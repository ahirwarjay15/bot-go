//go:build integration

package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalLeaseAndRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27099/?replicaSet=local"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Disconnect(context.Background())
	db := client.Database("fixture_" + bson.NewObjectID().Hex())
	defer db.Drop(context.Background())
	if ok, e := claimPollingLease(ctx, db, "first"); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if ok, e := claimPollingLease(ctx, db, "second"); ok || e != nil {
		t.Fatal(ok, e)
	}
	first := NewNoPreviewBotClient()
	if err := first.attachLease(ctx, db); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(24 * time.Hour)
	_, err = first.flood.outgoing.do(DurableRetry(ctx), func() (json.RawMessage, error) { return nil, rejected(86400) })
	if _, ok := RetryAfterSeconds(err); !ok {
		t.Fatal(err)
	}
	locks := db.Collection("service_locks")
	if _, e := locks.UpdateOne(ctx, bson.M{"_id": LeaseID}, bson.M{"$set": bson.M{"lease_until": time.Now().Add(-time.Minute)}}); e != nil {
		t.Fatal(e)
	}
	if ok, e := claimPollingLease(ctx, db, "second"); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if e := locks.FindOne(ctx, pollingLeaseRenewFilter("first", time.Now())).Err(); !errors.Is(e, mongo.ErrNoDocuments) {
		t.Fatal(e)
	}
	second := NewNoPreviewBotClient()
	if e := second.attachLease(ctx, db); e != nil {
		t.Fatal(e)
	}
	if second.flood.outgoing.until.Before(deadline) {
		t.Fatal("shortened restart wait")
	}
	wait, stop := context.WithCancel(ctx)
	stop()
	if e := second.flood.outgoing.wait(wait); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}

func TestLocalRenderHandoff(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27099/?replicaSet=local"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Disconnect(context.Background())
	db := client.Database("fixture_" + bson.NewObjectID().Hex())
	defer db.Drop(context.Background())
	if ok, err := claimPollingLease(ctx, db, "old"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	var requests atomic.Int32
	poll := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch {
		case strings.HasSuffix(r.URL.Path, "getMe"):
			fmt.Fprint(w, `{"ok":true,"result":{"id":1,"is_bot":true,"username":"FixtureBot","first_name":"T"}}`)
		case strings.HasSuffix(r.URL.Path, "getUpdates"):
			select {
			case poll <- struct{}{}:
			default:
			}
			<-ctx.Done()
			fmt.Fprint(w, `{"ok":true,"result":[]}`)
		default:
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		}
	}))
	defer srv.Close()
	defer cancel()
	cl := NewNoPreviewBotClient()
	cl.DefaultRequestOpts = &gotgbot.RequestOpts{APIURL: srv.URL}
	bot, err := gotgbot.NewBot("1:TEST", &gotgbot.BotOpts{BotClient: cl, DisableTokenCheck: true})
	if err != nil {
		t.Fatal(err)
	}
	waiting, ready, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- RunPollingWithLease(ctx, ext.NewUpdater(ext.NewDispatcher(nil), nil), bot, db, []string{"message"}, PollingHooks{
			Waiting: func() { close(waiting) }, Started: func() { close(ready) },
		})
	}()
	await := func(ch chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case err := <-done:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	await(waiting)
	if requests.Load() != 0 {
		t.Fatal("Telegram called during standby")
	}
	res, err := db.Collection("service_locks").UpdateOne(ctx, bson.M{"_id": LeaseID, "owner": "old"}, bson.M{"$set": bson.M{"lease_until": time.Now().UTC()}})
	if err != nil || res.ModifiedCount != 1 {
		t.Fatal("old lease lost", err)
	}
	await(ready)
	await(poll)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("shutdown timed out")
	}
}
