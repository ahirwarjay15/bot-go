package handlers

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func eligibleBroadcastRecipientFilter(jobID any, currentTime time.Time) bson.M {
	return bson.M{
		"job_id": jobID,
		"status": "pending",
		"$or": bson.A{
			bson.M{"retry_at": bson.M{"$exists": false}},
			bson.M{"retry_at": bson.M{"$lte": currentTime}},
		},
	}
}

func broadcastRetryWaitDuration(retryAt any, currentTime time.Time) time.Duration {
	var deadline time.Time
	switch value := retryAt.(type) {
	case bson.DateTime:
		deadline = value.Time()
	case time.Time:
		deadline = value
	default:
		return 100 * time.Millisecond
	}
	return max(0, deadline.Sub(currentTime))
}

func broadcastToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func FormatBroadcastReport(counts map[string]int64) string {
	statuses := []string{"sent", "failed", "blocked", "unknown", "skipped_banned"}
	norm := make(map[string]int64, len(statuses))
	var total int64
	for _, s := range statuses {
		v := counts[s]
		if v < 0 {
			v = 0
		}
		norm[s] = v
		total += v
	}
	return fmt.Sprintf(
		"<b><u>Bʀᴏᴀᴅᴄᴀꜱᴛ ʀᴇᴘᴏʀᴛ</u></b>\n\n<i>Recipients processed: %d\n"+
			"Sent successfully: %d\n"+
			"Failed: %d\n"+
			"Blocked/unreachable in this broadcast: %d\n"+
			"Delivery unknown: %d\n"+
			"Skipped (banned during broadcast): %d</i>",
		total, norm["sent"], norm["failed"], norm["blocked"], norm["unknown"], norm["skipped_banned"],
	)
}

func BroadcastConfirmationKeyboard(draftKey string) *gotgbot.InlineKeyboardMarkup {
	return &gotgbot.InlineKeyboardMarkup{
		InlineKeyboard: [][]gotgbot.InlineKeyboardButton{{
			{Text: "ᴄᴏɴꜰɪʀᴍ", CallbackData: "broadcast:yes:" + draftKey},
			{Text: "ᴄᴀɴᴄᴇʟ", CallbackData: "broadcast:no:" + draftKey},
		}},
	}
}

