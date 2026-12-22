package handlers

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func editMessageTextWithContext(ctx context.Context, bot *gotgbot.Bot, args ...any) (*gotgbot.Message, bool, error) {
	var opts *gotgbot.EditMessageTextOpts
	switch len(args) {
	case 1:
		opts, _ = args[0].(*gotgbot.EditMessageTextOpts)
	case 2:
		text, _ := args[0].(string)
		opts, _ = args[1].(*gotgbot.EditMessageTextOpts)
		if opts == nil {
			opts = &gotgbot.EditMessageTextOpts{}
		}
		opts.Text = text
	default:
		return nil, false, fmt.Errorf("invalid EditMessageTextWithContext arguments: %d", len(args))
	}
	if opts == nil {
		return nil, false, fmt.Errorf("missing EditMessageTextWithContext options")
	}
	return bot.EditMessageTextWithContext(ctx, opts)
}

func editMessageText(bot *gotgbot.Bot, args ...any) (*gotgbot.Message, bool, error) {
	var opts *gotgbot.EditMessageTextOpts
	switch len(args) {
	case 1:
		opts, _ = args[0].(*gotgbot.EditMessageTextOpts)
	case 2:
		text, _ := args[0].(string)
		opts, _ = args[1].(*gotgbot.EditMessageTextOpts)
		if opts == nil {
			opts = &gotgbot.EditMessageTextOpts{}
		}
		opts.Text = text
	default:
		return nil, false, fmt.Errorf("invalid EditMessageText arguments: %d", len(args))
	}
	if opts == nil {
		return nil, false, fmt.Errorf("missing EditMessageText options")
	}
	return bot.EditMessageText(opts)
}

func MaybeInaccessibleToMessage(message gotgbot.MaybeInaccessibleMessage) *gotgbot.Message {
	switch value := message.(type) {
	case *gotgbot.Message:
		// The Bot API decoder can provide the full message as a pointer.
		// Accept it directly so service updates (including pinned-message
		// notifications) are not silently skipped.
		return value
	case gotgbot.Message:
		return &value
	case gotgbot.InaccessibleMessage:
		return value.ToMessage()
	default:
		return nil
	}
}

const (
	StateSettingWaiting = "SettingInput:waiting"

	DefaultSettingsNotice           = services.DefaultNotice
	DefaultSettingsStartText        = "<blockquote><b><i>✨ ʜᴇʟʟᴏ {mention}</i></b></blockquote>\n\nɪ'm ᴀ ᴘᴇʀᴍᴀɴᴇɴᴛ ꜰɪʟᴇ ꜱᴛᴏʀᴇ ʙᴏᴛ ʙʏ <b><i>{anime}</i></b>.\n⚡ ᴛᴀᴘ ᴛʜᴇ ʙᴜᴛᴛᴏɴ ʙᴇʟᴏᴡ ᴛᴏ ᴅɪꜱᴄᴏᴠᴇʀ ᴍᴏʀᴇ ᴅᴇᴛᴀɪʟꜱ!"
	DefaultSettingsAfterText        = "<blockquote><i>ʏᴏᴜʀ ғɪʟᴇ ʜᴀs ʙᴇᴇɴ sᴜᴄᴄᴇssғᴜʟʟʏ ᴅᴇʟᴇᴛᴇᴅ! ✅\nᴛᴀᴘ ᴛʜᴇ ʙᴜᴛᴛᴏɴ ʙᴇʟᴏᴡ ᴛᴏ ʀᴇsᴛᴏʀᴇ ʏᴏᴜʀ ғɪʟᴇ.</i></blockquote>"
	DefaultSettingsAfterButton      = "↻ ʀᴇsᴛᴏʀᴇ ғɪʟᴇ ɴᴏᴡ!"
	DefaultSettingsForceJoinMessage = "<blockquote><b><i>⚡ ʜᴇʏ {mention},</i></b></blockquote>\n\n<blockquote><i>ᴘʟᴇᴀsᴇ ᴊᴏɪɴ ᴀʟʟ <b><i>ʀᴇǫᴜɪʀᴇᴅ ᴄʜᴀɴɴᴇʟs</i></b> ᴛᴏ ᴜɴʟᴏᴄᴋ ᴀᴄᴄᴇss!</i></blockquote>\n<blockquote><i>ᴛᴀᴘ </i><b>『 ᴠᴇʀɪғʏ ᴀɢᴀɪɴ 』</b><i> ᴀғᴛᴇʀ ᴊᴏɪɴɪɴɢ ᴛᴏ ᴠᴇʀɪғʏ.</i></blockquote>"
)

