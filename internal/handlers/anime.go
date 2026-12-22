package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	"github.com/ahirwarjay15/bot-go/internal/services"
)

const (
	AnimeLinksChatID     int64 = -1005822555597
	StateAnimeWaiting          = "AnimeStates:waiting_for_message"
	StateAnimeCollecting       = "AnimeStates:collecting"
	StateAnimeGenerating       = "AnimeStates:generating"

	animePanelText = "<i>Send more anime episode files/messages. When you're done, generate " +
		"individual links below. Each link will contain exactly one file.\n" +
		"You can also tap BACK to cancel this process.</i>"
)

type animeCollectedItem struct {
	SourceMessageID    int64
	FromStorageChannel bool
	OriginalChatID     int64
	OriginalMessageID  int64
	Buttons            [][]string
	ReplyText          string
	ReplyEntities      []gotgbot.MessageEntity
	FileName           string
	RecordKey          string
	LinkMessageID      int64
	CaptionSent        bool
}

type animePanelKey struct {
	chatID int64
	userID int64
}

var (
	animePanelMu     sync.Mutex
	animePanelTimers = make(map[animePanelKey]*time.Timer)

	animeRecvMu    sync.Mutex
	animeRecvLocks = make(map[int64]*sync.Mutex)

	animeSendMu    sync.Mutex
	animeSendLocks = make(map[int64]*sync.Mutex)
	animeLastSent  = make(map[int64]time.Time)
)

func animePanelKeyboard() *gotgbot.InlineKeyboardMarkup {
	return &gotgbot.InlineKeyboardMarkup{
		InlineKeyboard: [][]gotgbot.InlineKeyboardButton{
			// Post Bot locates this exact ASCII phrase in the Telegram button label.
			{{Text: "GENERATE LINKS", CallbackData: "anime:generate"}},
			{{Text: UnicodeButtons("❮❮ BACK"), CallbackData: "anime:back"}},
		},
	}
}

func orderedAnimeItems(items []animeCollectedItem) []animeCollectedItem {
	cp := append([]animeCollectedItem(nil), items...)
	sort.Slice(cp, func(i, j int) bool {
		return cp[i].OriginalMessageID < cp[j].OriginalMessageID
	})
	return cp
}

func animeSendMessage(b *gotgbot.Bot, chatID int64, text string, opts *gotgbot.SendMessageOpts) (*gotgbot.Message, error) {
	animeSendMu.Lock()
	mu, ok := animeSendLocks[chatID]
	if !ok {
		mu = &sync.Mutex{}
		animeSendLocks[chatID] = mu
	}
	animeSendMu.Unlock()

	mu.Lock()
	defer mu.Unlock()

	minInterval := 1050 * time.Millisecond
	if chatID == AnimeLinksChatID {
		minInterval = 3100 * time.Millisecond
	}
	animeSendMu.Lock()
	last := animeLastSent[chatID]
	animeSendMu.Unlock()
	if !last.IsZero() {
		if elapsed := time.Since(last); elapsed < minInterval {
			time.Sleep(minInterval - elapsed)
		}
	}

	if opts == nil {
		opts = &gotgbot.SendMessageOpts{}
	}
	if opts.LinkPreviewOptions == nil {
		opts.LinkPreviewOptions = &gotgbot.LinkPreviewOptions{IsDisabled: true}
	}
	ctx := context.Background()
	if chatID == AnimeLinksChatID {
		ctx = services.CustomContent(ctx)
	}
	msg, err := b.SendMessageWithContext(ctx, chatID, text, opts)
	animeSendMu.Lock()
	animeLastSent[chatID] = time.Now()
	animeSendMu.Unlock()
	return msg, err
}

func animeFloodWaitDuration(retrySeconds int64) time.Duration {
	wait := time.Duration(retrySeconds+1) * time.Second
	if wait < 2*time.Second {
		return 2 * time.Second
	}
	return wait
}

func animeRetryStep[T any](label string, op func() (T, error)) (T, error) {
	for {
		res, err := op()
		if err == nil {
			return res, nil
		}
		if retrySec, isRetry := services.RetryAfterSeconds(err); isRetry {
			wait := animeFloodWaitDuration(retrySec)
			slog.Warn("Anime step hit Telegram flood control; retrying", "label", label, "wait", wait)
			time.Sleep(wait)
			continue
		}
		// Mutations with ambiguous transport outcomes require operator review.
		var zero T
		return zero, err
	}
}

