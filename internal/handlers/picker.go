package handlers

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/ahirwarjay15/bot-go/internal/services"
)

const pickerOpening = "<i>Select a option below.👇</i>"
const pickerHelp = "Select a channel or group, forward a message with its source, or send a Telegram chat link or ID."

func chatPicker(channel, group int64) *gotgbot.ReplyKeyboardMarkup {
	button := func(label string, id int64, channel bool) gotgbot.KeyboardButton {
		return gotgbot.KeyboardButton{Text: label, RequestChat: &gotgbot.KeyboardButtonRequestChat{
			RequestId: int32(id), ChatIsChannel: channel, UserAdministratorRights: &gotgbot.ChatAdministratorRights{CanManageChat: true}, RequestTitle: true, RequestUsername: true,
		}}
	}
	return &gotgbot.ReplyKeyboardMarkup{Keyboard: [][]gotgbot.KeyboardButton{{button("Cʜᴀɴɴᴇʟ", channel, true), button("Gʀᴏᴜᴘ", group, false)}}, ResizeKeyboard: true, OneTimeKeyboard: true}
}

func dismissReplyKeyboard(b *gotgbot.Bot, chatID int64) {
	if chatID == 0 {
		return
	}
	opts := &gotgbot.SendMessageOpts{ReplyMarkup: gotgbot.ReplyKeyboardRemove{RemoveKeyboard: true}}
	m, err := b.SendMessageWithContext(services.CustomContent(context.Background()), chatID, "\u2063", opts)
	if services.IsTelegramBadRequest(err) {
		m, err = b.SendMessageWithContext(services.CustomContent(context.Background()), chatID, "...", opts)
	}
	if err == nil && m != nil {
		safeDeleteMessage(b, chatID, m.MessageId)
	}
}

var chatName = regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9_]{0,31}$")

func chatReference(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "@") && chatName.MatchString(s[1:]) {
		return s
	}
	if strings.Contains(s, "/") {
		if !strings.Contains(s, "://") {
			s = "https://" + s
		}
		u, err := url.Parse(s)
		if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
			return ""
		}
		switch strings.ToLower(u.Host) {
		case "t.me", "telegram.me", "www.t.me":
		default:
			return ""
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if parts[0] == "s" && len(parts) > 1 {
			parts = parts[1:]
		}
		if parts[0] != "c" {
			if parts[0] == "joinchat" || !chatName.MatchString(parts[0]) {
				return ""
			}
			return "@" + parts[0]
		}
		if len(parts) < 2 {
			return ""
		}
		s = parts[1]
	}
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id == 0 || strings.HasPrefix(s, "+") {
		return ""
	}
	if id < 0 {
		return strconv.FormatInt(id, 10)
	}
	if !strings.HasPrefix(s, "100") || len(s) <= 10 {
		s = "100" + s
	}
	id, err = strconv.ParseInt("-"+s, 10, 64)
	if err != nil {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

func selectedChatReference(msg *gotgbot.Message, channel, group int64) string {
	var ref string
	if shared := msg.ChatShared; shared != nil {
		if shared.RequestId != channel && shared.RequestId != group {
			return ""
		}
		ref = strconv.FormatInt(shared.ChatId, 10)
	} else if msg.ForwardOrigin != nil {
		origin := msg.ForwardOrigin.MergeMessageOrigin()
		switch {
		case origin.Type == "channel" && origin.Chat != nil:
			ref = strconv.FormatInt(origin.Chat.Id, 10)
		case origin.Type == "chat" && origin.SenderChat != nil:
			ref = strconv.FormatInt(origin.SenderChat.Id, 10)
		default:
			return ""
		}
	} else {
		ref = chatReference(msg.Text)
	}
	return ref
}

// ChatShared filters are client-side. Verify actual rights for every input path.
func resolveSelectedChat(b *gotgbot.Bot, msg *gotgbot.Message, channel, group int64) (*gotgbot.ChatFullInfo, error) {
	invalid := errors.New(pickerHelp)
	ref := selectedChatReference(msg, channel, group)
	if ref == "" {
		return nil, invalid
	}
	chat, err := services.GetChatByRef(context.Background(), b, ref)
	if err != nil || chat == nil {
		return nil, errors.New("I could not access that chat. Check the link or ID and my administrator permissions.")
	}
	if chat.Id >= 0 || (chat.Type != "channel" && chat.Type != "group" && chat.Type != "supergroup") {
		return nil, invalid
	}
	if shared := msg.ChatShared; shared != nil && (shared.RequestId == channel) != (chat.Type == "channel") {
		return nil, invalid
	}
	return chat, nil
}

func selectedChat(b *gotgbot.Bot, msg *gotgbot.Message, channel, group int64) (*gotgbot.ChatFullInfo, error) {
	chat, err := resolveSelectedChat(b, msg, channel, group)
	if err != nil {
		return nil, err
	}
	if err := checkPickerAdmin(b, chat.Id, msg.From.Id); err != nil {
		return nil, err
	}
	return chat, nil
}

func checkPickerAdmin(b *gotgbot.Bot, chatID, userID int64) error {
	member, err := b.GetChatMember(chatID, userID, nil)
	if err != nil || member == nil {
		return errors.New("I could not verify your administrator permissions. Try again.")
	}
	rights := member.MergeChatMember()
	if rights.Status != "creator" && (rights.Status != "administrator" || !rights.CanManageChat) {
		return errors.New("Choose a chat where you have permission to manage the chat.")
	}
	return nil
}

// Both checks use the same resolved chat. Neither can authorize a write alone.
func checkForceJoinAdmins(b *gotgbot.Bot, chat *gotgbot.ChatFullInfo, userID int64) error {
	var checks sync.WaitGroup
	var ownerErr error
	checks.Go(func() { ownerErr = checkPickerAdmin(b, chat.Id, userID) })
	member, err := b.GetChatMember(chat.Id, b.Id, nil)
	checks.Wait()
	if ownerErr != nil {
		return ownerErr
	}
	if err != nil || member == nil {
		return errors.New("I could not verify my administrator permissions. Try again.")
	}
	rights := member.MergeChatMember()
	if rights.Status != "administrator" && rights.Status != "creator" {
		return errors.New("Make the bot an administrator and select the chat again.")
	}
	if chat.Username == "" && rights.Status != "creator" && !rights.CanInviteUsers {
		return errors.New("The bot needs permission to create invite links. Enable it and try again.")
	}
	return nil
}
