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
	wait := deadline.Sub(currentTime)
	if wait < 100*time.Millisecond {
		return 100 * time.Millisecond
	}
	return wait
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
		"<b><u>BROADCAST REPORT</u></b>\n\n<i>Recipients processed: %d\n"+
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
	pinAfterSend := cmdWord == "pbroadcast"
	recipients, _ := database.CountActiveUsers(bg, db.DB)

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
		bson.M{"admin_id": adminID},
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
	text := fmt.Sprintf("<b><u>BROADCAST CONFIRMATION</u></b>\n\n<i>Review the message before sending it to users.\nAction: %s\nRecipients: %d</i>", action, recipients)
	_, _ = b.SendMessage(msg.Chat.Id, text, &gotgbot.SendMessageOpts{
		ParseMode:   "HTML",
		ReplyMarkup: BroadcastConfirmationKeyboard(draftKey),
	})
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
		var job bson.M
		if err := db.DB.Collection("broadcast_jobs").FindOne(bg, bson.M{
			"_id": jobID, "admin_id": adminID, "status": "retryable",
		}).Decode(&job); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "No failed recipients are waiting for retry.", ShowAlert: true})
			return nil
		}
		res, err := db.DB.Collection("broadcast_recipients").UpdateMany(
			bg, bson.M{"job_id": jobID, "status": "failed"},
			bson.M{"$set": bson.M{"status": "pending"}, "$inc": bson.M{"attempts": 1},
				"$unset": bson.M{"error": "", "finished_at": "", "retry_at": ""}},
		)
		if err != nil || res.ModifiedCount == 0 {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "No failed recipients are available to retry.", ShowAlert: true})
			return nil
		}
		_, _ = db.DB.Collection("broadcast_jobs").UpdateOne(
			bg, bson.M{"_id": jobID, "status": "retryable"},
			bson.M{"$set": bson.M{"status": "processing", "retry_started_at": time.Now().UTC()}},
		)
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: fmt.Sprintf("Retry queued for %d failed users.", res.ModifiedCount)})
		if qMsg != nil {
			_, _, _ = editMessageText(b, "<i>Retrying failed broadcast recipients.</i>", &gotgbot.EditMessageTextOpts{
				ChatId: qMsg.Chat.Id, MessageId: qMsg.MessageId, ParseMode: "HTML",
			})
		}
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

	pinAfter, _ := draft["pin_after_send"].(bool)
	_, _ = db.DB.Collection("broadcast_jobs").UpdateOne(
		bg,
		bson.M{"draft_id": draft["_id"]},
		bson.M{"$setOnInsert": bson.M{
			"draft_id":          draft["_id"],
			"admin_id":          adminID,
			"source_chat_id":    draft["chat_id"],
			"source_message_id": draft["message_id"],
			"reply_markup":      draft["reply_markup"],
			"pin_after_send":    pinAfter,
			"report_chat_id":    reportChatID,
			"report_message_id": reportMsgID,
			"status":            "preparing",
			"created_at":        time.Now().UTC(),
			"recipients_loaded": false,
		}},
		options.UpdateOne().SetUpsert(true),
	)
	_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Broadcast queued."})
	if qMsg != nil {
		_, _, _ = editMessageText(b, "<i>Broadcast queued.</i> You will receive the delivery report when it finishes.", &gotgbot.EditMessageTextOpts{
			ChatId:    qMsg.Chat.Id,
			MessageId: qMsg.MessageId,
			ParseMode: "HTML",
		})
	}
	return nil
}

func deliverBroadcastRecipient(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database, job, recipient bson.M) {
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

	copied, err := bot.CopyMessageWithContext(ctx, uid, srcChatID, srcMsgID, opts)
	if err == nil {
		if pin, _ := job["pin_after_send"].(bool); pin && copied != nil {
			if _, pinErr := bot.PinChatMessageWithContext(ctx, uid, copied.MessageId, &gotgbot.PinChatMessageOpts{
				DisableNotification: true,
			}); pinErr != nil {
				slog.Warn("Could not pin /pbroadcast message", "user_id", uid, "err", pinErr)
			}
		}
		_, _ = db.Collection("broadcast_recipients").UpdateOne(
			ctx,
			bson.M{"_id": recipient["_id"]},
			bson.M{"$set": bson.M{"status": "sent", "finished_at": time.Now().UTC()}},
		)
		return
	}

	if retrySec, isRetry := services.RetryAfterSeconds(err); isRetry {
		retryAt := time.Now().UTC().Add(time.Duration(float64(retrySec)*float64(time.Second)) + 500*time.Millisecond)
		_, _ = db.Collection("broadcast_recipients").UpdateOne(
			ctx,
			bson.M{"_id": recipient["_id"]},
			bson.M{"$set": bson.M{"status": "pending", "retry_at": retryAt}},
		)
		return
	}

	if services.IsTelegramForbidden(err) {
		_, _ = db.Collection("broadcast_recipients").UpdateOne(
			ctx,
			bson.M{"_id": recipient["_id"]},
			bson.M{"$set": bson.M{"status": "blocked", "finished_at": time.Now().UTC()}},
		)
		return
	}

	_, _ = db.Collection("broadcast_recipients").UpdateOne(
		ctx,
		bson.M{"_id": recipient["_id"]},
		bson.M{"$set": bson.M{"status": "failed", "error": fmt.Sprintf("%T", err), "finished_at": time.Now().UTC()}},
	)
}

