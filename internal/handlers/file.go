package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	MaxCollectionFiles  = 50
	StateFileWaiting    = "FileStates:waiting_for_message"
	StateFileCollecting = "FileStates:collecting"
	filePanelBaseText   = "<i>Send more files to create your collection. When you're done, generate your link below.\nYou can also tap BACK to cancel this process.</i>"
)

type collectedFileItem struct {
	SourceMessageID    int64
	FromStorageChannel bool
	OriginalChatID     int64
	OriginalMessageID  int64
	Buttons            [][]string
}

func filePanelKeyboard() *gotgbot.InlineKeyboardMarkup {
	return &gotgbot.InlineKeyboardMarkup{
		InlineKeyboard: [][]gotgbot.InlineKeyboardButton{
			{{Text: UnicodeButtons("GENERATE LINK"), CallbackData: "file:generate"}},
			{{Text: UnicodeButtons("❮❮ BACK"), CallbackData: "file:back"}},
		},
	}
}

func copyLinkKeyboard(link string) *gotgbot.InlineKeyboardMarkup {
	return &gotgbot.InlineKeyboardMarkup{
		InlineKeyboard: [][]gotgbot.InlineKeyboardButton{
			{{Text: "ᴄᴏᴘʏ", CopyText: &gotgbot.CopyTextButton{Text: link}}},
		},
	}
}

func extractForwardChannelOrigin(msg *gotgbot.Message) (int64, int64, bool) {
	if msg == nil || msg.ForwardOrigin == nil {
		return 0, 0, false
	}
	merged := msg.ForwardOrigin.MergeMessageOrigin()
	if merged.Chat != nil && merged.MessageId > 0 {
		return merged.Chat.Id, merged.MessageId, true
	}
	return 0, 0, false
}

func sourceChannelMessageID(msg *gotgbot.Message, sourceChannelID *int64) (int64, bool) {
	if sourceChannelID == nil {
		return 0, false
	}
	chatID, msgID, ok := extractForwardChannelOrigin(msg)
	if !ok || chatID != *sourceChannelID {
		return 0, false
	}
	return msgID, true
}

func extractCompactURLButtons(msg *gotgbot.Message) [][]string {
	if msg == nil || msg.ReplyMarkup == nil {
		return nil
	}
	styleCodes := map[string]string{
		"danger":  "D",
		"success": "S",
		"primary": "P",
	}
	var saved [][]string
	for rowIdx, row := range msg.ReplyMarkup.InlineKeyboard {
		colIdx := 0
		for _, btn := range row {
			if btn.Url == "" || btn.Text == "" {
				continue
			}
			code := styleCodes[strings.ToLower(btn.Style)]
			saved = append(saved, []string{
				strconv.Itoa(rowIdx + 1),
				strconv.Itoa(colIdx),
				btn.Text,
				btn.Url,
				code,
			})
			colIdx++
		}
	}
	return saved
}

func safeDeleteMessage(b *gotgbot.Bot, chatID, messageID int64) {
	if chatID == 0 || messageID <= 0 {
		return
	}
	_, _ = b.DeleteMessage(chatID, messageID, nil)
}

func clearFileCollectionUI(b *gotgbot.Bot, store *fsm.MemoryStorage, chatID, userID int64) {
	data := store.GetData(chatID, userID)
	store.Clear(chatID, userID)
	pChat, ok := database.ToInt64(data["prompt_chat_id"])
	if !ok || pChat == 0 {
		pChat = chatID
	}
	if pMid, ok := database.ToInt64(data["prompt_message_id"]); ok {
		safeDeleteMessage(b, pChat, pMid)
	}
	panChat, ok := database.ToInt64(data["panel_chat_id"])
	if !ok || panChat == 0 {
		panChat = chatID
	}
	if panMid, ok := database.ToInt64(data["panel_message_id"]); ok {
		safeDeleteMessage(b, panChat, panMid)
	}
}

