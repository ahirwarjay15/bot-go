package handlers

import (
	"strings"
	"testing"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestDeeplinkTokenFormat(t *testing.T) {
	tok, err := database.BuildDeeplinkToken("AbC1234")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(tok) != 22 || !strings.HasPrefix(tok, "AbC1234") {
		t.Fatalf("invalid token: %q", tok)
	}
}

func TestNormalizeAnimationConfig(t *testing.T) {
	cfg := NormalizeAnimationConfig(bson.M{
		"prefix": "old",
		"frames": bson.A{"A", "B"},
		"speed":  0.05,
		"mode":   "new_message",
	})
	if cfg["mode"] != "message" || cfg["enabled"] != true {
		t.Fatalf("unexpected mode/enabled: %v", cfg)
	}
	if cfg["speed"] != 0.20 {
		t.Fatalf("expected clamped speed 0.20, got %v", cfg["speed"])
	}
	frames, _ := cfg["frames"].([]string)
	if len(frames) != 3 {
		t.Fatalf("expected legacy prefix config migration to 3 default frames, got %v", frames)
	}
}

func TestSettingsHelpers(t *testing.T) {
	if got := NormalizeForceJoinOtherURL("tg://resolve?domain=lexianime&start=abc"); got != "https://t.me/lexianime?start=abc" {
		t.Fatalf("unexpected tg resolve url: %q", got)
	}
	if got := NormalizeForceJoinOtherURL("tg://join?invite=XYZ123"); got != "https://t.me/+XYZ123" {
		t.Fatalf("unexpected tg join url: %q", got)
	}
	if got := FormatSettingsPage("START MESSAGE\n___\nHello"); !strings.HasPrefix(got, "<b><u>START MESSAGE</u></b>\n\n<i>Hello</i>") {
		t.Fatalf("unexpected formatted settings page: %q", got)
	}
	if got := UnicodeButtons("BACK"); got != "ʙᴀᴄᴋ" {
		t.Fatalf("unexpected small-caps: %q", got)
	}
	if got := ExtractShortenerTarget("Check https://example.com/path)."); got != "https://example.com/path" {
		t.Fatalf("unexpected extracted url: %q", got)
	}
}

func TestFormatBroadcastReport(t *testing.T) {
	out := FormatBroadcastReport(map[string]int64{
		"sent": 10, "failed": 2, "blocked": 1, "unknown": 0, "skipped_banned": 1,
	})
	if !strings.Contains(out, "Recipients processed: 14") || !strings.Contains(out, "Sent successfully: 10") {
		t.Fatalf("unexpected report: %q", out)
	}
}

func TestEnsureDefaultQuoteFormat(t *testing.T) {
	legacyStart := "<b><i>✨ ʜᴇʟʟᴏ {mention}</i></b>\\n\\nɪ'm ᴀ ᴘᴇʀᴍᴀɴᴇɴᴛ ꜰɪʟᴇ ꜱᴛᴏʀᴇ ʙᴏᴛ ʙʏ <b><i>{anime}</i></b>.\nMore"
	gotStart := EnsureDefaultQuoteFormat(legacyStart, "start")
	if !strings.HasPrefix(gotStart, "<blockquote><b><i>✨ ʜᴇʟʟᴏ {mention}</i></b></blockquote>") {
		t.Fatalf("expected wrapped start quote, got %q", gotStart)
	}
	legacyFJ := "⚡ ʜᴇʏ {mention}, ᴘʟᴇᴀsᴇ ᴊᴏɪɴ ᴀʟʟ ʀᴇQᴜɪʀᴇᴅ ᴄʜᴀɴɴᴇʟꜱ ᴛᴏ ᴜɴʟᴏᴄᴋ ᴀᴄᴄᴇss!\\n\\nᴛᴀᴘ <b>『 ♻️ 𝐓ʀʏ 𝐀ɢᴀɪɴ 』</b> ᴀғᴛᴇʀ ᴊᴏɪɴɪɴɢ ᴛᴏ ᴠᴇʀɪғʏ."
	gotFJ := EnsureDefaultQuoteFormat(legacyFJ, "force_join")
	if !strings.Contains(gotFJ, "<blockquote><b><i>⚡ ʜᴇʏ {mention},</i></b></blockquote>") {
		t.Fatalf("expected repaired force_join quotes, got %q", gotFJ)
	}
}

func TestBotFullNameFallback(t *testing.T) {
	if got := botFullName(nil); got != "Bot" {
		t.Fatalf("expected Bot fallback, got %q", got)
	}
}

func TestMaybeInaccessibleToMessageAcceptsPointer(t *testing.T) {
	want := &gotgbot.Message{MessageId: 42}
	got := MaybeInaccessibleToMessage(want)
	if got != want {
		t.Fatalf("expected pointer message to be returned unchanged, got %#v", got)
	}
}

func TestMaybeInaccessibleToMessageAcceptsValue(t *testing.T) {
	want := gotgbot.Message{MessageId: 43}
	got := MaybeInaccessibleToMessage(want)
	if got == nil || got.MessageId != want.MessageId {
		t.Fatalf("expected value message to be converted, got %#v", got)
	}
}
