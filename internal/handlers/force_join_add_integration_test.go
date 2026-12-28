//go:build integration

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	"github.com/ahirwarjay15/bot-go/internal/services"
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

type revokeProbe struct {
	optimizationRecorder
	calls atomic.Int32
	wrong atomic.Bool
}

func (c *revokeProbe) RequestWithContext(ctx context.Context, token, method string, p map[string]any, o *gotgbot.RequestOpts) (json.RawMessage, error) {
	if method != "revokeChatInviteLink" {
		return c.optimizationRecorder.RequestWithContext(ctx, token, method, p, o)
	}
	if p["chat_id"] != int64(-10055) || p["invite_link"] != "https://t.me/+old" {
		c.wrong.Store(true)
	}
	switch c.calls.Add(1) {
	case 1:
		return nil, errors.New("network unavailable")
	case 2:
		return nil, &gotgbot.TelegramError{Code: 429, ResponseParams: &gotgbot.ResponseParameters{RetryAfter: 1}}
	default:
		return json.RawMessage(`{"invite_link":"https://t.me/+old","is_revoked":true}`), nil
	}
}

func TestLocalRemovedInviteRetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cfg := &config.Settings{OwnerIDs: []int64{7}, MongoDBURI: "mongodb://127.0.0.1:27099/?replicaSet=local", MongoDBDBName: "fixture_" + bson.NewObjectID().Hex()}
	db := database.NewDatabase(cfg, true, false)
	if err := db.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	defer db.DB.Drop(ctx)
	probe := &revokeProbe{}
	bot := &gotgbot.Bot{BotClient: probe}
	const ch = "-10055"
	const old = "https://t.me/+old"
	insert := func(coll string, row bson.M) {
		t.Helper()
		if _, err := db.DB.Collection(coll).InsertOne(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	insert("settings", bson.M{"key": "force_join", "channels": bson.A{ch, "-10077"}, "channels_override": true, "enabled": true})
	insert("settings", bson.M{"key": "force_join_channel", "channel": ch, "button_url": old})
	insert("settings", bson.M{"key": "force_join_channel", "channel": "-10077", "button_url": "https://t.me/Public"})
	insert("force_join_links", bson.M{"channel": ch, "chat_id": int64(-10055), "invite_link": old})
	insert("pending_join_requests", bson.M{"_id": int64(-10055)})
	tap := func(action string) {
		t.Helper()
		data := "settings:" + action + ":0"
		msg := gotgbot.Message{Chat: gotgbot.Chat{Id: 7}, MessageId: 23, ReplyMarkup: &gotgbot.InlineKeyboardMarkup{InlineKeyboard: [][]gotgbot.InlineKeyboardButton{{{CallbackData: data}}}}}
		q := &gotgbot.CallbackQuery{Data: data, Message: msg, From: gotgbot.User{Id: 7}}
		if err := HandleSettingsCallback(bot, &ext.Context{Update: &gotgbot.Update{CallbackQuery: q}}, cfg, db, fsm.NewMemoryStorage()); err != nil {
			t.Fatal(err)
		}
	}
	// Reject the queue insert and verify that removal rolls back with it.
	if err := db.DB.RunCommand(ctx, bson.D{{Key: "collMod", Value: "tasks"}, {Key: "validator", Value: bson.M{"kind": bson.M{"$ne": "force_join_revoke"}}}}).Err(); err != nil {
		t.Fatal(err)
	}
	if err := removeForceJoinChat(ctx, bot, db.DB, cfg, 0); err == nil {
		t.Fatal("removal committed without a durable task")
	}
	_, before, original, err := loadForceJoinSettings(ctx, db.DB, cfg)
	if err != nil || !slices.Equal(before, []string{ch, "-10077"}) || original[ch]["button_url"] != old {
		t.Fatal(before, original, err)
	}
	if err := db.DB.RunCommand(ctx, bson.D{{Key: "collMod", Value: "tasks"}, {Key: "validator", Value: bson.M{}}}).Err(); err != nil {
		t.Fatal(err)
	}
	tap("forcejoin_remove_one")
	tap("forcejoin_del")
	tasks := db.DB.Collection("tasks")
	if n, err := tasks.CountDocuments(ctx, bson.M{}); err != nil || n != 1 {
		t.Fatal("expected one unique private invite", n, err)
	}
	for _, name := range []string{"pending_join_requests", "force_join_links"} {
		if n, err := db.DB.Collection(name).CountDocuments(ctx, bson.M{}); err != nil || n != 0 {
			t.Fatal(name, n, err)
		}
	}
	force, channels, saved, err := loadForceJoinSettings(ctx, db.DB, cfg)
	if err != nil || len(channels) != 0 || len(saved) != 0 || force["enabled"] != false {
		t.Fatal(force, channels, saved, err)
	}
	if err := addForceJoinChat(ctx, bot, db.DB, force, channels, &gotgbot.ChatFullInfo{Id: -10055, Type: "channel"}, "normal"); err != nil {
		t.Fatal(err)
	}
	run := func(until func() bool) {
		t.Helper()
		workerCtx, stop := context.WithCancel(context.Background())
		defer stop()
		done := make(chan error, 1)
		go func() { done <- services.RunTaskWorker(workerCtx, bot, db.DB) }()
		for !until() {
			select {
			case err := <-done:
				t.Fatal("worker exited", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
		stop()
		<-done
	}
	filter := bson.M{"invite_link": old, "status": "pending", "retry_count": 1}
	run(func() bool { return tasks.FindOne(ctx, filter).Err() == nil })
	if err := tasks.FindOne(ctx, bson.M{"deadline": bson.M{"$gte": time.Now().Add(50 * time.Second)}}).Err(); err != nil {
		t.Fatal("missing backoff")
	}
	// Simulate an interrupted attempt on restart, then let the worker handle a real timer.
	if _, err := tasks.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"status": "processing"}}); err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	run(func() bool { n, err := tasks.CountDocuments(ctx, bson.M{}); return err == nil && n == 0 })
	if time.Since(begin) < time.Second || probe.calls.Load() != 3 || probe.wrong.Load() {
		t.Fatal("incorrect retry, duplicate, or wrong target", probe.calls.Load())
	}
	if err := db.DB.Collection("force_join_links").FindOne(ctx, bson.M{"channel": ch, "invite_link": "https://t.me/+Normal"}).Err(); err != nil {
		t.Fatal(err)
	}
}

func TestLocalPublicInvites(t *testing.T) {
	ctx := t.Context()
	settings := &config.Settings{OwnerIDs: []int64{7}, MongoDBURI: "mongodb://127.0.0.1:27099/?replicaSet=local", MongoDBDBName: "fixture_" + bson.NewObjectID().Hex()}
	db := database.NewDatabase(settings, true, false)
	if err := db.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	defer db.DB.Drop(ctx)
	const ch = "-10055"
	const id = int64(-10055)
	r := &optimizationRecorder{status: "left"}
	b := &gotgbot.Bot{BotClient: r}
	if err := PatchSetting(ctx, db.DB, "force_join", bson.M{"channels": bson.A{ch}, "enabled": true}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Collection("settings").InsertOne(ctx, bson.M{"key": "force_join_channel", "channel": ch, "chat_id": id, "button_url": "https://t.me/OldName", "is_private": false, "channel_title": "Keep", "metadata_cached_at": time.Now(), "mode": "normal"}); err != nil {
		t.Fatal(err)
	}
	r.reject = "createChatInviteLink"
	UpgradePublicForceJoinLinks(ctx, b, db.DB, settings)
	if err := db.DB.Collection("settings").FindOne(ctx, bson.M{"channel": ch, "button_url": "https://t.me/OldName"}).Err(); err != nil {
		t.Fatal(err)
	}
	*r = optimizationRecorder{status: "left"}
	UpgradePublicForceJoinLinks(ctx, b, db.DB, settings)
	UpgradePublicForceJoinLinks(ctx, b, db.DB, settings)
	if !slices.Equal(r.methods, []string{"createChatInviteLink"}) {
		t.Fatal(r.methods)
	}
	check := func(want string, missing bool) {
		t.Helper()
		_, channels, saved, err := loadForceJoinSettings(ctx, db.DB, settings)
		if err != nil || saved[ch]["is_private"] != false || saved[ch]["channel_title"] != "Keep" {
			t.Fatal(saved, err)
		}
		r.methods = nil
		if got := JoinStatus(ctx, b, 7, channels, db.DB, saved); (len(got) > 0) != missing || !slices.Equal(r.methods, []string{"getChatMember"}) {
			t.Fatal(got, r.methods)
		}
		if url := buildForceJoinMarkup(ctx, db.DB, channels, saved, nil, "file", true, "Retry").InlineKeyboard[0][0].Url; url != want {
			t.Fatal(url)
		}
	}
	pending := func() {
		req := &gotgbot.ChatJoinRequest{Chat: gotgbot.Chat{Id: id, Type: "channel"}, From: gotgbot.User{Id: 7}}
		if err := HandleChatJoinRequest(b, &ext.Context{Update: &gotgbot.Update{ChatJoinRequest: req}}, db); err != nil {
			t.Fatal(err)
		}
	}
	pending()
	check("https://t.me/+Normal", true)
	if err := removeForceJoinChat(ctx, b, db.DB, settings, 0); err != nil {
		t.Fatal(err)
	}
	if err := db.DB.Collection("tasks").FindOne(ctx, bson.M{"kind": "force_join_revoke", "invite_link": "https://t.me/+Normal", "chat_id": id}).Err(); err != nil {
		t.Fatal(err)
	}
	cfg, channels, _, err := loadForceJoinSettings(ctx, db.DB, settings)
	if err != nil {
		t.Fatal(err)
	}
	chat := &gotgbot.ChatFullInfo{Id: id, Type: "channel", Title: "Keep", Username: "Public"}
	if err := addForceJoinChat(ctx, b, db.DB, cfg, channels, chat, "join_request"); err != nil {
		t.Fatal(err)
	}
	check("https://t.me/+Example", true)
	pending()
	check("https://t.me/+Example", false)
	ev := &gotgbot.ChatMemberUpdated{Chat: gotgbot.Chat{Id: id, Username: "Public", Type: "channel"}, OldChatMember: gotgbot.ChatMemberLeft{}, NewChatMember: gotgbot.ChatMemberMember{User: gotgbot.User{Id: 7}}}
	if err := HandleChatMember(b, &ext.Context{Update: &gotgbot.Update{ChatMember: ev}}, db); err != nil {
		t.Fatal(err)
	}
	check("https://t.me/+Example", true)
}
