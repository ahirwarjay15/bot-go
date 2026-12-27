package handlers

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"strings"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const DefaultInvalid = "<b><i>🚫 Do Not Send Unnecessary Messages to the Bot!</i></b>"

func userMentionHTML(user *gotgbot.User) string {
	name := strings.TrimSpace(strings.TrimSpace(user.FirstName) + " " + strings.TrimSpace(user.LastName))
	if name == "" {
		name = "there"
	}
	return fmt.Sprintf(`<a href="tg://user?id=%d">%s</a>`, user.Id, html.EscapeString(name))
}

func invalidUserMentionHTML(user *gotgbot.User) string {
	name := user.FirstName
	if name == "" {
		name = "there"
	}
	return fmt.Sprintf(`<a href="tg://user?id=%d">%s</a>`, user.Id, html.EscapeString(name))
}

func renderCommonVariables(raw string, user *gotgbot.User, bot *gotgbot.User, mention string) string {
	text := raw
	var username, botName string
	if bot != nil {
		username = bot.Username
		if bot.LastName != "" {
			botName = strings.TrimSpace(bot.FirstName + " " + bot.LastName)
		} else {
			botName = bot.FirstName
		}
	}
	if botName == "" {
		botName = "Bot"
	}
	botNameEsc := html.EscapeString(botName)
	botMention := botNameEsc
	if username != "" {
		botMention = fmt.Sprintf(`<a href="https://t.me/%s">%s</a>`, html.EscapeString(username), botNameEsc)
	}
	firstEsc, lastEsc := "", ""
	if user != nil {
		firstEsc = html.EscapeString(user.FirstName)
		lastEsc = html.EscapeString(user.LastName)
	}
	replacements := [][2]string{
		{"{bot_mention}", botMention},
		{"{bot_name}", botNameEsc},
		{"{bot}", botMention},
		{"{user_mention}", mention},
		{"{user}", mention},
		{"{first_name}", firstEsc},
		{"{last_name}", lastEsc},
		{"{owner}", `<a href="https://t.me/lexxiowner">Lexi</a>`},
		{"{anime}", `<a href="https://t.me/lexianime">Lexi Anime</a>`},
		{"{hindi_anime}", `<a href="https://t.me/lexianimehindi">Lexi Anime Hindi</a>`},
		{"{mention}", mention},
	}
	for _, pair := range replacements {
		text = strings.ReplaceAll(text, pair[0], pair[1])
	}
	return text
}

func RenderCommonVariables(raw string, user *gotgbot.User, bot *gotgbot.User) string {
	mention := ""
	if user != nil {
		mention = userMentionHTML(user)
	}
	return renderCommonVariables(raw, user, bot, mention)
}

func renderInvalidText(raw string, user *gotgbot.User, bot *gotgbot.User) string {
	if raw == "" {
		raw = DefaultInvalid
	}
	mention := ""
	if user != nil {
		mention = invalidUserMentionHTML(user)
	}
	return renderCommonVariables(raw, user, bot, mention)
}

func aboutBackMarkup(callbackData string) *gotgbot.InlineKeyboardMarkup {
	return &gotgbot.InlineKeyboardMarkup{
		InlineKeyboard: [][]gotgbot.InlineKeyboardButton{
			{{Text: "❮❮ ʙᴀᴄᴋ", CallbackData: callbackData}},
		},
	}
}

