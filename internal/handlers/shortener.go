package handlers

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"net/url"
	"regexp"
	"strings"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const StateShortenerWaitingURL = "ShortenerState:waiting_for_url"

var reHTTPURL = regexp.MustCompile(`https?://[^\s<>]+`)

func ExtractShortenerTarget(source string) string {
	var target string
	if m := reHTTPURL.FindString(source); m != "" {
		target = strings.TrimRight(m, ").,;]")
	} else {
		candidate := strings.TrimRight(strings.TrimSpace(source), ").,;]")
		if candidate == "" || strings.HasPrefix(candidate, "/") {
			return ""
		}
		if strings.Contains(candidate, "://") {
			target = candidate
		} else {
			target = "https://" + candidate
		}
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme == "http" || scheme == "https") && parsed.Host != "" {
		return target
	}
	return ""
}

func shortenAndReply(b *gotgbot.Bot, msg *gotgbot.Message, settings *config.Settings, db *database.Database, target string) {
	if msg == nil || msg.From == nil {
		return
	}
	bg := context.Background()
	if isMod, _ := services.IsOwnerOrModerator(bg, db.DB, msg.From.Id, settings); !isMod {
		return
	}
	var cfg bson.M
	if err := db.DB.Collection("settings").FindOne(bg, bson.M{"key": "shortener", "enabled": true}).Decode(&cfg); err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>The link shortener is not configured. Open /settings → Link Shortener → ADD.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		_, _ = b.DeleteMessage(msg.Chat.Id, msg.MessageId, nil)
		return
	}
	baseURL, _ := cfg["url"].(string)
	token, _ := cfg["token"].(string)
	result, err := services.ShortenURL(bg, baseURL, token, target)
	if err != nil {
		slog.Warn("Shortener request failed", "err", err)
		detail := html.EscapeString(err.Error())
		_, _ = b.SendMessage(msg.Chat.Id, fmt.Sprintf("<i>Could not shorten this URL. <code>%s</code></i>", detail), &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return
	}
	kb := &gotgbot.InlineKeyboardMarkup{
		InlineKeyboard: [][]gotgbot.InlineKeyboardButton{{
			{Text: "ᴄᴏᴘʏ", CopyText: &gotgbot.CopyTextButton{Text: result}},
		}},
	}
	_, _ = b.SendMessage(msg.Chat.Id, result, &gotgbot.SendMessageOpts{
		ReplyMarkup:        kb,
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	})
}

func HandleShortenerCommand(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if isMod, _ := services.IsOwnerOrModerator(bg, db.DB, msg.From.Id, settings); !isMod {
		return nil
	}
	var cfg bson.M
	if err := db.DB.Collection("settings").FindOne(bg, bson.M{"key": "shortener", "enabled": true}).Decode(&cfg); err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>The link shortener is not configured. Open /settings → Link Shortener → ADD.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}

	source := ""
	if parts := strings.SplitN(strings.TrimSpace(msg.Text), " ", 2); len(parts) > 1 {
		source = strings.TrimSpace(parts[1])
	}
	if source == "" && msg.ReplyToMessage != nil {
		source = msg.ReplyToMessage.Text
		if source == "" {
			source = msg.ReplyToMessage.Caption
		}
	}
	target := ""
	if source != "" {
		target = ExtractShortenerTarget(source)
	}
	if target != "" {
		store.Clear(msg.Chat.Id, msg.From.Id)
		shortenAndReply(b, msg, settings, db, target)
		_, _ = b.DeleteMessage(msg.Chat.Id, msg.MessageId, nil)
		return nil
	}

	store.SetState(msg.Chat.Id, msg.From.Id, StateShortenerWaitingURL)
	_, _ = b.SendMessage(msg.Chat.Id, "<i>Send the URL you want to shorten, or use /cancel to stop.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	_, _ = b.DeleteMessage(msg.Chat.Id, msg.MessageId, nil)
	return nil
}

func HandleShortenerCancel(b *gotgbot.Bot, ctx *ext.Context, store *fsm.MemoryStorage) bool {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return false
	}
	if store.GetState(msg.Chat.Id, msg.From.Id) != StateShortenerWaitingURL {
		return false
	}
	store.Clear(msg.Chat.Id, msg.From.Id)
	_, _ = b.SendMessage(msg.Chat.Id, "<i>URL shortening cancelled.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	_, _ = b.DeleteMessage(msg.Chat.Id, msg.MessageId, nil)
	return true
}

func HandleShortenerURLInput(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) bool {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return false
	}
	if store.GetState(msg.Chat.Id, msg.From.Id) != StateShortenerWaitingURL {
		return false
	}
	if strings.HasPrefix(msg.Text, "/") {
		store.Clear(msg.Chat.Id, msg.From.Id)
		return false
	}
	bg := context.Background()
	if isMod, _ := services.IsOwnerOrModerator(bg, db.DB, msg.From.Id, settings); !isMod {
		store.Clear(msg.Chat.Id, msg.From.Id)
		return true
	}
	source := msg.Text
	if source == "" {
		source = msg.Caption
	}
	target := ExtractShortenerTarget(source)
	if target == "" {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Please send a valid URL, such as https://example.com, or use /cancel.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return true
	}
	store.Clear(msg.Chat.Id, msg.From.Id)
	shortenAndReply(b, msg, settings, db, target)
	return true
}
