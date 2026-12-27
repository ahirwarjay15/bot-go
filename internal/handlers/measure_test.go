//go:build integration

package handlers

import (
	"context"
	"fmt"
	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type meter struct{ tx, rx, n, conn atomic.Int64 }
type wire struct {
	net.Conn
	m *meter
}

func (w wire) Read(p []byte) (int, error) { n, e := w.Conn.Read(p); w.m.rx.Add(int64(n)); return n, e }
func (w wire) Write(p []byte) (int, error) {
	n, e := w.Conn.Write(p)
	w.m.tx.Add(int64(n))
	return n, e
}
func (m *meter) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	c, e := (&net.Dialer{}).DialContext(ctx, network, address)
	if e != nil {
		return nil, e
	}
	m.conn.Add(1)
	return wire{c, m}, nil
}
func (m *meter) stats() string {
	return fmt.Sprintf("calls=%d tx=%d rx=%d opens=%d", m.n.Swap(0), m.tx.Swap(0), m.rx.Swap(0), m.conn.Swap(0))
}
func TestLocalMeasure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var tg, mg meter
	report := make(chan bool, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		tg.n.Add(1)
		if strings.HasSuffix(r.URL.Path, "editMessageText") {
			report <- true
		}
		v := `{"message_id":42}`
		if strings.HasSuffix(r.URL.Path, "getChatMember") {
			v = `{"status":"member","user":{"id":2,"first_name":"user"}}`
		}
		fmt.Fprintf(w, `{"ok":true,"result":%s}`, v)
	}))
	defer s.Close()
	cl := services.NewNoPreviewBotClient()
	cl.Client.Transport.(*http.Transport).DialContext = tg.DialContext
	cl.DefaultRequestOpts = &gotgbot.RequestOpts{APIURL: s.URL}
	b := &gotgbot.Bot{Token: "1:TEST", BotClient: cl}
	client, e := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27099/?replicaSet=local&serverSelectionTimeoutMS=6000").SetDialer(&mg).SetMonitor(&event.CommandMonitor{Started: func(context.Context, *event.CommandStartedEvent) { mg.n.Add(1) }}))
	if e != nil {
		t.Fatal(e)
	}
	defer client.Disconnect(context.Background())
	db := client.Database("bench_" + bson.NewObjectID().Hex())
	defer db.Drop(context.Background())
	if _, e := db.Collection("settings").InsertOne(ctx, bson.M{"key": "custom_buttons"}); e != nil {
		t.Fatal(e)
	}
	measure := measureWorkload(t, &mg, &tg)
	ids := []string{}
	for i := 1001; i <= 1100; i++ {
		ids = append(ids, fmt.Sprint(i))
	}
	if _, err := db.Collection("users").InsertOne(ctx, bson.M{"id": strings.Join(ids, ",")}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	go func() { done <- services.RunTaskWorker(ctx, b, db) }()
	go func() { done <- RunBroadcastWorker(ctx, b, db) }()
	time.Sleep(time.Second)
	measure("idle", 1, func(int) { time.Sleep(22 * time.Second) })
	measure("single", 100, func(int) {
		n, _, e := services.DeliverReference(ctx, b, db, nil, 2, bson.M{"chat": -100, "id": "7"}, "", "")
		if n != 1 || e != nil {
			t.Fatal(n, e)
		}
	})
	measure("batch", 30, func(int) {
		n, _, e := services.DeliverBatch(ctx, b, db, nil, 2, bson.M{"chat": -100, "id": "1,2,3,4,5,6,7,8,9,10"}, "", "")
		if n != 10 || e != nil {
			t.Fatal(n, e)
		}
	})
	measure("join", 50, func(int) {
		if len(JoinStatus(ctx, b, 2, []string{"-1001", "-1002"}, db, map[string]bson.M{})) != 0 {
			t.Fatal("join")
		}
	})
	measure("stats", 100, func(int) { BuildStatsText(ctx, db) })
	measure("broadcast", 1, func(int) {
		if _, err := db.Collection("broadcast_drafts").InsertOne(ctx, bson.M{"admin_id": 9, "chat_id": 9, "message_id": 9, "report_chat_id": 9, "report_message_id": 19, "status": "queued"}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-report:
		case err := <-done:
			t.Fatal(err)
		case <-time.After(10 * time.Second):
			t.Fatal("broadcast timeout")
		}
	})
	time.Sleep(200 * time.Millisecond)
	cancel()
	for range 2 {
		select {
		case err := <-done:
			t.Log(err)
		case <-time.After(5 * time.Second):
			t.Fatal("worker shutdown")
		}
	}
}