func HandleRemoveBotPinServiceMessage(b *gotgbot.Bot, ctx *ext.Context) error {
	msg := ctx.EffectiveMessage
	if b == nil || msg == nil || msg.PinnedMessage == nil {
		return nil
	}

	pinned := MaybeInaccessibleToMessage(msg.PinnedMessage)
	if pinned == nil {
		slog.Warn("Pin service message has no accessible pinned message",
			"chat_id", msg.Chat.Id, "service_message_id", msg.MessageId)
		return nil
	}
	if pinned.From == nil {
		slog.Warn("Pinned message has no sender; cannot verify bot ownership",
			"chat_id", msg.Chat.Id, "service_message_id", msg.MessageId,
			"pinned_message_id", pinned.MessageId, "sender_chat", pinned.SenderChat)
		return nil
	}

	// Resolve the same bot identity used by the Python implementation (getMe),
	// and retain the token-derived ID as a fallback if Telegram is temporarily unavailable.
	botID := b.Id
	botUser, identityErr := services.GetBotIdentity(b)
	if identityErr == nil && botUser != nil && botUser.Id != 0 {
		botID = botUser.Id
	} else if identityErr != nil {
		slog.Warn("Could not resolve bot identity while handling pin notice",
			"chat_id", msg.Chat.Id, "service_message_id", msg.MessageId,
			"bot_id", b.Id, "err", identityErr)
	}
	if botID == 0 || pinned.From.Id != botID {
		slog.Info("Keeping pin service message because pinned sender is not this bot",
			"chat_id", msg.Chat.Id, "service_message_id", msg.MessageId,
			"pinned_message_id", pinned.MessageId, "pinned_sender_id", pinned.From.Id,
			"bot_id", botID)
		return nil
	}

	// Delete the Telegram service notification, not the actual pinned message.
	if _, deleteErr := b.DeleteMessage(msg.Chat.Id, msg.MessageId, nil); deleteErr != nil {
		slog.Warn("Could not remove bot pin service message",
			"chat_id", msg.Chat.Id, "message_id", msg.MessageId, "err", deleteErr)
	} else {
		slog.Info("Removed bot pin service message",
			"chat_id", msg.Chat.Id, "service_message_id", msg.MessageId,
			"pinned_message_id", pinned.MessageId)
	}
	return nil
}
func HandleBroadcastCommand(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	if msg.ReplyToMessage == nil {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Reply to the message you want to broadcast, then send /broadcast.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	adminID := msg.From.Id
	var active bson.M
	if db.DB.Collection("broadcast_drafts").FindOne(bg, bson.M{
		"admin_id": adminID,
		"status":   bson.M{"$in": bson.A{"draft", "queued", "running"}},
	}).Decode(&active) == nil {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>You already have a pending broadcast draft or an active broadcast. Finish it before starting another.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}

	source := msg.ReplyToMessage
	cmdWord := ""
	if fields := strings.Fields(msg.Text); len(fields) > 0 {
		cmdWord = strings.ToLower(strings.TrimPrefix(strings.SplitN(fields[0], "@", 2)[0], "/"))
	}
	pinAfterSend := services.CanonicalCommand(cmdWord) == "pin_broadcast"
	recipients, countErr := database.CountActiveUsers(bg, db.DB)
	if countErr != nil {
		return countErr
	}

	var markupData any
	if source.ReplyMarkup != nil {
		if raw, err := json.Marshal(source.ReplyMarkup); err == nil {
			var m bson.M
			if json.Unmarshal(raw, &m) == nil {
				markupData = m
			}
		}
	}

	draftKey := broadcastToken(8)
	_, err := db.DB.Collection("broadcast_drafts").UpdateOne(
		bg,
		bson.M{"admin_id": adminID, "status": bson.M{"$nin": bson.A{"draft", "queued", "running"}}},
		bson.M{"$set": bson.M{
			"admin_id":       adminID,
			"chat_id":        source.Chat.Id,
			"message_id":     source.MessageId,
			"reply_markup":   markupData,
			"pin_after_send": pinAfterSend,
			"created_at":     time.Now().UTC(),
			"draft_key":      draftKey,
			"status":         "draft",
		}},
		options.UpdateOne().SetUpsert(true),
	)
	if err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Could not create the broadcast draft. Please try again.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}

	action := "broadcast"
	if pinAfterSend {
		action = "broadcast and pin"
	}
	text := fmt.Sprintf("<b><u>Bʀᴏᴀᴅᴄᴀꜱᴛ ᴄᴏɴꜰɪʀᴍᴀᴛɪᴏɴ</u></b>\n\n<i>Review the message before sending it to users.\nAction: %s\nRecipients: %d</i>", action, recipients)
	_, err = b.SendMessage(msg.Chat.Id, text, &gotgbot.SendMessageOpts{
		ParseMode:   "HTML",
		ReplyMarkup: BroadcastConfirmationKeyboard(draftKey),
	})
	if err != nil {
		_, _ = db.DB.Collection("broadcast_drafts").DeleteOne(bg, bson.M{"admin_id": adminID, "draft_key": draftKey, "status": "draft"})
		return err
	}
	return nil
}

func retryFailedBroadcastKeyboard(jobID any) *gotgbot.InlineKeyboardMarkup {
	id := fmt.Sprint(jobID)
	if objectID, ok := jobID.(bson.ObjectID); ok {
		id = objectID.Hex()
	}
	return &gotgbot.InlineKeyboardMarkup{InlineKeyboard: [][]gotgbot.InlineKeyboardButton{{
		{Text: "ʀᴇᴛʀʏ ғᴀɪʟᴇᴅ ᴜsᴇʀs", CallbackData: "broadcast:retryfailed:" + id},
	}}}
}

