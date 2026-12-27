package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
)

type uiRecorder struct {
	gotgbot.BotClient
	methods []string
	params  []map[string]any
	reject  string
}

func (r *uiRecorder) RequestWithContext(_ context.Context, _ string, method string, p map[string]any, _ *gotgbot.RequestOpts) (json.RawMessage, error) {
	r.methods = append(r.methods, method)
	r.params = append(r.params, p)
	if method == r.reject {
		return nil, errors.New("unconfirmed")
	}
	switch method {
	case "sendMessage":
		if p["text"] == "\u2063" {
			return nil, &gotgbot.TelegramError{Code: 400}
		}
		return json.RawMessage(fmt.Sprintf(`{"message_id":%d,"chat":{"id":7,"type":"private"}}`, 100+len(r.methods))), nil
	case "getChat":
		return json.RawMessage(`{"id":-1001234567890,"type":"supergroup"}`), nil
	case "getChatMember":
		return json.RawMessage(`{"status":"administrator","can_manage_chat":true,"user":{"id":7,"first_name":"Test"}}`), nil
	}
	return json.RawMessage("true"), nil
}
func TestPickerReferences(t *testing.T) {
	for input, want := range map[string]string{
		"1234567890": "-1001234567890", "1001234567890": "-1001234567890", "-1001234567890": "-1001234567890", "-123": "-123",
		"https://t.me/c/1234567890/234": "-1001234567890", "t.me/Example/7": "@Example", "@Example": "@Example",
		"t.me/+invite": "", "https://example.com/name": "", "t.me/joinchat/token": "", "0": "", "999999999999999999999999": "", "https://t.me@fake.org/channel": "",
	} {
		if got := chatReference(input); got != want {
			t.Errorf("%q: got %q, want %q", input, got, want)
		}
	}
	for _, kb := range []*gotgbot.ReplyKeyboardMarkup{animeChannelPickerKeyboard(), forceJoinChatPickerKeyboard()} {
		if len(kb.Keyboard) != 1 || len(kb.Keyboard[0]) != 2 {
			t.Fatal(kb)
		}
		for i, button := range kb.Keyboard[0] {
			if button.Text != []string{"Cʜᴀɴɴᴇʟ", "Gʀᴏᴜᴘ"}[i] || button.RequestChat.ChatIsChannel != (i == 0) || !button.RequestChat.UserAdministratorRights.CanManageChat {
				t.Fatal(button)
			}
		}
	}
}
func TestPickerOrderAndDismissal(t *testing.T) {
	r := &uiRecorder{}
	b := &gotgbot.Bot{BotClient: r}
	msg := &gotgbot.Message{From: &gotgbot.User{Id: 7}, Chat: gotgbot.Chat{Id: 7}, MessageId: 1}
	store := fsm.NewMemoryStorage()
	if err := beginAnimeChannelSetup(b, msg, store, false); err != nil {
		t.Fatal(err)
	}
	if r.params[0]["reply_markup"] != nil || r.params[1]["text"] != "<i>Select a option below.👇</i>" || r.params[1]["reply_markup"] == nil {
		t.Fatal(r.params)
	}
	msg.Text = "t.me/group"
	if _, err := selectedChat(b, msg, 5201, 5202); err != nil {
		t.Fatal(err)
	}
	r.reject = "getChatMember"
	if _, err := selectedChat(b, msg, 5201, 5202); err == nil {
		t.Fatal("unverified selection")
	}
	dismissReplyKeyboard(b, 7)
	n := len(r.methods)
	if !slices.Equal(r.methods[n-3:], []string{"sendMessage", "sendMessage", "deleteMessage"}) || r.params[n-2]["text"] != "..." {
		t.Fatal(r.methods)
	}
}
func TestCommandCleanupCommit(t *testing.T) {
	var pages CommandPages
	r := &uiRecorder{}
	bot := &gotgbot.Bot{BotClient: r}
	store := fsm.NewMemoryStorage()
	for i := range 3 {
		msg := &gotgbot.Message{From: &gotgbot.User{Id: 7}, Chat: gotgbot.Chat{Id: 7}, MessageId: int64(i + 1)}
		b, finish := pages.Begin(bot, msg, store, "stats")
		safeDeleteMessage(b, 7, msg.MessageId)
		if i == 1 {
			r.reject = "sendMessage"
		} else {
			r.reject = ""
		}
		_, _ = b.SendMessage(7, "New statistics", nil)
		finish()
	}
	if !slices.Equal(r.methods, []string{"sendMessage", "deleteMessages", "sendMessage", "sendMessage", "deleteMessages"}) || !reflect.DeepEqual(r.params[4]["message_ids"], []int64{3, 101}) {
		t.Fatal(r.methods, r.params)
	}
}
func TestEditOnlyNavigation(t *testing.T) {
	r := &uiRecorder{reject: "editMessageText"}
	b := &gotgbot.Bot{BotClient: r}
	q := &gotgbot.CallbackQuery{Message: gotgbot.Message{MessageId: 9, Chat: gotgbot.Chat{Id: 7}}}
	RenderStartText(b, q)
	if len(r.methods) != 1 || r.params[0]["message_id"] != int64(9) {
		t.Fatal(r.methods)
	}
	body := r.params[0]["text"].(string)
	if !strings.HasPrefix(body, "<b><u>Cᴀᴘᴛɪᴏɴ</u></b>\n\n<i>") || FormatSettingsPage(body) != body {
		t.Fatal(body)
	}
	if !strings.Contains(fmt.Sprint(r.params[0]["reply_markup"]), "settings:start") {
		t.Fatal(r.params)
	}
}
func BenchmarkPanel(b *testing.B) {
	me := &gotgbot.User{Id: 7, Username: "ExampleBot", FirstName: "Test"}
	for b.Loop() {
		_ = settingsHomeText(me)
		_ = settingsHomeKB()
	}
}
