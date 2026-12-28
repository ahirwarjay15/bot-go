//go:build integration

package handlers

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestLocalOptimizations(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var finds, aggregates, swaps atomic.Int32
	monitor := &event.CommandMonitor{Started: func(_ context.Context, e *event.CommandStartedEvent) {
		switch e.CommandName {
		case "find":
			finds.Add(1)
		case "aggregate":
			aggregates.Add(1)
		case "findAndModify":
			swaps.Add(1)
		}
	}}
	client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27099/?replicaSet=local").SetServerSelectionTimeout(5 * time.Second).SetMonitor(monitor))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Disconnect(context.Background())
	db := client.Database("fixture_" + bson.NewObjectID().Hex())
	defer db.Drop(ctx)
	source := int64(-10010)
	settings := &config.Settings{OwnerIDs: []int64{7}, SourceChannelID: &source}
	wrapper := &database.Database{Settings: settings, DB: db, Client: client}
	insert := func(name string, row bson.M) {
		t.Helper()
		if _, err := db.Collection(name).InsertOne(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	r := &optimizationRecorder{status: "left"}
	b := &gotgbot.Bot{User: gotgbot.User{Id: 42, Username: "DemoBot"}, BotClient: r}
	insert("settings", bson.M{"key": "auto_delete", "enabled": true})
	insert("settings", bson.M{"key": "after_delete", "enabled": true, "text": "Keep"})
	insert("settings", bson.M{"key": "after_delete", "channel": "other", "enabled": false})
	insert("tasks", bson.M{"status": "pending"})
	auto, after, err := loadDeleteSettings(ctx, db)
	if err != nil || finds.Load() != 1 || auto["enabled"] != true || after["text"] != "Keep" {
		t.Fatal(auto, after, err, finds.Load())
	}
	if err := applyAutoDeleteEnabled(ctx, db, false, after); err != nil {
		t.Fatal(err)
	}
	if err := db.Collection("tasks").FindOne(ctx, bson.M{"after_delete_snapshot.text": "Keep", "after_delete_snapshot.enabled": true}).Err(); err != nil {
		t.Fatal(err)
	}
	if err := setAfterDeleteEnabled(ctx, db, true); err == nil {
		t.Fatal("enabled after delete without auto delete")
	}
	for i, status := range []string{"sent", "sent", "blocked", "failed", "unknown", "skipped_banned"} {
		row := bson.M{"job_id": 1, "status": status}
		if i < 2 {
			row["pin_status"] = []string{"failed", "unconfirmed"}[i]
		}
		insert("broadcast_recipients", row)
	}
	insert("broadcast_recipients", bson.M{"job_id": 2, "status": "sent", "pin_status": "failed"})
	counts, pins, err := broadcastReportCounts(ctx, db, 1, true)
	if err != nil || aggregates.Load() != 1 || counts["sent"] != 2 || counts["blocked"] != 1 || counts["failed"] != 1 || counts["unknown"] != 1 || counts["skipped_banned"] != 1 || pins != 2 {
		t.Fatal(counts, pins, err)
	}
	counts, pins, err = broadcastReportCounts(ctx, db, 3, false)
	if err != nil || len(counts) != 5 || counts["sent"] != 0 || pins != 0 {
		t.Fatal(counts, pins, err)
	}
	ch := "-100777"
	cfg := bson.M{"key": "force_join_channel", "channel": ch, "channel_title": "Original", "chat_type": "channel", "is_private": true, "mode": "join_request"}
	insert("settings", cfg)
	if !EnsureForceJoinLink(ctx, b, db, ch, cfg) {
		t.Fatal("missing invite")
	}
	if err := SaveForceJoinChannelLabel(ctx, db, ch, "Updated"); err != nil {
		t.Fatal(err)
	}
	if err := db.Collection("settings").FindOne(ctx, bson.M{"channel": ch, "button_text": "Updated", "channel_title": "Original", "mode": "join_request", "button_url": "https://t.me/+Example"}).Err(); err != nil {
		t.Fatal(err)
	}
	missing := JoinStatus(ctx, b, 7, []string{ch}, db, map[string]bson.M{ch: cfg})
	if !slices.Equal(missing, []string{ch}) || !slices.Equal(r.methods, []string{"createChatInviteLink", "getChatMember"}) {
		t.Fatal(missing, r.methods)
	}
	msg := &gotgbot.Message{MessageId: 55, From: &gotgbot.User{Id: 7}, Chat: gotgbot.Chat{Id: 7, Type: "private"}}
	*r = optimizationRecorder{kind: "channel", status: "administrator"}
	pickerStore := fsm.NewMemoryStorage()
	msg.Text = "@example"
	for range 2 {
		pickerStore.SetState(7, 7, StateSettingWaiting)
		pickerStore.UpdateData(7, 7, map[string]any{"field": "forcejoin_wait_chat"})
		if !HandleSettingsInput(b, &ext.Context{EffectiveMessage: msg}, settings, wrapper, pickerStore) {
			t.Fatal("chat selection ignored")
		}
	}
	if err := db.Collection("settings").FindOne(ctx, bson.M{"channel": "-1001234", "channel_title": "Saved Name", "is_private": false}).Err(); err != nil {
		t.Fatal(err, r.methods)
	}
	before := finds.Load()
	BuildForceJoinPage(ctx, db, settings)
	if finds.Load() != before+1 || slices.Index(r.methods, "getChat") != 0 || slices.Contains(r.methods[1:], "getChat") {
		t.Fatal(r.methods)
	}
	before = finds.Load()
	msg.Text = "/settings"
	*r = optimizationRecorder{}
	for _, reject := range []string{"", "sendMessage", ""} {
		r.reject = reject
		if err := HandleSettingsCommand(b, &ext.Context{EffectiveMessage: msg}, settings, wrapper); err != nil {
			t.Fatal(err)
		}
	}
	if finds.Load() != before || swaps.Load() != 2 || !slices.Equal(r.methods, []string{"sendMessage", "deleteMessage", "sendMessage", "sendMessage", "deleteMessage", "deleteMessage"}) || r.params[4]["message_id"] != int64(101) {
		t.Fatal(r.methods, r.params, swaps.Load())
	}
	store := fsm.NewMemoryStorage()
	for run, reject := range []string{"", "sendMessage"} {
		*r = optimizationRecorder{}
		r.reject = reject
		items := []animeCollectedItem{{SourceMessageID: 31, OriginalChatID: 7, OriginalMessageID: 11}, {SourceMessageID: 32, OriginalChatID: 7, OriginalMessageID: 12}}
		if err := createAnimeSession(ctx, db, 42, 7, source, -10022, int64(56+run), 0, items); err != nil {
			t.Fatal(err)
		}
		store.UpdateData(7, 7, map[string]any{"collected": items})
		runAnimeGeneration(ctx, b, 7, settings, wrapper, store)
		if reject == "" {
			if !slices.Equal(r.methods, []string{"sendMessage", "sendMessage", "deleteMessages"}) || r.params[2]["chat_id"] != int64(7) || !slices.Equal(r.params[2]["message_ids"].([]int64), []int64{11, 12}) {
				t.Fatal(r.methods, r.params)
			}
		} else if slices.Contains(r.methods, "deleteMessages") || slices.Contains(r.methods, "deleteMessage") {
			t.Fatal(r.methods)
		}
	}
	for _, reject := range []string{"", "editMessageText"} {
		*r = optimizationRecorder{}
		r.reject = reject
		store.SetState(7, 7, StateFileCollecting)
		store.UpdateData(7, 7, map[string]any{"collected": []collectedFileItem{{FromStorageChannel: true, SourceMessageID: 80, OriginalChatID: 7, OriginalMessageID: 19}}})
		err := handleFileGenerate(b, &gotgbot.CallbackQuery{From: *msg.From, Message: msg}, settings, wrapper, store)
		if reject == "" {
			if err != nil || !slices.Equal(r.methods, []string{"answerCallbackQuery", "editMessageText", "editMessageText", "deleteMessages"}) {
				t.Fatal(r.methods, err)
			}
		} else if err == nil || slices.Contains(r.methods, "deleteMessages") {
			t.Fatal(r.methods, err)
		}
	}
}