var (
	AutoDeleteMinutes = []int{2, 5, 10, 15, 30, 60, 180, 360, 720, 1440}

	StartVariables = [][2]string{
		{"{mention}", "Mention the user"},
		{"{user_mention}", "Mention the user"},
		{"{user}", "Mention the user"},
		{"{first_name}", "User's first name"},
		{"{last_name}", "User's last name"},
		{"{bot_mention}", "Clickable bot mention"},
		{"{bot_name}", "Bot name"},
		{"{bot}", "Clickable bot mention"},
		{"{owner}", "Owner link"},
		{"{anime}", "Lexi Anime link"},
		{"{hindi_anime}", "Lexi Anime Hindi link"},
	}

	reStripHTMLTags    = regexp.MustCompile(`</?[^>]+>`)
	reHeadingTags      = regexp.MustCompile(`(?i)</?(?:b|u|i)>`)
	reDividerOnlyLine  = regexp.MustCompile(`^[_\-\s—]+$`)
	reTemplateVarToken = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	reMarkdownChars    = regexp.MustCompile("[*_`]")
)

type trackedPromptRef struct {
	ChatID    int64
	MessageID int64
}

type kbButton struct {
	Label string
	Data  string
}

func ShortenerValidationError(err error, token string) string {
	if err == nil {
		return "Provider validation failed"
	}
	reason := strings.TrimSpace(strings.ReplaceAll(err.Error(), token, "[hidden]"))
	if reason == "" {
		reason = fmt.Sprintf("%T", err)
	}
	if len(reason) > 160 {
		reason = reason[:160]
	}
	return "Provider validation failed: " + reason
}

func NormalizeHTTPURL(raw string) string {
	value := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), "<>"))
	if value == "" {
		return ""
	}
	if strings.HasPrefix(value, "@") {
		value = "https://t.me/" + value[1:]
	} else if strings.HasPrefix(value, "t.me/") || strings.HasPrefix(value, "telegram.me/") || strings.HasPrefix(value, "www.") {
		value = "https://" + value
	} else if !strings.Contains(value, "://") {
		value = "https://" + value
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Host == "" || !strings.Contains(parsed.Host, ".") {
		return ""
	}
	return value
}

func NormalizeForceJoinOtherURL(raw string) string {
	value := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), "<>"))
	if strings.HasPrefix(value, "tg://resolve?") {
		if q, err := url.ParseQuery(strings.SplitN(value, "?", 2)[1]); err == nil {
			if domain := q.Get("domain"); domain != "" {
				value = "https://t.me/" + domain
				if start := q.Get("start"); start != "" {
					value += "?start=" + start
				}
			}
		}
	} else if strings.HasPrefix(value, "tg://join?") {
		if q, err := url.ParseQuery(strings.SplitN(value, "?", 2)[1]); err == nil {
			if invite := q.Get("invite"); invite != "" {
				value = "https://t.me/+" + invite
			}
		}
	}
	return NormalizeHTTPURL(value)
}

var smallCapsMap = map[rune]rune{
	'A': 'ᴀ', 'B': 'ʙ', 'C': 'ᴄ', 'D': 'ᴅ', 'E': 'ᴇ', 'F': 'ꜰ',
	'G': 'ɢ', 'H': 'ʜ', 'I': 'ɪ', 'J': 'ᴊ', 'K': 'ᴋ', 'L': 'ʟ',
	'M': 'ᴍ', 'N': 'ɴ', 'O': 'ᴏ', 'P': 'ᴘ', 'Q': 'ǫ', 'R': 'ʀ',
	'S': 'ꜱ', 'T': 'ᴛ', 'U': 'ᴜ', 'V': 'ᴠ', 'W': 'ᴡ', 'X': 'x',
	'Y': 'ʏ', 'Z': 'ᴢ',
}

