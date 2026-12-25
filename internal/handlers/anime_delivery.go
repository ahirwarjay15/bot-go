package handlers

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type animeGenerationSession struct {
	SourceChannelID int64                `bson:"source_channel_id"`
	DestinationChatID int64              `bson:"destination_chat_id"`
	PanelID         int64                `bson:"panel_id"`
	PromptID        int64                `bson:"prompt_id"`
	Items           []animeCollectedItem `bson:"items"`
	DeliveryScope   string               `bson:"delivery_scope"`
	CreatedAt       time.Time            `bson:"created_at"`
}

func animeSessionKey(botID, userID int64) string {
	return fmt.Sprintf("%d:%d", botID, userID)
}

func animeCollectionScope(userID, panelID int64) string {
	return fmt.Sprintf("%d:%d", userID, panelID)
}

func createAnimeSession(ctx context.Context, db *mongo.Database, botID, userID, source, destination, panelID, promptID int64, items []animeCollectedItem) error {
	_, err := db.Collection("anime_generation_sessions").InsertOne(ctx, bson.M{
		"_id": animeSessionKey(botID, userID), "source_channel_id": source, "destination_chat_id": destination,
		"panel_id": panelID, "prompt_id": promptID, "items": items, "created_at": time.Now().UTC(),
		"delivery_scope": animeCollectionScope(userID, panelID),
	})
	return err
}

// Use Telegram's stable media identity, or the original channel/message identity
// for non-media messages. No network lookup is required to deduplicate a collection.
func animeMediaIdentity(msg *gotgbot.Message) string {
	switch {
	case msg.Document != nil:
		return msg.Document.FileUniqueId
	case msg.Video != nil:
		return msg.Video.FileUniqueId
	case msg.Animation != nil:
		return msg.Animation.FileUniqueId
	case msg.Audio != nil:
		return msg.Audio.FileUniqueId
	case msg.Voice != nil:
		return msg.Voice.FileUniqueId
	case msg.VideoNote != nil:
		return msg.VideoNote.FileUniqueId
	case msg.Sticker != nil:
		return msg.Sticker.FileUniqueId
	case len(msg.Photo) != 0:
		return msg.Photo[len(msg.Photo)-1].FileUniqueId
	default:
		return ""
	}
}

func animeItemIdentity(item animeCollectedItem) string {
	if item.FileUniqueID != "" {
		return "media:" + item.FileUniqueID
	}
	if item.OriginChatID != 0 && item.OriginMessageID > 0 {
		return fmt.Sprintf("origin:%d:%d", item.OriginChatID, item.OriginMessageID)
	}
	return fmt.Sprintf("input:%d:%d", item.OriginalChatID, item.OriginalMessageID)
}

type animeLinkRecord struct {
	State           string `bson:"state"`
	SourceMessageID int64  `bson:"source_message_id"`
	RecordKey       string `bson:"record_key"`
	Link            string `bson:"link"`
	MessageID       int64  `bson:"message_id"`
	Attempt         string `bson:"attempt"`
	CreatedAt       time.Time `bson:"created_at"`
	UpdatedAt       time.Time `bson:"updated_at"`
}

type animeUncertainDelivery struct {
	Key, Link, Attempt string
}

func (e *animeUncertainDelivery) Error() string { return "anime destination send has an uncertain outcome" }

var animeLinkLocks [256]sync.Mutex

// Scope deduplication to one requested collection, not the lifetime of a file.
// The same collection keeps the same key across retries and process restarts.
func animeDeliveryKey(botID, destination int64, scope string, item animeCollectedItem) string {
	if scope == "" {
		return fmt.Sprintf("%d:%d:%s", botID, destination, animeItemIdentity(item))
	}
	return fmt.Sprintf("%d:%d:collection:%s:%s", botID, destination, scope, animeItemIdentity(item))
}

func animeLegacyRecordBelongsToSession(rec animeLinkRecord, created time.Time) bool {
	// Missing timestamps are ambiguous: preserve the old checkpoint rather
	// than blindly replaying a possibly confirmed send.
	return created.IsZero() || (rec.CreatedAt.IsZero() && rec.UpdatedAt.IsZero()) ||
		(!rec.CreatedAt.IsZero() && !rec.CreatedAt.Before(created)) ||
		(!rec.UpdatedAt.IsZero() && !rec.UpdatedAt.Before(created))
}

