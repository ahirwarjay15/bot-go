package handlers

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	StateBatchWaitingFirst = "BatchState:waiting_first"
	StateBatchWaitingLast  = "BatchState:waiting_last"
	BatchSessionTimeout    = 10 * time.Minute
	MaxBatchMessages       = 1000
)

var reTelegramMsgLink = regexp.MustCompile(`(?:https?://)?(?:www\.)?(?:t\.me|telegram\.me)/([^\s]+)`)

func batchSessionToken() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func scheduleBatchSessionExpiry(store *fsm.MemoryStorage, chatID, userID int64, token string) {
	go func() {
		time.Sleep(BatchSessionTimeout)
		data := store.GetData(chatID, userID)
		if t, _ := data["session_token"].(string); t != token {
			return
		}
		lastAct, _ := data["last_activity_at"].(time.Time)
		if time.Since(lastAct) >= BatchSessionTimeout {
			store.Clear(chatID, userID)
		}
	}()
}

func touchBatchSession(b *gotgbot.Bot, msg *gotgbot.Message, store *fsm.MemoryStorage) bool {
	data := store.GetData(msg.Chat.Id, msg.From.Id)
	token, _ := data["session_token"].(string)
	lastAct, _ := data["last_activity_at"].(time.Time)
	if token == "" || time.Since(lastAct) >= BatchSessionTimeout {
		store.Clear(msg.Chat.Id, msg.From.Id)
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Batch session timed out after 10 minutes. Start again with /batch.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return false
	}
	store.UpdateData(msg.Chat.Id, msg.From.Id, map[string]any{"last_activity_at": time.Now()})
	scheduleBatchSessionExpiry(store, msg.Chat.Id, msg.From.Id, token)
	return true
}

func botCanAccessChannel(ctx context.Context, b *gotgbot.Bot, chatID int64) bool {
	chat, err := b.GetChatWithContext(ctx, chatID, nil)
	if err != nil || chat == nil || chat.Type != "channel" {
		return false
	}
	me, err := services.GetBotIdentity(b)
	if err != nil || me == nil {
		return false
	}
	cm, err := b.GetChatMemberWithContext(ctx, chatID, me.Id, nil)
	if err != nil {
		return false
	}
	st := cm.MergeChatMember().Status
	return st == "member" || st == "administrator" || st == "creator"
}

func parseBatchMessageRef(ctx context.Context, b *gotgbot.Bot, msg *gotgbot.Message, configuredChatID *int64) (int64, int64, bool) {
	if cid, mid, ok := extractForwardChannelOrigin(msg); ok {
		if botCanAccessChannel(ctx, b, cid) {
			return cid, mid, true
		}
		return 0, 0, false
	}

	raw := strings.TrimSpace(msg.Text)
	if raw == "" {
		raw = strings.TrimSpace(msg.Caption)
	}
	m := reTelegramMsgLink.FindStringSubmatch(raw)
	if len(m) < 2 {
		return 0, 0, false
	}
	path := strings.Trim(strings.SplitN(m[1], "?", 2)[0], "/")
	parts := strings.Split(path, "/")

	var channelID, messageID int64
	if len(parts) >= 3 && parts[0] == "c" {
		cid, err1 := strconv.ParseInt("-100"+parts[1], 10, 64)
		mid, err2 := strconv.ParseInt(parts[2], 10, 64)
		if err1 != nil || err2 != nil {
			return 0, 0, false
		}
		if configuredChatID == nil || *configuredChatID != cid {
			return 0, 0, false
		}
		channelID, messageID = cid, mid
	} else if len(parts) >= 2 && parts[0] != "+" && parts[0] != "joinchat" {
		chat, err := services.GetChatByRef(ctx, b, "@"+strings.TrimLeft(parts[0], "@"))
		if err != nil || chat == nil {
			return 0, 0, false
		}
		mid, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return 0, 0, false
		}
		channelID, messageID = chat.Id, mid
	} else {
		return 0, 0, false
	}

	if !botCanAccessChannel(ctx, b, channelID) {
		return 0, 0, false
	}
	return channelID, messageID, true
}

