package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type gateTestClient struct {
	gotgbot.BotClient
	delay                time.Duration
	blocked              bool
	first, edits, checks atomic.Int32
}

func (c *gateTestClient) RequestWithContext(_ context.Context, _ string, method string, _ map[string]any, _ *gotgbot.RequestOpts) (json.RawMessage, error) {
	switch method {
	case "getChatMember":
		c.checks.Add(1)
		time.Sleep(c.delay)
		if c.blocked {
			return json.RawMessage(`{"status":"left","user":{"id":7,"first_name":"Test"}}`), nil
		}
		return json.RawMessage(`{"status":"member","user":{"id":7,"first_name":"Test"}}`), nil
	case "sendMessage", "sendPhoto", "sendAnimation":
		c.first.Add(1)
		return json.RawMessage(`{"message_id":42,"chat":{"id":7,"type":"private"},"photo":[{"file_id":"p"}]}`), nil
	case "editMessageText", "editMessageCaption":
		c.edits.Add(1)
		return json.RawMessage("true"), nil
	}
	return nil, fmt.Errorf("unexpected %s", method)
}

func TestForceGateTiming(t *testing.T) {
	for _, tc := range []struct {
		name, mode, media string
		frames            int
		delay, elapsed    time.Duration
		sends, edits      int32
	}{
		{"single", "message", "", 1, 0, 0, 1, 0},
		{"single slow", "message", "", 1, 5 * time.Second, 5 * time.Second, 1, 0},
		{"full round", "message", "", 3, 0, 400 * time.Millisecond, 1, 2},
		{"repeat", "message", "", 2, 750 * time.Millisecond, 750 * time.Millisecond, 1, 3},
		{"ten rounds then wait", "message", "", 2, 30 * time.Second, 30 * time.Second, 1, 19},
		{"disabled", "disabled", "", 3, 0, 0, 0, 0},
		{"photo", "poster", "photo", 3, 0, 0, 1, 0},
		{"gif", "poster", "animation", 3, 0, 0, 1, 0},
		{"no poster", "poster", "", 3, 0, 0, 0, 0},
		{"poster timing", "poster", "photo", 2, 4250 * time.Millisecond, 4250 * time.Millisecond, 1, 21},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client := &gateTestClient{delay: tc.delay}
				bot := &gotgbot.Bot{BotClient: client}
				var media *ForceJoinMedia
				if tc.media != "" {
					media = &ForceJoinMedia{Type: tc.media, FileID: "fixture"}
				}
				cfg := NormalizeAnimationConfig(bson.M{"mode": tc.mode, "speed": 0.2, "frames": bson.A{"one", "two", "three"}[:tc.frames]})
				begin := time.Now()
				missing, post := verifyWithAnimation(t.Context(), bot, nil, 7, "payload", &gotgbot.Message{}, []string{"@First", "@Second"}, nil, cfg, media, false)
				id := cancelGateAnimation(bot, 7, "payload", false)
				if len(missing) != 0 || client.checks.Load() != 2 || (post != nil) != (media != nil) || (id == 42) != (tc.mode == "message") {
					t.Fatal("wrong verification or animation result")
				}
				if time.Since(begin) != tc.elapsed || client.first.Load() != tc.sends || client.edits.Load() != tc.edits {
					t.Fatalf("duration=%v sends=%d edits=%d", time.Since(begin), client.first.Load(), client.edits.Load())
				}
			})
		})
	}
}

// Simulated time distinguishes a skipped minimum from a skipped verification.
func TestMessageGateRounds(t *testing.T) {
	for _, route := range []string{"direct", "verify"} {
		for _, blocked := range []bool{false, true} {
			for _, delay := range []time.Duration{50 * time.Millisecond, 30 * time.Second} {
				t.Run(fmt.Sprintf("%s/blocked=%t/%s", route, blocked, delay), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						c := &gateTestClient{delay: delay, blocked: blocked}
						bot := &gotgbot.Bot{BotClient: c}
						cfg := NormalizeAnimationConfig(bson.M{"mode": "message", "speed": 0.25, "frames": bson.A{"one", "two", "three"}})
						begin := time.Now()
						missing, _ := verifyWithAnimation(t.Context(), bot, nil, 7, "file", &gotgbot.Message{}, []string{"@First"}, nil, cfg, nil, route == "direct")
						cancelGateAnimation(bot, 7, "file", false)
						want, edits := delay, int32(0)
						if delay == 30*time.Second {
							edits = 29 // Initial send + 29 edits = ten complete three-frame rounds.
						} else if blocked || route == "verify" {
							want, edits = 500*time.Millisecond, 2
						}
						if (len(missing) > 0) != blocked || c.checks.Load() != 1 || c.first.Load() != 1 || c.edits.Load() != edits || time.Since(begin) != want {
							t.Fatalf("missing=%v checks=%d first=%d edits=%d elapsed=%v", missing, c.checks.Load(), c.first.Load(), c.edits.Load(), time.Since(begin))
						}
					})
				})
			}
		}
	}
}
