package handlers

import (
	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"strings"
	"testing"
	"time"
)

func TestAdminCommandsRejectNonOwnerBeforeIO(t *testing.T) {
	cfg := &config.Settings{OwnerIDs: []int64{71, 72}}
	if !services.IsOwner(72, cfg) || services.IsOwner(70, cfg) || len(services.UserCommands) != 1 || services.UserCommands[0].Command != "start" {
		t.Fatal("owner/menu mismatch")
	}
	msg := &gotgbot.Message{From: &gotgbot.User{Id: 70}, Chat: gotgbot.Chat{Id: 70, Type: "private"}}
	c := &ext.Context{EffectiveMessage: msg}
	for _, fn := range []func(*gotgbot.Bot, *ext.Context, *config.Settings, *database.Database) error{HandleSettingsCommand, HandleBroadcastCommand, HandleBanUser, HandleUnbanUser, HandleAddMod, HandleDelMod, HandleStatsCommand, HandleExportDatabase, HandleExportFiles, HandleSetStart, HandleSetStartText, HandleSetInvalid, HandleSetInvalidText, HandleSetAutoDelete, HandleSetAutoDeleteMin, HandleSetNotice, HandleSetAfterDelete, HandleSetAfterDeleteText, HandleSetAfterDeleteButton, HandleSetShortener} {
		if err := fn(nil, c, cfg, nil); err != nil {
			t.Fatal(err)
		}
	}
	store := fsm.NewMemoryStorage()
	for _, fn := range []func(*gotgbot.Bot, *ext.Context, *config.Settings, *database.Database, *fsm.MemoryStorage) error{HandleFileCommand, HandleAnimeCommand, HandleBatchCommand, HandleShortenerCommand} {
		if err := fn(nil, c, cfg, nil, store); err != nil {
			t.Fatal(err)
		}
	}
	for _, state := range []string{StateAnimeWaiting, StateFileCollecting, StateBatchWaitingFirst, StateSettingWaiting, StateShortenerWaitingURL} {
		store.SetState(70, 70, state)
		HandleFileMessageInput(nil, c, cfg, store)
		HandleAnimeMessageInput(nil, c, cfg, store)
		HandleBatchInput(nil, c, cfg, nil, store)
		HandleSettingsInput(nil, c, cfg, nil, store)
		HandleShortenerURLInput(nil, c, cfg, nil, store)
	}
}
func TestStaleCollectionPanel(t *testing.T) {
	store := fsm.NewMemoryStorage()
	store.SetState(10, 10, StateFileCollecting)
	store.UpdateData(10, 10, map[string]any{"panel_message_id": int64(8)})
	q := &gotgbot.CallbackQuery{From: gotgbot.User{Id: 10}, Data: "file:generate", Message: gotgbot.Message{Chat: gotgbot.Chat{Id: 10}, MessageId: 8}}
	if !currentCollectionPanel(q, store) {
		t.Fatal("valid callback rejected")
	}
	store.UpdateData(10, 10, map[string]any{"panel_message_id": int64(9)})
	if currentCollectionPanel(q, store) {
		t.Fatal("stale callback accepted")
	}
}
func TestOwnerPanelFormatting(t *testing.T) {
	if got := FormatSettingsPage("settings\n\n\nHelp"); got != "<b><u>SETTINGS</u></b>\n\n<i>Help</i>" {
		t.Fatal(got)
	}
	for _, row := range settingsHomeKB().InlineKeyboard {
		for _, b := range row {
			if strings.HasPrefix(b.Text, "❮❮") {
				t.Fatal("unexpected back")
			}
		}
	}
	buttons := SettingsKB([][]kbButton{{{"ADD", "settings:add"}, {"BACK", "settings:home"}}}).InlineKeyboard[0]
	if !strings.HasPrefix(buttons[0].Text, "✚ ") || !strings.HasPrefix(buttons[1].Text, "❮❮ ") {
		t.Fatal(buttons)
	}
}

func TestAnimeAutomationButtonAndRetry(t *testing.T) {
	button := animePanelKeyboard().InlineKeyboard[0][0]
	if button.Text != "GENERATE LINKS" || button.CallbackData != "anime:generate" {
		t.Fatal("external link generator cannot find the button")
	}
	m := fsm.NewMemoryStorage()
	m.SetState(7, 7, StateAnimeGenerating)
	m.UpdateData(7, 7, map[string]any{"retry_prompt_id": int64(99)})
	q := &gotgbot.CallbackQuery{From: gotgbot.User{Id: 7}, Data: "anime:retry", Message: gotgbot.Message{Chat: gotgbot.Chat{Id: 7}, MessageId: 99}}
	if !currentCollectionPanel(q, m) {
		t.Fatal("recovery prompt rejected")
	}
	m.UpdateData(7, 7, map[string]any{"retry_prompt_id": nil})
	if currentCollectionPanel(q, m) {
		t.Fatal("duplicate retry")
	}
}