func mergeBroadcastCounts(previous, current map[string]int64) map[string]int64 {
	out := make(map[string]int64, 5)
	for _, status := range []string{"sent", "failed", "blocked", "unknown", "skipped_banned"} {
		out[status] = previous[status] + current[status]
	}
	if len(previous) > 0 {
		out["failed"] = current["failed"]
	}
	return out
}

func HandleBroadcastCallback(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	q := ctx.CallbackQuery
	if q == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(q.From.Id, settings) {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Not authorized.", ShowAlert: true})
		return nil
	}
	parts := strings.Split(q.Data, ":")
	action := ""
	draftKey := ""
	if len(parts) > 1 {
		action = parts[1]
	}
	if len(parts) > 2 {
		draftKey = parts[2]
	}
	if len(parts) != 3 || draftKey == "" || (action != "yes" && action != "no" && action != "back" && action != "retryfailed") {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Invalid broadcast action.", ShowAlert: true})
		return nil
	}
	adminID := q.From.Id
	var qMsg *gotgbot.Message
	if q.Message != nil {
		qMsg = MaybeInaccessibleToMessage(q.Message)
	}

	if action == "retryfailed" {
		jobID, err := bson.ObjectIDFromHex(draftKey)
		if err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Invalid retry request.", ShowAlert: true})
			return nil
		}
		res, err := db.DB.Collection("broadcast_jobs").UpdateOne(bg, bson.M{"_id": jobID, "admin_id": adminID, "status": "retryable"}, bson.M{"$set": bson.M{"status": "retry_requested", "retry_started_at": time.Now().UTC()}})
		if err != nil || res.ModifiedCount != 1 {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "No retry could be confirmed.", ShowAlert: true})
			return err
		}
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "✨ Retry queued for failed recipients."})
		return nil
	}

	if action == "no" || action == "back" {
		res, _ := db.DB.Collection("broadcast_drafts").DeleteOne(bg, bson.M{
			"admin_id":  adminID,
			"status":    "draft",
			"draft_key": draftKey,
		})
		if res == nil || res.DeletedCount == 0 {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "This broadcast draft is no longer active.", ShowAlert: true})
			return nil
		}
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Broadcast cancelled."})
		if qMsg != nil {
			txt := "<i>Broadcast cancelled.</i>"
			if action == "back" {
				txt = "<i>Back. Draft cancelled.</i>"
			}
			_, _, _ = editMessageText(b, txt, &gotgbot.EditMessageTextOpts{
				ChatId:    qMsg.Chat.Id,
				MessageId: qMsg.MessageId,
				ParseMode: "HTML",
			})
		}
		return nil
	}

	reportChatID := adminID
	var reportMsgID any
	if qMsg != nil {
		reportChatID = qMsg.Chat.Id
		reportMsgID = qMsg.MessageId
	}

	var draft bson.M
	err := db.DB.Collection("broadcast_drafts").FindOneAndUpdate(
		bg,
		bson.M{"admin_id": adminID, "status": "draft", "draft_key": draftKey},
		bson.M{"$set": bson.M{
			"status":            "queued",
			"queued_at":         time.Now().UTC(),
			"report_chat_id":    reportChatID,
			"report_message_id": reportMsgID,
		}},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&draft)
	if err != nil {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "No pending broadcast draft, or it has already been queued.", ShowAlert: true})
		return nil
	}

	// The worker materializes the queued draft idempotently. A second job
	// upsert here could recreate a job after a fast worker already finished.
	_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "✨ Broadcast queued."})
	return nil
}