func invalidMarkup(cfg bson.M) *gotgbot.InlineKeyboardMarkup {
	var rows [][]gotgbot.InlineKeyboardButton
	for _, pair := range [][2]int{{1, 2}, {3, 4}} {
		var row []gotgbot.InlineKeyboardButton
		for _, idx := range pair {
			textKey := fmt.Sprintf("button%d_text", idx)
			urlKey := fmt.Sprintf("button%d_url", idx)
			enKey := fmt.Sprintf("button%d_enabled", idx)

			text, _ := cfg[textKey].(string)
			if text == "" && idx == 1 {
				text, _ = cfg["button_text"].(string)
			}
			urlStr, _ := cfg[urlKey].(string)
			if urlStr == "" && idx == 1 {
				urlStr, _ = cfg["button_url"].(string)
			}
			enabled := false
			if v, ok := cfg[enKey].(bool); ok {
				enabled = v
			} else if idx == 1 {
				enabled = text != "" && urlStr != ""
			}
			if enabled && text != "" && urlStr != "" {
				row = append(row, gotgbot.InlineKeyboardButton{Text: text, Url: urlStr})
			}
		}
		if len(row) > 0 {
			rows = append(rows, row)
		}
	}
	if aboutEnabled, _ := cfg["about_enabled"].(bool); aboutEnabled {
		rows = append(rows, []gotgbot.InlineKeyboardButton{{Text: "ᴀʙᴏᴜᴛ", CallbackData: "invalid:about"}})
	}
	if len(rows) == 0 {
		return nil
	}
	return &gotgbot.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func editAboutPost(b *gotgbot.Bot, msg *gotgbot.Message, text string, markup *gotgbot.InlineKeyboardMarkup) {
	if msg.Animation != nil || len(msg.Photo) > 0 || msg.Document != nil {
		opts := &gotgbot.EditMessageCaptionOpts{
			ChatId:    msg.Chat.Id,
			MessageId: msg.MessageId,
			Caption:   text,
			ParseMode: "HTML",
		}
		if markup != nil {
			opts.ReplyMarkup = *markup
		}
		if _, _, err := b.EditMessageCaption(opts); err != nil {
			slog.Error("Could not edit existing invalid/About post caption", "err", err)
		}
		return
	}
	opts := &gotgbot.EditMessageTextOpts{
		ChatId:             msg.Chat.Id,
		MessageId:          msg.MessageId,
		ParseMode:          "HTML",
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	}
	if markup != nil {
		opts.ReplyMarkup = *markup
	}
	if _, _, err := editMessageText(b, text, opts); err != nil {
		slog.Error("Could not edit existing invalid/About post text", "err", err)
	}
}

func CancelFallback(b *gotgbot.Bot, ctx *ext.Context) error {
	if ctx.EffectiveMessage != nil {
		_, err := b.SendMessage(ctx.EffectiveMessage.Chat.Id, "There is no active operation to cancel.", nil)
		return err
	}
	return nil
}

func HandleInvalidPost(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, allowSlash bool) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	if !allowSlash && strings.HasPrefix(msg.Text, "/") {
		return nil
	}
	bg := context.Background()
	repo := database.NewFileRepository(db.DB)
	ok, err := repo.SaveUser(bg, msg.From)
	if err != nil || !ok {
		return nil
	}
	if services.IsOwner(msg.From.Id, settings) {
		return nil
	}

	var cfg bson.M
	err = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "invalid_post"}).Decode(&cfg)
	if err == mongo.ErrNoDocuments {
		return nil
	}
	if err != nil {
		slog.Error("Invalid-post settings lookup failed", "err", err)
		return nil
	}
	if enabled, _ := cfg["enabled"].(bool); !enabled {
		return nil
	}

	me, _ := services.GetBotIdentity(b)
	rawText, _ := cfg["text"].(string)
	text := renderInvalidText(rawText, msg.From, me)
	markup := invalidMarkup(cfg)

	var sendErr error
	if fileID, _ := cfg["poster_file_id"].(string); fileID != "" {
		opts := &gotgbot.SendAnimationOpts{Caption: text, ParseMode: "HTML"}
		if markup != nil {
			opts.ReplyMarkup = markup
		}
		_, sendErr = b.SendAnimationWithContext(services.CustomContent(bg), msg.Chat.Id, gotgbot.InputFileByID(fileID), opts)
	} else if photoID, _ := cfg["poster_photo_id"].(string); photoID != "" {
		opts := &gotgbot.SendPhotoOpts{Caption: text, ParseMode: "HTML"}
		if markup != nil {
			opts.ReplyMarkup = markup
		}
		_, sendErr = b.SendPhotoWithContext(services.CustomContent(bg), msg.Chat.Id, gotgbot.InputFileByID(photoID), opts)
	} else {
		opts := &gotgbot.SendMessageOpts{
			ParseMode:          "HTML",
			LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
		}
		if markup != nil {
			opts.ReplyMarkup = markup
		}
		_, sendErr = b.SendMessageWithContext(services.CustomContent(bg), msg.Chat.Id, text, opts)
	}

	if sendErr != nil {
		slog.Warn("Invalid-post poster send failed; retrying as text", "err", sendErr)
		opts := &gotgbot.SendMessageOpts{
			ParseMode:          "HTML",
			LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
		}
		if markup != nil {
			opts.ReplyMarkup = markup
		}
		_, _ = b.SendMessageWithContext(services.CustomContent(bg), msg.Chat.Id, text, opts)
	}
	return nil
}

func HandleInvalidAbout(b *gotgbot.Bot, ctx *ext.Context, db *database.Database) error {
	q := ctx.CallbackQuery
	if q == nil {
		return nil
	}
	_, _ = q.Answer(b, nil)
	if q.Message == nil || services.IsBanned(q.From.Id) {
		return nil
	}
	msg := MaybeInaccessibleToMessage(q.Message)
	if msg == nil {
		return nil
	}
	var cfg bson.M
	_ = db.DB.Collection("settings").FindOne(context.Background(), bson.M{"key": "invalid_post"}).Decode(&cfg)
	if aboutEnabled, _ := cfg["about_enabled"].(bool); !aboutEnabled {
		return nil
	}
	me, _ := services.GetBotIdentity(b)
	rendered := renderInvalidText(DefaultAbout, &q.From, me)
	editAboutPost(b, msg, rendered, aboutBackMarkup("invalid:about_back"))
	return nil
}

func HandleInvalidAboutBack(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	q := ctx.CallbackQuery
	if q == nil {
		return nil
	}
	_, _ = q.Answer(b, nil)
	if q.Message == nil || services.IsBanned(q.From.Id) {
		return nil
	}
	msg := MaybeInaccessibleToMessage(q.Message)
	if msg == nil {
		return nil
	}
	bg := context.Background()
	if services.IsOwner(q.From.Id, settings) {
		return nil
	}
	var cfg bson.M
	if err := db.DB.Collection("settings").FindOne(bg, bson.M{"key": "invalid_post", "enabled": true}).Decode(&cfg); err != nil {
		return nil
	}
	me, _ := services.GetBotIdentity(b)
	rawText, _ := cfg["text"].(string)
	editAboutPost(b, msg, renderInvalidText(rawText, &q.From, me), invalidMarkup(cfg))
	return nil
}
