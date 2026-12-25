package services

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

func TestDeliveryBlinkOrder(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		mu.Lock()
		calls = append(calls, method)
		mu.Unlock()
		switch method {
		case "sendMessage":
			io.WriteString(w, `{"ok":true,"result":{"message_id":9,"date":1,"chat":{"id":7,"type":"private"},"text":"blink"}}`)
		case "deleteMessage":
			if r.FormValue("message_id") != "9" { t.Error("wrong blink message deleted") }
			io.WriteString(w, `{"ok":true,"result":true}`)
		case "copyMessage":
			io.WriteString(w, `{"ok":true,"result":{"message_id":10}}`)
		default:
			t.Error("unexpected API request", method)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	client := NewNoPreviewBotClient()
	client.DefaultRequestOpts = &gotgbot.RequestOpts{APIURL: server.URL}
	bot := &gotgbot.Bot{User: gotgbot.User{Id: 1, Username: "FixtureBot"}, Token: "1:TEST", BotClient: client}
	sendDeliveryBlink(context.Background(), bot, 7, "")
	sendDeliveryBlink(context.Background(), bot, 7, "Blink")
	if _, err := bot.CopyMessageWithContext(context.Background(), 7, -10042, 11, nil); err != nil { t.Fatal(err) }
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(calls, ",") != "sendMessage,deleteMessage,copyMessage" { t.Fatal(calls) }
}
