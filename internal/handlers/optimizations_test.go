package handlers

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

type optimizationRecorder struct {
	uiRecorder
	mu           sync.Mutex
	kind, status string
}

func (r *optimizationRecorder) RequestWithContext(ctx context.Context, token, method string, p map[string]any, o *gotgbot.RequestOpts) (json.RawMessage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw, err := r.uiRecorder.RequestWithContext(ctx, token, method, p, o)
	if err != nil {
		return nil, err
	}
	switch method {
	case "getChat":
		return json.RawMessage(`{"id":-1001234,"title":"Saved Name","username":"example","type":"` + r.kind + `"}`), nil
	case "getChatMember":
		return json.RawMessage(`{"can_manage_chat":true,"can_invite_users":true,"status":"` + r.status + `","user":{"id":7,"first_name":"Test"}}`), nil
	case "createChatInviteLink":
		if p["creates_join_request"] == true {
			return json.RawMessage(`{"invite_link":"https://t.me/+Example","creates_join_request":true}`), nil
		}
		return json.RawMessage(`{"invite_link":"https://t.me/+Normal"}`), nil
	case "revokeChatInviteLink":
		return json.RawMessage(`{"invite_link":"https://t.me/+Normal","is_revoked":true}`), nil
	}
	return raw, nil
}

func TestOptimizationBatchAccess(t *testing.T) {
	for _, tc := range []struct {
		kind, status string
		ok           bool
	}{
		{"channel", "member", true}, {"channel", "left", false}, {"supergroup", "administrator", false},
	} {
		r := &optimizationRecorder{kind: tc.kind, status: tc.status}
		b := &gotgbot.Bot{User: gotgbot.User{Id: 10, Username: "DemoBot"}, BotClient: r}
		cid, mid, ok := parseBatchMessageRef(t.Context(), b, &gotgbot.Message{Text: "https://t.me/example/42"}, nil)
		want := []string{"getChat"}
		if tc.kind == "channel" {
			want = append(want, "getChatMember")
		}
		if !slices.Equal(r.methods, want) || ok != tc.ok || ok && (cid != -1001234 || mid != 42) {
			t.Fatal(tc, r.methods, cid, mid, ok)
		}
	}
}

func TestOptimizationPrivateBulkCleanup(t *testing.T) {
	r := &uiRecorder{}
	b := &gotgbot.Bot{BotClient: r}
	refs := []trackedPromptRef{{ChatID: -100, MessageID: 991}, {ChatID: 8, MessageID: 992}, {ChatID: 7, MessageID: 999}, {ChatID: 7, MessageID: 1}}
	for i := int64(1); i <= 100; i++ {
		refs = append(refs, trackedPromptRef{ChatID: 7, MessageID: i})
	}
	data := map[string]any{"prompt_message_id": 101, "panel_chat_id": -100, "panel_message_id": 993}
	for _, chat := range []int64{-100, 8, 7} {
		cleanupLinkInputs(t.Context(), b, 7, chat, 999, refs, data, "prompt", "panel")
	}
	if !slices.Equal(r.methods, []string{"deleteMessages", "deleteMessages"}) {
		t.Fatal(r.methods)
	}
	var got []int64
	for _, p := range r.params {
		ids, ok := p["message_ids"].([]int64)
		if !ok || len(ids) > 100 || p["chat_id"] != int64(7) {
			t.Fatal(p)
		}
		got = append(got, ids...)
	}
	if len(got) != 101 {
		t.Fatal(got)
	}
	for i, id := range got {
		if id != int64(i+1) {
			t.Fatal(got)
		}
	}
}

func TestRetryVerificationExclusion(t *testing.T) {
	key := gateKey{userID: 321, payload: "same"}
	for range 20 {
		var wg sync.WaitGroup
		wins := make(chan bool, 32)
		for range cap(wins) {
			wg.Go(func() {
				if beginVerification(key) {
					wins <- true
				}
			})
		}
		wg.Wait()
		if len(wins) != 1 {
			t.Fatalf("concurrent verifications: %d", len(wins))
		}
		for _, other := range []gateKey{{userID: 322, payload: key.payload}, {userID: key.userID, payload: "other"}} {
			if !beginVerification(other) {
				t.Fatal("unrelated verification blocked")
			}
			endVerification(other)
		}
		endVerification(key)
	}
}
