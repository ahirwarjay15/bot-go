package services

import (
	"context"
	"log/slog"
	"sort"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var UserCommands = []gotgbot.BotCommand{
	{Command: "start", Description: "Start the adventure ✨"},
}

var OwnerCommands = []gotgbot.BotCommand{
	{Command: "start", Description: "Start the adventure ✨"},
	{Command: "settings", Description: "Open bot settings"},
	{Command: "file", Description: "Generate a permanent file link"},
	{Command: "anime", Description: "Generate individual anime episode links"},
	{Command: "batch", Description: "Generate a batch link for multiple files"},
	{Command: "shortener", Description: "Shorten a URL"},
	{Command: "stats", Description: "View bot statistics"},
	{Command: "broadcast", Description: "Broadcast a message to users"},
	{Command: "ban", Description: "Ban a user by Telegram ID"},
	{Command: "unban", Description: "Unban a user by Telegram ID"},
	{Command: "cancel", Description: "Cancel the current operation"},
	{Command: "set_start", Description: "Set the start message"},
	{Command: "set_start_text", Description: "Set start message text"},
	{Command: "set_invalid", Description: "Set invalid-post message"},
	{Command: "set_invalid_text", Description: "Set invalid-post text"},
	{Command: "set_auto_delete", Description: "Configure auto delete"},
	{Command: "set_auto_delete_time", Description: "Set auto-delete time"},
	{Command: "set_notice", Description: "Set notice message"},
	{Command: "set_after_delete", Description: "Configure after-delete message"},
	{Command: "set_after_delete_text", Description: "Set after-delete text"},
	{Command: "set_after_delete_button", Description: "Set after-delete button"},
	{Command: "set_shortener", Description: "Set shortener configuration"},
	{Command: "add_mod", Description: "Add a moderator (owner only)"},
	{Command: "del_mod", Description: "Remove a moderator (owner only)"},
	{Command: "pin_broadcast", Description: "Broadcast a message and pin it"},
}

func SetUserCommands(bot *gotgbot.Bot, userID int64) error {
	_, err := bot.SetMyCommands(UserCommands, &gotgbot.SetMyCommandsOpts{
		Scope: gotgbot.BotCommandScopeChat{ChatId: userID},
	})
	return err
}

func ConfigureBotCommands(ctx context.Context, bot *gotgbot.Bot, settings *config.Settings, db *mongo.Database) {
	if _, err := bot.SetMyCommandsWithContext(ctx, UserCommands, &gotgbot.SetMyCommandsOpts{
		Scope: gotgbot.BotCommandScopeAllPrivateChats{},
	}); err != nil {
		slog.Error("Could not register public Telegram command menu", "err", err)
		return
	}

	ownerSet := make(map[int64]struct{}, len(settings.OwnerIDs))
	ownerList := make([]int64, 0, len(settings.OwnerIDs))
	for _, id := range settings.OwnerIDs {
		if _, ok := ownerSet[id]; !ok {
			ownerSet[id] = struct{}{}
			ownerList = append(ownerList, id)
		}
	}
	sort.Slice(ownerList, func(i, j int) bool { return ownerList[i] < ownerList[j] })

	modSet := make(map[int64]struct{})
	cur, err := db.Collection("moderators").Find(ctx, bson.M{}, options.Find().SetProjection(bson.M{"user_id": 1}))
	if err == nil {
		defer cur.Close(ctx)
		for cur.Next(ctx) {
			var doc bson.M
			if decErr := cur.Decode(&doc); decErr == nil {
				if uid, ok := database.ToInt64(doc["user_id"]); ok && uid > 0 {
					if _, isOwner := ownerSet[uid]; !isOwner {
						modSet[uid] = struct{}{}
					}
				}
			}
		}
	}

	modList := make([]int64, 0, len(modSet))
	for id := range modSet {
		modList = append(modList, id)
	}
	sort.Slice(modList, func(i, j int) bool { return modList[i] < modList[j] })

	for _, uid := range modList {
		if err := SetUserCommands(bot, uid); err != nil {
			slog.Warn("Could not register moderator command menu", "chat_id", uid, "err", err)
		}
	}
	for _, uid := range ownerList {
		if _, err := bot.SetMyCommandsWithContext(ctx, OwnerCommands, &gotgbot.SetMyCommandsOpts{
			Scope: gotgbot.BotCommandScopeChat{ChatId: uid},
		}); err != nil {
			slog.Warn("Could not register owner command menu", "chat_id", uid, "err", err)
		}
	}
	slog.Info("Telegram command menus registered",
		"public", len(UserCommands),
		"moderators", len(modList),
		"owners", len(ownerList),
	)
}

// CanonicalCommand preserves old command spellings for existing integrations.
func CanonicalCommand(command string) string {
	switch command {
	case "setstart":
		return "set_start"
	case "setstarttext":
		return "set_start_text"
	case "setinvalid":
		return "set_invalid"
	case "setinvalidtext":
		return "set_invalid_text"
	case "setautodelete":
		return "set_auto_delete"
	case "setautodeletemin":
		return "set_auto_delete_time"
	case "setnotice":
		return "set_notice"
	case "setafterdelete":
		return "set_after_delete"
	case "setafterdeletetext":
		return "set_after_delete_text"
	case "setafterdeletebutton":
		return "set_after_delete_button"
	case "setshortener":
		return "set_shortener"
	case "addmod":
		return "add_mod"
	case "delmod":
		return "del_mod"
	case "exportfiles":
		return "export_files"
	case "pbroadcast":
		return "pin_broadcast"
	case "setautodeletetime", "set_auto_delete_min", "setafterdeletetime", "set_after_delete_time":
		return "set_auto_delete_time"
	default:
		return command
	}
}
