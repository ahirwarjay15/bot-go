//go:build integration

package handlers

import (
	"context"
	"slices"
	"strings"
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
	for attempt := range 2 {
		pickerStore.SetState(7, 7, StateSettingWaiting)
		pickerStore.UpdateData(7, 7, map[string]any{"field": "forcejoin_wait_chat", "forcejoin_panel_chat_id": int64(7), "forcejoin_panel_message_id": int64(33)})
		if !HandleSettingsInput(b, &ext.Context{EffectiveMessage: msg}, settings, wrapper, pickerStore) {
			t.Fatal("chat selection ignored")
		}
		if attempt == 0 {
			if pickerStore.GetData(7, 7)["field"] != "forcejoin_wait_mode" {
				t.Fatal("missing public mode selector", r.methods)
			}
			data := "settings:forcejoin_mode:normal"
			panel := gotgbot.Message{Chat: msg.Chat, MessageId: 33, ReplyMarkup: &gotgbot.InlineKeyboardMarkup{InlineKeyboard: [][]gotgbot.InlineKeyboardButton{{{CallbackData: data}}}}}
			q := &gotgbot.CallbackQuery{Data: data, Message: panel, From: *msg.From}
			if err := HandleSettingsCallback(b, &ext.Context{Update: &gotgbot.Update{CallbackQuery: q}}, settings, wrapper, pickerStore); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.Collection("settings").FindOne(ctx, bson.M{"channel": "-1001234", "channel_title": "Saved Name", "is_private": false, "button_url": "https://t.me/+Normal"}).Err(); err != nil {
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

func TestLocalRetryAndQueueOptimizations(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var claims atomic.Int32
	overlap := make(chan struct{})
	var links []string
	monitor := &event.CommandMonitor{Started: func(_ context.Context, e *event.CommandStartedEvent) {
		switch e.CommandName {
		case "find":
			if e.Command.Lookup("find").StringValue() == "force_join_links" {
				links = append(links, e.Command.Lookup("filter").String())
			}
		case "findAndModify":
			switch claims.Add(1) {
			case 2:
				select {
				case <-overlap:
				case <-time.After(3 * time.Second):
					t.Error("claims did not overlap")
				}
			case 3:
				close(overlap)
			}
		}
	}}
	client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27099/?replicaSet=local").SetMonitor(monitor))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Disconnect(context.Background())
	db := client.Database("fixture_" + bson.NewObjectID().Hex())
	defer db.Drop(context.Background())
	insert := func(t *testing.T, name string, row bson.M) {
		t.Helper()
		if _, err := db.Collection(name).InsertOne(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("direct and private links", func(t *testing.T) {
		const public = "https://t.me/Public"
		const private = "https://t.me/+saved"
		cfg := map[string]bson.M{"public": {"button_url": public}, "private": {"button_url": private}}
		insert(t, "force_join_links", bson.M{"channel": "private", "invite_link": private})
		render := func(ch ...string) []gotgbot.InlineKeyboardButton {
			return buildForceJoinMarkup(ctx, db, ch, cfg, nil, "payload", true, "Retry").InlineKeyboard[0]
		}
		if render("public")[0].Url != public || len(links) != 0 {
			t.Fatal(links)
		}
		row := render("public", "private")
		if len(links) != 1 || strings.Contains(links[0], "public") || row[0].Url != public || row[1].Url != private {
			t.Fatal(links, row)
		}
		cfg["private"]["button_url"] = "https://t.me/+obsolete"
		if render("private")[0].CallbackData != "forcejoin:repair:private" {
			t.Fatal("accepted obsolete invite")
		}
	})
	t.Run("atomic broadcast claims", func(t *testing.T) {
		now := time.Now()
		for i := 1; i <= 21; i++ {
			rec := bson.M{"job_id": "batch", "status": "pending", "user_id": int64(i)}
			if i == 1 {
				rec["copied_id"] = int64(45)
				rec["retry_at"] = now.Add(-time.Minute)
			}
			if i == 21 {
				rec["retry_at"] = now.Add(time.Hour)
			}
			insert(t, "broadcast_recipients", rec)
		}
		seen := map[int64]bool{}
		for _, want := range []int{10, 10, 0} {
			rows, err := claimBroadcastBatch(ctx, db, "batch")
			if err != nil || len(rows) != want {
				t.Fatal(rows, err)
			}
			for _, r := range rows {
				id, _ := database.ToInt64(r["user_id"])
				if id <= 0 || id > 20 || seen[id] || r["_id"] == nil || (id == 1 && r["copied_id"] != int64(45)) {
					t.Fatal(r)
				}
				seen[id] = true
			}
		}
		if claims.Load() != 21 || len(seen) != 20 {
			t.Fatal(claims.Load(), len(seen))
		}
		if err := recoverBroadcasts(ctx, db); err != nil {
			t.Fatal(err)
		}
		rows, err := claimBroadcastBatch(ctx, db, "batch")
		if err != nil || len(rows) != 1 || rows[0]["copied_id"] != int64(45) {
			t.Fatal(rows, err)
		}
	})
	t.Run("safe partial retention", func(t *testing.T) {
		coll := db.Collection("delivery_requests")
		if _, err := coll.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "request_key", Value: 1}}, Options: options.Index().SetUnique(true)}); err != nil {
			t.Fatal(err)
		}
		for key, status := range map[string]string{"old": "partial", "recent": "partial", "resume": "partial", "unknown": "unknown", "waiting": "flood_wait", "processing": "processing", "incomplete": "partial", "done": "done", "failed": "failed"} {
			row := bson.M{"request_key": key, "updated_at": time.Now().Add(-31 * 24 * time.Hour), "payload": "link", "user_id": 15, "status": status, "sent": 1, "failed": 1}
			switch key {
			case "recent":
				row["updated_at"] = time.Now()
			case "resume":
				row["resume"] = bson.M{"due": time.Now()}
			case "incomplete":
				delete(row, "sent")
			}
			insert(t, "delivery_requests", row)
		}
		for _, want := range []int64{1, 0} {
			result, err := database.CleanupCompletedTransients(ctx, db)
			if err != nil || result["compacted_partial_requests"] != want {
				t.Fatal(result, err)
			}
		}
		if n, err := coll.CountDocuments(ctx, bson.M{"payload": "link"}); err != nil || n != 6 {
			t.Fatal(n, err)
		}
		if err := coll.FindOne(ctx, bson.M{"request_key": "old", "status": "partial", "sent": 1, "failed": 1, "payload": bson.M{"$exists": false}}).Err(); err != nil {
			t.Fatal(err)
		}
		if ok, err := services.ClaimDeliveryRequest(ctx, db, "old", 15, "link"); ok || err != nil {
			t.Fatal("duplicate partial replay", ok, err)
		}
	})
}
