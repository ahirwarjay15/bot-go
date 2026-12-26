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

func TestDefaultNoticeFollowsConfiguredTimer(t *testing.T) {
	cases := []struct {
		minutes int
		label   string
	}{
		{2, "2 ᴍɪɴᴜᴛᴇs"},
		{5, "5 ᴍɪɴᴜᴛᴇs"},
		{10, "10 ᴍɪɴᴜᴛᴇs"},
		{15, "15 ᴍɪɴᴜᴛᴇs"},
		{30, "30 ᴍɪɴᴜᴛᴇs"},
		{60, "1 ʜᴏᴜʀ"},
		{180, "3 ʜᴏᴜʀs"},
		{360, "6 ʜᴏᴜʀs"},
		{720, "12 ʜᴏᴜʀs"},
		{1440, "24 ʜᴏᴜʀs"},
	}
	for _, tc := range cases {
		want := strings.ReplaceAll(legacyDefaultNotice, "5 ᴍɪɴᴜᴛᴇs", tc.label)
		for _, cfg := range []bson.M{nil, {}, {"notice": legacyDefaultNotice}, {"notice": DefaultNotice}} {
			got, entities, custom := FormatNotice(cfg, tc.minutes, DefaultNotice)
			if got != want || len(entities) != 0 || custom {
				t.Errorf("minutes=%d cfg=%v: got %q, want %q; entities=%v custom=%v", tc.minutes, cfg, got, want, entities, custom)
			}
		}
	}
}

func TestCustomNoticeTimerBehaviorUnchanged(t *testing.T) {
	for _, tc := range []struct {
		minutes int
		want    string
	}{
		{5, "5 ᴍɪɴᴜᴛᴇs"},
		{15, "15 ᴍɪɴᴜᴛᴇs"},
		{60, "1 hour"},
		{180, "3 hours"},
	} {
		got, _, custom := FormatNotice(bson.M{"notice": "Custom: {auto_delete_time}", "notice_entities": bson.A{}}, tc.minutes, DefaultNotice)
		if got != "Custom: "+tc.want || !custom {
			t.Errorf("custom timer %d: got %q custom=%v", tc.minutes, got, custom)
		}
	}
	got, _, custom := FormatNotice(bson.M{"notice": legacyDefaultNotice, "notice_entities": bson.A{}}, 15, DefaultNotice)
	if got != legacyDefaultNotice || !custom {
		t.Errorf("explicit custom notice was changed: %q custom=%v", got, custom)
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
	if got := StoredMessageIDs("0,-1,2"); len(got) != 2 || got[0] != 0 || got[1] != 2 {
		t.Fatalf("stored string IDs should preserve digit-only zero and reject negative tokens, got %v", got)
	}
}

func TestPythonParityShortenerProviderNormalization(t *testing.T) {
	cases := map[string]string{
		"shrinkme.io": "https://shrinkme.io/api",
		"https://shrtfly.com/": "https://shrtfly.com/api",
		"https://shortener.example/api": "https://shortener.example/api",
		"https://gplinks.com": "https://api.gplinks.com/st",
		"https://www.gplinks.in/": "https://api.gplinks.com/st",
		"https://www.shrtfly.com/": "https://www.shrtfly.com/api",
	}
	for input, want := range cases {
		got, err := NormalizedProviderURL(input)
		if err != nil || got != want {
			t.Errorf("NormalizedProviderURL(%q) = %q, err=%v; want %q", input, got, err, want)
		}
	}
}

func TestPythonParityShortenerResponseShapesAndErrors(t *testing.T) {
	cases := []struct {
		name string
		data any
		raw string
		want string
	}{
		{"short_url", map[string]any{"short_url": "https://short.example/abc"}, "", "https://short.example/abc"},
		{"shortenedUrl", map[string]any{"shortenedUrl": "https://short.example/abc"}, "", "https://short.example/abc"},
		{"shortlink", map[string]any{"shortlink": "https://short.example/abc"}, "", "https://short.example/abc"},
		{"plain_text", "https://short.example/abc", "", "https://short.example/abc"},
		{"nested_data", map[string]any{"data": map[string]any{"short_url": "https://short.example/a"}}, "", "https://short.example/a"},
		{"nested_result", map[string]any{"result": map[string]any{"shortenedUrl": "https://short.example/b"}}, "", "https://short.example/b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := extractShortURL(tc.data, tc.raw)
			if err != nil || got != tc.want {
				t.Fatalf("extractShortURL() = %q, err=%v; want %q", got, err, tc.want)
			}
		})
	}

	if _, err := extractShortURL(map[string]any{"status": "error", "message": "Invalid API token"}, ""); err == nil || err.Error() != "Invalid API token" {
		t.Fatalf("provider error should be preserved, got %v", err)
	}
	if _, err := extractShortURL("<!DOCTYPE html><html><title>Just a moment</title></html>", ""); err == nil || !strings.Contains(err.Error(), "Cloudflare") {
		t.Fatalf("HTML challenge should be reported, got %v", err)
	}
	if _, err := extractShortURL("invalid API token", ""); err == nil || !strings.Contains(err.Error(), "unrecognized response") {
		t.Fatalf("unknown plain-text response must fail, got %v", err)
	}
}