func showFilePanel(b *gotgbot.Bot, msg *gotgbot.Message, store *fsm.MemoryStorage) error {
	data := store.GetData(msg.Chat.Id, msg.From.Id)
	items, _ := data["collected"].([]collectedFileItem)
	count := len(items)
	var text string
	if count < MaxCollectionFiles {
		text = fmt.Sprintf("%s\n\n<i>Files added: %d</i>", filePanelBaseText, count)
	} else {
		text = fmt.Sprintf("<i>LIMIT REACHED — maximum %d files. Generate your link below.</i>\n\n<i>Files added: %d</i>", MaxCollectionFiles, MaxCollectionFiles)
	}
	oldChat, _ := database.ToInt64(data["panel_chat_id"])
	oldMid, _ := database.ToInt64(data["panel_message_id"])
	text = FormatSettingsPage("FILE LINK\n" + text)
	if oldChat == msg.Chat.Id && oldMid > 0 {
		mid := RefreshSettingsPanel(b, oldChat, oldMid, text, filePanelKeyboard())
		if mid == 0 {
			return fmt.Errorf("file panel refresh failed")
		}
		store.UpdateData(msg.Chat.Id, msg.From.Id, map[string]any{"panel_message_id": mid})
		return nil
	}
	panel, err := b.SendMessage(msg.Chat.Id, text, &gotgbot.SendMessageOpts{
		ParseMode:   "HTML",
		ReplyMarkup: filePanelKeyboard(),
	})
	if err != nil {
		return err
	}
	if panel == nil {
		return fmt.Errorf("empty panel response")
	}
	store.UpdateData(msg.Chat.Id, msg.From.Id, map[string]any{
		"panel_message_id": panel.MessageId,
		"panel_chat_id":    panel.Chat.Id,
	})
	if oldChat != 0 && oldMid > 0 {
		safeDeleteMessage(b, oldChat, oldMid)
	}
	return nil
}

func HandleFileCommand(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	if settings.SourceChannelID == nil {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Storage is not configured. Set SOURCE_CHANNEL_ID to your private storage channel.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
		return nil
	}

	oldData := store.GetData(msg.Chat.Id, msg.From.Id)
	prompt, err := b.SendMessage(msg.Chat.Id, "<i>Send me the <b>message/file</b> you want to store.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	if err != nil || prompt == nil {
		return nil
	}
	store.Clear(msg.Chat.Id, msg.From.Id)
	store.SetState(msg.Chat.Id, msg.From.Id, StateFileWaiting)
	store.UpdateData(msg.Chat.Id, msg.From.Id, map[string]any{
		"prompt_message_id": prompt.MessageId,
		"prompt_chat_id":    prompt.Chat.Id,
		"collected":         []collectedFileItem{},
	})

	oldPromptChat, ok := database.ToInt64(oldData["prompt_chat_id"])
	if !ok || oldPromptChat == 0 {
		oldPromptChat = msg.Chat.Id
	}
	if oldPromptMid, ok := database.ToInt64(oldData["prompt_message_id"]); ok {
		safeDeleteMessage(b, oldPromptChat, oldPromptMid)
	}
	oldPanelChat, ok := database.ToInt64(oldData["panel_chat_id"])
	if !ok || oldPanelChat == 0 {
		oldPanelChat = msg.Chat.Id
	}
	if oldPanelMid, ok := database.ToInt64(oldData["panel_message_id"]); ok {
		safeDeleteMessage(b, oldPanelChat, oldPanelMid)
	}
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	return nil
}

func HandleFileCancel(b *gotgbot.Bot, ctx *ext.Context, store *fsm.MemoryStorage) bool {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return false
	}
	st := store.GetState(msg.Chat.Id, msg.From.Id)
	if st != StateFileWaiting && st != StateFileCollecting {
		return false
	}
	clearFileCollectionUI(b, store, msg.Chat.Id, msg.From.Id)
	_, _ = b.SendMessage(msg.Chat.Id, "<i>File link creation cancelled.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	return true
}

func currentCollectionPanel(q *gotgbot.CallbackQuery, store *fsm.MemoryStorage) bool {
	if q.Message == nil {
		return false
	}
	msg := MaybeInaccessibleToMessage(q.Message)
	if msg == nil || msg.MessageId <= 0 {
		return false
	}
	data := store.GetData(msg.Chat.Id, q.From.Id)
	field := "panel_message_id"
	isAnimeRetry := q.Data == "anime:retry" || q.Data == "anime:retry_unsent" || q.Data == "anime:confirm_sent"
	if isAnimeRetry {
		field = "retry_prompt_id"
	}
	id, ok := database.ToInt64(data[field])
	st := store.GetState(msg.Chat.Id, q.From.Id)
	if strings.HasPrefix(q.Data, "anime:") {
		if msg.Chat.Id != q.From.Id || !(st == StateAnimeCollecting || (st == StateAnimeGenerating && isAnimeRetry)) {
			return false
		}
	} else if st != StateFileCollecting {
		return false
	}
	return ok && id == msg.MessageId
}

func HandleFileCallback(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) error {
	q := ctx.CallbackQuery
	if q == nil {
		return nil
	}
	if !services.IsOwner(q.From.Id, settings) || !currentCollectionPanel(q, store) {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "This panel is no longer available.", ShowAlert: true})
		return nil
	}

	switch q.Data {
	case "file:limit":
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{
			Text:      fmt.Sprintf("LIMIT REACHED — maximum %d files.", MaxCollectionFiles),
			ShowAlert: true,
		})
		return nil
	case "file:back":
		if q.Message != nil {
			if msg := MaybeInaccessibleToMessage(q.Message); msg != nil {
				clearFileCollectionUI(b, store, msg.Chat.Id, q.From.Id)
			}
		}
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Collection cancelled"})
		return nil
	case "file:generate":
		return handleFileGenerate(b, q, settings, db, store)
	}
	return nil
}

