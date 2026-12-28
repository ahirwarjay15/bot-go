package services

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const inviteRevocationKind = "force_join_revoke"

// QueueInviteRevocation runs inside the removal transaction. The existing
// change stream wakes the task worker as soon as the removal commits.
func QueueInviteRevocation(ctx context.Context, db *mongo.Database, chatID int64, link string) error {
	_, err := db.Collection("tasks").InsertOne(ctx, bson.M{
		"kind": inviteRevocationKind, "chat_id": chatID, "invite_link": link,
		"status": "pending", "deadline": time.Now().UTC(),
	})
	return err
}

func IsUnusableInviteError(err error) bool {
	if !IsTelegramBadRequest(err) {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, term := range []string{"invite link is invalid", "invite link has expired", "invite link was revoked", "invite link is revoked", "already revoked", "already expired", "invite_hash_expired", "invite_hash_invalid"} {
		if strings.Contains(msg, term) {
			return true
		}
	}
	return false
}

// Never look up the current channel URL: the owner may have re-added it.
func runInviteRevocation(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database, task bson.M) error {
	id, _ := database.ToInt64(task["chat_id"])
	link, _ := task["invite_link"].(string)
	filter := bson.M{"_id": task["_id"], "kind": inviteRevocationKind, "status": "processing"}
	tasks := db.Collection("tasks")
	if id == 0 || link == "" {
		_, err := tasks.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"status": "unknown"}})
		return err
	}
	result, err := bot.RevokeChatInviteLinkWithContext(DurableRetry(ctx), id, link, nil)
	if err == nil && (result == nil || !result.IsRevoked || result.InviteLink != link) {
		err = errors.New("unconfirmed Force Sub invite revocation")
	}
	if err == nil || IsUnusableInviteError(err) {
		_, err = tasks.DeleteOne(ctx, filter)
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	count, _ := database.ToInt64(task["retry_count"])
	now := time.Now().UTC()
	var deadline time.Time
	if seconds, limited := RetryAfterSeconds(err); limited {
		deadline = RetryDeadline(now, seconds)
	} else {
		// Back off from one minute to hourly, without dropping unresolved links.
		deadline = now.Add(min(time.Minute<<min(max(count, 0), 6), time.Hour))
		count++
	}
	slog.Warn("Force Sub invite revocation pending", "chat_id", id, "retry_at", deadline)
	_, err = tasks.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"status": "pending", "deadline": deadline, "retry_count": count}, "$unset": bson.M{"claimed_at": ""}})
	return err
}
