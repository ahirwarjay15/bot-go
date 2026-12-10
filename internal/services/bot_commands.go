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

var ModeratorCommands = []gotgbot.BotCommand{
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
	{Command: "setstart", Description: "Set the start message"},
	{Command: "setstarttext", Description: "Set start message text"},
	{Command: "setinvalid", Description: "Set invalid-post message"},
	{Command: "setinvalidtext", Description: "Set invalid-post text"},
	{Command: "setautodelete", Description: "Configure auto delete"},
	{Command: "setautodeletemin", Description: "Set auto-delete minimum"},
	{Command: "setnotice", Description: "Set notice message"},
	{Command: "setafterdelete", Description: "Configure after-delete message"},
	{Command: "setafterdeletetext", Description: "Set after-delete text"},
	{Command: "setafterdeletebutton", Description: "Set after-delete button"},
	{Command: "setshortener", Description: "Set shortener configuration"},
	{Command: "addmod", Description: "Add a moderator (owner only)"},
	{Command: "delmod", Description: "Remove a moderator (owner only)"},
	{Command: "export", Description: "Export the complete database"},
	{Command: "exportfiles", Description: "Export file records"},
}

var OwnerCommands = append(append([]gotgbot.BotCommand(nil), ModeratorCommands...),
	gotgbot.BotCommand{Command: "pbroadcast", Description: "Broadcast a message and pin it"},
)

func SetUserCommands(bot *gotgbot.Bot, userID int64) error {
	_, err := bot.SetMyCommands(UserCommands, &gotgbot.SetMyCommandsOpts{
		Scope: gotgbot.BotCommandScopeChat{ChatId: userID},
	})
	return err
}

func SetModeratorCommands(bot *gotgbot.Bot, userID int64) error {
	_, err := bot.SetMyCommands(ModeratorCommands, &gotgbot.SetMyCommandsOpts{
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
		if err := SetModeratorCommands(bot, uid); err != nil {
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