func clearAnimeCollectionUI(b *gotgbot.Bot, store *fsm.MemoryStorage, userID, fallbackChatID int64) {
	data := store.GetData(userID, userID)
	store.Clear(userID, userID)
	pChat, ok := database.ToInt64(data["prompt_chat_id"])
	if !ok || pChat == 0 {
		pChat = fallbackChatID
	}
	if pMid, ok := database.ToInt64(data["prompt_message_id"]); ok {
		safeDeleteMessage(b, pChat, pMid)
	}
	panChat, ok := database.ToInt64(data["panel_chat_id"])
	if !ok || panChat == 0 {
		panChat = fallbackChatID
	}
	if panMid, ok := database.ToInt64(data["panel_message_id"]); ok {
		safeDeleteMessage(b, panChat, panMid)
	}
}

func scheduleAnimePanel(b *gotgbot.Bot, userID int64, store *fsm.MemoryStorage) {
	dataAtStart := store.GetData(userID, userID)
	dmChatID, ok := database.ToInt64(dataAtStart["session_chat_id"])
	if !ok || dmChatID == 0 {
		dmChatID = userID
	}
	key := animePanelKey{chatID: dmChatID, userID: userID}

	animePanelMu.Lock()
	if prev := animePanelTimers[key]; prev != nil {
		prev.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(time.Second, func() {
		defer store.LockOwner(userID)()
		animePanelMu.Lock()
		if animePanelTimers[key] != timer {
			animePanelMu.Unlock()
			return
		}
		delete(animePanelTimers, key)
		animePanelMu.Unlock()
		if store.GetState(userID, userID) != StateAnimeCollecting {
			return
		}
		data := store.GetData(userID, userID)
		items, _ := data["collected"].([]animeCollectedItem)
		panelText := fmt.Sprintf("%s\n\n<i>Files added: %d</i>", animePanelText, len(items))
		oldChat, _ := database.ToInt64(data["panel_chat_id"])
		oldMid, _ := database.ToInt64(data["panel_message_id"])

		panelText = FormatSettingsPage("ANIME LINKS\n" + panelText)
		if oldChat == dmChatID && oldMid > 0 {
			if mid := RefreshSettingsPanel(b, dmChatID, oldMid, panelText, animePanelKeyboard()); mid > 0 {
				store.UpdateData(userID, userID, map[string]any{"panel_message_id": mid})
			}
			return
		}
		panel, err := animeRetryStep("send DM collection panel", func() (*gotgbot.Message, error) {
			return animeSendMessage(b, dmChatID, panelText, &gotgbot.SendMessageOpts{
				ParseMode:   "HTML",
				ReplyMarkup: animePanelKeyboard(),
			})
		})
		if err != nil || panel == nil {
			slog.Error("Could not send anime collection confirmation", "err", err)
			return
		}
		store.UpdateData(userID, userID, map[string]any{
			"panel_message_id": panel.MessageId,
			"panel_chat_id":    panel.Chat.Id,
		})
		if oldChat != 0 && oldMid > 0 {
			safeDeleteMessage(b, oldChat, oldMid)
		}
	})
	animePanelTimers[key] = timer
	animePanelMu.Unlock()
}

func HandleAnimeCommand(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil || msg.Chat.Type != "private" {
		return nil
	}
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	if settings.SourceChannelID == nil {
		_, _ = animeSendMessage(b, msg.Chat.Id, "<i>Storage is not configured. Set SOURCE_CHANNEL_ID to your private storage channel.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
		return nil
	}

	userID := msg.From.Id
	oldData := store.GetData(userID, userID)
	prevState := store.GetState(userID, userID)

	prompt, err := animeRetryStep("send DM anime prompt", func() (*gotgbot.Message, error) {
		return animeSendMessage(b, msg.Chat.Id, "<i>Send me the anime episode <b>message/file</b> you want to add.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	})
	if err != nil || prompt == nil {
		return nil
	}

	store.Clear(userID, userID)
	store.SetState(userID, userID, StateAnimeWaiting)
	store.UpdateData(userID, userID, map[string]any{
		"prompt_message_id": prompt.MessageId,
		"prompt_chat_id":    prompt.Chat.Id,
		"collected":         []animeCollectedItem{},
		"session_chat_id":   msg.Chat.Id,
	})

	oldPChat, ok := database.ToInt64(oldData["prompt_chat_id"])
	if !ok || oldPChat == 0 {
		oldPChat = msg.Chat.Id
	}
	if oldPMid, ok := database.ToInt64(oldData["prompt_message_id"]); ok {
		safeDeleteMessage(b, oldPChat, oldPMid)
	}
	oldPanChat, ok := database.ToInt64(oldData["panel_chat_id"])
	if !ok || oldPanChat == 0 {
		oldPanChat = msg.Chat.Id
	}
	if oldPanMid, ok := database.ToInt64(oldData["panel_message_id"]); ok {
		safeDeleteMessage(b, oldPanChat, oldPanMid)
	}
	if strings.HasPrefix(prevState, "FileStates:") {
		// Previous file collection UI already removed above; state is now AnimeStates.
	}
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	return nil
}

func HandleAnimeCancel(b *gotgbot.Bot, ctx *ext.Context, store *fsm.MemoryStorage) bool {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil || msg.Chat.Type != "private" {
		return false
	}
	st := store.GetState(msg.From.Id, msg.From.Id)
	if st != StateAnimeWaiting && st != StateAnimeCollecting {
		return false
	}
	clearAnimeCollectionUI(b, store, msg.From.Id, msg.Chat.Id)
	_, _ = animeSendMessage(b, msg.Chat.Id, "<i>Anime link creation cancelled.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	return true
}

func HandleAnimeCallback(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) error {
	q := ctx.CallbackQuery
	if q == nil {
		return nil
	}
	if !services.IsOwner(q.From.Id, settings) || !currentCollectionPanel(q, store) {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "This panel is no longer available.", ShowAlert: true})
		return nil
	}

	userID := q.From.Id
	var qMsg *gotgbot.Message
	if q.Message != nil {
		qMsg = MaybeInaccessibleToMessage(q.Message)
	}

	switch q.Data {
	case "anime:back":
		fallbackChat := userID
		if qMsg != nil {
			fallbackChat = qMsg.Chat.Id
		}
		clearAnimeCollectionUI(b, store, userID, fallbackChat)
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Collection cancelled"})
		return nil

	case "anime:generate":
		data := store.GetData(userID, userID)
		items, _ := data["collected"].([]animeCollectedItem)
		if len(items) == 0 {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Send at least one file first.", ShowAlert: true})
			return nil
		}
		st := store.GetState(userID, userID)
		if st != StateAnimeWaiting && st != StateAnimeCollecting {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "This collection has already ended. Start again with /anime.", ShowAlert: true})
			return nil
		}
		if running, _ := data["generation_running"].(bool); running {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Link generation is already running."})
			return nil
		}
		_, _ = q.Answer(b, nil)
		store.SetState(userID, userID, StateAnimeGenerating)
		store.UpdateData(userID, userID, map[string]any{"generation_running": true, "generation_pending": false, "retry_prompt_id": nil})
		go runAnimeGeneration(b, userID, settings, db, store)
		return nil

	case "anime:retry":
		data := store.GetData(userID, userID)
		if pending, _ := data["generation_pending"].(bool); !pending {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "There is no pending anime step.", ShowAlert: true})
			return nil
		}
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Resuming from the failed step..."})
		if qMsg != nil {
			safeDeleteMessage(b, qMsg.Chat.Id, qMsg.MessageId)
		}
		store.UpdateData(userID, userID, map[string]any{"generation_running": true, "generation_pending": false, "retry_prompt_id": nil})
		go runAnimeGeneration(b, userID, settings, db, store)
		return nil
	}
	return nil
}