func HandleBatchCommand(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if isMod, _ := services.IsOwnerOrModerator(bg, db.DB, msg.From.Id, settings); !isMod {
		return nil
	}
	if settings.SourceChannelID == nil {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Configure SOURCE_CHANNEL_ID first.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
		return nil
	}

	prompt, err := b.SendMessage(msg.Chat.Id,
		"<i>Forward the batch first message from the Database Channel or another channel where the bot is an Admin <b><i>(with forward tag)..</i></b> or send its message link.</i>",
		&gotgbot.SendMessageOpts{ParseMode: "HTML"},
	)
	if err != nil || prompt == nil {
		return nil
	}
	oldData := store.GetData(msg.Chat.Id, msg.From.Id)
	store.Clear(msg.Chat.Id, msg.From.Id)
	store.SetState(msg.Chat.Id, msg.From.Id, StateBatchWaitingFirst)
	tok := batchSessionToken()
	store.UpdateData(msg.Chat.Id, msg.From.Id, map[string]any{
		"admin_id":          msg.From.Id,
		"source_chat_id":    *settings.SourceChannelID,
		"session_token":     tok,
		"last_activity_at":  time.Now(),
		"prompt_message_id": prompt.MessageId,
	})
	scheduleBatchSessionExpiry(store, msg.Chat.Id, msg.From.Id, tok)

	if oldPromptMid, ok := database.ToInt64(oldData["prompt_message_id"]); ok && oldPromptMid != prompt.MessageId {
		safeDeleteMessage(b, msg.Chat.Id, oldPromptMid)
	}
	oldPanelChat, ok := database.ToInt64(oldData["panel_chat_id"])
	if !ok || oldPanelChat == 0 {
		oldPanelChat = msg.Chat.Id
	}
	if oldPanelMid, ok := database.ToInt64(oldData["panel_message_id"]); ok && oldPanelMid != prompt.MessageId {
		safeDeleteMessage(b, oldPanelChat, oldPanelMid)
	}
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	return nil
}

func HandleBatchCancel(b *gotgbot.Bot, ctx *ext.Context, store *fsm.MemoryStorage) bool {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return false
	}
	st := store.GetState(msg.Chat.Id, msg.From.Id)
	if st != StateBatchWaitingFirst && st != StateBatchWaitingLast {
		return false
	}
	store.Clear(msg.Chat.Id, msg.From.Id)
	_, _ = b.SendMessage(msg.Chat.Id, "<i>Batch creation cancelled.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	return true
}