// RunBroadcastWorker processes queued broadcasts using MongoDB Change Streams and 10-way concurrent delivery.
func RunBroadcastWorker(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database) error {
	staleBefore := time.Now().UTC().Add(-10 * time.Minute)
	_, _ = db.Collection("broadcast_recipients").UpdateMany(
		ctx,
		bson.M{"status": "sending", "attempted_at": bson.M{"$lte": staleBefore}},
		bson.M{"$set": bson.M{"status": "unknown", "error": "stale send recovered", "recovered_at": time.Now().UTC()}},
	)

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{
			"$or": bson.A{
				bson.M{"ns.coll": bson.M{"$in": bson.A{"broadcast_jobs", "broadcast_drafts"}}, "operationType": "insert",
					"fullDocument.status": bson.M{"$in": bson.A{"queued", "preparing", "pending", "processing", "reporting"}}},
				bson.M{"ns.coll": bson.M{"$in": bson.A{"broadcast_jobs", "broadcast_drafts"}}, "operationType": "replace",
					"fullDocument.status": bson.M{"$in": bson.A{"queued", "preparing", "pending", "processing", "reporting"}}},
				bson.M{"ns.coll": bson.M{"$in": bson.A{"broadcast_jobs", "broadcast_drafts"}}, "operationType": "update",
					"updateDescription.updatedFields.status": bson.M{"$in": bson.A{"queued", "preparing", "pending", "processing", "reporting"}}},
				bson.M{"ns.coll": "broadcast_recipients", "operationType": bson.M{"$in": bson.A{"insert", "update", "replace", "delete"}}},
			},
		}}},
	}
	streamOpts := options.ChangeStream().SetMaxAwaitTime(10 * time.Minute)
	stream, err := db.Watch(ctx, pipeline, streamOpts)
	if err != nil {
		return fmt.Errorf("broadcast change stream startup failed: %w", err)
	}
	defer stream.Close(context.Background())

	wakeCh := make(chan struct{}, 1)
	streamErrCh := make(chan error, 1)
	go func() {
		for stream.Next(ctx) {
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
				if dCur.Decode(&draft) != nil {
					continue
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
				_, _ = db.Collection("broadcast_jobs").UpdateOne(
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
			}
			dCur.Close(ctx)
		}

		var job bson.M
		err := db.Collection("broadcast_jobs").FindOneAndUpdate(
			ctx,
			bson.M{"status": bson.M{"$in": bson.A{"preparing", "pending", "processing"}}},
			bson.M{"$set": bson.M{"status": "processing", "worker_seen_at": time.Now().UTC()}},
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
		if loaded, _ := job["recipients_loaded"].(bool); !loaded {
			loadedCount := 0
			var batch []any
			if uCur, err := db.Collection("users").Find(ctx, bson.M{}, options.Find().SetProjection(bson.M{"id": 1})); err == nil {
				for uCur.Next(ctx) {
					var bucket bson.M
					if uCur.Decode(&bucket) != nil {
						continue
					}
					rawIDs, _ := bucket["id"].(string)
					for _, part := range strings.Split(rawIDs, ",") {
						if part == "" {
							continue
						}
						uid, parseErr := strconv.ParseInt(part, 10, 64)
						if parseErr != nil {
							continue
						}
						batch = append(batch, bson.M{
							"job_id":  jobID,
							"user_id": uid,
							"status":  "pending",
						})
						loadedCount++
						if len(batch) >= 1000 {
							_, _ = db.Collection("broadcast_recipients").InsertMany(ctx, batch, options.InsertMany().SetOrdered(false))
							batch = batch[:0]
						}
					}
				}
				uCur.Close(ctx)
			}
			if len(batch) > 0 {
				_, _ = db.Collection("broadcast_recipients").InsertMany(ctx, batch, options.InsertMany().SetOrdered(false))
			}
			_, _ = db.Collection("broadcast_jobs").UpdateOne(ctx, bson.M{"_id": jobID}, bson.M{
				"$set": bson.M{
					"recipients_loaded": true,
					"recipient_count":   loadedCount,
					"status":            "processing",
				},
			})
		}

		// Claim up to 10 eligible recipients atomically
		var recipients []bson.M
		for i := 0; i < 10; i++ {
			claimTime := time.Now().UTC()
			var rec bson.M
			err := db.Collection("broadcast_recipients").FindOneAndUpdate(
				ctx,
				eligibleBroadcastRecipientFilter(jobID, claimTime),
				bson.M{
					"$set":   bson.M{"status": "sending", "attempted_at": claimTime},
					"$unset": bson.M{"retry_at": ""},
				},
				options.FindOneAndUpdate().SetSort(bson.D{{Key: "user_id", Value: 1}}),
			).Decode(&rec)
			if err != nil {
				break
			}
			recipients = append(recipients, rec)
		}

		if len(recipients) == 0 {
			retryNow := time.Now().UTC()
			var deferred bson.M
			if db.Collection("broadcast_recipients").FindOne(
				ctx,
				bson.M{"job_id": jobID, "status": "pending", "retry_at": bson.M{"$gt": retryNow}},
				options.FindOne().SetSort(bson.D{{Key: "retry_at", Value: 1}}).SetProjection(bson.M{"retry_at": 1}),
			).Decode(&deferred) == nil {
				waitDur := broadcastRetryWaitDuration(deferred["retry_at"], retryNow)
				timer := time.NewTimer(waitDur)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
				continue
			}

			outstanding, _ := db.Collection("broadcast_recipients").CountDocuments(ctx, bson.M{
				"job_id": jobID,
				"status": bson.M{"$in": bson.A{"pending", "sending"}},
			})
			if outstanding > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case err := <-streamErrCh:
					return err
				case <-wakeCh:
				}
				continue
			}

			finalized, _ := db.Collection("broadcast_jobs").UpdateOne(
				ctx,
				bson.M{"_id": jobID, "status": bson.M{"$in": bson.A{"preparing", "pending", "processing"}}},
				bson.M{"$set": bson.M{"status": "reporting", "reporting_at": time.Now().UTC()}},
			)
			if finalized == nil || finalized.ModifiedCount == 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case err := <-streamErrCh:
					return err
				case <-wakeCh:
				}
				continue
			}

			counts := make(map[string]int64, 5)
			for _, st := range []string{"sent", "failed", "blocked", "unknown", "skipped_banned"} {
				c, _ := db.Collection("broadcast_recipients").CountDocuments(ctx, bson.M{"job_id": jobID, "status": st})
				counts[st] = c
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
				_, _, _ = editMessageTextWithContext(ctx, bot, report, opts)
			} else if reportChatID != 0 {
				opts := &gotgbot.SendMessageOpts{ParseMode: "HTML"}
				if retryMarkup != nil {
					opts.ReplyMarkup = retryMarkup
				}
				_, _ = bot.SendMessageWithContext(ctx, reportChatID, report, opts)
			}

			_, _ = db.Collection("broadcast_drafts").DeleteOne(ctx, bson.M{"_id": job["draft_id"]})
			if counts["failed"] > 0 {
				_, _ = db.Collection("broadcast_recipients").DeleteMany(ctx, bson.M{"job_id": jobID, "status": bson.M{"$ne": "failed"}})
				_, _ = db.Collection("broadcast_jobs").UpdateOne(ctx, bson.M{"_id": jobID},
					bson.M{"$set": bson.M{"status": "retryable", "previous_counts": combined, "failed_count": counts["failed"], "last_reported_at": time.Now().UTC()}})
			} else {
				_, _ = db.Collection("broadcast_recipients").DeleteMany(ctx, bson.M{"job_id": jobID})
				_, _ = db.Collection("broadcast_jobs").DeleteOne(ctx, bson.M{"_id": jobID})
			}
			continue
		}

		var wg sync.WaitGroup
		for _, rec := range recipients {
			wg.Add(1)
			go func(r bson.M) {
				defer wg.Done()
				deliverBroadcastRecipient(ctx, bot, db, job, r)
			}(rec)
		}
		wg.Wait()
	}
}
