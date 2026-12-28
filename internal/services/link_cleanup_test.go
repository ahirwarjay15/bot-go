package services

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

type cleanupRecorder struct {
	gotgbot.BotClient
	bulk, individual []int64
	failures         []error
}

func (r *cleanupRecorder) RequestWithContext(_ context.Context, _ string, method string, p map[string]any, _ *gotgbot.RequestOpts) (json.RawMessage, error) {
	switch method {
	case "deleteMessages":
		r.bulk = append(r.bulk, p["message_ids"].([]int64)[0])
		if len(r.failures) > 0 {
			err := r.failures[0]
			r.failures = r.failures[1:]
			if err != nil {
				return nil, err
			}
		}
	case "deleteMessage":
		id := p["message_id"].(int64)
		r.individual = append(r.individual, id)
		if id == 5 {
			return nil, &gotgbot.TelegramError{Code: 400}
		}
	}
	return json.RawMessage("true"), nil
}

func TestLinkCleanupRecovery(t *testing.T) {
	ids := make([]int64, 201)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	temp := errors.New("transport")
	for _, tc := range []struct {
		name             string
		failures         []error
		starts           []int64
		delay            time.Duration
		failed, fallback bool
	}{
		{"permanent", []error{&gotgbot.TelegramError{Code: 400}}, []int64{1, 101, 201}, 0, true, true},
		{"temporary", []error{nil, temp}, []int64{1, 101, 101, 201}, 250 * time.Millisecond, false, false},
		{"offline", []error{temp, temp, temp}, []int64{1, 1, 1, 101, 201}, 750 * time.Millisecond, true, false},
		{"flood", []error{rejected(2), rejected(4)}, []int64{1, 1, 1, 101, 201}, 6 * time.Second, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := &cleanupRecorder{failures: tc.failures}
				start := time.Now()
				err := DeleteLinkInputs(t.Context(), &gotgbot.Bot{BotClient: r}, 7, ids)
				if (err != nil) != tc.failed || !slices.Equal(r.bulk, tc.starts) || time.Since(start) != tc.delay {
					t.Fatal(err, r.bulk, time.Since(start))
				}
				var want []int64
				if tc.fallback {
					want = ids[:100]
				}
				if !slices.Equal(r.individual, want) {
					t.Fatal(r.individual)
				}
			})
		})
	}
}