func HandleBatchInput(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) bool {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return false
	}
	st := store.GetState(msg.Chat.Id, msg.From.Id)
	if st != StateBatchWaitingFirst && st != StateBatchWaitingLast {
		return false
	}
	if !touchBatchSession(b, msg, store) {
		return true
	}
	if strings.HasPrefix(msg.Text, "/") {
		return false
	}

	bg := context.Background()
	if st == StateBatchWaitingFirst {
		firstChatID, firstID, ok := parseBatchMessageRef(bg, b, msg, settings.SourceChannelID)
		if !ok {
			_, _ = b.SendMessage(msg.Chat.Id,
				"<i>Forward the batch first message from the Database Channel or another channel where the bot is an Admin <b><i>(with forward tag)..</i></b> or send its message link.</i>",
				&gotgbot.SendMessageOpts{ParseMode: "HTML"},
			)
			return true
		}
		data := store.GetData(msg.Chat.Id, msg.From.Id)
		store.UpdateData(msg.Chat.Id, msg.From.Id, map[string]any{
			"first_source_chat_id": firstChatID,
			"first_message_id":     firstID,
		})
		store.SetState(msg.Chat.Id, msg.From.Id, StateBatchWaitingLast)
		prompt, _ := b.SendMessage(msg.Chat.Id,
			"<i>Forward the batch last message from the Database Channel or another channel where the bot is an Admin <b><i>(with forward tag)..</i></b> or send its message link.</i>",
			&gotgbot.SendMessageOpts{ParseMode: "HTML"},
		)
		if prompt != nil {
			store.UpdateData(msg.Chat.Id, msg.From.Id, map[string]any{"prompt_message_id": prompt.MessageId})
			if oldMid, ok := database.ToInt64(data["prompt_message_id"]); ok && oldMid != prompt.MessageId {
				safeDeleteMessage(b, msg.Chat.Id, oldMid)
			}
		}
		safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
		return true
	}

	// Waiting for last message
	lastChatID, lastID, ok := parseBatchMessageRef(bg, b, msg, settings.SourceChannelID)
	if !ok {
		_, _ = b.SendMessage(msg.Chat.Id,
			"<i>Forward the batch last message from the Database Channel or another channel where the bot is an Admin <b><i>(with forward tag)..</i></b> or send its message link.</i>",
			&gotgbot.SendMessageOpts{ParseMode: "HTML"},
		)
		return true
	}
	data := store.GetData(msg.Chat.Id, msg.From.Id)
	firstID, _ := database.ToInt64(data["first_message_id"])
	sourceChatID, hasFirst := database.ToInt64(data["first_source_chat_id"])
	if !hasFirst {
		sourceChatID, _ = database.ToInt64(data["source_chat_id"])
	}
	if sourceChatID != lastChatID {
		_, _ = b.SendMessage(msg.Chat.Id, "These messages are from different channels. The first message is still selected; send the last message again from that same channel.", nil)
		return true
	}
	if lastID < firstID {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>The last message must be after the first message in the selected source channel. Please send the last post again.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return true
	}
	count := lastID - firstID + 1
	if count < 2 {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Please choose at least two messages. Send the last post again.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return true
	}
	if count > MaxBatchMessages {
		_, _ = b.SendMessage(msg.Chat.Id, fmt.Sprintf("This batch contains %d messages. The maximum batch size is %d; please choose a smaller range.", count, MaxBatchMessages), nil)
		return true
	}

	ids := make([]int64, 0, count)
	for mid := firstID; mid <= lastID; mid++ {
		ids = append(ids, mid)
	}

	progressText := fmt.Sprintf("Generating link, please wait...\n\n➛ Total Messages: %d\n➛ Completed: 0\n➛ Remaining: %d", count, count)
	promptMid, _ := database.ToInt64(data["prompt_message_id"])
	if promptMid > 0 {
		_, _, _ = editMessageText(b, progressText, &gotgbot.EditMessageTextOpts{
			ChatId:    msg.Chat.Id,
			MessageId: promptMid,
		})
	} else {
		if pm, err := b.SendMessage(msg.Chat.Id, progressText, nil); err == nil && pm != nil {
			promptMid = pm.MessageId
			store.UpdateData(msg.Chat.Id, msg.From.Id, map[string]any{"prompt_message_id": promptMid})
		}
	}

	var externalChatID *int64
	if settings.SourceChannelID == nil || sourceChatID != *settings.SourceChannelID {
		c := sourceChatID
		externalChatID = &c
	}

	repo := database.NewFileRepository(db.DB)
	batchDoc, err := repo.SaveBatch(bg, ids, "", externalChatID, nil)
	if err != nil {
		slog.Error("Range batch generation failed", "err", err)
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Batch link generation failed. Check that the message links are valid and that the bot is a member of the source channel.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return true
	}

	me, err := services.GetBotIdentity(b)
	if err != nil || me == nil {
		_, _ = db.DB.Collection("files").DeleteOne(bg, bson.M{"key": batchDoc["key"]})
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Batch link generation failed. Check that the message links are valid and that the bot is a member of the source channel.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return true
	}
	keyStr, _ := batchDoc["key"].(string)
	tok, err := database.BuildDeeplinkToken(keyStr)
	if err != nil {
		_, _ = db.DB.Collection("files").DeleteOne(bg, bson.M{"key": keyStr})
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Batch link generation failed. Check that the message links are valid and that the bot is a member of the source channel.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return true
	}

	link := fmt.Sprintf("https://t.me/%s?start=%s", me.Username, tok)
	kb := copyLinkKeyboard(link)
	if promptMid > 0 {
		doneText := fmt.Sprintf("Generating link, please wait...\n\n➛ Total Messages: %d\n➛ Completed: %d\n➛ Remaining: 0", count, count)
		_, _, _ = editMessageText(b, doneText, &gotgbot.EditMessageTextOpts{
			ChatId:    msg.Chat.Id,
			MessageId: promptMid,
		})
	}
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	if promptMid > 0 {
		if _, _, editErr := editMessageText(b, link, &gotgbot.EditMessageTextOpts{
			ChatId:             msg.Chat.Id,
			MessageId:          promptMid,
			ReplyMarkup:        *kb,
			LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
		}); editErr != nil {
			_, _ = b.SendMessage(msg.Chat.Id, link, &gotgbot.SendMessageOpts{
				ReplyMarkup:        kb,
				LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
			})
		}
	} else {
		_, _ = b.SendMessage(msg.Chat.Id, link, &gotgbot.SendMessageOpts{
			ReplyMarkup:        kb,
			LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
		})
	}
	store.Clear(msg.Chat.Id, msg.From.Id)
	return true
}
