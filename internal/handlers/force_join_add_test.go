package handlers

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

type joinCheckClient struct {
	gotgbot.BotClient
	denied   int64
	attempts int
}

func (c *joinCheckClient) RequestWithContext(_ context.Context, _ string, method string, p map[string]any, _ *gotgbot.RequestOpts) (json.RawMessage, error) {
	if method == "createChatInviteLink" {
		c.attempts++
		if c.attempts <= 2 {
			return nil, &gotgbot.TelegramError{Code: 429, ResponseParams: &gotgbot.ResponseParameters{RetryAfter: 2}}
		}
		return json.RawMessage(`{"invite_link":"https://t.me/+ok","creates_join_request":true}`), nil
	}
	time.Sleep(100 * time.Millisecond)
	if p["user_id"] == c.denied {
		return json.RawMessage(`{"status":"member","user":{"id":1}}`), nil
	}
	return json.RawMessage(`{"status":"administrator","can_manage_chat":true,"can_invite_users":true,"user":{"id":1}}`), nil
}

func TestForceJoinParallelRights(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &joinCheckClient{}
		b := &gotgbot.Bot{User: gotgbot.User{Id: 42}, BotClient: c}
		baseline := time.Now()
		if err := checkPickerAdmin(b, -100, 7); err != nil {
			t.Fatal(err)
		}
		if _, err := b.GetChatMember(-100, b.Id, nil); err != nil {
			t.Fatal(err)
		}
		if time.Since(baseline) != 200*time.Millisecond {
			t.Fatal("unexpected sequential baseline")
		}
		for _, deny := range []int64{0, 7, 42} {
			c.denied = deny
			start := time.Now()
			err := checkForceJoinAdmins(b, &gotgbot.ChatFullInfo{Id: -100}, 7)
			if (err != nil) != (deny != 0) || time.Since(start) != 100*time.Millisecond {
				t.Fatal(deny, err, time.Since(start))
			}
		}
		start := time.Now()
		url, err := newForceJoinInvite(t.Context(), b, -100, "join_request")
		if err != nil || url == "" || time.Since(start) != 4*time.Second || c.attempts != 3 {
			t.Fatal(err, url, c.attempts, time.Since(start))
		}
	})
}