func deliverBroadcastRecipient(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database, job, recipient bson.M) error {
	uid, _ := database.ToInt64(recipient["user_id"])
	srcChatID, _ := database.ToInt64(job["source_chat_id"])
	srcMsgID, _ := database.ToInt64(job["source_message_id"])

	opts := &gotgbot.CopyMessageOpts{}
	if rmRaw := job["reply_markup"]; rmRaw != nil {
		if raw, err := database.BSONToJSON(rmRaw); err == nil {
			var kb gotgbot.InlineKeyboardMarkup
			if json.Unmarshal(raw, &kb) == nil && len(kb.InlineKeyboard) > 0 {
				opts.ReplyMarkup = &kb
			}
		}
	}

	coll := db.Collection("broadcast_recipients")
	filter := bson.M{"_id": recipient["_id"], "status": "sending"}
	checkpoint := func(fields bson.M) error {
		res, err := coll.UpdateOne(ctx, filter, bson.M{"$set": fields})
		if err != nil {
			return err
		}
		if res.MatchedCount != 1 {
			return errors.New("lost recipient claim")
		}
		return nil
	}
	mid, _ := database.ToInt64(recipient["copied_id"])
	if mid == 0 {
		if services.IsBanned(uid) {
			return checkpoint(bson.M{"status": "skipped_banned", "finished_at": time.Now().UTC()})
		}
		copied, err := bot.CopyMessageWithContext(services.DurableRetry(ctx), uid, srcChatID, srcMsgID, opts)
		if err != nil {
			if seconds, limited := services.RetryAfterSeconds(err); limited {
				return checkpoint(deferredRecipient(seconds))
			}
			return checkpoint(bson.M{"status": broadcastFailureStatus(err), "error": fmt.Sprintf("%T", err), "finished_at": time.Now().UTC()})
		}
		if copied == nil || copied.MessageId <= 0 {
			return checkpoint(bson.M{"status": "unknown"})
		}
		mid = copied.MessageId
		if pin, _ := job["pin_after_send"].(bool); !pin {
			return checkpoint(bson.M{"status": "sent", "finished_at": time.Now().UTC()})
		}
		if err := checkpoint(bson.M{"copied_id": mid}); err != nil {
			return err
		}
	}
	pinned, err := bot.PinChatMessageWithContext(services.DurableRetry(ctx), uid, mid, &gotgbot.PinChatMessageOpts{DisableNotification: true})
	if seconds, limited := services.RetryAfterSeconds(err); limited {
		return checkpoint(deferredRecipient(seconds))
	}
	outcome := "pinned"
	if err != nil || !pinned {
		outcome = "unconfirmed"
		if services.IsTelegramAPIError(err) {
			outcome = "failed"
		}
	}
	return checkpoint(bson.M{"status": "sent", "pin_status": outcome, "finished_at": time.Now().UTC()})
}

func deferredRecipient(seconds int64) bson.M {
	return bson.M{"status": "pending", "retry_at": services.RetryDeadline(time.Now().UTC(), seconds)}
}

func broadcastFailureStatus(err error) string {
	var tg *gotgbot.TelegramError
	if services.IsTelegramForbidden(err) {
		return "blocked"
	}
	if errors.As(err, &tg) && tg.Code >= 400 && tg.Code < 500 && tg.Code != 429 && tg.Code != 408 {
		return "failed"
	}
	return "unknown"
}

// Recover only under the exclusive polling lease. A persisted copy ID means
// only the pin is pending. Other interrupted sends cannot be safely replayed.
func recoverBroadcasts(ctx context.Context, db *mongo.Database) error {
	coll := db.Collection("broadcast_recipients")
	if _, err := coll.UpdateMany(ctx, bson.M{"status": "sending", "copied_id": bson.M{"$gt": 0}}, bson.M{"$set": bson.M{"status": "pending"}}); err != nil {
		return err
	}
	if _, err := coll.UpdateMany(ctx, bson.M{"status": "sending"}, bson.M{"$set": bson.M{"status": "unknown", "recovered_at": time.Now().UTC()}}); err != nil {
		return err
	}
	_, err := db.Collection("broadcast_jobs").UpdateMany(ctx, bson.M{"status": "reporting", "report_message_id": bson.M{"$gt": 0}}, bson.M{"$set": bson.M{"status": "processing"}})
	return err
}

