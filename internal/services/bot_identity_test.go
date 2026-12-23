package services

import (
	"testing"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

func TestGetBotIdentityReusesCachedIdentity(t *testing.T) {
	botID := int64(987654321)
	want := &gotgbot.User{Id: botID, Username: "cached_bot"}
	identityMu.Lock()
	identityCache[botID] = want
	identityMu.Unlock()
	defer func() {
		identityMu.Lock()
		delete(identityCache, botID)
		identityMu.Unlock()
	}()

	bot := &gotgbot.Bot{}
	bot.Id = botID
	got, err := GetBotIdentity(bot)
	if err != nil {
		t.Fatalf("GetBotIdentity() error = %v", err)
	}
	if got != want {
		t.Fatalf("cached identity pointer was not reused: got %p want %p", got, want)
	}
}

func TestGetBotIdentityHandlesNilBot(t *testing.T) {
	got, err := GetBotIdentity(nil)
	if err != nil || got != nil {
		t.Fatalf("GetBotIdentity(nil) = %v, %v; want nil, nil", got, err)
	}
}

func TestGetBotIdentityRejectsDisabledTokenCheckPlaceholder(t *testing.T) {
	botID := int64(987654322)
	want := &gotgbot.User{Id: botID, FirstName: "Luffy", Username: "real_bot"}
	identityMu.Lock()
	identityCache[botID] = want
	identityMu.Unlock()
	defer func() {
		identityMu.Lock()
		delete(identityCache, botID)
		identityMu.Unlock()
	}()
	bot := &gotgbot.Bot{User: gotgbot.User{Id: botID, FirstName: "<missing>", Username: "<missing>"}}
	got, err := GetBotIdentity(bot)
	if err != nil || got != want {
		t.Fatalf("placeholder returned instead of real identity: %v, %v", got, err)
	}
}