func TestSettingsHomeActualIdentityAndPlaceholder(t *testing.T) {
	got := settingsHomeText(&gotgbot.User{FirstName: "Luffy & Co", Username: "LuffyBot"})
	if !strings.HasPrefix(got, "<b><u>SETTINGS</u></b>\n\n") || !strings.Contains(got, `<a href="https://t.me/LuffyBot">Luffy &amp; Co</a>`) {
		t.Fatal(got)
	}
	placeholder := settingsHomeText(&gotgbot.User{FirstName: "<missing>", Username: "<missing>"})
	if strings.Contains(placeholder, "missing") || strings.Contains(placeholder, "https://t.me/") {
		t.Fatal(placeholder)
	}
}

func TestAnimeStableMediaAndOriginIdentity(t *testing.T) {
	first := animeCollectedItem{OriginalChatID: 11, OriginalMessageID: 100, FileUniqueID: "same-file"}
	repeated := animeCollectedItem{OriginalChatID: 11, OriginalMessageID: 101, FileUniqueID: "same-file"}
	if animeDeliveryKey(1, -10043, "job-a", first) != animeDeliveryKey(1, -10043, "job-a", repeated) {
		t.Fatal("same file can be published twice")
	}
	repeated.FileUniqueID = "another-file"
	if animeDeliveryKey(1, -10043, "job-a", first) == animeDeliveryKey(1, -10043, "job-a", repeated) {
		t.Fatal("distinct files would be skipped")
	}
	first.FileUniqueID, repeated.FileUniqueID = "", ""
	first.OriginChatID, repeated.OriginChatID = -100, -100
	first.OriginMessageID, repeated.OriginMessageID = 42, 42
	if animeDeliveryKey(1, -10043, "job-a", first) != animeDeliveryKey(1, -10043, "job-a", repeated) {
		t.Fatal("forwarded source duplicate not detected")
	}
}

func TestAnimeDedupDoesNotSuppressNewCollection(t *testing.T) {
	item := animeCollectedItem{FileUniqueID: "same-media"}
	scopeA := animeCollectionScope(11, 100)
	scopeB := animeCollectionScope(11, 101)
	if animeDeliveryKey(1, -10043, scopeA, item) == animeDeliveryKey(1, -10043, scopeB, item) {
		t.Fatal("completed collection suppresses a new job")
	}
	if animeDeliveryKey(1, -10043, scopeA, item) == animeDeliveryKey(1, -10043, animeCollectionScope(12, 100), item) {
		t.Fatal("different owners share a checkpoint")
	}
	if animeDeliveryKey(1, -10043, scopeA, item) != animeDeliveryKey(1, -10043, animeCollectionScope(11, 100), item) {
		t.Fatal("retry changed checkpoint")
	}
}

func TestAnimeLegacySessionCheckpointAge(t *testing.T) {
	start := time.Unix(100, 0)
	old := animeLinkRecord{CreatedAt: start.Add(-time.Minute), UpdatedAt: start.Add(-time.Second)}
	if animeLegacyRecordBelongsToSession(old, start) {
		t.Fatal("historical send would suppress new collection")
	}
	old.UpdatedAt = start.Add(time.Second)
	if !animeLegacyRecordBelongsToSession(old, start) {
		t.Fatal("pending collection would resend an existing checkpoint")
	}
	if !animeLegacyRecordBelongsToSession(animeLinkRecord{}, start) {
		t.Fatal("unknown checkpoint must not be replayed blindly")
	}
}

func TestAnimeDestinationSeparatesCheckpoints(t *testing.T) {
	item := animeCollectedItem{FileUniqueID: "one"}
	if animeDeliveryKey(1, -1001, "job", item) == animeDeliveryKey(1, -1002, "job", item) {
		t.Fatal("different destinations share a checkpoint")
	}
	if animeChannelPickerKeyboard().Keyboard[0][0].RequestChat.RequestId != animeChannelRequestID {
		t.Fatal("wrong channel picker request")
	}
}

func TestAnimeChannelPickerManageChatFilter(t *testing.T) {
	request := animeChannelPickerKeyboard().Keyboard[0][0].RequestChat
	if !request.ChatIsChannel || request.UserAdministratorRights == nil || !request.UserAdministratorRights.CanManageChat || request.UserAdministratorRights.CanPostMessages {
		t.Fatal("anime picker must use the same manage-chat filter as Force Sub")
	}
}
