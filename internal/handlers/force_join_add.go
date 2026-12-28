package handlers

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func newForceJoinInvite(ctx context.Context, b *gotgbot.Bot, id int64, mode string) (string, error) {
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		invite, err := b.CreateChatInviteLinkWithContext(ctx, id, &gotgbot.CreateChatInviteLinkOpts{CreatesJoinRequest: mode == "join_request"})
		if seconds, limited := services.RetryAfterSeconds(err); limited {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(time.Duration(seconds) * time.Second):
			}
			continue
		}
		if err != nil {
			return "", err
		}
		if invite == nil || invite.IsRevoked || strings.TrimSpace(invite.InviteLink) == "" {
			return "", errors.New("missing or revoked invite")
		}
		if invite.CreatesJoinRequest != (mode == "join_request") {
			revokeUnusedInvite(ctx, b, id, invite.InviteLink)
			return "", errors.New("unexpected invite access mode")
		}
		return invite.InviteLink, nil
	}
}

// Telegram mutations stay outside WithTransaction: MongoDB may rerun its callback.
func addForceJoinChat(ctx context.Context, b *gotgbot.Bot, db *mongo.Database, cfg bson.M, channels []string, chat *gotgbot.ChatFullInfo, mode string) error {
	channel := strconv.FormatInt(chat.Id, 10)
	for _, ch := range channels {
		if ch == channel || (chat.Username != "" && strings.EqualFold(ch, "@"+chat.Username)) {
			return errors.New("That Force Sub chat is already configured.")
		}
	}
	if len(channels) >= 10 {
		return errors.New("Maximum 10 Force Sub channels/groups are allowed.")
	}
	session, err := db.Client().StartSession()
	if err != nil {
		return errors.New("Could not start saving settings. Please try again.")
	}
	defer session.EndSession(ctx)
	private := chat.Username == ""
	target := "https://t.me/" + chat.Username
	if private {
		target, err = newForceJoinInvite(ctx, b, chat.Id, mode)
		if err != nil {
			slog.Warn("Force Sub invite creation failed", "chat_id", chat.Id, "err", err)
			return errors.New("Could not create an invite. Check the bot's invite permissions and try again.")
		}
	}
	title := chat.Title
	if title == "" {
		title = channel
	}
	now := time.Now().UTC()
	// Match the original list so a concurrent owner edit cannot be overwritten.
	filter := bson.M{"key": "force_join", "channel": bson.M{"$exists": false}}
	for _, key := range []string{"channels", "channels_override"} {
		if value, ok := cfg[key]; ok {
			filter[key] = value
		} else {
			filter[key] = bson.M{"$exists": false}
		}
	}
	readyToCommit := false
	_, err = session.WithTransaction(ctx, func(tx context.Context) (any, error) {
		readyToCommit = false
		if private {
			if _, err := db.Collection("force_join_links").InsertOne(tx, bson.M{
				"channel": channel, "chat_id": chat.Id, "invite_link": target, "mode": mode, "created_at": now,
			}); err != nil {
				return nil, err
			}
		}
		settings := db.Collection("settings")
		_, err := settings.UpdateOne(tx, bson.M{"key": "force_join_channel", "channel": channel},
			bson.M{"$set": bson.M{"button_url": target, "chat_id": chat.Id, "is_private": private,
				"channel_title": title, "chat_type": chat.Type, "mode": mode, "metadata_cached_at": now},
				"$unset": bson.M{"link_mode": "", "refresh_at": "", "expires_at": ""}}, options.UpdateOne().SetUpsert(true))
		if err != nil {
			return nil, err
		}
		result, err := settings.UpdateOne(tx, filter, bson.M{"$set": bson.M{
			"channels": append(channels, channel), "channels_override": true, "enabled": true,
		}}, options.UpdateOne().SetUpsert(cfg["_id"] == nil))
		if err != nil {
			return nil, err
		}
		if result.MatchedCount == 0 && result.UpsertedCount == 0 {
			return nil, errors.New("chat list changed")
		}
		readyToCommit = true
		return nil, nil
	})
	if err != nil {
		slog.Error("Force Sub add failed", "chat_id", chat.Id, "err", err)
		// A lost commit acknowledgement is not proof that the invite is unused.
		if private && !readyToCommit {
			revokeUnusedInvite(ctx, b, chat.Id, target)
		}
		return errors.New("Could not confirm the update. Reopen Force Sub and check the chat list.")
	}
	if private {
		retireLegacyForceJoinLinks(ctx, b, db, channel)
	}
	return nil
}

func revokeUnusedInvite(ctx context.Context, b *gotgbot.Bot, id int64, target string) {
	if _, err := b.RevokeChatInviteLinkWithContext(ctx, id, target, nil); err != nil {
		slog.Warn("Could not revoke unused invite", "chat_id", id, "err", err)
	}
}