func UnicodeButtons(value string) string {
	if value == "📟 UPDATE CHANNEL" {
		return value
	}
	var out strings.Builder
	for _, r := range value {
		if mapped, ok := smallCapsMap[r]; ok {
			out.WriteRune(mapped)
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

// EntitiesToHTML converts Telegram text + UTF-16 MessageEntity list into Telegram HTML, matching aiogram's message.html_text.
func EntitiesToHTML(text string, entities []gotgbot.MessageEntity) string {
	if text == "" {
		return ""
	}
	if len(entities) == 0 {
		return html.EscapeString(text)
	}
	u16 := utf16.Encode([]rune(text))
	n := len(u16)

	type tagEvent struct {
		pos      int
		isOpen   bool
		priority int
		tag      string
	}
	var events []tagEvent
	for idx, ent := range entities {
		start := int(ent.Offset)
		end := int(ent.Offset + ent.Length)
		if start < 0 {
			start = 0
		}
		if end > n {
			end = n
		}
		if start >= end {
			continue
		}
		var openTag, closeTag string
		switch ent.Type {
		case "bold":
			openTag, closeTag = "<b>", "</b>"
		case "italic":
			openTag, closeTag = "<i>", "</i>"
		case "underline":
			openTag, closeTag = "<u>", "</u>"
		case "strikethrough":
			openTag, closeTag = "<s>", "</s>"
		case "spoiler":
			openTag, closeTag = "<tg-spoiler>", "</tg-spoiler>"
		case "code":
			openTag, closeTag = "<code>", "</code>"
		case "pre":
			if ent.Language != "" {
				openTag = fmt.Sprintf(`<pre><code class="language-%s">`, html.EscapeString(ent.Language))
				closeTag = "</code></pre>"
			} else {
				openTag, closeTag = "<pre>", "</pre>"
			}
		case "text_link":
			openTag = fmt.Sprintf(`<a href="%s">`, html.EscapeString(ent.Url))
			closeTag = "</a>"
		case "text_mention":
			if ent.User != nil {
				openTag = fmt.Sprintf(`<a href="tg://user?id=%d">`, ent.User.Id)
				closeTag = "</a>"
			}
		case "blockquote":
			openTag, closeTag = "<blockquote>", "</blockquote>"
		case "expandable_blockquote":
			openTag, closeTag = "<blockquote expandable>", "</blockquote>"
		case "custom_emoji":
			if ent.CustomEmojiId != "" {
				openTag = fmt.Sprintf(`<tg-emoji emoji-id="%s">`, html.EscapeString(ent.CustomEmojiId))
				closeTag = "</tg-emoji>"
			}
		default:
			continue
		}
		if openTag == "" {
			continue
		}
		events = append(events,
			tagEvent{pos: start, isOpen: true, priority: idx, tag: openTag},
			tagEvent{pos: end, isOpen: false, priority: -idx, tag: closeTag},
		)
	}
	if len(events) == 0 {
		return html.EscapeString(text)
	}
	sort.SliceStable(events, func(i, j int) bool {
		if events[i].pos != events[j].pos {
			return events[i].pos < events[j].pos
		}
		if events[i].isOpen != events[j].isOpen {
			return !events[i].isOpen
		}
		return events[i].priority < events[j].priority
	})

	var out strings.Builder
	cursor := 0
	for _, ev := range events {
		if ev.pos > cursor {
			chunk := string(utf16.Decode(u16[cursor:ev.pos]))
			out.WriteString(html.EscapeString(chunk))
			cursor = ev.pos
		}
		out.WriteString(ev.tag)
	}
	if cursor < n {
		out.WriteString(html.EscapeString(string(utf16.Decode(u16[cursor:]))))
	}
	return out.String()
}

func FormattedInputText(msg *gotgbot.Message, fallback string) string {
	if msg != nil {
		if msg.Text != "" {
			if len(msg.Entities) > 0 {
				return strings.TrimSpace(EntitiesToHTML(msg.Text, msg.Entities))
			}
			return strings.TrimSpace(services.NormalizeTelegramText(msg.Text))
		}
		if msg.Caption != "" {
			if len(msg.CaptionEntities) > 0 {
				return strings.TrimSpace(EntitiesToHTML(msg.Caption, msg.CaptionEntities))
			}
			return strings.TrimSpace(services.NormalizeTelegramText(msg.Caption))
		}
	}
	return strings.TrimSpace(services.NormalizeTelegramText(fallback))
}

func PlainPreview(value string) string {
	return strings.TrimSpace(html.UnescapeString(reStripHTMLTags.ReplaceAllString(value, "")))
}

func ValidButtonText(value string) bool {
	n := len([]rune(strings.TrimSpace(value)))
	return n >= 1 && n <= 64
}

func NextAnimationMode(current string) string {
	order := []string{"message", "poster", "disabled"}
	for i, mode := range order {
		if current == mode {
			return order[(i+1)%len(order)]
		}
	}
	return "message"
}

func ForceJoinModeForChat(username string) string {
	if username != "" {
		return "normal"
	}
	return "join_request"
}

func SaveForceJoinChannelLabel(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database, channel, label string) {
	values := bson.M{
		"key":         "force_join_channel",
		"channel":     channel,
		"button_text": label,
	}
	if chat, err := services.GetChatByRef(ctx, bot, channel); err == nil && chat != nil {
		title := chat.Title
		if title == "" {
			title = strconv.FormatInt(chat.Id, 10)
		}
		values["channel_title"] = title
		values["chat_type"] = chat.Type
		values["mode"] = ForceJoinModeForChat(chat.Username)
		values["metadata_cached_at"] = time.Now().UTC()
		if chat.Username != "" {
			values["button_url"] = "https://t.me/" + chat.Username
		} else if inv, invErr := bot.CreateChatInviteLinkWithContext(ctx, chat.Id, &gotgbot.CreateChatInviteLinkOpts{
			CreatesJoinRequest: true,
		}); invErr == nil && inv != nil {
			values["button_url"] = inv.InviteLink
		}
	}
	res, _ := db.Collection("settings").UpdateOne(
		ctx,
		bson.M{"key": "force_join_channel", "channel": channel},
		bson.M{"$set": values},
	)
	if res == nil || res.MatchedCount == 0 {
		_, _ = db.Collection("settings").UpdateOne(
			ctx,
			bson.M{"key": "force_join_channel", "channel": channel},
			bson.M{"$set": values},
			options.UpdateOne().SetUpsert(true),
		)
	}
}

func PatchSetting(ctx context.Context, db *mongo.Database, key string, values, defaults bson.M) error {
	setDoc := bson.M{"key": key}
	for k, v := range values {
		setDoc[k] = v
	}
	update := bson.M{"$set": setDoc}
	insert := bson.M{}
	for key, value := range defaults {
		if _, exists := setDoc[key]; !exists {
			insert[key] = value
		}
	}
	if len(insert) > 0 {
		update["$setOnInsert"] = insert
	}
	_, err := db.Collection("settings").UpdateOne(
		ctx,
		bson.M{"key": key, "channel": bson.M{"$exists": false}},
		update,
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func TimeLabel(minutes int) string {
	if minutes >= 60 {
		return fmt.Sprintf("%dh", minutes/60)
	}
	return fmt.Sprintf("%dm", minutes)
}

func TimeWords(minutes int) string {
	if minutes >= 60 && minutes%60 == 0 {
		hours := minutes / 60
		if hours == 1 {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", hours)
	}
	return fmt.Sprintf("%d ᴍɪɴᴜᴛᴇs", minutes)
}

func CustomButtonSettingsRows(buttons []bson.M) [][]gotgbot.InlineKeyboardButton {
	var rows [][]gotgbot.InlineKeyboardButton
	for i, item := range buttons {
		if i >= 2 {
			break
		}
		label, _ := item["text"].(string)
		if label == "" {
			label = fmt.Sprintf("Button %d", i+1)
		}
		if r := []rune(label); len(r) > 64 {
			label = string(r[:64])
		}
		urlStr, _ := item["url"].(string)
		rows = append(rows, []gotgbot.InlineKeyboardButton{
			{Text: label, Url: urlStr},
			{Text: "✖", CallbackData: fmt.Sprintf("settings:custom_button_remove:%d", i)},
		})
	}
	return rows
}

func SettingsKB(rows [][]kbButton) *gotgbot.InlineKeyboardMarkup {
	out := make([][]gotgbot.InlineKeyboardButton, 0, len(rows))
	for _, r := range rows {
		row := make([]gotgbot.InlineKeyboardButton, 0, len(r))
		for _, btn := range r {
			txt := btn.Label
			if !strings.HasPrefix(btn.Data, "settings:forcejoin_channel:") &&
				!strings.HasPrefix(btn.Data, "settings:forcejoin_other_item:") {
				if txt == "BACK" {
					txt = "❮❮ BACK"
				}
				if txt == "ADD" || strings.HasPrefix(txt, "ADD ") {
					txt = "✚ " + txt
				}
				txt = UnicodeButtons(txt)
			}
			row = append(row, gotgbot.InlineKeyboardButton{Text: txt, CallbackData: btn.Data})
		}
		out = append(out, row)
	}
	return &gotgbot.InlineKeyboardMarkup{InlineKeyboard: out}
}

func FormatSettingsPage(text string) string {
	raw := strings.ReplaceAll(text, "\u0332", "")
	lines := strings.Split(raw, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	if len(lines) == 0 {
		return ""
	}
	heading := strings.TrimSpace(lines[0])
	lines = lines[1:]
	heading = reHeadingTags.ReplaceAllString(heading, "")
	heading = strings.TrimSpace(strings.ReplaceAll(heading, "_", ""))
	heading = strings.Join(strings.Fields(heading), " ")
	if !strings.ContainsAny(heading, "<&") {
		heading = strings.ToUpper(heading)
	}
	for len(lines) > 0 && (strings.TrimSpace(lines[0]) == "" || reDividerOnlyLine.MatchString(lines[0])) {
		lines = lines[1:]
	}
	body := strings.TrimRight(strings.Join(lines, "\n"), " \t\r\n")
	title := fmt.Sprintf("<b><u>%s</u></b>", heading)
	if body != "" && !strings.Contains(body, "<i>") && !strings.Contains(body, "</i>") {
		body = "<i>" + body + "</i>"
	}
	if body != "" {
		return title + "\n\n" + body
	}
	return title
}

func FormatInputPrompt(prompt string) string {
	text := prompt
	if strings.Contains(text, "<") && strings.Contains(text, ">") {
		lower := strings.ToLower(text)
		if strings.Contains(lower, "<i>") && strings.Contains(lower, "</i>") {
			return text
		}
		return "<i>" + text + "</i>"
	}
	text = html.EscapeString(text)
	text = reTemplateVarToken.ReplaceAllString(text, "<code>{$1}</code>")
	return "<i>" + text + "</i>"
}

func TrackTemporaryPrompt(store *fsm.MemoryStorage, chatID, userID int64, msg *gotgbot.Message) {
	if store == nil || msg == nil {
		return
	}
	data := store.GetData(chatID, userID)
	ids, _ := data["temporary_prompt_ids"].([]trackedPromptRef)
	next := append([]trackedPromptRef(nil), ids...)
	next = append(next, trackedPromptRef{ChatID: msg.Chat.Id, MessageID: msg.MessageId})
	store.UpdateData(chatID, userID, map[string]any{"temporary_prompt_ids": next})
}

func TrackedAnswer(b *gotgbot.Bot, store *fsm.MemoryStorage, chatID, userID int64, text string, parseMode string, markup gotgbot.ReplyMarkup) *gotgbot.Message {
	if parseMode == "" {
		text = FormatInputPrompt(text)
		parseMode = "HTML"
	}
	opts := &gotgbot.SendMessageOpts{
		ParseMode:          parseMode,
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	}
	if markup != nil {
		opts.ReplyMarkup = markup
	}
	sent, err := b.SendMessage(chatID, text, opts)
	if err != nil || sent == nil {
		return nil
	}
	TrackTemporaryPrompt(store, chatID, userID, sent)
	return sent
}

func ShowInputPrompt(b *gotgbot.Bot, q *gotgbot.CallbackQuery, store *fsm.MemoryStorage, field, prompt, backAction string, extra map[string]any) {
	if q == nil || q.Message == nil {
		return
	}
	msg := MaybeInaccessibleToMessage(q.Message)
	if msg == nil {
		return
	}
	sent, err := b.SendMessage(msg.Chat.Id, FormatInputPrompt(prompt), &gotgbot.SendMessageOpts{
		ParseMode:          "HTML",
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	})
	if err != nil || sent == nil {
		return
	}
	TrackTemporaryPrompt(store, msg.Chat.Id, q.From.Id, sent)
	store.SetState(msg.Chat.Id, q.From.Id, StateSettingWaiting)
	patch := map[string]any{
		"field":                   field,
		"input_prompt_chat_id":    sent.Chat.Id,
		"input_prompt_message_id": sent.MessageId,
		"input_back_action":       backAction,
	}
	for k, v := range extra {
		patch[k] = v
	}
	store.UpdateData(msg.Chat.Id, q.From.Id, patch)
}

func ClearStatePreservingPrompts(store *fsm.MemoryStorage, chatID, userID int64) {
	data := store.GetData(chatID, userID)
	ids, _ := data["temporary_prompt_ids"].([]trackedPromptRef)
	copied := append([]trackedPromptRef(nil), ids...)
	store.Clear(chatID, userID)
	if len(copied) > 0 {
		store.UpdateData(chatID, userID, map[string]any{"temporary_prompt_ids": copied})
	}
}

func RemoveTemporaryPrompts(b *gotgbot.Bot, data map[string]any) {
	refs, _ := data["temporary_prompt_ids"].([]trackedPromptRef)
	all := append([]trackedPromptRef(nil), refs...)
	if cid, ok1 := database.ToInt64(data["input_prompt_chat_id"]); ok1 && cid != 0 {
		if mid, ok2 := database.ToInt64(data["input_prompt_message_id"]); ok2 && mid > 0 {
			all = append(all, trackedPromptRef{ChatID: cid, MessageID: mid})
		}
	}
	seen := make(map[trackedPromptRef]struct{}, len(all))
	for _, ref := range all {
		if ref.ChatID == 0 || ref.MessageID <= 0 {
			continue
		}
		if _, dup := seen[ref]; dup {
			continue
		}
		seen[ref] = struct{}{}
		safeDeleteMessage(b, ref.ChatID, ref.MessageID)
	}
}

func RemoveInputPrompt(b *gotgbot.Bot, data map[string]any) {
	if cid, ok1 := database.ToInt64(data["input_prompt_chat_id"]); ok1 && cid != 0 {
		if mid, ok2 := database.ToInt64(data["input_prompt_message_id"]); ok2 && mid > 0 {
			safeDeleteMessage(b, cid, mid)
		}
	}
}

func EditSettingsPage(b *gotgbot.Bot, q *gotgbot.CallbackQuery, text string, keyboard *gotgbot.InlineKeyboardMarkup) *gotgbot.Message {
	if q == nil || q.Message == nil {
		return nil
	}
	msg := MaybeInaccessibleToMessage(q.Message)
	if msg == nil {
		return nil
	}
	formatted := FormatSettingsPage(text)
	opts := &gotgbot.EditMessageTextOpts{
		ChatId:             msg.Chat.Id,
		MessageId:          msg.MessageId,
		ParseMode:          "HTML",
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	}
	if keyboard != nil {
		opts.ReplyMarkup = *keyboard
	}
	_, _, err := editMessageText(b, formatted, opts)
	if err == nil {
		return msg
	}
	if services.IsTelegramBadRequest(err) && strings.Contains(strings.ToLower(err.Error()), "message is not modified") {
		return msg
	}
	sendOpts := &gotgbot.SendMessageOpts{
		ParseMode:          "HTML",
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	}
	if keyboard != nil {
		sendOpts.ReplyMarkup = keyboard
	}
	replacement, sendErr := b.SendMessage(msg.Chat.Id, formatted, sendOpts)
	if sendErr != nil || replacement == nil {
		return msg
	}
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	return replacement
}

func RefreshSettingsPanel(b *gotgbot.Bot, chatID, messageID int64, text string, keyboard *gotgbot.InlineKeyboardMarkup) int64 {
	if chatID == 0 || messageID <= 0 {
		return 0
	}
	pageText := FormatSettingsPage(text)
	opts := &gotgbot.EditMessageTextOpts{
		ChatId:             chatID,
		MessageId:          messageID,
		ParseMode:          "HTML",
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	}
	if keyboard != nil {
		opts.ReplyMarkup = *keyboard
	}
	_, _, err := editMessageText(b, pageText, opts)
	if err == nil || (services.IsTelegramBadRequest(err) && strings.Contains(strings.ToLower(err.Error()), "message is not modified")) {
		return messageID
	}
	sendOpts := &gotgbot.SendMessageOpts{
		ParseMode:          "HTML",
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	}
	if keyboard != nil {
		sendOpts.ReplyMarkup = keyboard
	}
	rep, sendErr := b.SendMessage(chatID, pageText, sendOpts)
	if sendErr != nil || rep == nil {
		return 0
	}
	safeDeleteMessage(b, chatID, messageID)
	return rep.MessageId
}

func RefreshAnimationPanel(ctx context.Context, b *gotgbot.Bot, chatID, messageID int64, db *mongo.Database) int64 {
	if chatID == 0 || messageID <= 0 {
		return 0
	}
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "animation"}).Decode(&cfg)
	text, markup := BuildAnimationPage(cfg)
	return RefreshSettingsPanel(b, chatID, messageID, text, markup)
}

func RefreshMediaParentPanel(ctx context.Context, b *gotgbot.Bot, chatID, messageID int64, kind string, db *mongo.Database, settings *config.Settings) {
	if chatID == 0 || messageID <= 0 {
		return
	}
	var text string
	var markup *gotgbot.InlineKeyboardMarkup
	switch kind {
	case "forcejoin_media":
		var cfg bson.M
		_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "force_join"}).Decode(&cfg)
		items := ForceJoinMediaItems(cfg)
		var rows [][]kbButton
		for start := 0; start < len(items); start += 2 {
			var row []kbButton
			for i := start; i < start+2 && i < len(items); i++ {
				row = append(row, kbButton{fmt.Sprintf("MEDIA %d", i+1), fmt.Sprintf("settings:forcejoin_media_item:%d", i)})
			}
			rows = append(rows, row)
		}
		if len(items) < 10 {
			rows = append(rows, []kbButton{{"✚ ADD", "settings:forcejoin_media_add"}})
		}
		rows = append(rows, []kbButton{{"❮❮ BACK", "settings:forcejoin"}})
		text = "FORCE SUB MEDIA\n\nAdd or remove the image/GIF shown with the Force Sub message."
		markup = SettingsKB(rows)
	case "forcejoin":
		text, markup = BuildForceJoinPage(ctx, db, settings)
	case "start":
		var cfg bson.M
		_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "start_message"}).Decode(&cfg)
		text = "MEDIA\n\nInclude an image or GIF with your start message."
		row := []kbButton{{"✚ ADD", "settings:start_poster_add"}}
		if hasMediaPoster(cfg) {
			row = append(row, kbButton{"REMOVE", "settings:start_poster_remove"})
		}
		markup = SettingsKB([][]kbButton{row, {{"❮❮ BACK", "settings:start"}}})
	case "invalid_media":
		var cfg bson.M
		_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "invalid_post"}).Decode(&cfg)
		text = "MEDIA\n\n<i>Include an image or GIF with your Invalid Message.</i>"
		row := []kbButton{{"✚ ADD", "settings:poster_add"}}
		if hasMediaPoster(cfg) {
			row = append(row, kbButton{"REMOVE", "settings:poster_remove"})
		}
		markup = SettingsKB([][]kbButton{row, {{"❮❮ BACK", "settings:invalid"}}})
	default:
		var cfg bson.M
		_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "invalid_post"}).Decode(&cfg)
		capText, _ := cfg["text"].(string)
		capStatus := "Added ✅"
		if capText == "" || capText == DefaultInvalid {
			capStatus = "Default ✨"
		}
		mediaStatus := "None ❌"
		if hasMediaPoster(cfg) {
			mediaStatus = "Added ✅"
		}
		aboutStatus := "Disabled ❌"
		if en, _ := cfg["about_enabled"].(bool); en {
			aboutStatus = "Enabled ✅"
		}
		text = fmt.Sprintf("INVALID MESSAGE\n\n<i>Customize your bot's Invalid Message using the following options.</i>\n\n<i>Caption: %s\nMedia: %s\nAbout: %s</i>", capStatus, mediaStatus, aboutStatus)
		markup = SettingsKB([][]kbButton{
			{{"CAPTION", "settings:invalid_text"}, {"MEDIA", "settings:invalid_poster"}},
			{{"BUTTONS", "settings:invalid_button"}, {"ABOUT", "settings:invalid_about_toggle"}},
			{{"❮❮ BACK", "settings:home"}},
		})
	}
	RefreshSettingsPanel(b, chatID, messageID, text, markup)
}