func measureWorkload(t *testing.T, mg, tg *meter) func(string, int, func(int)) {
	var r syscall.Rusage
	var mem runtime.MemStats
	sample := func() { syscall.Getrusage(syscall.RUSAGE_SELF, &r); runtime.ReadMemStats(&mem) }
	cpu := func() int64 { return r.Utime.Nano() + r.Stime.Nano() }
	return func(label string, n int, f func(int)) {
		mg.stats()
		tg.stats()
		sample()
		c, a, g := cpu(), mem.TotalAlloc, mem.PauseTotalNs
		now := time.Now()
		for i := 0; i < n; i++ {
			f(i)
		}
		elapsed := time.Since(now)
		sample()
		t.Logf("%s x%d wall=%v cpu=%dus alloc=%d GC=%dus peakRSS=%d KiB goroutines=%d mongo[%s] tg[%s]", label, n, elapsed, (cpu()-c)/1000, mem.TotalAlloc-a, (mem.PauseTotalNs-g)/1000, r.Maxrss, runtime.NumGoroutine(), mg.stats(), tg.stats())
	}
}
func TestPollMeter(t *testing.T) {
	if testing.Short() {
		t.Skip("one-minute long polling measurement")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var tg, mg meter
	started := time.Now()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		tg.n.Add(1)
		v := "true"
		if strings.HasSuffix(r.URL.Path, "getMe") {
			v = `{"id":1,"is_bot":true,"username":"FixtureBot","first_name":"T"}`
		}
		if strings.HasSuffix(r.URL.Path, "getUpdates") {
			select {
			case <-time.After(25 * time.Second):
			case <-ctx.Done():
			}
			v = "[]"
		}
		fmt.Fprintf(w, `{"ok":true,"result":%s}`, v)
	}))
	defer s.Close()
	defer cancel()
	cl := services.NewNoPreviewBotClient()
	cl.Client.Transport.(*http.Transport).DialContext = tg.DialContext
	cl.DefaultRequestOpts = &gotgbot.RequestOpts{APIURL: s.URL}
	b, botErr := gotgbot.NewBot("1:TEST", &gotgbot.BotOpts{BotClient: cl, DisableTokenCheck: true})
	if botErr != nil {
		t.Fatal(botErr)
	}
	client, e := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27099/?replicaSet=local&serverSelectionTimeoutMS=6000").SetDialer(&mg).SetMonitor(&event.CommandMonitor{Started: func(context.Context, *event.CommandStartedEvent) { mg.n.Add(1) }}))
	if e != nil {
		t.Fatal(e)
	}
	defer client.Disconnect(context.Background())
	db := client.Database("bench_" + bson.NewObjectID().Hex())
	defer db.Drop(context.Background())
	if _, e := db.Collection("settings").InsertOne(ctx, bson.M{"key": "custom_buttons"}); e != nil {
		t.Fatal(e)
	}
	measure := measureWorkload(t, &mg, &tg)
	ready := make(chan struct{})
	done := make(chan error, 3)
	go func() {
		done <- services.RunPollingWithLease(ctx, ext.NewUpdater(ext.NewDispatcher(nil), nil), b, db, []string{"message", "callback_query", "chat_join_request", "chat_member"}, services.PollingHooks{Started: func() { close(ready) }})
	}()
	select {
	case <-ready:
	case e := <-done:
		t.Fatal(e)
	case <-time.After(8 * time.Second):
		t.Fatal("startup timeout")
	}
	t.Logf("fixture readiness %s", time.Since(started))
	go func() { done <- services.RunTaskWorker(ctx, b, db) }()
	go func() { done <- RunBroadcastWorker(ctx, b, db) }()
	time.Sleep(time.Second)
	measure("idlePoll", 1, func(int) { time.Sleep(61 * time.Second) })
	cancel()
	for range 3 {
		select {
		case e := <-done:
			t.Log(e)
		case <-time.After(5 * time.Second):
			t.Fatal("shutdown")
		}
	}
}
