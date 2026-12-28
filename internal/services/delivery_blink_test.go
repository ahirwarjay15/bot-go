package services

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

func TestDeliveryBlinkCleanup(t *testing.T) {
	for _, tc := range []struct {
		name, text     string
		fail           bool
		sends, deletes int32
	}{
		{"off", "  ", false, 0, 0},
		{"early return", "Blink", false, 1, 1},
		{"failed send", "Blink", true, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sends, deletes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:] {
				case "sendMessage":
					sends.Add(1)
					if tc.fail {
						w.WriteHeader(400)
						io.WriteString(w, `{"ok":false,"error_code":400,"description":"bad request"}`)
						return
					}
					io.WriteString(w, `{"ok":true,"result":{"message_id":9}}`)
				case "deleteMessage":
					deletes.Add(1)
					if r.FormValue("message_id") != "9" {
						t.Error("wrong message deleted")
					}
					io.WriteString(w, `{"ok":true,"result":true}`)
				default:
					t.Error("unexpected API request")
				}
			}))
			defer server.Close()
			client := NewNoPreviewBotClient()
			client.DefaultRequestOpts = &gotgbot.RequestOpts{APIURL: server.URL}
			bot := &gotgbot.Bot{Token: "1:TEST", BotClient: client}
			ctx, cleanup := BeginDeliveryBlink(context.Background(), bot, 7, tc.text)
			cleanup()
			releaseDeliveryBlink(ctx)
			cleanup()
			if sends.Load() != tc.sends || deletes.Load() != tc.deletes {
				t.Fatalf("sends=%d deletes=%d", sends.Load(), deletes.Load())
			}
		})
	}
}