func FinishInputPanel(b *gotgbot.Bot, msg *gotgbot.Message, store *fsm.MemoryStorage, title string) {
	if msg == nil || msg.From == nil {
		return
	}
	data := store.GetData(msg.Chat.Id, msg.From.Id)
	RemoveInputPrompt(b, data)
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	TrackedAnswer(b, store, msg.Chat.Id, msg.From.Id, fmt.Sprintf("<i>✨ %s saved successfully.</i>", html.EscapeString(title)), "HTML", nil)
}

func hasMediaPoster(cfg bson.M) bool {
	if cfg == nil {
		return false
	}
	if s, _ := cfg["poster_file_id"].(string); s != "" {
		return true
	}
	if s, _ := cfg["poster_photo_id"].(string); s != "" {
		return true
	}
	return false
}

func dismissReplyKeyboard(b *gotgbot.Bot, chatID int64) {
	if chatID == 0 {
		return
	}
	m, err := b.SendMessage(chatID, " ", &gotgbot.SendMessageOpts{
		ReplyMarkup: gotgbot.ReplyKeyboardRemove{RemoveKeyboard: true},
	})
	if err == nil && m != nil {
		safeDeleteMessage(b, chatID, m.MessageId)
	}
}

func forceJoinChatPickerKeyboard() *gotgbot.ReplyKeyboardMarkup {
	adminRights := &gotgbot.ChatAdministratorRights{CanManageChat: true}
	return &gotgbot.ReplyKeyboardMarkup{
		Keyboard: [][]gotgbot.KeyboardButton{
			{
				{
					Text: "ᴄʜᴀɴɴᴇʟ",
					RequestChat: &gotgbot.KeyboardButtonRequestChat{
						RequestId:               5102,
						ChatIsChannel:           true,
						UserAdministratorRights: adminRights,
						RequestTitle:            true,
						RequestUsername:         true,
					},
				},
				{
					Text: "ɢʀᴏᴜᴘ",
					RequestChat: &gotgbot.KeyboardButtonRequestChat{
						RequestId:               5101,
						ChatIsChannel:           false,
						UserAdministratorRights: adminRights,
						RequestTitle:            true,
						RequestUsername:         true,
					},
				},
			},
			{{Text: "ᴏᴛʜᴇʀ ʟɪɴᴋꜱ"}},
		},
		ResizeKeyboard:  true,
		OneTimeKeyboard: true,
	}
}