func animeSessionDeliveryKey(ctx context.Context, collection *mongo.Collection, botID, userID int64, session animeGenerationSession, item animeCollectedItem) (string, error) {
	if session.DeliveryScope != "" {
		return animeDeliveryKey(botID, session.DestinationChatID, session.DeliveryScope, item), nil
	}
	// Recover unfinished collections from the prior release without replaying
	// their confirmed sends. Historical checkpoints from before this job must
	// not suppress a new requested link.
	legacyKey := animeDeliveryKey(botID, session.DestinationChatID, "", item)
	var legacy animeLinkRecord
	err := collection.FindOne(ctx, bson.M{"_id": legacyKey}).Decode(&legacy)
	if err == nil && animeLegacyRecordBelongsToSession(legacy, session.CreatedAt) {
		return legacyKey, nil
	}
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return "", err
	}
	return animeDeliveryKey(botID, session.DestinationChatID, animeCollectionScope(userID, session.PanelID), item), nil
}

func updateAnimeLink(ctx context.Context, collection *mongo.Collection, key, state string, fields bson.M) error {
	fields["updated_at"] = time.Now().UTC()
	r, err := collection.UpdateOne(ctx, bson.M{"_id": key, "state": state}, bson.M{"$set": fields})
	if err == nil && r.MatchedCount != 1 {
		return errors.New("anime link checkpoint state changed")
	}
	return err
}

// A structured Telegram 4xx rejection means the mutation was not accepted.
// Transport failures, timeouts and server errors do not establish that.
func animeDefiniteRejection(err error) bool {
	var telegramErr *gotgbot.TelegramError
	return errors.As(err, &telegramErr) && telegramErr.Code >= 400 && telegramErr.Code < 500 && telegramErr.Code != 408
}

func resolveAnimeLinkReview(ctx context.Context, db *mongo.Database, key, link, attempt string, wasSent bool) error {
	state := "ready"
	if wasSent {
		state = "sent"
	}
	r, err := db.Collection("anime_link_deliveries").UpdateOne(ctx,
		bson.M{"_id": key, "state": "sending", "link": link, "attempt": attempt},
		bson.M{"$set": bson.M{"state": state, "owner_confirmed_sent": wasSent, "updated_at": time.Now().UTC()}})
	if err == nil && r.MatchedCount != 1 {
		return errors.New("anime review checkpoint state changed")
	}
	return err
}

// publishAnimeLink claims the persisted request before sending. A crash or
// unconfirmed response leaves it in sending state; only evidence or an explicit
// owner review can move it out of that state.
func publishAnimeLink(ctx context.Context, collection *mongo.Collection, key string, rec animeLinkRecord, knownID int64, knownAttempt string, send func() (*gotgbot.Message, error)) (int64, string, error) {
	switch rec.State {
	case "sent":
		return rec.MessageID, rec.Attempt, nil
	case "sending":
		if knownID > 0 && knownAttempt != "" && knownAttempt == rec.Attempt {
			err := updateAnimeLink(ctx, collection, key, "sending", bson.M{"state": "sent", "message_id": knownID})
			return knownID, rec.Attempt, err
		}
		return 0, "", &animeUncertainDelivery{Key: key, Link: rec.Link, Attempt: rec.Attempt}
	case "ready":
		// Continue below.
	default:
		return 0, "", errors.New("unknown anime destination checkpoint state")
	}
	if rec.Link == "" {
		return 0, "", errors.New("missing saved anime link")
	}
	attempt := bson.NewObjectID().Hex()
	if err := updateAnimeLink(ctx, collection, key, "ready", bson.M{"state": "sending", "attempt": attempt}); err != nil {
		return 0, "", err
	}
	post, err := send()
	if err != nil {
		if animeDefiniteRejection(err) {
			if saveErr := updateAnimeLink(ctx, collection, key, "sending", bson.M{"state": "ready"}); saveErr != nil {
				return 0, "", saveErr
			}
			return 0, "", err
		}
		return 0, "", &animeUncertainDelivery{Key: key, Link: rec.Link, Attempt: attempt}
	}
	if post == nil || post.MessageId <= 0 {
		return 0, "", &animeUncertainDelivery{Key: key, Link: rec.Link, Attempt: attempt}
	}
	err = updateAnimeLink(ctx, collection, key, "sending", bson.M{"state": "sent", "message_id": post.MessageId})
	return post.MessageId, attempt, err
}