func pauseAnimeGeneration(b *gotgbot.Bot, store *fsm.MemoryStorage, userID, dmChatID int64, itemIndex int, err error) {
	defer store.LockOwner(userID)()
	details := fmt.Sprintf("%T", err)
	store.UpdateData(userID, userID, map[string]any{
		"generation_running":    false,
		"generation_pending":    true,
		"generation_index":      itemIndex,
		"last_generation_error": details,
	})
	if len(details) > 3000 {
		details = details[:3000] + "..."
	}
	text := fmt.Sprintf("ANIME LINK GENERATION FAILED\nItem: %d\nError type: %s\n\nPress Retry to continue from the exact step where processing stopped.", itemIndex+1, details)
	kb := &gotgbot.InlineKeyboardMarkup{
		InlineKeyboard: [][]gotgbot.InlineKeyboardButton{{
			{Text: UnicodeButtons("RETRY"), CallbackData: "anime:retry"},
		}},
	}
	prompt, pErr := animeRetryStep("send DM retry prompt", func() (*gotgbot.Message, error) {
		return animeSendMessage(b, dmChatID, FormatSettingsPage(text), &gotgbot.SendMessageOpts{ReplyMarkup: kb, ParseMode: "HTML"})
	})
	if pErr == nil && prompt != nil {
		store.UpdateData(userID, userID, map[string]any{"retry_prompt_id": prompt.MessageId})
	}
}