func RefreshButtonPanel(ctx context.Context, b *gotgbot.Bot, chatID, messageID int64, db *mongo.Database, kind string) {
	if chatID == 0 || messageID <= 0 {
		return
	}
	isStart := kind == "start"
	key := "invalid_post"
	if isStart {
		key = "start_message"
	}
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": key}).Decode(&cfg)
	st := func(idx int) string {
		en := false
		if v, ok := cfg[fmt.Sprintf("button%d_enabled", idx)].(bool); ok {
			en = v
		} else if idx == 1 {
			if isStart {
				en, _ = cfg["button_enabled"].(bool)
			} else {
				bt, _ := cfg["button_text"].(string)
				bu, _ := cfg["button_url"].(string)
				en = bt != "" && bu != ""
			}
		}
		if en {
			return "ON ✅"
		}
		return "OFF ❌"
	}
	s1, s2, s3, s4 := st(1), st(2), st(3), st(4)
	title := "INVALID MESSAGE BUTTONS"
	desc := "Customize buttons shown with your Invalid Message."
	back := "settings:invalid"
	prefix := "invalid"
	if isStart {
		title = "START BUTTONS"
		desc = "Customize buttons shown with your start message."
		back = "settings:start"
		prefix = "start"
	}
	pageText := FormatSettingsPage(fmt.Sprintf("%s\n%s\n\nButton 1: %s\nButton 2: %s\nButton 3: %s\nButton 4: %s", title, desc, s1, s2, s3, s4))
	keyboard := SettingsKB([][]kbButton{
		{{"1 " + s1, fmt.Sprintf("settings:%s_button_toggle:1", prefix)}, {"2 " + s2, fmt.Sprintf("settings:%s_button_toggle:2", prefix)}},
		{{"3 " + s3, fmt.Sprintf("settings:%s_button_toggle:3", prefix)}, {"4 " + s4, fmt.Sprintf("settings:%s_button_toggle:4", prefix)}},
		{{"❮❮ BACK", back}},
	})
	_, _, _ = editMessageText(b, pageText, &gotgbot.EditMessageTextOpts{
		ChatId:             chatID,
		MessageId:          messageID,
		ParseMode:          "HTML",
		ReplyMarkup:        *keyboard,
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	})
}