func loadBroadcastRecipients(ctx context.Context, db *mongo.Database, jobID any) error {
	cur, err := db.Collection("users").Find(ctx, bson.M{}, options.Find().SetProjection(bson.M{"id": 1, "_id": 0}))
	if err != nil {
		return err
	}
	defer cur.Close(ctx)
	var batch []mongo.WriteModel
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		_, err := db.Collection("broadcast_recipients").BulkWrite(ctx, batch, options.BulkWrite().SetOrdered(false))
		batch = batch[:0]
		return err
	}
	count := 0
	for cur.Next(ctx) {
		var row struct {
			IDs string `bson:"id"`
		}
		if err := cur.Decode(&row); err != nil {
			return err
		}
		for part := range strings.SplitSeq(row.IDs, ",") {
			if part == "" {
				continue
			}
			uid, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
			if err != nil || uid <= 0 {
				return errors.New("invalid broadcast recipient record")
			}
			model := mongo.NewUpdateOneModel().SetFilter(bson.M{"job_id": jobID, "user_id": uid}).SetUpdate(bson.M{"$setOnInsert": bson.M{"status": "pending"}}).SetUpsert(true)
			batch = append(batch, model)
			count++
			if len(batch) == 1000 {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	if err := cur.Err(); err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	_, err = db.Collection("broadcast_jobs").UpdateOne(ctx, bson.M{"_id": jobID}, bson.M{"$set": bson.M{"recipients_loaded": true, "recipient_count": count}})
	return err
}

const broadcastBatchSize = 10

// Probe once so an idle job or a future retry doesn't fan out empty queries.
// Each remaining slot claims independently, with a common eligibility cutoff.
func claimBroadcastBatch(ctx context.Context, db *mongo.Database, jobID any) ([]bson.M, error) {
	coll := db.Collection("broadcast_recipients")
	now := time.Now().UTC()
	claim := func() (bson.M, error) {
		var rec bson.M
		err := coll.FindOneAndUpdate(ctx, eligibleBroadcastRecipientFilter(jobID, now),
			bson.M{"$set": bson.M{"status": "sending", "attempted_at": now}, "$unset": bson.M{"retry_at": ""}},
			options.FindOneAndUpdate().SetSort(bson.D{{Key: "user_id", Value: 1}}).SetProjection(bson.M{"_id": 1, "user_id": 1, "copied_id": 1})).Decode(&rec)
		if err == mongo.ErrNoDocuments {
			return nil, nil
		}
		return rec, err
	}
	first, err := claim()
	if err != nil || first == nil {
		return nil, err
	}
	recipients := make([]bson.M, 1, broadcastBatchSize)
	recipients[0] = first
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i := 1; i < broadcastBatchSize; i++ {
		wg.Go(func() {
			rec, claimErr := claim()
			mu.Lock()
			defer mu.Unlock()
			if claimErr != nil {
				err = errors.Join(err, claimErr)
			} else if rec != nil {
				recipients = append(recipients, rec)
			}
		})
	}
	wg.Wait()
	return recipients, err
}

// RunBroadcastWorker processes queued broadcasts using MongoDB Change Streams and 10-way concurrent delivery.
func RunBroadcastWorker(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database) error {
	if err := recoverBroadcasts(ctx, db); err != nil {
		return err
	}
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{
			"$or": bson.A{
				bson.M{"ns.coll": bson.M{"$in": bson.A{"broadcast_jobs", "broadcast_drafts"}}, "operationType": "insert",
					"fullDocument.status": bson.M{"$in": bson.A{"queued", "preparing", "pending", "processing", "retry_requested"}}},
				bson.M{"ns.coll": bson.M{"$in": bson.A{"broadcast_jobs", "broadcast_drafts"}}, "operationType": "replace",
					"fullDocument.status": bson.M{"$in": bson.A{"queued", "preparing", "pending", "processing", "retry_requested"}}},
				bson.M{"ns.coll": bson.M{"$in": bson.A{"broadcast_jobs", "broadcast_drafts"}}, "operationType": "update",
					"updateDescription.updatedFields.status": bson.M{"$in": bson.A{"queued", "preparing", "pending", "processing", "retry_requested"}}},
			},
		}}},
	}
	// Only the wake-up matters. Keep the resume token and omit document bodies.
	pipeline = append(pipeline, bson.D{{Key: "$project", Value: bson.M{"_id": 1}}})
	streamOpts := options.ChangeStream().SetMaxAwaitTime(10 * time.Minute)
	stream, err := db.Watch(ctx, pipeline, streamOpts)
	if err != nil {
		return fmt.Errorf("broadcast change stream startup failed: %w", err)
	}
	defer stream.Close(context.Background())

	wakeCh := make(chan struct{}, 1)
	streamErrCh := make(chan error, 1)
	watchCtx, cancelWatch := context.WithCancel(ctx)
	stopped := make(chan struct{})
	defer func() { cancelWatch(); <-stopped }()
	go func() {
		defer close(stopped)
		for stream.Next(watchCtx) {
			select {
			case wakeCh <- struct{}{}:
			default:
			}
		}
		if err := stream.Err(); err != nil {
			streamErrCh <- err
		} else {
			streamErrCh <- errors.New("broadcast change stream stopped unexpectedly")
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-streamErrCh:
			return err
		default:
		}

		// Recover crash window between draft=queued and job insert
		if dCur, err := db.Collection("broadcast_drafts").Find(ctx, bson.M{"status": "queued"}, options.Find().SetLimit(20)); err == nil {
			for dCur.Next(ctx) {
				var draft bson.M
				if err := dCur.Decode(&draft); err != nil {
					dCur.Close(ctx)
					return err
				}
				pinAfter, _ := draft["pin_after_send"].(bool)
				reportChat := draft["report_chat_id"]
				if reportChat == nil {
					reportChat = draft["admin_id"]
				}
				createdAt := draft["queued_at"]
				if createdAt == nil {
					createdAt = draft["created_at"]
				}
				if createdAt == nil {
					createdAt = time.Now().UTC()
				}
				_, err = db.Collection("broadcast_jobs").UpdateOne(
					ctx,
					bson.M{"draft_id": draft["_id"]},
					bson.M{"$setOnInsert": bson.M{
						"draft_id":          draft["_id"],
						"admin_id":          draft["admin_id"],
						"source_chat_id":    draft["chat_id"],
						"source_message_id": draft["message_id"],
						"reply_markup":      draft["reply_markup"],
						"pin_after_send":    pinAfter,
						"report_chat_id":    reportChat,
						"report_message_id": draft["report_message_id"],
						"status":            "preparing",
						"created_at":        createdAt,
						"recipients_loaded": false,
					}},
					options.UpdateOne().SetUpsert(true),
				)
				if err != nil {
					dCur.Close(ctx)
					return err
				}
			}
			dCur.Close(ctx)
			if err := dCur.Err(); err != nil {
				return err
			}
		} else {
			return err
		}

		var job bson.M
		err := db.Collection("broadcast_jobs").FindOneAndUpdate(
			ctx,
			bson.M{"status": bson.M{"$in": bson.A{"preparing", "pending", "processing", "retry_requested"}}},
			bson.M{"$set": bson.M{"worker_seen_at": time.Now().UTC()}},
			options.FindOneAndUpdate().SetSort(bson.D{{Key: "created_at", Value: 1}}),
		).Decode(&job)
		if err == mongo.ErrNoDocuments {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case err := <-streamErrCh:
				return err
			case <-wakeCh:
			}
			continue
		}
		if err != nil {
			return err
		}

		jobID := job["_id"]
		if job["status"] == "retry_requested" {
			_, err := db.Collection("broadcast_recipients").UpdateMany(ctx, bson.M{"job_id": jobID, "status": "failed"}, bson.M{"$set": bson.M{"status": "pending"}, "$inc": bson.M{"attempts": 1}, "$unset": bson.M{"error": "", "finished_at": "", "retry_at": ""}})
			if err != nil {
				return err
			}
		}
		if job["status"] != "processing" {
			if _, err := db.Collection("broadcast_jobs").UpdateOne(ctx, bson.M{"_id": jobID}, bson.M{"$set": bson.M{"status": "processing"}}); err != nil {
				return err
			}
		}
		if loaded, _ := job["recipients_loaded"].(bool); !loaded {
			if err := loadBroadcastRecipients(ctx, db, jobID); err != nil {
				return err
			}
		}
		for {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Finish confirmed claims even if another slot had a database error.
			recipients, claimErr := claimBroadcastBatch(ctx, db, jobID)
			if claimErr != nil && len(recipients) == 0 {
				return claimErr
			}
			if len(recipients) == 0 {
				retryNow := time.Now().UTC()
				var deferred bson.M
				if err := db.Collection("broadcast_recipients").FindOne(
					ctx,
					bson.M{"job_id": jobID, "status": "pending", "retry_at": bson.M{"$gt": retryNow}},
					options.FindOne().SetSort(bson.D{{Key: "retry_at", Value: 1}}).SetProjection(bson.M{"retry_at": 1}),
				).Decode(&deferred); err == nil {
					waitDur := broadcastRetryWaitDuration(deferred["retry_at"], retryNow)
					timer := time.NewTimer(waitDur)
					select {
					case <-ctx.Done():
						timer.Stop()
						return ctx.Err()
					case <-timer.C:
					}
					continue
				} else if err != mongo.ErrNoDocuments {
					return err
				}
				outstanding, err := db.Collection("broadcast_recipients").CountDocuments(ctx, bson.M{"job_id": jobID, "status": bson.M{"$in": bson.A{"pending", "sending"}}})
				if err != nil {
					return err
				}
				if outstanding > 0 {
					continue
				}

				finalized, err := db.Collection("broadcast_jobs").UpdateOne(
					ctx,
					bson.M{"_id": jobID, "status": bson.M{"$in": bson.A{"preparing", "pending", "processing"}}},
					bson.M{"$set": bson.M{"status": "reporting", "reporting_at": time.Now().UTC()}},
				)
				if err != nil {
					return err
				}
				if finalized.ModifiedCount != 1 {
					break
				}
				pin, _ := job["pin_after_send"].(bool)
				counts, failures, err := broadcastReportCounts(ctx, db, jobID, pin)
				if err != nil {
					return err
				}
				previous := make(map[string]int64)
				if raw, ok := database.AsMap(job["previous_counts"]); ok {
					for key, value := range raw {
						if count, valid := database.ToInt64(value); valid {
							previous[key] = count
						}
					}
				}
				combined := mergeBroadcastCounts(previous, counts)
				report := FormatBroadcastReport(combined)
				if pin {
					report += fmt.Sprintf("\n<i>Pins failed or unconfirmed: %d</i>", failures)
				}
				var reportErr error
				reportChatID, _ := database.ToInt64(job["report_chat_id"])
				reportMsgID, hasMsgID := database.ToInt64(job["report_message_id"])
				var retryMarkup *gotgbot.InlineKeyboardMarkup
				if counts["failed"] > 0 {
					retryMarkup = retryFailedBroadcastKeyboard(jobID)
				}
				if hasMsgID && reportMsgID > 0 {
					opts := &gotgbot.EditMessageTextOpts{ChatId: reportChatID, MessageId: reportMsgID, ParseMode: "HTML"}
					if retryMarkup != nil {
						opts.ReplyMarkup = *retryMarkup
					}
					_, _, reportErr = editMessageTextWithContext(ctx, bot, report, opts)
				} else if reportChatID != 0 {
					opts := &gotgbot.SendMessageOpts{ParseMode: "HTML"}
					if retryMarkup != nil {
						opts.ReplyMarkup = retryMarkup
					}
					_, reportErr = bot.SendMessageWithContext(ctx, reportChatID, report, opts)
				}

				// Keep recipient records for retries and unresolved outcomes. Do not
				// roll these totals into previous_counts again on the next attempt.
				status := "completed"
				if combined["unknown"] > 0 {
					status = "review"
				}
				if counts["failed"] > 0 {
					status = "retryable"
				}
				if reportErr != nil && !(services.IsTelegramBadRequest(reportErr) && strings.Contains(strings.ToLower(reportErr.Error()), "message is not modified")) {
					slog.Warn("Broadcast report unconfirmed", "err", reportErr)
					status = "report_unconfirmed"
				}
				if _, err := db.Collection("broadcast_drafts").DeleteOne(ctx, bson.M{"_id": job["draft_id"]}); err != nil {
					return err
				}
				if _, err := db.Collection("broadcast_jobs").UpdateOne(ctx, bson.M{"_id": jobID}, bson.M{"$set": bson.M{"status": status, "counts": combined, "failed_count": counts["failed"], "last_reported_at": time.Now().UTC()}}); err != nil {
					return err
				}
				if status == "completed" {
					if _, err := db.Collection("broadcast_recipients").DeleteMany(ctx, bson.M{"job_id": jobID}); err != nil {
						return err
					}
					if _, err := db.Collection("broadcast_jobs").DeleteOne(ctx, bson.M{"_id": jobID}); err != nil {
						return err
					}
				}
				break
			}

			var wg sync.WaitGroup
			failures := make(chan error, len(recipients))
			for _, rec := range recipients {
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer func() {
						if recover() != nil {
							failures <- errors.New("broadcast recipient worker panic")
						}
					}()
					if err := deliverBroadcastRecipient(ctx, bot, db, job, rec); err != nil {
						failures <- err
					}
				}()
			}
			wg.Wait()
			close(failures)
			if err := errors.Join(claimErr, <-failures); err != nil {
				return err
			}
		}
	}
}