func runAnimeGeneration(b *gotgbot.Bot, userID int64, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) {
	data := store.GetData(userID, userID)
	rawItems, _ := data["collected"].([]animeCollectedItem)
	collected := orderedAnimeItems(rawItems)
	store.UpdateData(userID, userID, map[string]any{"collected": collected})

	dmChatID, ok := database.ToInt64(data["session_chat_id"])
	if !ok || dmChatID == 0 {
		dmChatID = userID
	}
	index := 0
	if idx, ok := database.ToInt64(data["generation_index"]); ok && idx >= 0 {
		index = int(idx)
	}
	store.SetState(userID, userID, StateAnimeGenerating)
	store.UpdateData(userID, userID, map[string]any{
		"generation_running": true,
		"generation_pending": false,
		"retry_prompt_id":    nil,
	})

	progressID, _ := database.ToInt64(data["panel_message_id"])
	if progressID > 0 {
		_, _, _ = editMessageText(b, fmt.Sprintf("<i>Generating links... %d/%d</i>", index, len(collected)), &gotgbot.EditMessageTextOpts{
			ChatId:    dmChatID,
			MessageId: progressID,
			ParseMode: "HTML",
		})
	}

	bg := context.Background()
	repo := database.NewFileRepository(db.DB)
	me, err := animeRetryStep("bot identity lookup", func() (*gotgbot.User, error) {
		return services.GetBotIdentity(b)
	})
	if err != nil || me == nil {
		pauseAnimeGeneration(b, store, userID, dmChatID, index, fmt.Errorf("bot identity lookup failed: %w", err))
		return
	}

	for index < len(collected) {
		item := collected[index]
		if item.SourceMessageID == 0 {
			copied, cErr := animeRetryStep(fmt.Sprintf("copy item %d to storage", index+1), func() (*gotgbot.MessageId, error) {
				return b.CopyMessageWithContext(bg, *settings.SourceChannelID, item.OriginalChatID, item.OriginalMessageID, nil)
			})
			if cErr != nil {
				store.UpdateData(userID, userID, map[string]any{"collected": collected, "generation_index": index})
				pauseAnimeGeneration(b, store, userID, dmChatID, index, cErr)
				return
			}
			item.SourceMessageID = copied.MessageId
			collected[index] = item
			store.UpdateData(userID, userID, map[string]any{"collected": collected})
		}

		if item.RecordKey == "" {
			rec, rErr := animeRetryStep(fmt.Sprintf("save item %d record", index+1), func() (string, error) {
				doc, e := repo.SaveFile(bg, item.SourceMessageID, nil, item.Buttons)
				if e != nil {
					return "", e
				}
				k, _ := doc["key"].(string)
				return k, nil
			})
			if rErr != nil {
				store.UpdateData(userID, userID, map[string]any{"collected": collected, "generation_index": index})
				pauseAnimeGeneration(b, store, userID, dmChatID, index, rErr)
				return
			}
			item.RecordKey = rec
			collected[index] = item
			store.UpdateData(userID, userID, map[string]any{"collected": collected})
		}

		tok, tErr := database.BuildDeeplinkToken(item.RecordKey)
		if tErr != nil {
			store.UpdateData(userID, userID, map[string]any{"collected": collected, "generation_index": index})
			pauseAnimeGeneration(b, store, userID, dmChatID, index, tErr)
			return
		}
		link := fmt.Sprintf("https://t.me/%s?start=%s", me.Username, tok)

		if item.LinkMessageID == 0 {
			caption := item.ReplyText
			if caption == "" {
				caption = item.FileName
			}
			if caption == "" {
				caption = "File"
			}
			prefix := link + "\n\n"
			prefixUTF16 := int64(len(utf16.Encode([]rune(prefix))))
			var shifted []gotgbot.MessageEntity
			for _, ent := range item.ReplyEntities {
				cp := ent
				cp.Offset += prefixUTF16
				shifted = append(shifted, cp)
			}
			sentPost, sErr := animeRetryStep(fmt.Sprintf("send item %d link and caption", index+1), func() (*gotgbot.Message, error) {
				return animeSendMessage(b, AnimeLinksChatID, prefix+caption, &gotgbot.SendMessageOpts{
					Entities:    shifted,
					ReplyMarkup: copyLinkKeyboard(link),
				})
			})
			if sErr != nil {
				store.UpdateData(userID, userID, map[string]any{"collected": collected, "generation_index": index})
				pauseAnimeGeneration(b, store, userID, dmChatID, index, sErr)
				return
			}
			item.LinkMessageID = sentPost.MessageId
			item.CaptionSent = true
			collected[index] = item
			store.UpdateData(userID, userID, map[string]any{"collected": collected})
		}

		safeDeleteMessage(b, item.OriginalChatID, item.OriginalMessageID)
		index++
		store.UpdateData(userID, userID, map[string]any{"generation_index": index})
		if progressID > 0 && (index%10 == 0 || index == len(collected)) {
			_, _, _ = editMessageText(b, fmt.Sprintf("<i>Generating links... %d/%d</i>", index, len(collected)), &gotgbot.EditMessageTextOpts{
				ChatId:    dmChatID,
				MessageId: progressID,
				ParseMode: "HTML",
			})
		}
	}

	store.Clear(userID, userID)
	if progressID > 0 {
		_, _, _ = editMessageText(b, fmt.Sprintf("Anime links completed: %d/%d.", len(collected), len(collected)), &gotgbot.EditMessageTextOpts{
			ChatId:    dmChatID,
			MessageId: progressID,
		})
	}
	if pMid, ok := database.ToInt64(data["prompt_message_id"]); ok {
		safeDeleteMessage(b, dmChatID, pMid)
	}
}

