package services

import (
	"errors"
	"testing"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

func TestSkippableBatchCopyError(t *testing.T) {
	for _, tc := range []struct {
		code                int
		method, description string
		want                bool
	}{
		{400, "copyMessage", "Bad Request: message to copy not found", true},
		{400, "copyMessage", "Bad Request: message can't be copied", true},
		{400, "copyMessage", "Bad Request: service messages cannot be copied", true},
		{400, "copyMessage", "Bad Request: message to forward not found", true},
		{400, "copyMessage", "Bad Request: MESSAGE_ID_INVALID", true},
		{400, "copyMessage", "Bad Request: message not found", true},
		{400, "copyMessage", "Bad Request: service message can’t be copied.", true},
		{400, "copyMessage", "Bad Request: service messages cannot be forwarded", true},
		{400, "copyMessage", "Bad Request: message can't be forwarded", false},
		{400, "copyMessage", "Bad Request: not found", false},
		{500, "copyMessage", "message to copy not found", false},
		{400, "copyMessage", "Bad Request: chat not found", false},
		{400, "copyMessage", "Bad Request: BUTTON_URL_INVALID", false},
		{403, "copyMessage", "Forbidden: bot was blocked by the user", false},
		{429, "copyMessage", "Too Many Requests", false},
		{400, "sendMessage", "Bad Request: message to copy not found", false},
	} {
		err := &gotgbot.TelegramError{Code: tc.code, Method: tc.method, Description: tc.description}
		if got := skippableBatchCopyError(err); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.description, got, tc.want)
		}
	}
	if skippableBatchCopyError(errors.New("message to copy not found")) {
		t.Fatal("transport error must not be skipped")
	}
}
