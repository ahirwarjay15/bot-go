package database

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var legacyBotCollections = []string{
	"deeplink_codes", "files", "moderators", "tasks", "broadcast_jobs",
	"batch_deliveries", "delivery_requests", "broadcast_drafts",
	"system_migrations", "settings", "broadcast_recipients", "service_locks",
	"batch_sessions", "users", "banned_users", "pending_join_requests", "batches",
	"force_join_links",
}

func CleanupLegacyDatabase(ctx context.Context, bot *gotgbot.Bot, client *mongo.Client, activeDBName string) (bool, error) {
	legacyName := strings.TrimSpace(os.Getenv("LEGACY_MONGODB_DB_NAME"))
	if legacyName == "" || legacyName == activeDBName {
		return false, nil
	}
	legacy := client.Database(legacyName)
	const marker = "titania_legacy_bot_database_reset_v1"

	var existing bson.M
	err := legacy.Collection("system_migrations").FindOne(ctx, bson.M{"_id": marker}).Decode(&existing)
	if err == nil {
		return false, nil
	}
	if err != mongo.ErrNoDocuments {
		return false, err
	}

	cur, err := legacy.Collection("settings").Find(ctx, bson.M{
		"key":        "force_join_channel",
		"button_url": bson.M{"$type": "string"},
	})
	if err == nil {
		defer cur.Close(ctx)
		for cur.Next(ctx) {
			var cfg bson.M
			if decErr := cur.Decode(&cfg); decErr != nil {
				continue
			}
			chatID, ok := ToInt64(cfg["channel"])
			inviteLink, _ := cfg["button_url"].(string)
			if !ok || chatID == 0 || inviteLink == "" {
				continue
			}
			if _, revErr := bot.RevokeChatInviteLink(chatID, inviteLink, nil); revErr != nil {
				slog.Warn("Could not revoke a legacy Force Join link", "chat_id", chatID, "err", revErr)
			}
		}
	}

	for _, collName := range legacyBotCollections {
		if collName == "system_migrations" {
			continue
		}
		if _, err := legacy.Collection(collName).DeleteMany(ctx, bson.M{}); err != nil {
			slog.Error("Could not clear legacy bot collection", "collection", collName, "err", err)
			return false, err
		}
	}

	if _, err := legacy.Collection("system_migrations").DeleteMany(ctx, bson.M{}); err != nil {
		return false, err
	}
	if _, err := legacy.Collection("system_migrations").InsertOne(ctx, bson.M{
		"_id":             marker,
		"completed":       true,
		"completed_at":    time.Now().UTC(),
		"active_database": activeDBName,
	}); err != nil {
		return false, err
	}
	slog.Info("Legacy bot database was reset; unrelated databases were not touched", "legacy_db", legacyName)
	return true, nil
}
