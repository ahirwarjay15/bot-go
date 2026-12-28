//go:build integration

package handlers

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestLocalForceJoinCommit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	settings := &config.Settings{OwnerIDs: []int64{7}, MongoDBURI: "mongodb://127.0.0.1:27099/?replicaSet=local", MongoDBDBName: "fixture_" + bson.NewObjectID().Hex()}
	db := database.NewDatabase(settings, true, false)
	if err := db.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	defer db.DB.Drop(ctx)
	if err := PatchSetting(ctx, db.DB, "force_join", bson.M{"enabled": true, "channels": bson.A{"@first"}, "message": "Keep"}, nil); err != nil {
		t.Fatal(err)
	}
	r := &optimizationRecorder{}
	b := &gotgbot.Bot{BotClient: r}
	store := fsm.NewMemoryStorage()
	store.UpdateData(7, 7, map[string]any{"pending_forcejoin_chat_id": int64(-10055), "pending_forcejoin_channel_id": "-10055", "pending_forcejoin_chat_title": "Private", "pending_forcejoin_chat_type": "channel"})
	data := "settings:forcejoin_mode:join_request"
	msg := gotgbot.Message{Chat: gotgbot.Chat{Id: 7}, MessageId: 23, ReplyMarkup: &gotgbot.InlineKeyboardMarkup{InlineKeyboard: [][]gotgbot.InlineKeyboardButton{{{CallbackData: data}}}}}
	q := &gotgbot.CallbackQuery{Data: data, Message: msg, From: gotgbot.User{Id: 7}}
	tap := func() {
		t.Helper()
		if err := HandleSettingsCallback(b, &ext.Context{Update: &gotgbot.Update{CallbackQuery: q}}, settings, db, store); err != nil {
			t.Fatal(err)
		}
	}
	verify := func(want []string, links int64) bson.M {
		t.Helper()
		cfg, channels, saved, err := loadForceJoinSettings(ctx, db.DB, settings)
		if err != nil || !slices.Equal(channels, want) || cfg["message"] != "Keep" || cfg["enabled"] != true || len(saved) != int(links) {
			t.Fatal(err, cfg, saved)
		}
		if n, err := db.DB.Collection("force_join_links").CountDocuments(ctx, bson.M{}); err != nil || n != links {
			t.Fatal(n, err)
		}
		return saved["-10055"]
	}
	r.reject = "createChatInviteLink"
	tap()
	if !slices.Equal(r.methods, []string{"createChatInviteLink", "answerCallbackQuery"}) || r.params[1]["show_alert"] != true {
		t.Fatal(r.methods, r.params)
	}
	verify([]string{"@first"}, 0)
	r.reject = ""
	// A concurrent change must roll back both invite and metadata, and revoke the unused invite.
	stale := bson.M{"_id": 1, "channels": bson.A{"@old"}}
	if err := addForceJoinChat(ctx, b, db.DB, stale, []string{"@old"}, &gotgbot.ChatFullInfo{Id: -10066, Type: "channel"}, "normal"); err == nil {
		t.Fatal("accepted stale list")
	}
	if !slices.Contains(r.methods, "revokeChatInviteLink") {
		t.Fatal(r.methods)
	}
	verify([]string{"@first"}, 0)
	tap()
	saved := verify([]string{"@first", "-10055"}, 1)
	if saved["button_url"] != "https://t.me/+Example" || saved["channel_title"] != "Private" || saved["mode"] != "join_request" || r.params[len(r.params)-2]["creates_join_request"] != true {
		t.Fatal(saved, r.methods)
	}
	tap()
	verify([]string{"@first", "-10055"}, 1)
}
