package services

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

// NoPreviewBotClient wraps gotgbot.BaseBotClient to enforce link_preview_options.is_disabled=true
// globally on sendMessage and editMessageText (mirroring aiogram DefaultBotProperties).
type NoPreviewBotClient struct {
	*gotgbot.BaseBotClient
	flood        floodGate
	lifetime     context.Context
	OnPollResult func(bool)
}

func NewNoPreviewBotClient() *NoPreviewBotClient {
	// Keep Telegram API traffic on HTTP/1.1. The default Go transport may
	// negotiate HTTP/2; long-poll getUpdates requests have been resetting or
	// hanging on that connection path in the Render runtime.
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   12, // 10 broadcast recipients plus polling and interactive traffic.
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &NoPreviewBotClient{
		flood: floodGate{
			outgoing:    deadlineGate{scope: "outgoing"},
			pollingGate: deadlineGate{scope: "polling"},
		},
		BaseBotClient: &gotgbot.BaseBotClient{
			Client: http.Client{Transport: transport},
		},
	}
}

func (c *NoPreviewBotClient) RequestWithContext(
	ctx context.Context,
	token string,
	method string,
	params map[string]any,
	opts *gotgbot.RequestOpts,
) (json.RawMessage, error) {
	if method == "sendMessage" || method == "editMessageText" ||
		method == "sendPhoto" || method == "sendAnimation" || method == "sendDocument" ||
		method == "sendVideo" || method == "sendAudio" || method == "sendVoice" ||
		method == "editMessageCaption" {
		copied := make(map[string]any, len(params)+2)
		for k, v := range params {
			copied[k] = v
		}
		if ctx.Value(preserveFormat{}) == nil {
			applyDefaultItalicToPlainText(copied)
		}
		if method == "sendMessage" || method == "editMessageText" {
			if _, exists := copied["link_preview_options"]; !exists {
				copied["link_preview_options"] = `{"is_disabled":true}`
			}
		}
		params = copied
	}
	if c.lifetime != nil {
		if c.lifetime.Err() != nil {
			return nil, context.Canceled
		}
		if ctx == context.Background() {
			ctx = c.lifetime
		} else {
			req, cancel := context.WithCancel(ctx)
			defer cancel()
			stop := context.AfterFunc(c.lifetime, cancel)
			defer stop()
			ctx = req
		}
	}
	gate := &c.flood.outgoing
	if method == "getUpdates" {
		gate = &c.flood.pollingGate
	}
	return gate.do(ctx, func() (json.RawMessage, error) {
		result, err := c.BaseBotClient.RequestWithContext(ctx, token, method, params, opts)
		if method == "getUpdates" && c.OnPollResult != nil {
			if _, limited := RetryAfterSeconds(err); !limited {
				c.OnPollResult(err == nil)
			}
		}
		if err != nil && token != "" && strings.Contains(err.Error(), token) {
			return result, redactedError{err, strings.ReplaceAll(err.Error(), token, "[redacted]")}
		}
		return result, err
	})
}

type redactedError struct {
	cause   error
	message string
}

func (e redactedError) Error() string { return e.message }
func (e redactedError) Unwrap() error { return e.cause }

var telegramFormattingTags = []string{
	"<b", "</b", "<strong", "</strong", "<i", "</i", "<em", "</em",
	"<u", "</u", "<ins", "</ins", "<s", "</s", "<strike", "</strike",
	"<del", "</del", "<code", "</code", "<pre", "</pre", "<a ", "</a",
	"<blockquote", "</blockquote", "<tg-spoiler", "</tg-spoiler", "<span", "</span",
}

