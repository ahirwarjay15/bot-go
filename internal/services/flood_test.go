package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mongodb.org/mongo-driver/v2/bson"
	"testing"
	"testing/synctest"
	"time"
)

func rejected(s int64) error {
	return &gotgbot.TelegramError{Code: 429, ResponseParams: &gotgbot.ResponseParameters{RetryAfter: s}}
}
func TestFloodWaitRepeatedAndShared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate deadlineGate
		start := time.Now()
		delays := []int64{1, 10, 60, 300, 3600, 86400}
		var elapsed time.Duration
		calls := 0
		_, err := gate.do(t.Context(), func() (json.RawMessage, error) {
			if time.Since(start) != elapsed {
				t.Fatal("shortened or extended wait", elapsed, time.Since(start))
			}
			if calls == len(delays) {
				return nil, nil
			}
			sec := delays[calls]
			calls++
			elapsed += time.Duration(sec) * time.Second
			return nil, rejected(sec)
		})
		if err != nil || calls != 6 {
			t.Fatal(err, calls)
		}
		var saved time.Time
		gate.save = func(_ context.Context, d time.Time) error { saved = d; return nil }
		_, err = gate.do(DurableRetry(t.Context()), func() (json.RawMessage, error) { return nil, rejected(86400) })
		if _, ok := RetryAfterSeconds(err); !ok || saved.IsZero() {
			t.Fatal(err)
		}
		restored := deadlineGate{until: saved}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- gate.wait(ctx) }()
		synctest.Wait()
		cancel()
		if !errors.Is(<-done, context.Canceled) {
			t.Fatal("cancellation")
		}
		if err := restored.wait(t.Context()); err != nil || time.Now() != saved && !time.Now().Equal(saved) {
			t.Fatal("restore", err)
		}
	})
}
func TestAmbiguousRequestNeverReplayed(t *testing.T) {
	var g deadlineGate
	calls := 0
	_, err := g.do(t.Context(), func() (json.RawMessage, error) { calls++; return nil, context.DeadlineExceeded })
	if err == nil || calls != 1 {
		t.Fatal(err, calls)
	}
}
func TestTypedEntitiesAreNeverReformatted(t *testing.T) {
	p := map[string]any{"caption": "original", "caption_entities": []gotgbot.MessageEntity{{Type: "bold", Length: 5}}}
	applyDefaultItalicToPlainText(p)
	if p["caption"] != "original" || p["parse_mode"] != nil {
		t.Fatal(p)
	}
}

func TestFinalExpiryFloodDoesNotSpendRetry(t *testing.T) {
	now := time.Now()
	task := bson.M{"retry_count": 3, "final_retry_at": now}
	for _, seconds := range []int64{1, 10, 60, 300, 3600, 86400} {
		update := expiryFailure(task, rejected(seconds), now)["$set"].(bson.M)
		if update["status"] != "pending" || update["retry_count"] != nil || update["deadline"].(time.Time).Before(now.Add(time.Duration(seconds)*time.Second)) {
			t.Fatal(update)
		}
	}
	if expiryFailure(task, errUnknownSend, now)["$set"].(bson.M)["status"] != "unknown" {
		t.Fatal("ambiguous send must be held")
	}
	if expiryFailure(task, errors.New("permanent"), now)["$set"].(bson.M)["status"] != "exhausted" {
		t.Fatal("terminal retry repeated")
	}
}

func TestFloodWaitDiagnosticsOncePerDeadline(t *testing.T) {
	var output bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	defer slog.SetDefault(old)
	synctest.Test(t, func(t *testing.T) {
		gate := deadlineGate{scope: "diagnostic-test", until: time.Now().Add(18 * time.Minute)}
		start := time.Now()
		var wg sync.WaitGroup
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := gate.wait(t.Context()); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if elapsed := time.Since(start); elapsed != 18*time.Minute {
			t.Fatal("diagnostics changed wait duration", elapsed)
		}
	})
	log := output.String()
	if strings.Count(log, "Waiting for Telegram FloodWait deadline") != 1 ||
		strings.Count(log, "Telegram FloodWait completed; requests may resume") != 1 ||
		!strings.Contains(log, "scope=diagnostic-test") {
		t.Fatal("expected one wait and one completion log", log)
	}
}
