package handlers

import (
	"context"
	"encoding/json"
	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Propagate cancellation through all Telegram operations, including the
// shared flood gate, without losing custom content or entity context values.
type generationClient struct {
	gotgbot.BotClient
	run context.Context
}

func (c generationClient) RequestWithContext(ctx context.Context, token, method string, p map[string]any, o *gotgbot.RequestOpts) (json.RawMessage, error) {
	if err := c.run.Err(); err != nil {
		return nil, err
	}
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.run, cancel)
	defer stop()
	return c.BotClient.RequestWithContext(request, token, method, p, o)
}

type generationRun struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func startGeneration(b *gotgbot.Bot, id int64, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) {
	run, cancel := context.WithCancel(context.Background())
	active := &generationRun{cancel, make(chan struct{})}
	store.UpdateData(id, id, map[string]any{"generation_run": active})
	local := *b
	local.BotClient = generationClient{b.BotClient, run}
	go func() {
		defer close(active.done)
		defer cancel()
		runAnimeGeneration(run, &local, id, settings, db, store)
	}()
}

// Called under the owner's dispatcher lock. Drain the worker before allowing
// a new collection to take over the same session. Link journals are retained.
func CancelGeneration(b *gotgbot.Bot, msg *gotgbot.Message, db *database.Database, store *fsm.MemoryStorage) bool {
	id := msg.From.Id
	if msg.Chat.Id != id || store.GetState(id, id) != StateAnimeGenerating {
		return false
	}
	data := store.GetData(id, id)
	if run, _ := data["generation_run"].(*generationRun); run != nil {
		run.cancel()
		<-run.done
	}
	if _, err := db.DB.Collection("anime_generation_sessions").DeleteOne(context.Background(), bson.M{"_id": animeSessionKey(b.Id, id)}); err != nil {
		store.UpdateData(id, id, map[string]any{"generation_running": false})
		_, _ = b.SendMessage(id, "Generation stopped. I could not clear the saved session. Send /cancel again.", nil)
		return true
	}
	store.Clear(id, id)
	if _, err := b.SendMessage(id, "Anime link generation cancelled. Published links are unchanged.", nil); err == nil {
		for _, field := range []string{"panel_message_id", "retry_prompt_id", "prompt_message_id"} {
			if mid, ok := database.ToInt64(data[field]); ok {
				safeDeleteMessage(b, id, mid)
			}
		}
	}
	return true
}