// Compute all terminal outcomes for this job in one bounded aggregation.
func broadcastReportCounts(ctx context.Context, db *mongo.Database, jobID any, pin bool) (map[string]int64, int64, error) {
	group := bson.M{"_id": nil}
	sumIf := func(expr bson.M) bson.M { return bson.M{"$sum": bson.M{"$cond": bson.A{expr, 1, 0}}} }
	counts := map[string]int64{"sent": 0, "failed": 0, "blocked": 0, "unknown": 0, "skipped_banned": 0}
	for status := range counts {
		group[status] = sumIf(bson.M{"$eq": bson.A{"$status", status}})
	}
	if pin {
		group["pin_errors"] = sumIf(bson.M{"$in": bson.A{"$pin_status", bson.A{"failed", "unconfirmed"}}})
	}
	cur, err := db.Collection("broadcast_recipients").Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"job_id": jobID}}},
		{{Key: "$group", Value: group}},
	})
	if err != nil {
		return nil, 0, err
	}
	defer cur.Close(ctx)
	if !cur.Next(ctx) {
		return counts, 0, cur.Err()
	}
	var row bson.M
	if err := cur.Decode(&row); err != nil {
		return nil, 0, err
	}
	for status := range counts {
		counts[status], _ = database.ToInt64(row[status])
	}
	failures, _ := database.ToInt64(row["pin_errors"])
	return counts, failures, nil
}
