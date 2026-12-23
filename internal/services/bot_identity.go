package services

import (
	"fmt"
	"strings"
	"sync"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

var (
	identityMu    sync.RWMutex
	identityCache = make(map[int64]*gotgbot.User)
)

// validBotIdentity rejects the sentinel values used by DisableTokenCheck.
func validBotIdentity(user *gotgbot.User) bool {
	if user == nil {
		return false
	}
	username := strings.TrimSpace(user.Username)
	name := strings.TrimSpace(user.FirstName)
	return username != "" && !strings.EqualFold(username, "<missing>") &&
		!strings.EqualFold(name, "<missing>")
}

// GetBotIdentity returns the cached bot User identity, falling back to Telegram getMe.
func GetBotIdentity(bot *gotgbot.Bot) (*gotgbot.User, error) {
	if bot == nil {
		return nil, nil
	}
	if validBotIdentity(&bot.User) {
		u := bot.User
		return &u, nil
	}
	identityMu.RLock()
	cached := identityCache[bot.Id]
	identityMu.RUnlock()
	if validBotIdentity(cached) {
		return cached, nil
	}
	me, err := bot.GetMe(nil)
	if err != nil {
		return nil, err
	}
	if !validBotIdentity(me) {
		return nil, fmt.Errorf("Telegram returned an incomplete bot identity")
	}
	identityMu.Lock()
	identityCache[bot.Id] = me
	identityMu.Unlock()
	return me, nil
}