// applyDefaultItalicToPlainText italicizes only unformatted outgoing text.
// Existing HTML/Markdown formatting and explicit Telegram entities are preserved.
func applyDefaultItalicToPlainText(params map[string]any) {
	field := "text"
	entityField := "entities"
	value, ok := params[field].(string)
	if !ok {
		field = "caption"
		entityField = "caption_entities"
		value, ok = params[field].(string)
	}
	if !ok || strings.TrimSpace(value) == "" {
		return
	}
	if _, ok := params[entityField]; ok {
		return
	}
	parseMode, _ := params["parse_mode"].(string)
	if parseMode != "" && !strings.EqualFold(parseMode, "HTML") {
		return
	}
	lower := strings.ToLower(value)
	for _, tag := range telegramFormattingTags {
		if strings.Contains(lower, tag) {
			return
		}
	}
	if parseMode == "" {
		value = html.EscapeString(value)
	}
	params[field] = "<i>" + value + "</i>"
	params["parse_mode"] = "HTML"
}

// RetryAfterSeconds extracts Telegram's flood-control retry_after value if err is a 429 TelegramError.
func RetryAfterSeconds(err error) (int64, bool) {
	var tgErr *gotgbot.TelegramError
	if errors.As(err, &tgErr) && tgErr.Code == 429 && tgErr.ResponseParams != nil && tgErr.ResponseParams.RetryAfter > 0 {
		return tgErr.ResponseParams.RetryAfter, true
	}
	return 0, false
}

// IsTelegramForbidden returns true when Telegram rejects delivery with HTTP 403.
func IsTelegramForbidden(err error) bool {
	var tgErr *gotgbot.TelegramError
	return errors.As(err, &tgErr) && tgErr.Code == 403
}

// IsTelegramBadRequest returns true when Telegram responds with HTTP 400.
func IsTelegramBadRequest(err error) bool {
	var tgErr *gotgbot.TelegramError
	return errors.As(err, &tgErr) && tgErr.Code == 400
}

// IsTelegramAPIError returns true if err originated from the Telegram Bot API.
func IsTelegramAPIError(err error) bool {
	var tgErr *gotgbot.TelegramError
	return errors.As(err, &tgErr)
}

// GetChatByRef resolves either a numeric chat ID or a public @username via Telegram getChat.
func GetChatByRef(ctx context.Context, bot *gotgbot.Bot, chatRef string) (*gotgbot.ChatFullInfo, error) {
	ref := strings.TrimSpace(chatRef)
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		return bot.GetChatWithContext(ctx, id, nil)
	}
	raw, err := bot.RequestWithContext(ctx, "getChat", map[string]any{"chat_id": ref}, nil)
	if err != nil {
		return nil, err
	}
	var chat gotgbot.ChatFullInfo
	if err := json.Unmarshal(raw, &chat); err != nil {
		return nil, err
	}
	return &chat, nil
}

// ChatMemberStatus holds normalized Telegram membership status for numeric or @username chats.
type ChatMemberStatus struct {
	Status   string `json:"status"`
	IsMember bool   `json:"is_member"`
}

func (m ChatMemberStatus) IsJoined() bool {
	switch m.Status {
	case "creator", "administrator", "member":
		return true
	case "restricted":
		return m.IsMember
	default:
		return false
	}
}

// GetChatMemberByRef fetches chat membership for either a numeric ID or @username channel.
func GetChatMemberByRef(ctx context.Context, bot *gotgbot.Bot, chatRef string, userID int64) (ChatMemberStatus, error) {
	ref := strings.TrimSpace(chatRef)
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		cm, err := bot.GetChatMemberWithContext(ctx, id, userID, nil)
		if err != nil {
			return ChatMemberStatus{}, err
		}
		merged := cm.MergeChatMember()
		return ChatMemberStatus{
			Status:   merged.Status,
			IsMember: merged.IsMember,
		}, nil
	}
	raw, err := bot.RequestWithContext(ctx, "getChatMember", map[string]any{
		"chat_id": ref,
		"user_id": strconv.FormatInt(userID, 10),
	}, nil)
	if err != nil {
		return ChatMemberStatus{}, err
	}
	var out ChatMemberStatus
	if err := json.Unmarshal(raw, &out); err != nil {
		return ChatMemberStatus{}, err
	}
	return out, nil
}

// DefiniteRejection excludes timeouts and server errors with unknown outcomes.
func DefiniteRejection(err error) bool {
	var tg *gotgbot.TelegramError
	return errors.As(err, &tg) && tg.Code >= 400 && tg.Code < 500 && tg.Code != 408
}
