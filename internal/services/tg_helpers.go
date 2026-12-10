package services

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

// NoPreviewBotClient wraps gotgbot.BaseBotClient to enforce link_preview_options.is_disabled=true
// globally on sendMessage and editMessageText (mirroring aiogram DefaultBotProperties).
type NoPreviewBotClient struct {
	*gotgbot.BaseBotClient
}

func NewNoPreviewBotClient() *NoPreviewBotClient {
	return &NoPreviewBotClient{
		BaseBotClient: &gotgbot.BaseBotClient{
			Client: http.Client{},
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
	if method == "sendMessage" || method == "editMessageText" {
		copied := make(map[string]any, len(params)+1)
		for k, v := range params {
			copied[k] = v
		}
		if _, exists := copied["link_preview_options"]; !exists {
			copied["link_preview_options"] = `{"is_disabled":true}`
		}
		return c.BaseBotClient.RequestWithContext(ctx, token, method, copied, opts)
	}
	return c.BaseBotClient.RequestWithContext(ctx, token, method, params, opts)
}

// RetryAfterSeconds extracts Telegram's flood-control retry_after value if err is a 429 TelegramError.
func RetryAfterSeconds(err error) (int64, bool) {
	var tgErr *gotgbot.TelegramError
	if errors.As(err, &tgErr) && tgErr.ResponseParams != nil && tgErr.ResponseParams.RetryAfter > 0 {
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