func TestPythonParityShortenerRejectsUnsafeProviderTargets(t *testing.T) {
	for _, input := range []string{
		"http://127.0.0.1/api",
		"http://localhost:8080",
		"http://10.0.0.2",
		"http://192.168.1.1",
		"http://service.internal",
		"http://192.0.2.1",
		"http://192.0.0.1",
		"http://198.51.100.1",
		"http://203.0.113.1",
		"http://[2001:db8::1]",
		"http://[2002::1]",
		"http://[100::1]",
		"http://[64:ff9b:1::1]",
		"http://[3fff::1]",
		"ftp://example.com",
		"https://user:pass@example.com/api",
	} {
		if got, err := NormalizedProviderURL(input); err == nil {
			t.Errorf("NormalizedProviderURL(%q) unexpectedly accepted %q", input, got)
		}
	}
}

func TestPythonParityAutoDeleteMinutesAndNoticeTimer(t *testing.T) {
	for _, minutes := range []int{2, 5, 10, 15, 30, 60, 180, 360, 720, 1440} {
		if got := autoDeleteMinutes(bson.M{"minutes": minutes}); got != minutes {
			t.Errorf("autoDeleteMinutes(%d) = %d", minutes, got)
		}
	}
	if got := autoDeleteMinutes(nil); got != 5 {
		t.Fatalf("missing timer should default to 5, got %d", got)
	}
	if got := autoDeleteMinutes(bson.M{"minutes": 7}); got != 10 {
		t.Fatalf("invalid timer should fall back to 10, got %d", got)
	}
	if got := autoDeleteMinutes(bson.M{}); got != 5 {
		t.Fatalf("empty timer config should default to 5, got %d", got)
	}

}

func TestPythonParityNoticeEntityShiftAfterTimerPlaceholder(t *testing.T) {
	const marker = "{auto_delete_time}"
	cfg := bson.M{
		"notice": marker + " bold",
		"notice_entities": bson.A{
			bson.M{"type": "bold", "offset": utf16Units(marker) + 1, "length": 4},
		},
	}
	text, entities, custom := FormatNotice(cfg, 30, DefaultNotice)
	if !custom || text != "30 ᴍɪɴᴜᴛᴇs bold" || len(entities) != 1 {
		t.Fatalf("unexpected formatted notice: %q entities=%+v custom=%v", text, entities, custom)
	}
	wantOffset := utf16Units("30 ᴍɪɴᴜᴛᴇs") + 1
	if entities[0].Offset != wantOffset || entities[0].Length != 4 {
		t.Fatalf("entity was not shifted to UTF-16 offset %d: %+v", wantOffset, entities[0])
	}
}

func TestPythonParityScheduledDeletionChunksAt100AndDeduplicates(t *testing.T) {
	ids := make([]int64, 0, 207)
	for i := int64(1); i <= 205; i++ {
		ids = append(ids, i)
	}
	ids = append(ids, 1)
	chunks := scheduledMessageIDChunks(ids)
	if len(chunks) != 3 || len(chunks[0]) != 100 || len(chunks[1]) != 100 || len(chunks[2]) != 5 {
		t.Fatalf("scheduled deletion chunks should be [100, 100, 5], got %v", []int{len(chunks[0]), len(chunks[1]), len(chunks[2])})
	}
	if chunks[0][0] != 1 || chunks[2][4] != 205 {
		t.Fatalf("scheduled deletion changed message order: first=%d last=%d", chunks[0][0], chunks[2][4])
	}
	if got := scheduledMessageIDChunks(nil); len(got) != 0 {
		t.Fatalf("empty deletion task should not create Telegram requests, got %d chunks", len(got))
	}
}
