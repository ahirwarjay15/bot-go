package handlers

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/ahirwarjay15/bot-go/internal/config"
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

	fullNameUser := &gotgbot.User{Id: 43, FirstName: "First", LastName: "Last"}
	fullName := RenderCommonVariables("{mention}|{first_name}|{last_name}", fullNameUser, bot)
	if fullName != `<a href="tg://user?id=43">First Last</a>|First|Last` {
		t.Fatalf("user mention should use Aiogram full_name while name variables remain separate: %s", fullName)
	}
}

func TestPythonParityShortenerTargetValidation(t *testing.T) {
	cases := map[string]string{
		"https://example.com/a":         "https://example.com/a",
		"Check https://example.com/a).": "https://example.com/a",
		"example.com":                   "https://example.com",
		"/batch":                        "",
		"ftp://example.com":             "",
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

func TestPythonParityAnimationNormalizationPreservesCanonicalFrames(t *testing.T) {
	cfg := NormalizeAnimationConfig(bson.M{
		"prefix":         "Checking..",
		"frames":         bson.A{"🟢", "🟡", "🔴", "🔵"},
		"frames_enabled": true,
		"speed":          0.3,
		"mode":           "message",
	})
	frames, ok := cfg["frames"].([]string)
	if !ok || strings.Join(frames, "|") != "🟢|🟡|🔴|🔵" {
		t.Fatalf("valid four-frame configuration must survive legacy prefix cleanup, got %#v", cfg["frames"])
	}
	if cfg["speed"] != 0.3 || cfg["mode"] != "message" {
		t.Fatalf("normalization changed valid speed or mode: %#v", cfg)
	}
	if _, exists := cfg["prefix"]; exists {
		t.Fatal("legacy prefix must be removed")
	}
	if _, exists := cfg["frames_enabled"]; exists {
		t.Fatal("legacy frames_enabled must be removed")
	}
}

func TestPythonParityAnimationSettingsPage(t *testing.T) {
	text, markup := BuildAnimationPage(bson.M{
		"prefix": "Verifying", "prefix_enabled": true,
		"frames": bson.A{"1", "2", "3", "4"}, "frames_enabled": true,
		"enabled": true, "mode": "message", "speed": 0.3,
	})
	for _, want := range []string{
		"Status: Message", "Frames: 1, 2, 3, 4", "Speed: 0.30s per frame", "Blink: Disabled ❌",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("animation page missing %q: %s", want, text)
		}
	}
	if strings.Contains(strings.ToLower(text), "prefix") {
		t.Fatalf("legacy prefix leaked into animation page: %s", text)
	}
	if markup == nil || len(markup.InlineKeyboard) != 3 {
		t.Fatalf("expected exactly three animation control rows: %#v", markup)
	}
	labels := []string{}
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			labels = append(labels, button.Text)
		}
	}
	wantLabels := []string{"ꜰʀᴀᴍᴇꜱ", "ꜱᴘᴇᴇᴅ", "ᴍᴏᴅᴇ", "ʙʟɪɴᴋ", "❮❮ ʙᴀᴄᴋ"}
	if strings.Join(labels, "|") != strings.Join(wantLabels, "|") {
		t.Fatalf("unexpected animation controls: %v", labels)
	}

	disabledText, disabledMarkup := BuildAnimationPage(bson.M{
		"frames": bson.A{".", "..", "..."}, "enabled": false, "mode": "disabled", "speed": 0.1,
	})
	if !strings.Contains(disabledText, "Status: Disabled ❌") || !strings.Contains(disabledText, "Speed: 0.20s per frame") {
		t.Fatalf("disabled mode or minimum speed mismatch: %s", disabledText)
	}
	if len(disabledMarkup.InlineKeyboard) != 3 {
		t.Fatalf("disabled animation should retain the same three control rows")
	}
}

