package handlers

import (
	"context"
	"encoding/json"
	"slices"
	"sync"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	"github.com/ahirwarjay15/bot-go/internal/services"
)

// CommandPages belongs to one dispatcher. Keep only the current UI, never a
// navigation stack. Discard old cache entries without an idle cleanup worker.
type CommandPages struct {
	mu    sync.Mutex
	pages map[fsm.Key][]int64
}

type commandClient struct {
	gotgbot.BotClient
	mu             sync.Mutex
	chat           int64
	closed         bool
	confirmed      bool
	fresh, cleanup []int64
}

func (c *commandClient) RequestWithContext(ctx context.Context, token, method string, p map[string]any, o *gotgbot.RequestOpts) (json.RawMessage, error) {
	if p["chat_id"] != c.chat || services.IsDeliveryContent(ctx) {
		return c.BotClient.RequestWithContext(ctx, token, method, p, o)
	}
	switch method {
	case "deleteMessage", "deleteMessages":
		c.mu.Lock()
		if !c.closed {
			if id, ok := p["message_id"].(int64); ok {
				c.cleanup = append(c.cleanup, id)
			}
			if ids, ok := p["message_ids"].([]int64); ok {
				c.cleanup = append(c.cleanup, ids...)
			}
			c.mu.Unlock()
			return json.RawMessage("true"), nil
		}
		c.mu.Unlock()
	case "sendMessage", "sendPhoto", "sendAnimation", "sendDocument", "copyMessage":
		raw, err := c.BotClient.RequestWithContext(ctx, token, method, p, o)
		var result struct {
			ID int64 `json:"message_id"`
		}
		if err == nil && json.Unmarshal(raw, &result) == nil && result.ID > 0 {
			c.mu.Lock()
			if !c.closed {
				c.confirmed = true
				if method != "copyMessage" && method != "sendDocument" && p["text"] != pickerOpening {
					c.fresh = append(c.fresh, result.ID)
				}
			}
			c.mu.Unlock()
		}
		return raw, err
	}
	return c.BotClient.RequestWithContext(ctx, token, method, p, o)
}

// Begin works on a request-local bot copy. A failed send leaves the visible
// page intact. Batch the command and superseded UI in one deleteMessages call.
func (pages *CommandPages) Begin(bot *gotgbot.Bot, msg *gotgbot.Message, store *fsm.MemoryStorage, cmd string) (*gotgbot.Bot, func()) {
	key := fsm.Key{ChatID: msg.Chat.Id, UserID: msg.From.Id}
	state := store.GetState(key.ChatID, key.UserID)
	data := store.GetData(key.ChatID, key.UserID)
	client := &commandClient{BotClient: bot.BotClient, chat: key.ChatID}
	local := *bot
	local.BotClient = client
	return &local, func() {
		client.mu.Lock()
		client.closed = true
		client.mu.Unlock()
		if !client.confirmed {
			return
		}
		if state == StateShortenerWaitingURL && cmd != "shortener" && store.GetState(key.ChatID, key.UserID) == state {
			store.Clear(key.ChatID, key.UserID)
		}
		ids := append(client.cleanup, msg.MessageId)
		// If the picker opening failed, its feature prompt was rolled back. Keep
		// the previous page and its state until a replacement really exists.
		if len(client.fresh) == 1 && slices.Contains(client.cleanup, client.fresh[0]) {
			safeDeleteMessage(bot, key.ChatID, client.fresh[0])
			return
		}
		next := store.GetState(key.ChatID, key.UserID)
		// Keep controls for collections that explicitly reject a command switch.
		keep := state != "" && state == next && state != StateSettingWaiting && cmd != "cancel" && cmd != "file" && cmd != "batch" && cmd != "anime" && cmd != "link_channel"
		if (state == StateSettingWaiting || state == "" || state == StateAnimeChannel && !keep) && cmd != "cancel" && cmd != "done" {
			if state == StateAnimeChannel && next != StateAnimeChannel {
				dismissReplyKeyboard(bot, key.ChatID)
				if mid, ok := data["anime_channel_prompt_id"].(int64); ok {
					ids = append(ids, mid)
				}
			}
			if data["field"] == "forcejoin_wait_chat" {
				dismissReplyKeyboard(bot, key.ChatID)
			}
			refs, _ := data["temporary_prompt_ids"].([]trackedPromptRef)
			for _, ref := range refs {
				if ref.ChatID == key.ChatID {
					ids = append(ids, ref.MessageID)
				}
			}
			if next == state && (state == StateSettingWaiting || state == "") && directSettingPrompts[cmd].Field == "" {
				store.Clear(key.ChatID, key.UserID)
			}
		}
		fresh := client.fresh
		// Broadcast confirmations control a durable draft. Generated URLs are
		// owner output, just like exported files and delivered copies.
		if cmd == "broadcast" || cmd == "pin_broadcast" || cmd == "shortener" && next != StateShortenerWaitingURL {
			fresh = nil
		}
		pages.mu.Lock()
		if pages.pages == nil {
			pages.pages = make(map[fsm.Key][]int64)
		}
		if keep {
			previous := pages.pages[key]
			if len(previous) > 1 {
				ids = append(ids, previous[1:]...)
				previous = previous[:1]
			}
			fresh = append(previous, fresh...)
		} else {
			ids = append(ids, pages.pages[key]...)
		}
		if len(pages.pages) >= 16384 {
			for k := range pages.pages {
				delete(pages.pages, k)
				break
			}
		}
		if len(fresh) == 0 {
			delete(pages.pages, key)
		} else {
			pages.pages[key] = fresh
		}
		pages.mu.Unlock()
		_ = services.DeleteScheduledMessages(context.Background(), bot, key.ChatID, ids)
	}
}

// Only a usable Force Sub post should replace the previous command page.
func (c *commandClient) forgetGateFrame(id int64) {
	c.mu.Lock()
	if i := slices.Index(c.fresh, id); i >= 0 {
		c.fresh = slices.Delete(c.fresh, i, i+1)
		if len(c.fresh) == 0 {
			c.confirmed = false
		}
	}
	c.mu.Unlock()
}

// A temporary gate frame must be deleted immediately, outside the end-of-command
// batch. Forget only that frame so it cannot become the next command's old UI.
func deleteGateFrame(tasks *sync.WaitGroup, bot *gotgbot.Bot, chatID, id int64) {
	if id <= 0 {
		return
	}
	if c, ok := bot.BotClient.(*commandClient); ok && c.chat == chatID {
		c.forgetGateFrame(id)
		direct := *bot
		direct.BotClient = c.BotClient
		bot = &direct
	}
	tasks.Go(func() { safeDeleteMessage(bot, chatID, id) })
}

// A Verify callback can replace the prompt between two /start commands.
// Only advance an exact match, never overwrite a newer page.
func (pages *CommandPages) replaceGatePost(userID, oldID, newID int64) {
	if pages == nil || oldID <= 0 {
		return
	}
	key := fsm.Key{ChatID: userID, UserID: userID}
	pages.mu.Lock()
	defer pages.mu.Unlock()
	ids := pages.pages[key]
	if i := slices.Index(ids, oldID); i >= 0 {
		if newID > 0 {
			ids[i] = newID
		} else if len(ids) == 1 {
			delete(pages.pages, key)
		} else {
			pages.pages[key] = slices.Delete(ids, i, i+1)
		}
	}
}
