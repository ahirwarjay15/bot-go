package handlers

import (
	"strings"
	"testing"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestPythonParityForceJoinModeAndLabels(t *testing.T) {
	if got := ForceJoinModeForChat("public_channel"); got != "normal" {
		t.Fatalf("public chats should use normal join mode, got %q", got)
	}
	if got := ForceJoinModeForChat(""); got != "join_request" {
		t.Fatalf("private chats should use join-request mode, got %q", got)
	}
	if got := ForceJoinButtonLabel(bson.M{}, 1); got != "Join 1" {
		t.Fatalf("default first channel label = %q", got)
	}
	if got := ForceJoinButtonLabel(bson.M{"button_text": "Premium Channel"}, 3); got != "Premium Channel" {
		t.Fatalf("custom label = %q", got)
	}
	if got := ForceJoinButtonLabel(bson.M{}, 4); got != "Join 4" {
		t.Fatalf("custom label must not reset following channel numbering, got %q", got)
	}
	long := strings.Repeat("界", 70)
	if got := ForceJoinButtonLabel(bson.M{"button_text": long}, 1); len([]rune(got)) != 64 {
		t.Fatalf("Telegram button label must be truncated to 64 runes, got %d", len([]rune(got)))
	}
}

func TestPythonParityForceJoinSignatureAndButtonValidation(t *testing.T) {
	if joinSignature([]string{"@one", "@two"}) != joinSignature([]string{"@two", "@one"}) {
		t.Fatal("force-join signature should be order independent")
	}
	if joinSignature([]string{"@one", "@two"}) == joinSignature([]string{"@one", "@three"}) {
		t.Fatal("force-join signature should change when channel configuration changes")
	}
	if !ValidButtonText("A") || !ValidButtonText(strings.Repeat("x", 64)) {
		t.Fatal("button text of 1 to 64 runes should be accepted")
	}
	if ValidButtonText("") || ValidButtonText("   ") || ValidButtonText(strings.Repeat("x", 65)) {
		t.Fatal("empty, whitespace-only, and over-limit button text should be rejected")
	}
}

func TestPythonParityStartKeyboardRows(t *testing.T) {
	markup := BuildStartMarkup(bson.M{
		"button1_enabled": true, "button1_text": "One", "button1_url": "https://one.example",
		"button2_enabled": true, "button2_text": "Two", "button2_url": "https://two.example",
		"button3_enabled": false, "button3_text": "Three", "button3_url": "https://three.example",
		"button4_enabled": true, "button4_text": "Four", "button4_url": "https://four.example",
		"about_enabled": true,
	})
	if markup == nil || len(markup.InlineKeyboard) != 3 {
		t.Fatalf("expected two configured button rows plus About, got %#v", markup)
	}
	if len(markup.InlineKeyboard[0]) != 2 || len(markup.InlineKeyboard[1]) != 1 {
		t.Fatalf("button pairs must be arranged 1+2 and 3+4, got %#v", markup.InlineKeyboard)
	}
	last := markup.InlineKeyboard[2]
	if len(last) != 1 || last[0].CallbackData != "start:about" {
		t.Fatalf("About must be the final row, got %#v", last)
	}
}

func TestPythonParityCommonVariablesEscapeAndLink(t *testing.T) {
	user := &gotgbot.User{Id: 42, FirstName: "A&B"}
	bot := &gotgbot.User{FirstName: "Sample", Username: "sample_bot"}
	got := RenderCommonVariables("{bot_name}|{bot_mention}|{mention}|{first_name}|{owner}|{anime}|{hindi_anime}", user, bot)
	for _, want := range []string{
		"Sample",
		`<a href="https://t.me/sample_bot">Sample</a>`,
		`<a href="tg://user?id=42">A&amp;B</a>`,
		"A&amp;B",
		`<a href="https://t.me/lexxiowner">Lexi</a>`,
		`<a href="https://t.me/lexianime">Lexi Anime</a>`,
		`<a href="https://t.me/lexianimehindi">Lexi Anime Hindi</a>`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("rendered common variables missing %q: %s", want, got)
		}
	}
}

func TestPythonParityShortenerTargetValidation(t *testing.T) {
	cases := map[string]string{
		"https://example.com/a": "https://example.com/a",
		"Check https://example.com/a).": "https://example.com/a",
		"example.com": "https://example.com",
		"/batch": "",
		"ftp://example.com": "",
	}
	for input, expected := range cases {
		if got := ExtractShortenerTarget(input); got != expected {
			t.Errorf("ExtractShortenerTarget(%q) = %q, want %q", input, got, expected)
		}
	}
}

func TestPythonParityCustomButtonSettingsLayout(t *testing.T) {
	rows := CustomButtonSettingsRows([]bson.M{
		{"text": "First", "url": "https://one.example"},
		{"text": "Second", "url": "https://two.example"},
		{"text": "Third", "url": "https://three.example"},
	})
	if len(rows) != 2 {
		t.Fatalf("settings should show at most two custom buttons, got %d rows", len(rows))
	}
	for i, row := range rows {
		if len(row) != 2 || row[1].CallbackData != "settings:custom_button_remove:"+string(rune('0'+i)) {
			t.Fatalf("custom button row %d should contain its button and matching remove control: %#v", i, row)
		}
	}
}