func shouldReceiveAnimeMessage(msg *gotgbot.Message, state string, sessionChatID int64) bool {
	if msg == nil || msg.From == nil || msg.Chat.Type != "private" {
		return false
	}
	if state != StateAnimeWaiting && state != StateAnimeCollecting {
		return false
	}
	if strings.HasPrefix(msg.Text, "/") {
		return false
	}
	return sessionChatID != 0
}

func HandleAnimeMessageInput(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, store *fsm.MemoryStorage) bool {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil || !services.IsOwner(msg.From.Id, settings) || msg.Chat.Type != "private" {
		return false
	}
	userID := msg.From.Id
	animeRecvMu.Lock()
	mu, ok := animeRecvLocks[userID]
	if !ok {
		mu = &sync.Mutex{}
		animeRecvLocks[userID] = mu
	}
	animeRecvMu.Unlock()

	mu.Lock()
	defer mu.Unlock()

	st := store.GetState(userID, userID)
	data := store.GetData(userID, userID)
	sessChat, _ := database.ToInt64(data["session_chat_id"])
	if !shouldReceiveAnimeMessage(msg, st, sessChat) {
		return false
	}

	store.SetState(userID, userID, StateAnimeCollecting)
	existing, _ := data["collected"].([]animeCollectedItem)
	collected := append([]animeCollectedItem(nil), existing...)

	srcID, fromStorage := sourceChannelMessageID(msg, settings.SourceChannelID)
	replyText := msg.Text
	entities := msg.Entities
	if msg.Caption != "" || len(msg.CaptionEntities) > 0 {
		replyText = msg.Caption
		entities = msg.CaptionEntities
	}
	fileName := ""
	if msg.Document != nil {
		fileName = msg.Document.FileName
	}

	item := animeCollectedItem{
		SourceMessageID:    srcID,
		FromStorageChannel: fromStorage,
		OriginalChatID:     msg.Chat.Id,
		OriginalMessageID:  msg.MessageId,
		Buttons:            extractCompactURLButtons(msg),
		ReplyText:          replyText,
		ReplyEntities:      append([]gotgbot.MessageEntity(nil), entities...),
		FileName:           fileName,
	}
	for _, old := range collected {
		if old.OriginalMessageID == item.OriginalMessageID && old.OriginalChatID == item.OriginalChatID {
			return true
		}
	}
	collected = append(collected, item)
	store.UpdateData(userID, userID, map[string]any{"collected": collected})
	scheduleAnimePanel(b, userID, store)

	pChat, ok := database.ToInt64(data["prompt_chat_id"])
	if !ok || pChat == 0 {
		pChat = msg.Chat.Id
	}
	if pMid, ok := database.ToInt64(data["prompt_message_id"]); ok {
		safeDeleteMessage(b, pChat, pMid)
	}
	return true
}
