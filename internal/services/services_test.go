package services

import (
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestNormalizeTelegramText(t *testing.T) {
	in := "> **Hello** *World*\\n" + "`code`" + "\n```\n<b>raw</b>\n```"
	out := NormalizeTelegramText(in)
	if !strings.Contains(out, "<b>Hello</b>") || !strings.Contains(out, "<i>World</i>") {
		t.Fatalf("unexpected bold/italic output: %q", out)
	}
	if !strings.Contains(out, "<code>code</code>") {
		t.Fatalf("expected inline code tag: %q", out)
	}
	if !strings.Contains(out, "<pre>&lt;b&gt;raw&lt;/b&gt;</pre>") {
		t.Fatalf("expected escaped pre block: %q", out)
	}
}

func TestFormatNoticeUTF16Offsets(t *testing.T) {
	cfg := bson.M{
		"notice": "✨ File deletes in {auto_delete_time}!",
		"notice_entities": bson.A{
			bson.M{"type": "bold", "offset": 0, "length": 18},
			bson.M{"type": "italic", "offset": 36, "length": 1},
		},
	}
	text, ents, custom := FormatNotice(cfg, 10, DefaultNotice)
	if !custom {
		t.Fatal("expected custom=true")
	}
	if !strings.Contains(text, "10 ᴍɪɴᴜᴛᴇs") {
		t.Fatalf("expected timer substitution, got %q", text)
	}
	if len(ents) != 2 {
		t.Fatalf("expected 2 entities, got %d", len(ents))
	}
	if ents[1].Offset != 28 {
		t.Fatalf("expected shifted offset 28, got %d", ents[1].Offset)
	}
}

func TestCompactButtonsMarkup(t *testing.T) {
	kb := CompactButtonsMarkup([]string{
		"42|1|1|Second|https://example.com/2|S",
		"42|1|0|First|https://example.com/1|P",
		"42|2|0|Third|https://example.com/3|D",
	})
	if kb == nil || len(kb.InlineKeyboard) != 2 {
		t.Fatalf("unexpected keyboard rows: %+v", kb)
	}
	if kb.InlineKeyboard[0][0].Text != "First" || kb.InlineKeyboard[0][0].Style != "primary" {
		t.Fatalf("unexpected first button: %+v", kb.InlineKeyboard[0][0])
	}
	if kb.InlineKeyboard[0][1].Text != "Second" || kb.InlineKeyboard[0][1].Style != "success" {
		t.Fatalf("unexpected second button: %+v", kb.InlineKeyboard[0][1])
	}
	if kb.InlineKeyboard[1][0].Style != "danger" {
		t.Fatalf("unexpected third button style: %+v", kb.InlineKeyboard[1][0])
	}
}

func TestNormalizedProviderURLBlocksPrivate(t *testing.T) {
	if _, err := NormalizedProviderURL("http://127.0.0.1/api"); err == nil {
		t.Fatal("expected loopback IP rejection")
	}
	if _, err := NormalizedProviderURL("http://localhost:8080"); err == nil {
		t.Fatal("expected localhost rejection")
	}
	u, err := NormalizedProviderURL("gplinks.com")
	if err != nil || u != "https://api.gplinks.com/st" {
		t.Fatalf("unexpected gplinks normalization: %q err=%v", u, err)
	}
}

func TestFormatNoticeHandlesNestedBSOND(t *testing.T) {
	cfg := bson.M{
		"notice": "Deletes in {auto_delete_time}.",
		"notice_entities": bson.A{
			bson.D{
				{Key: "type", Value: "bold"},
				{Key: "offset", Value: int64(0)},
				{Key: "length", Value: int64(29)},
			},
		},
	}
	text, ents, custom := FormatNotice(cfg, 5, DefaultNotice)
	if !custom || len(ents) != 1 || ents[0].Type != "bold" || !strings.Contains(text, "5 ᴍɪɴᴜᴛᴇs") {
		t.Fatalf("unexpected FormatNotice bson.D result: text=%q ents=%+v custom=%v", text, ents, custom)
	}
}

func TestStoredMessageIDsPreservesLegacyDictOrder(t *testing.T) {
	legacy := bson.M{
		"10": int32(100),
		"2":  int32(20),
		"1":  int32(10),
	}
	got := StoredMessageIDs(legacy)
	if len(got) != 3 || got[0] != 10 || got[1] != 20 || got[2] != 100 {
		t.Fatalf("expected deterministic numeric key order [10 20 100], got %v", got)
	}
	comma := StoredMessageIDs("5, 5, 8")
	if len(comma) != 3 || comma[0] != 5 || comma[1] != 5 || comma[2] != 8 {
		t.Fatalf("expected repeated selections preserved [5 5 8], got %v", comma)
	}
}
