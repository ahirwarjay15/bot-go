package main

import (
	"encoding/json"
	"log/slog"
	"sync"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/services"
)

// Route owner interactions in polling arrival order, before the library starts
// concurrent goroutines. A mutex acquired inside a handler cannot ensure FIFO.
type orderedOwnerDispatcher struct {
	dispatcher *ext.Dispatcher
	settings   *config.Settings
	done       chan struct{}
}

func newOrderedOwnerDispatcher(d *ext.Dispatcher, settings *config.Settings) *orderedOwnerDispatcher {
	return &orderedOwnerDispatcher{dispatcher: d, settings: settings, done: make(chan struct{})}
}

func (d *orderedOwnerDispatcher) Start(b *gotgbot.Bot, updates <-chan json.RawMessage) {
	defer close(d.done)
	regular := make(chan json.RawMessage)
	owner := make(chan gotgbot.Update, ext.DefaultMaxRoutines)
	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		d.dispatcher.Start(b, regular)
	}()
	go func() {
		defer workers.Done()
		for update := range owner {
			if err := d.dispatcher.ProcessUpdate(b, &update, nil); err != nil {
				slog.Error("Owner update handler error", "err", err)
			}
		}
	}()
	for raw := range updates {
		var update gotgbot.Update
		if err := json.Unmarshal(raw, &update); err == nil {
			var userID int64
			if update.Message != nil && update.Message.From != nil {
				userID = update.Message.From.Id
			} else if update.CallbackQuery != nil {
				userID = update.CallbackQuery.From.Id
			}
			if userID != 0 && services.IsOwner(userID, d.settings) {
				owner <- update
				continue
			}
		}
		regular <- raw
	}
	close(owner)
	close(regular)
	workers.Wait()
}

func (d *orderedOwnerDispatcher) Stop() {
	<-d.done
	d.dispatcher.Stop()
}