func TestPythonParityForceJoinOtherLinksAndPrivateChatDetection(t *testing.T) {
	if got := BuildForceJoinOtherLinkButtons(bson.A{
		bson.M{"url": "https://t.me/example"},
	}, 0); len(got) != 0 {
		t.Fatalf("other links must be hidden without required channels, got %#v", got)
	}
	buttons := BuildForceJoinOtherLinkButtons(bson.A{
		bson.M{"url": "https://t.me/example"},
		bson.M{"button_text": "Visit Website", "url": "https://example.com"},
	}, 3)
	if len(buttons) != 2 || buttons[0].Text != "Join 4" || buttons[1].Text != "Visit Website" {
		t.Fatalf("unexpected other-link labels: %#v", buttons)
	}
	if buttons[1].Url != "https://example.com" {
		t.Fatalf("custom other-link URL lost: %#v", buttons[1])
	}

	cases := []struct {
		chatType string
		username string
		want     bool
	}{
		{"channel", "", true},
		{"private", "", false},
		{"supergroup", "", true},
		{"group", "", true},
		{"channel", "public_channel", false},
		{"supergroup", "public_group", false},
		{"private", "privateuser", false},
	}
	for _, tc := range cases {
		if got := isPrivateChatType(tc.chatType, tc.username); got != tc.want {
			t.Errorf("isPrivateChatType(%q, %q) = %v, want %v", tc.chatType, tc.username, got, tc.want)
		}
	}
}

func TestPythonParityPendingRequestExpiryRequiresCompactTimestamp(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	if !pendingRequestIsRecent(bson.M{"t": now.Add(-14*24*time.Hour - 23*time.Hour)}, now) {
		t.Fatal("14 days 23 hours old compact request should remain recent")
	}
	if pendingRequestIsRecent(bson.M{"t": now.Add(-15*24*time.Hour - time.Second)}, now) {
		t.Fatal("request older than 15 days should expire")
	}
	if pendingRequestIsRecent(bson.M{"requested_at": now}, now) {
		t.Fatal("legacy requested_at field must not count as a compact timestamp")
	}
}

func TestPythonParityTimeLabelsAndForceJoinButtonLimits(t *testing.T) {
	for _, tc := range []struct {
		minutes int
		want    string
	}{
		{2, "2m"}, {30, "30m"}, {60, "1h"}, {180, "3h"}, {1440, "24h"},
	} {
		if got := TimeLabel(tc.minutes); got != tc.want {
			t.Errorf("TimeLabel(%d) = %q, want %q", tc.minutes, got, tc.want)
		}
	}
	for _, tc := range []struct {
		minutes int
		want    string
	}{
		{30, "30 ᴍɪɴᴜᴛᴇs"}, {60, "1 hour"}, {180, "3 hours"},
	} {
		if got := TimeWords(tc.minutes); got != tc.want {
			t.Errorf("TimeWords(%d) = %q, want %q", tc.minutes, got, tc.want)
		}
	}
	long := strings.Repeat("界", 70)
	if got := ForceJoinButtonLabel(bson.M{"button_text": long}, 1); len([]rune(got)) != 64 {
		t.Fatalf("Force Join button label should be limited to 64 Unicode characters, got %d", len([]rune(got)))
	}
	if !ValidButtonText("A") || !ValidButtonText(strings.Repeat("x", 64)) {
		t.Fatal("valid 1-64 character labels should be accepted")
	}
	if ValidButtonText("") || ValidButtonText("   ") || ValidButtonText(strings.Repeat("x", 65)) {
		t.Fatal("empty, whitespace-only, and over-limit labels should be rejected")
	}
}