func RefreshAutoButtonPanel(ctx context.Context, b *gotgbot.Bot, chatID, messageID int64, db *mongo.Database) {
	if chatID == 0 || messageID <= 0 {
		return
	}
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "auto_delete"}).Decode(&cfg)
	s1 := "OFF ❌"
	if en, _ := cfg["button1_enabled"].(bool); en {
		s1 = "ON ✅"
	}
	s2 := "OFF ❌"
	if en, _ := cfg["button2_enabled"].(bool); en {
		s2 = "ON ✅"
	}
	pageText := FormatSettingsPage(fmt.Sprintf("AUTO DELETE MESSAGE BUTTONS\nCustomize the two buttons shown with the auto-delete notice.\n\nButton 1: %s\nButton 2: %s", s1, s2))
	keyboard := SettingsKB([][]kbButton{
		{{"1 " + s1, "settings:auto_button_toggle:1"}, {"2 " + s2, "settings:auto_button_toggle:2"}},
		{{"❮❮ BACK", "settings:auto_message"}},
	})
	_, _, _ = editMessageText(b, pageText, &gotgbot.EditMessageTextOpts{
		ChatId:             chatID,
		MessageId:          messageID,
		ParseMode:          "HTML",
		ReplyMarkup:        *keyboard,
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	})
}