func deliverAnimeLink(ctx context.Context, b *gotgbot.Bot, db *mongo.Database, userID int64, session animeGenerationSession, username string, item animeCollectedItem) (int64, string, error) {
	collection := db.Collection("anime_link_deliveries")
	key, err := animeSessionDeliveryKey(ctx, collection, b.Id, userID, session, item)
	if err != nil {
		return 0, "", fmt.Errorf("resolve anime delivery checkpoint: %w", err)
	}
	source := session.SourceChannelID
	digest := sha256.Sum256([]byte(key))
	lock := &animeLinkLocks[digest[0]]
	lock.Lock()
	defer lock.Unlock()

	var rec animeLinkRecord
	err = collection.FindOneAndUpdate(ctx, bson.M{"_id": key},
		bson.M{"$setOnInsert": bson.M{"state": "ready", "source_message_id": item.SourceMessageID, "created_at": time.Now().UTC()}},
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&rec)
	if mongo.IsDuplicateKeyError(err) {
		err = collection.FindOne(ctx, bson.M{"_id": key}).Decode(&rec)
	}
	if err != nil {
		return 0, "", err
	}
	if rec.State == "sent" {
		return rec.MessageID, rec.Attempt, nil
	}
	if rec.State == "sending" {
		return publishAnimeLink(ctx, collection, key, rec, item.LinkMessageID, item.LinkAttempt, nil)
	}
	if rec.State != "ready" {
		return 0, "", errors.New("invalid anime link checkpoint state")
	}
	if rec.SourceMessageID == 0 {
		copied, err := animeRetryStep("copy anime item to storage", func() (*gotgbot.MessageId, error) {
			return b.CopyMessageWithContext(ctx, source, item.OriginalChatID, item.OriginalMessageID, nil)
		})
		if err != nil {
			return 0, "", err
		}
		if copied == nil || copied.MessageId <= 0 {
			return 0, "", errors.New("missing anime storage copy confirmation")
		}
		rec.SourceMessageID = copied.MessageId
		if err := updateAnimeLink(ctx, collection, key, "ready", bson.M{"source_message_id": rec.SourceMessageID}); err != nil {
			return 0, "", err
		}
	}
	if rec.RecordKey == "" {
		repo := database.NewFileRepository(db)
		doc, err := repo.SaveFile(ctx, rec.SourceMessageID, nil, item.Buttons)
		if err != nil {
			return 0, "", err
		}
		rec.RecordKey, _ = doc["key"].(string)
		if rec.RecordKey == "" {
			return 0, "", errors.New("missing anime file record key")
		}
		if err := updateAnimeLink(ctx, collection, key, "ready", bson.M{"record_key": rec.RecordKey}); err != nil {
			return 0, "", err
		}
	}
	if rec.Link == "" {
		token, err := database.BuildDeeplinkToken(rec.RecordKey)
		if err != nil {
			return 0, "", err
		}
		rec.Link = fmt.Sprintf("https://t.me/%s?start=%s", username, token)
		if err := updateAnimeLink(ctx, collection, key, "ready", bson.M{"link": rec.Link}); err != nil {
			return 0, "", err
		}
	}

	caption := item.ReplyText
	if caption == "" {
		caption = item.FileName
	}
	if caption == "" {
		caption = "File"
	}
	prefix := rec.Link + "\n\n"
	offset := int64(len(utf16.Encode([]rune(prefix))))
	shifted := make([]gotgbot.MessageEntity, 0, len(item.ReplyEntities))
	for _, ent := range item.ReplyEntities {
		ent.Offset += offset
		shifted = append(shifted, ent)
	}
	return publishAnimeLink(ctx, collection, key, rec, 0, "", func() (*gotgbot.Message, error) {
		return animeRetryStep("send anime destination link", func() (*gotgbot.Message, error) {
			return animeSendMessageMode(b, session.DestinationChatID, prefix+caption, &gotgbot.SendMessageOpts{
				Entities: shifted, ReplyMarkup: copyLinkKeyboard(rec.Link),
			}, true)
		})
	})
}