func handleFileGenerate(b *gotgbot.Bot, q *gotgbot.CallbackQuery, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) error {
	if q.Message == nil {
		_, _ = q.Answer(b, nil)
		return nil
	}
	progressMsg := MaybeInaccessibleToMessage(q.Message)
	if progressMsg == nil {
		_, _ = q.Answer(b, nil)
		return nil
	}
	chatID := progressMsg.Chat.Id
	userID := q.From.Id
	data := store.GetData(chatID, userID)
	collected, _ := data["collected"].([]collectedFileItem)
	if len(collected) == 0 {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Send at least one file first.", ShowAlert: true})
		return nil
	}
	st := store.GetState(chatID, userID)
	if st != StateFileWaiting && st != StateFileCollecting {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "This collection has already ended. Start again with /file.", ShowAlert: true})
		return nil
	}

	_, _ = q.Answer(b, nil)
	_, _, _ = editMessageText(b, "<i>Generating your file link…</i>", &gotgbot.EditMessageTextOpts{
		ChatId:    chatID,
		MessageId: progressMsg.MessageId,
		ParseMode: "HTML",
	})

	bg := context.Background()
	repo := database.NewFileRepository(db.DB)

	type copyOutcome struct {
		sourceMsgID int64
		buttons     [][]string
		copiedNew   bool
		err         error
	}
	outcomes := make([]copyOutcome, len(collected))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup

	for i, item := range collected {
		sem <- struct{}{}
		wg.Add(1)
		go func(idx int, it collectedFileItem) {
			defer wg.Done()
			defer func() { <-sem }()
			if it.FromStorageChannel {
				outcomes[idx] = copyOutcome{sourceMsgID: it.SourceMessageID, buttons: it.Buttons}
				return
			}
			if settings.SourceChannelID == nil {
				outcomes[idx] = copyOutcome{err: fmt.Errorf("SOURCE_CHANNEL_ID is not configured")}
				return
			}
			copied, err := b.CopyMessageWithContext(bg, *settings.SourceChannelID, it.OriginalChatID, it.OriginalMessageID, nil)
			if err != nil {
				outcomes[idx] = copyOutcome{err: err}
				return
			}
			if copied == nil || copied.MessageId <= 0 {
				outcomes[idx] = copyOutcome{err: fmt.Errorf("copy was not confirmed")}
				return
			}
			outcomes[idx] = copyOutcome{sourceMsgID: copied.MessageId, buttons: it.Buttons, copiedNew: true}
		}(i, item)
	}
	wg.Wait()

	var copiedIDs []int64
	var firstErr error
	ids := make([]int64, 0, len(collected))
	buttonsMap := make(map[string][][]string)

	for _, out := range outcomes {
		if out.err != nil {
			if firstErr == nil {
				firstErr = out.err
			}
			continue
		}
		if out.copiedNew {
			copiedIDs = append(copiedIDs, out.sourceMsgID)
		}
		ids = append(ids, out.sourceMsgID)
		midStr := strconv.FormatInt(out.sourceMsgID, 10)
		if len(out.buttons) > 0 {
			if _, exists := buttonsMap[midStr]; !exists {
				buttonsMap[midStr] = out.buttons
			}
		}
	}

	var record bson.M
	cleanupOnFail := func(cause error) {
		slog.Error("Collection link generation failed", "err", cause)
		if record != nil {
			if k, ok := record["key"].(string); ok && k != "" {
				_, _ = db.DB.Collection("files").DeleteOne(bg, bson.M{"key": k})
			}
		}
		if settings.SourceChannelID != nil {
			for _, cid := range copiedIDs {
				safeDeleteMessage(b, *settings.SourceChannelID, cid)
			}
		}
		const errText = "Link generation failed. No new files should remain in the storage channel; check bot logs and try again."
		if _, _, editErr := editMessageText(b, errText, &gotgbot.EditMessageTextOpts{
			ChatId:    chatID,
			MessageId: progressMsg.MessageId,
		}); editErr != nil {
			_, _ = b.SendMessage(chatID, errText, nil)
		}
	}

	if firstErr != nil {
		cleanupOnFail(firstErr)
		return nil
	}

	var saveErr error
	if len(ids) > 1 {
		record, saveErr = repo.SaveBatch(bg, ids, "", nil, buttonsMap)
	} else {
		record, saveErr = repo.SaveFile(bg, ids[0], nil, buttonsMap[strconv.FormatInt(ids[0], 10)])
	}
	if saveErr != nil {
		cleanupOnFail(saveErr)
		return nil
	}

	me, err := services.GetBotIdentity(b)
	if err != nil || me == nil {
		cleanupOnFail(fmt.Errorf("bot identity lookup failed: %w", err))
		return nil
	}
	keyStr, _ := record["key"].(string)
	if keyStr == "" {
		keyStr, _ = record["file_key"].(string)
	}
	token, err := database.BuildDeeplinkToken(keyStr)
	if err != nil {
		cleanupOnFail(err)
		return nil
	}
	link := fmt.Sprintf("https://t.me/%s?start=%s", me.Username, token)

	if _, _, err := editMessageText(b, linkResult("FILE LINK", link), &gotgbot.EditMessageTextOpts{ParseMode: "HTML",
		ChatId:             chatID,
		MessageId:          progressMsg.MessageId,
		ReplyMarkup:        *copyLinkKeyboard(link),
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	}); err != nil {
		// A lost edit response does not prove the link was never shown.
		// Keep the record and source copies valid in either case.
		slog.Warn("File link edit unconfirmed", "err", err)
		if !services.IsTelegramBadRequest(err) {
			return err
		}
		if _, sendErr := b.SendMessage(chatID, linkResult("FILE LINK", link), &gotgbot.SendMessageOpts{ParseMode: "HTML", ReplyMarkup: copyLinkKeyboard(link)}); sendErr != nil {
			return sendErr
		}
	}

	store.Clear(chatID, userID)

	refs := make([]trackedPromptRef, 0, len(collected)+2)
	for _, it := range collected {
		refs = append(refs, trackedPromptRef{ChatID: it.OriginalChatID, MessageID: it.OriginalMessageID})
	}
	cleanupLinkInputs(bg, b, userID, chatID, progressMsg.MessageId, refs, data, "prompt", "panel")
	return nil
}

