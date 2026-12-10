package services

import (
	"sync"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

var (
	identityMu    sync.RWMutex
	identityCache = make(map[int64]*gotgbot.User)
)

// GetBotIdentity returns the cached bot User identity, falling back to Telegram getMe.
func GetBotIdentity(bot *gotgbot.Bot) (*gotgbot.User, error) {
	if bot == nil {
		return nil, nil
	}
	if bot.Username != "" {
		u := bot.User
		return &u, nil
	}
	identityMu.RLock()
	cached := identityCache[bot.Id]
	identityMu.RUnlock()
	if cached != nil && cached.Username != "" {
		return cached, nil
	}
	me, err := bot.GetMe(nil)
	if err != nil {
		return nil, err
	}
	identityMu.Lock()
	identityCache[bot.Id] = me
	identityMu.Unlock()
	return me, nil
}
