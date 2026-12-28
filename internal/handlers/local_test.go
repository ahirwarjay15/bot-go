//go:build integration

package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

func TestLocalDeliveryAndWorkers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	source := int64(-10000001)
	cfg := &config.Settings{MongoDBURI: "mongodb://127.0.0.1:27099/?replicaSet=local", MongoDBDBName: "fixture_" + bson.NewObjectID().Hex(), SourceChannelID: &source}
	db := database.NewDatabase(cfg, true, false)
	if err := db.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	defer db.DB.Drop(context.Background())
	for _, tc := range []struct {
		key          string
		sent, failed int
		cause        error
		retry        bool
	}{
		{"done", 2, 0, nil, false}, {"partial", 1, 1, nil, false}, {"unknown", 0, 1, context.DeadlineExceeded, false}, {"failed", 0, 1, nil, true},
	} {
		if ok, e := services.ClaimDeliveryRequest(ctx, db.DB, tc.key, 15, "fixture"); !ok || e != nil {
			t.Fatal(e)
		}
		if e := services.FinishDeliveryRequest(ctx, db.DB, tc.key, tc.sent, tc.failed, tc.cause); e != nil {
			t.Fatal(e)
		}
		if ok, e := services.ClaimDeliveryRequest(ctx, db.DB, tc.key, 15, "fixture"); ok != tc.retry || e != nil {
			t.Fatal(tc.key, e, ok)
		}
	}
	var mu sync.Mutex
	requests := []string{}
	count := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, method+":"+r.FormValue("from_chat_id")+":"+r.FormValue("message_id"))
		count[method]++
		if method == "pinChatMessage" && count[method] == 1 {
			w.WriteHeader(429)
			io.WriteString(w, `{"ok":false,"error_code":429,"parameters":{"retry_after":1}}`)
			return
		}
		if method == "copyMessage" && r.FormValue("message_id") == "99" {
			io.WriteString(w, `{"ok":false,"error_code":400,"description":"not found"}`)
			return
		}
		v := "true"
		if method == "copyMessage" || method == "sendMessage" || method == "editMessageText" {
			v = fmt.Sprintf(`{"message_id":%d,"chat":{"id":15,"type":"private"}}`, len(requests)+200)
		}
		fmt.Fprintf(w, `{"ok":true,"result":%s}`, v)
	}))
	defer srv.Close()
	client := services.NewNoPreviewBotClient()
	client.DefaultRequestOpts = &gotgbot.RequestOpts{APIURL: srv.URL}
	bot := &gotgbot.Bot{User: gotgbot.User{Id: 1, Username: "FixtureBot"}, Token: "1:TEST", BotClient: client}
	for _, f := range []struct {
		doc       bson.M
		n, failed int
	}{
		{bson.M{"id": "5", "buttons": bson.A{"5|1|0|Saved|https://example.org|P"}}, 1, 0},
		{bson.M{"source_chat_id": -105, "source_message_id": 7}, 1, 0},
		{bson.M{"chat": -106, "id": "8,99,10"}, 2, 1},
		{bson.M{"items": bson.A{bson.M{"source_message_id": 11, "source_chat_id": -108}, bson.M{"source_message_id": 12}}}, 2, 0},
	} {
		n, failed, err := DeliverPayload(ctx, bot, db, cfg, 15, "AbC1234abcdefghijklmno", f.doc, "")
		if err != nil || n != f.n || failed != f.failed {
			t.Fatalf("delivery = %d/%d %v", n, failed, err)
		}
	}
	mu.Lock()
	actual := strings.Join(requests, " ")
	mu.Unlock()
	if actual != "copyMessage:-10000001:5 copyMessage:-105:7 copyMessage:-106:8 copyMessage:-106:99 copyMessage:-106:10 copyMessage:-108:11 copyMessage:-10000001:12" {
		t.Fatal(actual)
	}
	for _, key := range []string{"auto_delete", "after_delete"} {
		if err := PatchSetting(ctx, db.DB, key, bson.M{"enabled": true, "minutes": 5}, nil); err != nil {
			t.Fatal(err)
		}
	}
	n, _, err := DeliverPayload(ctx, bot, db, cfg, 15, "AbC1234abcdefghijklmno", bson.M{"id": "16"}, "fixture")
	if n != 1 || err != nil {
		t.Fatal(n, err)
	}
	tasks := db.DB.Collection("tasks")
	var task bson.M
	if err := tasks.FindOne(ctx, bson.M{"status": "pending"}).Decode(&task); err != nil {
		t.Fatal(err)
	}
	if len(services.StoredMessageIDs(task["message_ids"])) != 1 || task["notice_message_id"] == nil {
		t.Fatal(task)
	}
	_, err = tasks.UpdateOne(ctx, bson.M{"_id": task["_id"]}, bson.M{"$set": bson.M{"status": "failed", "retry_count": 3, "exhausted_at": time.Now().Add(-96 * time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []int64{1, 0} {
		n, err := services.RetryExhaustedAutoDeleteTasks(ctx, db.DB, bot, time.Now().Add(-24*time.Hour))
		if n != want || err != nil {
			t.Fatal(n, err)
		}
	}
	if _, err := db.DB.Collection("users").InsertMany(ctx, []bson.M{{"_id": int64(15)}, {"_id": int64(16)}, {"_id": int64(17)}}); err != nil {
		t.Fatal(err)
	}
	workerCtx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 2)
	go func() { done <- services.RunTaskWorker(workerCtx, bot, db.DB) }()
	go func() { done <- RunBroadcastWorker(workerCtx, bot, db.DB) }()
	wait := func(fn func() bool) {
		t.Helper()
		for !fn() {
			select {
			case err := <-done:
				t.Fatal(err)
			case <-ctx.Done():
				t.Fatal("worker timeout")
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	wait(func() bool { n, e := tasks.CountDocuments(ctx, bson.M{}); return e == nil && n == 0 })
	drafts := db.DB.Collection("broadcast_drafts")
	if _, err := drafts.InsertOne(ctx, bson.M{"status": "queued", "admin_id": 1, "chat_id": 1, "message_id": 23, "report_chat_id": 1, "report_message_id": 27, "pin_after_send": true}); err != nil {
		t.Fatal(err)
	}
	wait(func() bool { n, e := drafts.CountDocuments(ctx, bson.M{}); return e == nil && n == 0 })
	stop()
	for range 2 {
		if err := <-done; !errors.Is(err, context.Canceled) && !strings.Contains(fmt.Sprint(err), "context canceled") {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if count["copyMessage"] != 11 || count["pinChatMessage"] != 4 || count["deleteMessages"] != 1 || count["editMessageText"] != 2 {
		t.Fatal(requests)
	}
	if strings.Index(strings.Join(requests, " "), "deleteMessages") > strings.Index(strings.Join(requests, " "), "editMessageText") {
		t.Fatal(requests)
	}
}

func TestLocalLegacyProtection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cfg := &config.Settings{MongoDBURI: "mongodb://127.0.0.1:27099/?replicaSet=local", MongoDBDBName: "fixture_" + bson.NewObjectID().Hex()}
	db := database.NewDatabase(cfg, true, false)
	if err := db.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	defer db.DB.Drop(context.Background())
	users := db.DB.Collection("users")
	if _, err := users.InsertOne(ctx, bson.M{"user_id": 11, "banned": true, "sentinel": "untouched"}); err != nil {
		t.Fatal(err)
	}
	other := database.NewDatabase(cfg, true, false)
	defer other.Close(context.Background())
	if err := other.Connect(ctx); !errors.Is(err, database.ErrLegacyStorage) {
		t.Fatal(err)
	}
	if err := users.FindOne(ctx, bson.M{"user_id": 11, "banned": true, "sentinel": "untouched"}).Err(); err != nil {
		t.Fatal(err)
	}
}

func TestLocalPublicStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	source := int64(-1234)
	cfg := &config.Settings{MongoDBURI: "mongodb://127.0.0.1:27099/?replicaSet=local", MongoDBDBName: "fixture_" + bson.NewObjectID().Hex(), OwnerIDs: []int64{75}, SourceChannelID: &source}
	db := database.NewDatabase(cfg, true, false)
	if err := db.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	defer db.DB.Drop(context.Background())
	if _, err := db.DB.Collection("files").InsertOne(ctx, bson.M{"key": "AbC1234", "id": "81,82,83,84,85"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Collection("moderators").InsertOne(ctx, bson.M{"user_id": 15}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, method+":"+r.FormValue("message_id"))
		switch method {
		case "copyMessage":
			if r.FormValue("from_chat_id") != "-1234" || r.FormValue("chat_id") != "15" {
				t.Error("wrong destination")
			}
			description := map[string]string{
				"82": "Bad Request: message to copy not found",
				"83": "Bad Request: service message can't be copied",
				"84": "Bad Request: MESSAGE_ID_INVALID",
			}[r.FormValue("message_id")]
			if description != "" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintf(w, `{"ok":false,"error_code":400,"description":%q}`, description)
				return
			}
			fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d}}`, 100+len(calls))
		case "sendMessage":
			if r.FormValue("text") != unavailableBatch {
				t.Errorf("unexpected batch warning: %s", r.FormValue("text"))
			}
			io.WriteString(w, `{"ok":true,"result":{"message_id":200}}`)
		case "deleteMessage":
			io.WriteString(w, `{"ok":true,"result":true}`)
		default:
			t.Errorf("unexpected method %s", method)
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	cl := services.NewNoPreviewBotClient()
	cl.DefaultRequestOpts = &gotgbot.RequestOpts{APIURL: srv.URL}
	bot := &gotgbot.Bot{User: gotgbot.User{Id: 1, Username: "FixtureBot"}, Token: "1:TEST", BotClient: cl}
	msg := &gotgbot.Message{From: &gotgbot.User{Id: 15}, Chat: gotgbot.Chat{Id: 15, Type: "private"}, MessageId: 7, Text: "/start AbC1234abcdefghijklmno"}
	store := fsm.NewMemoryStorage()
	for range 2 {
		if err := HandleStartCommand(bot, &ext.Context{EffectiveMessage: msg}, cfg, db, store); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.DB.Collection("delivery_requests").FindOne(ctx, bson.M{"request_key": "start:15:7", "status": "done", "sent": 2, "failed": 0}).Err(); err != nil {
		t.Fatal("skipped messages counted as failures", err)
	}
	if _, err := db.DB.Collection("files").InsertOne(ctx, bson.M{"key": "Def1234", "id": "82,83"}); err != nil {
		t.Fatal(err)
	}
	empty := *msg
	empty.MessageId = 9
	empty.Text = "/start Def1234abcdefghijklmno"
	if err := HandleStartCommand(bot, &ext.Context{EffectiveMessage: &empty}, cfg, db, store); err != nil {
		t.Fatal(err)
	}
	if ok, err := database.SetUserBanned(ctx, db.DB, 15, true); err != nil || !ok {
		t.Fatal(err)
	}
	defer database.SetUserBanned(context.Background(), db.DB, 15, false)
	msg.MessageId = 8
	if err := HandleStartCommand(bot, &ext.Context{EffectiveMessage: msg}, cfg, db, store); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(calls, ",") != "copyMessage:81,copyMessage:82,copyMessage:83,copyMessage:84,copyMessage:85,deleteMessage:7,copyMessage:82,copyMessage:83,sendMessage:" {
		t.Fatal(calls)
	}
}

func TestLocalAnimeDestinationJournal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cfg := &config.Settings{MongoDBURI: "mongodb://127.0.0.1:27099/?replicaSet=local", MongoDBDBName: "fixture_" + bson.NewObjectID().Hex()}
	db := database.NewDatabase(cfg, true, false)
	if err := db.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	defer db.DB.Drop(context.Background())
	collection := db.DB.Collection("anime_link_deliveries")
	link := "https://t.me/FixtureBot?start=AbC1234abcdefghijklmno"
	for _, key := range []string{"sent", "failed", "uncertain", "checkpoint", "unsent"} {
		if _, err := collection.InsertOne(ctx, bson.M{"_id": key, "state": "ready", "link": link}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(key string) animeLinkRecord {
		t.Helper()
		var rec animeLinkRecord
		if err := collection.FindOne(ctx, bson.M{"_id": key}).Decode(&rec); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	calls := 0
	okSend := func() (*gotgbot.Message, error) {
		calls++
		return &gotgbot.Message{MessageId: 88}, nil
	}
	if id, _, err := publishAnimeLink(ctx, collection, "sent", read("sent"), 0, "", okSend); err != nil || id != 88 {
		t.Fatal(id, err)
	}
	if id, _, err := publishAnimeLink(ctx, collection, "sent", read("sent"), 0, "", okSend); err != nil || id != 88 || calls != 1 {
		t.Fatal(id, err, calls)
	}
	if _, _, err := publishAnimeLink(ctx, collection, "failed", read("failed"), 0, "", func() (*gotgbot.Message, error) {
		return nil, &gotgbot.TelegramError{Code: 403}
	}); err == nil || read("failed").State != "ready" {
		t.Fatal("confirmed rejection is not retryable", err)
	}
	if _, _, err := publishAnimeLink(ctx, collection, "failed", read("failed"), 0, "", okSend); err != nil {
		t.Fatal(err)
	}
	if _, _, err := publishAnimeLink(ctx, collection, "uncertain", read("uncertain"), 0, "", func() (*gotgbot.Message, error) {
		return nil, context.DeadlineExceeded
	}); err == nil || read("uncertain").State != "sending" {
		t.Fatal("ambiguous response was not held", err)
	}
	if _, _, err := publishAnimeLink(ctx, collection, "uncertain", read("uncertain"), 0, "", okSend); err == nil || calls != 2 {
		t.Fatal("ambiguous response was sent again", err, calls)
	}
	if err := resolveAnimeLinkReview(ctx, db.DB, "uncertain", link, read("uncertain").Attempt, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := publishAnimeLink(ctx, collection, "uncertain", read("uncertain"), 0, "", okSend); err != nil || calls != 2 {
		t.Fatal("owner-confirmed link was resent", err, calls)
	}
	if err := updateAnimeLink(ctx, collection, "checkpoint", "ready", bson.M{"state": "sending", "attempt": "known-attempt"}); err != nil {
		t.Fatal(err)
	}
	if id, _, err := publishAnimeLink(ctx, collection, "checkpoint", read("checkpoint"), 91, "known-attempt", okSend); err != nil || id != 91 || calls != 2 {
		t.Fatal("known success did not recover without resending", id, err, calls)
	}
	if _, _, err := publishAnimeLink(ctx, collection, "unsent", read("unsent"), 0, "", func() (*gotgbot.Message, error) {
		return nil, context.DeadlineExceeded
	}); err == nil {
		t.Fatal("expected an uncertain delivery")
	}
	attempt := read("unsent").Attempt
	if err := resolveAnimeLinkReview(ctx, db.DB, "unsent", link, "stale-attempt", false); err == nil {
		t.Fatal("stale review was accepted")
	}
	if err := resolveAnimeLinkReview(ctx, db.DB, "unsent", link, attempt, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := publishAnimeLink(ctx, collection, "unsent", read("unsent"), 0, "", okSend); err != nil || calls != 3 {
		t.Fatal("verified unsent link was not retried", err, calls)
	}
	items := []animeCollectedItem{{OriginalChatID: 15, OriginalMessageID: 33, FileUniqueID: "stable-file", ReplyText: "caption", ReplyEntities: []gotgbot.MessageEntity{{Type: "bold", Offset: 0, Length: 7}}}}
	if err := createAnimeSession(ctx, db.DB, 1, 15, -10042, -10043, 55, 56, items); err != nil {
		t.Fatal(err)
	}
	var restored animeGenerationSession
	if err := db.DB.Collection("anime_generation_sessions").FindOne(ctx, bson.M{"_id": animeSessionKey(1, 15)}).Decode(&restored); err != nil {
		t.Fatal(err)
	}
	if len(restored.Items) != 1 || restored.Items[0].FileUniqueID != "stable-file" || restored.Items[0].ReplyEntities[0].Length != 7 || restored.SourceChannelID != -10042 || restored.DestinationChatID != -10043 || restored.DeliveryScope != animeCollectionScope(15, 55) {
		t.Fatal("durable collection was not restored")
	}

	oldKey := animeDeliveryKey(1, -10043, "", items[0])
	if _, err := collection.InsertOne(ctx, bson.M{"_id": oldKey, "state": "sent", "created_at": restored.CreatedAt.Add(-time.Hour), "message_id": 999}); err != nil {
		t.Fatal(err)
	}
	legacy := restored
	legacy.DeliveryScope = ""
	key, err := animeSessionDeliveryKey(ctx, collection, 1, 15, legacy, items[0])
	if err != nil || key == oldKey {
		t.Fatal("historical send suppressed a new collection", key, err)
	}
	if _, err := collection.UpdateOne(ctx, bson.M{"_id": oldKey}, bson.M{"$set": bson.M{"updated_at": restored.CreatedAt.Add(time.Second)}}); err != nil {
		t.Fatal(err)
	}
	key, err = animeSessionDeliveryKey(ctx, collection, 1, 15, legacy, items[0])
	if err != nil || key != oldKey {
		t.Fatal("unfinished legacy collection lost its checkpoint", key, err)
	}
	key, err = animeSessionDeliveryKey(ctx, collection, 1, 15, restored, items[0])
	if err != nil || key == oldKey {
		t.Fatal("new collection unexpectedly used old global key", key, err)
	}

}
