package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/PaulSonOfLars/gotgbot/v2/ext/handlers"
	"github.com/PaulSonOfLars/gotgbot/v2/ext/handlers/filters/message"
	"github.com/ahirwarjay15/bot-go/internal/config"
)

func TestOwnerBatchInputsStayInArrivalOrder(t *testing.T) {
	dispatcher := ext.NewDispatcher(nil)
	var received []int64
	dispatcher.AddHandler(handlers.NewMessage(message.All, func(_ *gotgbot.Bot, ctx *ext.Context) error {
		received = append(received, ctx.EffectiveMessage.MessageId)
		return nil
	}))
	ordered := newOrderedOwnerDispatcher(dispatcher, &config.Settings{OwnerIDs: []int64{42}})
	updates := make(chan json.RawMessage, 3)
	for i, text := range []string{"/batch", "first", "last"} {
		raw, err := json.Marshal(gotgbot.Update{
			UpdateId: int64(i + 1),
			Message: &gotgbot.Message{
				MessageId: int64(i + 1),
				From: &gotgbot.User{Id: 42},
				Chat: gotgbot.Chat{Id: 42, Type: "private"},
				Text: text,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		updates <- raw
	}
	close(updates)
	ordered.Start(&gotgbot.Bot{}, updates)
	ordered.Stop()
	if !reflect.DeepEqual(received, []int64{1, 2, 3}) {
		t.Fatalf("owner updates reordered: %v", received)
	}
}