// Only confirmed link deliveries may clean up the owner's private inputs.
// Source channel IDs and the message containing the result are never targets.
func cleanupLinkInputs(ctx context.Context, b *gotgbot.Bot, owner, chat, keep int64, refs []trackedPromptRef, data map[string]any, extras ...string) {
	if owner <= 0 || chat != owner {
		return
	}
	ids := make([]int64, 0, len(refs)+len(extras))
	for _, ref := range refs {
		if ref.ChatID == owner && ref.MessageID > 0 && ref.MessageID != keep {
			ids = append(ids, ref.MessageID)
		}
	}
	for _, key := range extras {
		cid, _ := database.ToInt64(data[key+"_chat_id"])
		mid, _ := database.ToInt64(data[key+"_message_id"])
		if (cid == 0 || cid == owner) && mid > 0 && mid != keep {
			ids = append(ids, mid)
		}
	}
	if err := services.DeleteScheduledMessages(ctx, b, owner, ids); err != nil {
		slog.Warn("Link input cleanup failed", "err", err)
	}
}

func HandleFileMessageInput(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, store *fsm.MemoryStorage) bool {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil || !services.IsOwner(msg.From.Id, settings) {
		return false
	}
	st := store.GetState(msg.Chat.Id, msg.From.Id)
	if st != StateFileWaiting && st != StateFileCollecting {
		return false
	}
	if strings.HasPrefix(msg.Text, "/") {
		return false
	}
	store.SetState(msg.Chat.Id, msg.From.Id, StateFileCollecting)

	data := store.GetData(msg.Chat.Id, msg.From.Id)
	existing, _ := data["collected"].([]collectedFileItem)
	collected := append([]collectedFileItem(nil), existing...)
	for _, old := range collected {
		if old.OriginalMessageID == msg.MessageId && old.OriginalChatID == msg.Chat.Id {
			return true
		}
	}
	if len(collected) >= MaxCollectionFiles {
		_, _ = b.SendMessage(msg.Chat.Id, fmt.Sprintf("LIMIT REACHED — maximum %d files. Tap GENERATE LINK.", MaxCollectionFiles), nil)
		return true
	}

	srcID, fromStorage := sourceChannelMessageID(msg, settings.SourceChannelID)
	item := collectedFileItem{
		SourceMessageID:    srcID,
		FromStorageChannel: fromStorage,
		OriginalChatID:     msg.Chat.Id,
		OriginalMessageID:  msg.MessageId,
		Buttons:            extractCompactURLButtons(msg),
	}
	collected = append(collected, item)
	store.UpdateData(msg.Chat.Id, msg.From.Id, map[string]any{"collected": collected})
	if err := showFilePanel(b, msg, store); err != nil {
		slog.Error("Could not collect file", "err", err)
		if services.IsTelegramAPIError(err) {
			_, _ = b.SendMessage(msg.Chat.Id, "<i>Could not add this file to the collection. Please try again.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		} else {
			_, _ = b.SendMessage(msg.Chat.Id, "Something went wrong while processing this message. Your collection is still open; try again or use /cancel.", nil)
		}
		return true
	}
	return true
}