func TestPythonParityShortenerTargetCommandAndPlainDomain(t *testing.T) {
	cases := map[string]string{
		"https://example.com/a":         "https://example.com/a",
		"Check https://example.com/a).": "https://example.com/a",
		"example.com":                   "https://example.com",
		"/batch":                        "",
		"ftp://example.com":             "",
	}
	for input, want := range cases {
		if got := ExtractShortenerTarget(input); got != want {
			t.Errorf("ExtractShortenerTarget(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPythonParitySettingsHomeDescriptionKeepsItalicMarkup(t *testing.T) {
	input := "CUSTOMIZE\n<i>✰ Name: Bot</i>\n\n<i>Configure Bot Settings Using the Buttons Below.</i>"
	got := FormatSettingsPage(input)
	if !strings.HasSuffix(got, "<i>✰ Name: Bot\n\nConfigure Bot Settings Using the Buttons Below.</i>") {
		t.Fatalf("settings page normalization removed italic home description: %s", got)
	}
}

func TestPythonParityAnimeOriginalMessageOrdering(t *testing.T) {
	items := []animeCollectedItem{
		{OriginalMessageID: 103, FileName: "third"},
		{OriginalMessageID: 101, FileName: "first"},
		{OriginalMessageID: 102, FileName: "second"},
	}
	ordered := orderedAnimeItems(items)
	got := []string{ordered[0].FileName, ordered[1].FileName, ordered[2].FileName}
	if strings.Join(got, "|") != "first|second|third" {
		t.Fatalf("anime items were not ordered by original Telegram message ID: %v", got)
	}
	if items[0].FileName != "third" {
		t.Fatal("ordering must not mutate the caller's collected slice")
	}
}

func TestAnimeFloodControlWait(t *testing.T) {
	for _, seconds := range []int64{0, 1, 2, 9, 36000} {
		if got := animeFloodWaitDuration(seconds); got != time.Duration(seconds)*time.Second {
			t.Fatalf("retry_after=%d got %s", seconds, got)
		}
	}
}

func TestPythonParityCollectionAndBatchLimits(t *testing.T) {
	if MaxCollectionFiles != 50 {
		t.Fatalf("file collection limit = %d, want 50", MaxCollectionFiles)
	}
	if MaxBatchMessages != 1000 {
		t.Fatalf("batch range limit = %d, want 1000", MaxBatchMessages)
	}
}

func TestPythonParityForceJoinMediaLegacyPosterAndLimit(t *testing.T) {
	if got := ForceJoinMediaItems(bson.M{"poster_file_id": "legacy-gif"}); len(got) != 1 || got[0].Type != "animation" || got[0].FileID != "legacy-gif" {
		t.Fatalf("legacy animation poster was not preserved: %#v", got)
	}
	if got := ForceJoinMediaItems(bson.M{"poster_photo_id": "legacy-photo"}); len(got) != 1 || got[0].Type != "photo" || got[0].FileID != "legacy-photo" {
		t.Fatalf("legacy photo poster was not preserved: %#v", got)
	}
	items := make(bson.A, 12)
	for i := range items {
		items[i] = bson.M{"type": "photo", "file_id": fmt.Sprintf("photo-%d", i)}
	}
	got := ForceJoinMediaItems(bson.M{"media_items": items})
	if len(got) != 10 || got[0].FileID != "photo-0" || got[9].FileID != "photo-9" {
		t.Fatalf("Force Join media list should retain at most the first ten entries: %#v", got)
	}
}

func TestPythonParityForceJoinOtherURLNormalization(t *testing.T) {
	cases := map[string]string{
		"@samplechannel":                    "https://t.me/samplechannel",
		"t.me/samplechannel":                "https://t.me/samplechannel",
		"telegram.me/joinchat/abc123":       "https://telegram.me/joinchat/abc123",
		"tg://resolve?domain=samplechannel": "https://t.me/samplechannel",
		"tg://join?invite=abc123":           "https://t.me/+abc123",
		"example.com/path":                  "https://example.com/path",
	}
	for raw, want := range cases {
		if got := NormalizeForceJoinOtherURL(raw); got != want {
			t.Errorf("NormalizeForceJoinOtherURL(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestPythonParityAnimeRouterPassesCommandsAndOtherChatsThrough(t *testing.T) {
	user := &gotgbot.User{Id: 42}
	private := &gotgbot.Message{From: user, Chat: gotgbot.Chat{Type: "private"}, Text: "episode"}
	if !shouldReceiveAnimeMessage(private, StateAnimeWaiting, 42) {
		t.Fatal("active private anime collection should receive ordinary messages")
	}
	for _, tc := range []struct {
		name          string
		msg           *gotgbot.Message
		state         string
		sessionChatID int64
	}{
		{"unrelated_message", private, "", 42},
		{"command_during_collection", &gotgbot.Message{From: user, Chat: gotgbot.Chat{Type: "private"}, Text: "/cancel"}, StateAnimeCollecting, 42},
		{"command_before_collection", &gotgbot.Message{From: user, Chat: gotgbot.Chat{Type: "private"}, Text: "/settings"}, StateAnimeWaiting, 42},
		{"group_message", &gotgbot.Message{From: user, Chat: gotgbot.Chat{Type: "group"}, Text: "episode"}, StateAnimeCollecting, 42},
		{"missing_session", private, StateAnimeCollecting, 0},
		{"missing_sender", &gotgbot.Message{Chat: gotgbot.Chat{Type: "private"}, Text: "episode"}, StateAnimeCollecting, 42},
		{"missing_message", nil, StateAnimeCollecting, 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if shouldReceiveAnimeMessage(tc.msg, tc.state, tc.sessionChatID) {
				t.Fatal("message should be passed to the next router/handler")
			}
		})
	}
}

func TestPythonParityFormattedInputPreservesTelegramEntitiesAndUTF16Offsets(t *testing.T) {
	msg := &gotgbot.Message{
		Text: "A😀B & C",
		Entities: []gotgbot.MessageEntity{
			{Type: "bold", Offset: 3, Length: 1},
			{Type: "text_link", Offset: 5, Length: 1, Url: "https://example.com"},
		},
	}
	got := FormattedInputText(msg, "fallback")
	if got != "A😀<b>B</b> <a href=\"https://example.com\">&amp;</a> C" {
		t.Fatalf("FormattedInputText() = %q", got)
	}
	if got := FormattedInputText(nil, "  <b>fallback</b>  "); got != "<b>fallback</b>" {
		t.Fatalf("fallback normalization = %q", got)
	}
}

func TestPythonParityStartStatusAndAfterDeleteSettingsPages(t *testing.T) {
	caption, media, about := StartStatusLines(bson.M{})
	if caption != "Default ✨" || media != "None ❌" || about != "Enabled ✅" {
		t.Fatalf("default start status mismatch: %q, %q, %q", caption, media, about)
	}
	caption, media, about = StartStatusLines(bson.M{
		"text": "Custom start text", "poster_photo_id": "photo", "about_enabled": false,
	})
	if caption != "Added ✅" || media != "Added ✅" || about != "Disabled ❌" {
		t.Fatalf("custom start status mismatch: %q, %q, %q", caption, media, about)
	}

	disabledText, disabledMarkup := BuildAfterPage(
		bson.M{"enabled": false},
		bson.M{"enabled": true, "callback_button_enabled": true},
	)
	if !strings.Contains(disabledText, "Status: DISABLED ❌") {
		t.Fatalf("After Delete must be disabled when auto-delete is off: %s", disabledText)
	}
	disabledLabels := []string{}
	for _, row := range disabledMarkup.InlineKeyboard {
		for _, button := range row {
			disabledLabels = append(disabledLabels, button.Text)
		}
	}
	if disabledLabels[0] != UnicodeButtons("ENABLE") || disabledLabels[1] != UnicodeButtons("CLEAR CALLBACK: ON ✅") {
		t.Fatalf("unexpected disabled After Delete controls: %v", disabledLabels)
	}

	enabledText, enabledMarkup := BuildAfterPage(
		bson.M{"enabled": true},
		bson.M{"enabled": true, "callback_button_enabled": false},
	)
	if !strings.Contains(enabledText, "Status: ENABLED ✅") {
		t.Fatalf("After Delete should be enabled when both settings are on: %s", enabledText)
	}
	if enabledMarkup.InlineKeyboard[0][0].Text != UnicodeButtons("DISABLE") || enabledMarkup.InlineKeyboard[0][1].Text != UnicodeButtons("CLEAR CALLBACK: OFF ❌") {
		t.Fatalf("unexpected enabled After Delete controls: %#v", enabledMarkup.InlineKeyboard[0])
	}
}

func TestPythonParityAnimationModeCycleAndSpeedBounds(t *testing.T) {
	cases := map[string]string{
		"message":  "poster",
		"poster":   "disabled",
		"disabled": "message",
		"unknown":  "message",
		"":         "message",
	}
	for current, want := range cases {
		if got := NextAnimationMode(current); got != want {
			t.Errorf("NextAnimationMode(%q) = %q, want %q", current, got, want)
		}
	}
	cfg := NormalizeAnimationConfig(bson.M{"frames": bson.A{"only"}, "speed": 9})
	if cfg["speed"] != 1.0 {
		t.Fatalf("animation speed must clamp at 1.0, got %#v", cfg["speed"])
	}
	frames, _ := cfg["frames"].([]string)
	if len(frames) != 1 || frames[0] != "only" {
		t.Fatalf("modern 1-frame animation should remain valid, got %#v", frames)
	}
}

func TestPythonParityForceJoinChannelButtonFallbackAndResolvedURL(t *testing.T) {
	cfg := bson.M{"button_text": "Private Channel"}
	fallback := BuildForceJoinChannelButton(cfg, 2, "", "@privatechannel")
	if fallback == nil || fallback.Text != "Private Channel" || fallback.CallbackData != "forcejoin:repair:@privatechannel" || fallback.Url != "" {
		t.Fatalf("unresolved invite should retain a repair callback button: %#v", fallback)
	}
	resolved := BuildForceJoinChannelButton(cfg, 2, "https://t.me/+invite", "@privatechannel")
	if resolved == nil || resolved.Url != "https://t.me/+invite" || resolved.CallbackData != "" {
		t.Fatalf("resolved invite should use the actual URL: %#v", resolved)
	}
	if BuildForceJoinChannelButton(cfg, 2, "", "") != nil {
		t.Fatal("channel button should be omitted only when both target and channel are missing")
	}
	if got := UnicodeButtons("📟 UPDATE CHANNEL"); got != "📟 UPDATE CHANNEL" {
		t.Fatalf("special update-channel label should not be transformed, got %q", got)
	}
}

func TestPythonParityInvalidPostMentionsFirstNameOnly(t *testing.T) {
	user := &gotgbot.User{Id: 44, FirstName: "First", LastName: "Last"}
	got := renderInvalidText("{mention}|{first_name}|{last_name}", user, nil)
	want := `<a href="tg://user?id=44">First</a>|First|Last`
	if got != want {
		t.Fatalf("invalid-post user variables should use first-name mention, got %s", got)
	}
}

func TestPythonParityEffectiveForceJoinChannelsAndEnvironmentFallback(t *testing.T) {
	settings := &config.Settings{ForceJoinChannels: []string{"@envchannel", "t.me/Second/123"}}
	fallback, err := EffectiveForceJoinChannels(context.Background(), nil, settings, bson.M{
		"channels": bson.A{}, "channels_override": false,
	})
	if err != nil || strings.Join(fallback, "|") != "@envchannel|@Second" {
		t.Fatalf("empty unmodified channel list should use environment defaults, got %v err=%v", fallback, err)
	}
	explicitEmpty, err := EffectiveForceJoinChannels(context.Background(), nil, settings, bson.M{
		"channels": bson.A{}, "channels_override": true,
	})
	if err != nil || len(explicitEmpty) != 0 {
		t.Fatalf("explicit empty override should disable Force Join channels, got %v err=%v", explicitEmpty, err)
	}
	configured, err := EffectiveForceJoinChannels(context.Background(), nil, settings, bson.M{
		"channels": bson.A{"https://t.me/One/123", "@Two/extra", "tg://resolve?domain=Three&start=x"},
	})
	if err != nil || strings.Join(configured, "|") != "@One|@Two|@Three" {
		t.Fatalf("configured Force Join references were not normalized: %v err=%v", configured, err)
	}
}
