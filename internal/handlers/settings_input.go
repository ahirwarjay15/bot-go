package handlers

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"slices"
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
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func HandleSettingsCancel(b *gotgbot.Bot, ctx *ext.Context, store *fsm.MemoryStorage) bool {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return false
	}
	if store.GetState(msg.Chat.Id, msg.From.Id) != StateSettingWaiting {
		return false
	}
	pending := store.GetData(msg.Chat.Id, msg.From.Id)
	backAction, _ := pending["input_back_action"].(string)
	if backAction == "" {
		backAction = "home"
	}
	RemoveTemporaryPrompts(b, pending)
	RemoveInputPrompt(b, pending)
	ClearStatePreservingPrompts(store, msg.Chat.Id, msg.From.Id)
	TrackedAnswer(b, store, msg.Chat.Id, msg.From.Id, "Input cancelled. Use Back to return to settings.", "",
		SettingsKB([][]kbButton{{{"❮❮ BACK", "settings:" + backAction}}}),
	)
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	return true
}

func HandleButtonSettingsReplyKeyboard(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) bool {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil || msg.Text == "" || strings.HasPrefix(msg.Text, "/") {
		return false
	}
	if store.GetState(msg.Chat.Id, msg.From.Id) != "" {
		return false
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return false
	}
	value := strings.TrimSpace(msg.Text)
	data := store.GetData(msg.Chat.Id, msg.From.Id)
	kind, _ := data["button_panel_kind"].(string)
	if kind != "start" && kind != "invalid" {
		return false
	}

	if value == "❮❮ BACK" {
		RemoveTemporaryPrompts(b, data)
		ClearStatePreservingPrompts(store, msg.Chat.Id, msg.From.Id)
		var parentText string
		var parentKB *gotgbot.InlineKeyboardMarkup
		if kind == "start" {
			parentText = FormatSettingsPage("START\nCustomize bot's start message using the following options.")
			parentKB = SettingsKB([][]kbButton{
				{{"BUTTON", "settings:start_button"}, {"CAPTION", "settings:start_text"}},
				{{"MEDIA", "settings:start_poster"}, {"ABOUT", "settings:start_about"}},
				{{"❮❮ BACK", "settings:home"}},
			})
		} else {
			parentText = FormatSettingsPage("INVALID\nSet a response for users who send normal messages to the bot.")
			parentKB = SettingsKB([][]kbButton{
				{{"DISABLE/ENABLE", "settings:invalid_toggle"}},
				{{"TEXT", "settings:invalid_text"}, {"BUTTON", "settings:invalid_button"}},
				{{"MEDIA", "settings:invalid_poster"}, {"ABOUT", "settings:invalid_about_toggle"}},
				{{"❮❮ BACK", "settings:home"}},
			})
		}
		parent, err := b.SendMessage(msg.Chat.Id, parentText, &gotgbot.SendMessageOpts{
			ParseMode:          "HTML",
			ReplyMarkup:        gotgbot.ReplyKeyboardRemove{RemoveKeyboard: true},
			LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
		})
		if err == nil && parent != nil && parentKB != nil {
			_, _, _ = b.EditMessageReplyMarkup(&gotgbot.EditMessageReplyMarkupOpts{
				ChatId:      parent.Chat.Id,
				MessageId:   parent.MessageId,
				ReplyMarkup: *parentKB,
			})
		}
		return true
	}

	isStart := kind == "start"
	cfgKey := "invalid_post"
	labelKind := "Invalid"
	if isStart {
		cfgKey = "start_message"
		labelKind = "Start"
	}

	switch value {
	case "1 ON ✅", "1 OFF ❌", "2 ON ✅", "2 OFF ❌", "3 ON ✅", "3 OFF ❌":
		idx := value[:1]
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": cfgKey}).Decode(&cfg)
		key := fmt.Sprintf("button%s_enabled", idx)
		enabled := false
		if v, ok := cfg[key].(bool); ok {
			enabled = v
		} else if idx == "1" {
			if isStart {
				enabled, _ = cfg["button_enabled"].(bool)
			} else {
				bt, _ := cfg["button_text"].(string)
				bu, _ := cfg["button_url"].(string)
				enabled = bt != "" && bu != ""
			}
		}
		if enabled {
			defs := bson.M{"enabled": false}
			if isStart {
				defs = bson.M{"enabled": true, "text": DefaultSettingsStartText}
			}
			if err := PatchSetting(bg, db.DB, cfgKey, bson.M{key: false}, defs); err != nil {
				_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
				return true
			}
			pData := store.GetData(msg.Chat.Id, msg.From.Id)
			pChat, _ := database.ToInt64(pData["button_panel_chat_id"])
			pMid, _ := database.ToInt64(pData["button_panel_message_id"])
			SendButtonSettingsReplyPanel(bg, b, msg, db.DB, kind, pChat, pMid)
		} else {
			store.SetState(msg.Chat.Id, msg.From.Id, StateSettingWaiting)
			store.UpdateData(msg.Chat.Id, msg.From.Id, map[string]any{
				"field":        fmt.Sprintf("%s_button_%s_text", kind, idx),
				"button_index": idx,
				"panel_kind":   kind,
			})
			TrackedAnswer(b, store, msg.Chat.Id, msg.From.Id, fmt.Sprintf("Send text for %s Button %s.", labelKind, idx), "", nil)
		}
		return true

	case "1 BUTTON", "2 BUTTON":
		idx := value[:1]
		store.SetState(msg.Chat.Id, msg.From.Id, StateSettingWaiting)
		store.UpdateData(msg.Chat.Id, msg.From.Id, map[string]any{
			"field":        fmt.Sprintf("%s_button_%s_text", kind, idx),
			"button_index": idx,
			"panel_kind":   kind,
		})
		TrackedAnswer(b, store, msg.Chat.Id, msg.From.Id, fmt.Sprintf("Send text for %s Button %s.", labelKind, idx), "", nil)
		return true
	}
	return false
}

func HandleSettingsInput(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) bool {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return false
	}
	chatID := msg.Chat.Id
	userID := msg.From.Id
	if store.GetState(chatID, userID) != StateSettingWaiting {
		return false
	}
	data := store.GetData(chatID, userID)
	field, _ := data["field"].(string)

	firstToken := ""
	if parts := strings.Fields(msg.Text); len(parts) > 0 {
		firstToken = strings.ToLower(parts[0])
	}
	if strings.HasPrefix(msg.Text, "/") && !(field == "animation_frames_collect" && firstToken == "/done") {
		return false
	}

	bg := context.Background()
	if !services.IsOwner(userID, settings) {
		return true
	}
	value := strings.TrimSpace(msg.Text)

	buttonLabelFields := map[string]bool{
		"custom_button_text":         true,
		"forcejoin_label":            true,
		"forcejoin_verify_text":      true,
		"start_button_text":          true,
		"invalid_button_text":        true,
		"after_text_button":          true,
		"after_callback_button_text": true,
	}
	dynamicBtnLabel := (strings.HasPrefix(field, "start_button_") || strings.HasPrefix(field, "invalid_button_")) && strings.HasSuffix(field, "_text")
	if buttonLabelFields[field] || dynamicBtnLabel {
		if !ValidButtonText(value) {
			TrackedAnswer(b, store, chatID, userID, "Button text must be between 1 and 64 characters.", "", nil)
			return true
		}
	}

	if (field == "forcejoin_wait_chat" || field == "forcejoin_wait_mode") && strings.EqualFold(value, "cancel") {
		pending := store.GetData(chatID, userID)
		pChat, _ := database.ToInt64(pending["forcejoin_panel_chat_id"])
		pMid, _ := database.ToInt64(pending["forcejoin_panel_message_id"])
		RemoveTemporaryPrompts(b, pending)
		RemoveInputPrompt(b, pending)
		ClearStatePreservingPrompts(store, chatID, userID)
		safeDeleteMessage(b, chatID, msg.MessageId)
		dismissReplyKeyboard(b, chatID)
		if pChat != 0 && pMid > 0 {
			panelText, panelMarkup := BuildForceJoinPage(bg, db.DB, settings)
			RefreshSettingsPanel(b, pChat, pMid, panelText, panelMarkup)
		}
		return true
	}

	if field == "forcejoin_wait_chat" {
		if strings.EqualFold(value, "other links") || value == "ᴏᴛʜᴇʀ ʟɪɴᴋꜱ" {
			pending := store.GetData(chatID, userID)
			dismissReplyKeyboard(b, chatID)
			safeDeleteMessage(b, chatID, msg.MessageId)
			store.SetState(chatID, userID, StateSettingWaiting)
			store.UpdateData(chatID, userID, map[string]any{
				"field":                      "forcejoin_other_label",
				"forcejoin_panel_chat_id":    pending["forcejoin_panel_chat_id"],
				"forcejoin_panel_message_id": pending["forcejoin_panel_message_id"],
			})
			kb := &gotgbot.InlineKeyboardMarkup{
				InlineKeyboard: [][]gotgbot.InlineKeyboardButton{{{Text: "DEFAULT", CallbackData: "settings:forcejoin_other_default"}}},
			}
			TrackedAnswer(b, store, chatID, userID, "Send the button text, or choose DEFAULT for automatic Join numbering.", "", kb)
			return true
		}

		shared := msg.ChatShared
		var forwardedChatID int64
		if msg.ForwardOrigin != nil {
			merged := msg.ForwardOrigin.MergeMessageOrigin()
			switch merged.Type {
			case "channel":
				if merged.Chat != nil {
					forwardedChatID = merged.Chat.Id
				}
			case "chat":
				if merged.SenderChat != nil {
					forwardedChatID = merged.SenderChat.Id
				}
			}
		}
		if shared == nil && forwardedChatID == 0 {
			TrackedAnswer(b, store, chatID, userID, "Please use the Group/Channel buttons or forward a message from that Group/Channel with its Forward tag. Send /cancel to stop.", "", nil)
			return true
		}
		dismissReplyKeyboard(b, chatID)
		safeDeleteMessage(b, chatID, msg.MessageId)

		expectedType := ""
		var targetChatID int64
		if shared != nil {
			if shared.RequestId != 5101 && shared.RequestId != 5102 {
				TrackedAnswer(b, store, chatID, userID, "That chat selection expired. Open /settings → Force Sub → Add again.", "", nil)
				ClearStatePreservingPrompts(store, chatID, userID)
				return true
			}
			if shared.RequestId == 5102 {
				expectedType = "channel"
			} else {
				expectedType = "group"
			}
			targetChatID = shared.ChatId
		} else {
			targetChatID = forwardedChatID
		}

		me, _ := services.GetBotIdentity(b)
		chat, chatErr := b.GetChatWithContext(bg, targetChatID, nil)
		if chatErr != nil || chat == nil {
			cancelForceJoinSetup(bg, b, store, db.DB, settings, chatID, userID, "The bot cannot access this chat. Setup cancelled.")
			return true
		}
		typeAllowed := false
		switch expectedType {
		case "channel":
			typeAllowed = chat.Type == "channel"
		case "group":
			typeAllowed = chat.Type == "group" || chat.Type == "supergroup"
		default:
			typeAllowed = chat.Type == "channel" || chat.Type == "group" || chat.Type == "supergroup"
		}
		if !typeAllowed {
			TrackedAnswer(b, store, chatID, userID, "Please forward a message from a Group or Channel, not a private user chat.", "", nil)
			return true
		}

		cm, cmErr := b.GetChatMemberWithContext(bg, chat.Id, me.Id, nil)
		if cmErr != nil {
			cancelForceJoinSetup(bg, b, store, db.DB, settings, chatID, userID, "The bot cannot access this chat. Setup cancelled.")
			return true
		}
		mergedCM := cm.MergeChatMember()
		if mergedCM.Status != "administrator" && mergedCM.Status != "creator" {
			cancelForceJoinSetup(bg, b, store, db.DB, settings, chatID, userID, "The bot is not an administrator in this chat. Setup cancelled.")
			return true
		}
		if chat.Username == "" && mergedCM.Status != "creator" && !mergedCM.CanInviteUsers {
			TrackedAnswer(b, store, chatID, userID, "The bot is admin but lacks permission to create an approval-required invite link. Enable invite-link permission and try again.", "", nil)
			ClearStatePreservingPrompts(store, chatID, userID)
			return true
		}

		title := chat.Title
		if title == "" {
			title = strconv.FormatInt(chat.Id, 10)
		}
		store.UpdateData(chatID, userID, map[string]any{
			"pending_chat_id":       chat.Id,
			"pending_chat_title":    title,
			"pending_chat_type":     chat.Type,
			"pending_chat_username": chat.Username,
		})
		curData := store.GetData(chatID, userID)
		channels, _ := EffectiveForceJoinChannels(bg, db.DB, settings, nil)
		channelID := strconv.FormatInt(chat.Id, 10)
		for _, ch := range channels {
			if ch == channelID || (chat.Username != "" && ch == "@"+chat.Username) {
				RemoveTemporaryPrompts(b, curData)
				ClearStatePreservingPrompts(store, chatID, userID)
				TrackedAnswer(b, store, chatID, userID, "That Force Sub chat is already configured.", "", gotgbot.ReplyKeyboardRemove{RemoveKeyboard: true})
				return true
			}
		}
		if len(channels) >= 10 {
			RemoveTemporaryPrompts(b, curData)
			ClearStatePreservingPrompts(store, chatID, userID)
			TrackedAnswer(b, store, chatID, userID, "Maximum 10 Force Sub channels/groups are allowed.", "", gotgbot.ReplyKeyboardRemove{RemoveKeyboard: true})
			return true
		}

		if chat.Username == "" {
			store.UpdateData(chatID, userID, map[string]any{
				"pending_forcejoin_chat_id":             chat.Id,
				"pending_forcejoin_channel_id":          channelID,
				"pending_forcejoin_chat_title":          title,
				"pending_forcejoin_chat_type":           chat.Type,
				"pending_forcejoin_selected_message_id": msg.MessageId,
				"pending_forcejoin_panel_chat_id":       curData["forcejoin_panel_chat_id"],
				"pending_forcejoin_panel_message_id":    curData["forcejoin_panel_message_id"],
			})
			modeText := fmt.Sprintf("Choose a mode for <b>%s</b>:", html.EscapeString(title))
			modeMarkup := &gotgbot.InlineKeyboardMarkup{
				InlineKeyboard: [][]gotgbot.InlineKeyboardButton{
					{{Text: "ɴᴏʀᴍᴀʟ ᴍᴏᴅᴇ", CallbackData: "settings:forcejoin_mode:normal"}},
					{{Text: "ʀᴇQᴜᴇꜱᴛ ᴍᴏᴅᴇ", CallbackData: "settings:forcejoin_mode:join_request"}},
				},
			}
			editedCarrier := false
			if cc, ok1 := database.ToInt64(curData["forcejoin_carrier_chat_id"]); ok1 && cc != 0 {
				if cmid, ok2 := database.ToInt64(curData["forcejoin_carrier_message_id"]); ok2 && cmid > 0 {
					if _, _, eErr := editMessageText(b, modeText, &gotgbot.EditMessageTextOpts{
						ChatId:      cc,
						MessageId:   cmid,
						ParseMode:   "HTML",
						ReplyMarkup: *modeMarkup,
					}); eErr == nil {
						editedCarrier = true
					}
				}
			}
			if !editedCarrier {
				TrackedAnswer(b, store, chatID, userID, modeText, "HTML", modeMarkup)
			}
			store.SetState(chatID, userID, StateSettingWaiting)
			store.UpdateData(chatID, userID, map[string]any{"field": "forcejoin_wait_mode"})
			return true
		}

		channels = append(channels, channelID)
		if err := PatchSetting(bg, db.DB, "force_join", bson.M{
			"channels":          channels,
			"channels_override": true,
			"enabled":           len(channels) > 0,
		}, nil); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		if _, err := db.DB.Collection("settings").UpdateOne(
			bg,
			bson.M{"key": "force_join_channel", "channel": channelID},
			bson.M{"$set": bson.M{
				"key":                "force_join_channel",
				"channel":            channelID,
				"button_url":         "https://t.me/" + chat.Username,
				"channel_title":      title,
				"chat_type":          chat.Type,
				"mode":               "normal",
				"metadata_cached_at": time.Now().UTC(),
			}},
			options.UpdateOne().SetUpsert(true),
		); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		RemoveTemporaryPrompts(b, curData)
		safeDeleteMessage(b, chatID, msg.MessageId)
		dismissReplyKeyboard(b, chatID)
		panChat, _ := database.ToInt64(curData["forcejoin_panel_chat_id"])
		panMid, _ := database.ToInt64(curData["forcejoin_panel_message_id"])
		store.Clear(chatID, userID)
		if panChat != 0 && panMid > 0 {
			panelText, panelMarkup := BuildForceJoinPage(bg, db.DB, settings)
			if RefreshSettingsPanel(b, panChat, panMid, panelText, panelMarkup) == 0 {
				_, _ = b.SendMessage(userID, FormatSettingsPage(panelText), &gotgbot.SendMessageOpts{
					ParseMode:   "HTML",
					ReplyMarkup: panelMarkup,
				})
			}
		}
		return true
	}

	if field == "custom_button_text" {
		if !ValidButtonText(value) {
			TrackedAnswer(b, store, chatID, userID, "Button text must be between 1 and 64 characters.", "", nil)
			return true
		}
		store.UpdateData(chatID, userID, map[string]any{
			"custom_button_pending_text": value,
			"field":                      "custom_button_url",
		})
		safeDeleteMessage(b, chatID, msg.MessageId)
		RemoveInputPrompt(b, data)
		prompt := TrackedAnswer(b, store, chatID, userID, "Now send the button URL (https://... or t.me/...).", "", nil)
		if prompt != nil {
			store.UpdateData(chatID, userID, map[string]any{
				"input_prompt_chat_id":    prompt.Chat.Id,
				"input_prompt_message_id": prompt.MessageId,
			})
		}
		return true
	}

	if field == "custom_button_url" {
		normalized := NormalizeHTTPURL(value)
		if normalized == "" {
			TrackedAnswer(b, store, chatID, userID, "Please send a valid http/https URL.", "", nil)
			return true
		}
		prev := store.GetData(chatID, userID)
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "custom_buttons"}).Decode(&cfg)
		btns := customButtonsSlice(cfg)
		if len(btns) >= 2 {
			TrackedAnswer(b, store, chatID, userID, "Maximum 2 custom buttons allowed.", "", nil)
			ClearStatePreservingPrompts(store, chatID, userID)
			return true
		}
		pendingText, _ := prev["custom_button_pending_text"].(string)
		btns = append(btns, bson.M{"text": pendingText, "url": normalized})
		if err := PatchSetting(bg, db.DB, "custom_buttons", bson.M{"buttons": btns}, nil); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		RemoveInputPrompt(b, prev)
		safeDeleteMessage(b, chatID, msg.MessageId)
		if pChat, ok1 := database.ToInt64(prev["custom_panel_chat_id"]); ok1 && pChat != 0 {
			if pMid, ok2 := database.ToInt64(prev["custom_panel_message_id"]); ok2 && pMid > 0 {
				rows := CustomButtonSettingsRows(btns)
				if len(btns) < 2 {
					rows = append(rows, []gotgbot.InlineKeyboardButton{{Text: "✚", CallbackData: "settings:custom_button_add"}})
				}
				rows = append(rows, []gotgbot.InlineKeyboardButton{{Text: "❮❮ BACK", CallbackData: "settings:home"}})
				RefreshSettingsPanel(b, pChat, pMid, "CUSTOM BUTTON\n\nYou can add a custom buttons to your files.", &gotgbot.InlineKeyboardMarkup{InlineKeyboard: rows})
			}
		}
		ClearStatePreservingPrompts(store, chatID, userID)
		return true
	}

	if field == "file_animation_text" {
		if msg.Text == "" || value == "" {
			TrackedAnswer(b, store, chatID, userID, "Please send non-empty Blink text.", "", nil)
			return true
		}
		pChat, _ := database.ToInt64(data["animation_panel_chat_id"])
		pMid, _ := database.ToInt64(data["animation_panel_message_id"])
		if _, err := db.DB.Collection("settings").UpdateOne(bg, bson.M{"key": "animation"}, bson.M{"$set": bson.M{"file_animation_text": FormattedInputText(msg, value)}}, options.UpdateOne().SetUpsert(true)); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		ClearStatePreservingPrompts(store, chatID, userID)
		RefreshAnimationPanel(bg, b, pChat, pMid, db.DB)
		TrackedAnswer(b, store, chatID, userID, "✨ Blink text saved and enabled.", "", nil)
		return true
	}

	if field == "animation_frames_collect" {
		existing, _ := data["pending_frames"].([]string)
		frames := append([]string(nil), existing...)
		if strings.EqualFold(value, "/done") {
			if len(frames) < 1 {
				TrackedAnswer(b, store, chatID, userID, "At least 1 frame is required. Send a frame, then /done to save, or /cancel.", "", nil)
				return true
			}
			var raw bson.M
			_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "animation"}).Decode(&raw)
			animCfg := NormalizeAnimationConfig(raw)
			if _, err := db.DB.Collection("settings").UpdateOne(
				bg,
				bson.M{"key": "animation"},
				bson.M{
					"$set": bson.M{
						"key":     "animation",
						"frames":  frames,
						"speed":   animCfg["speed"],
						"mode":    animCfg["mode"],
						"enabled": animCfg["enabled"],
					},
					"$unset": bson.M{"prefix": "", "prefix_enabled": "", "frames_enabled": ""},
				},
				options.UpdateOne().SetUpsert(true),
			); err != nil {
				_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
				return true
			}
			var savedRaw bson.M
			_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "animation"}).Decode(&savedRaw)
			savedCfg := NormalizeAnimationConfig(savedRaw)
			savedFrames, _ := savedCfg["frames"].([]string)
			if !slices.Equal(savedFrames, frames) {
				TrackedAnswer(b, store, chatID, userID, "❌ Frames could not be verified in the database. Please retry.", "", nil)
				return true
			}
			pChat, _ := database.ToInt64(data["animation_panel_chat_id"])
			pMid, _ := database.ToInt64(data["animation_panel_message_id"])
			ClearStatePreservingPrompts(store, chatID, userID)
			refreshed := RefreshAnimationPanel(bg, b, pChat, pMid, db.DB)
			if refreshed == 0 && pChat != 0 {
				var savedRaw bson.M
				_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "animation"}).Decode(&savedRaw)
				txt, mk := BuildAnimationPage(savedRaw)
				_, _ = b.SendMessage(pChat, FormatSettingsPage(txt), &gotgbot.SendMessageOpts{
					ParseMode:          "HTML",
					ReplyMarkup:        mk,
					LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
				})
			}
			TrackedAnswer(b, store, chatID, userID, fmt.Sprintf("✨ Saved %d animation frames.", len(frames)), "", nil)
			return true
		}
		if msg.Text == "" || value == "" {
			TrackedAnswer(b, store, chatID, userID, "Please send a non-empty text frame.", "", nil)
			return true
		}
		if len(frames) >= 6 {
			TrackedAnswer(b, store, chatID, userID, "Maximum 6 frames reached. Send /done to save them.", "", nil)
			return true
		}
		frames = append(frames, FormattedInputText(msg, value))
		store.UpdateData(chatID, userID, map[string]any{"field": "animation_frames_collect", "pending_frames": frames})
		if refs, ok := data["temporary_prompt_ids"].([]trackedPromptRef); ok {
			for _, ref := range refs {
				if ref.ChatID == chatID && ref.MessageID > 0 {
					safeDeleteMessage(b, ref.ChatID, ref.MessageID)
				}
			}
		}
		statusPrompt := TrackedAnswer(b, store, chatID, userID,
			fmt.Sprintf("Frame %d received. Send another frame (up to 6), or /done to save. Minimum: 1 frame.", len(frames)),
			"", nil,
		)
		if statusPrompt != nil {
			store.UpdateData(chatID, userID, map[string]any{"animation_status_prompt_id": statusPrompt.MessageId})
		}
		return true
	}

	if field == "forcejoin_other_label" {
		if !ValidButtonText(value) {
			safeDeleteMessage(b, chatID, msg.MessageId)
			TrackedAnswer(b, store, chatID, userID, "Button text must be between 1 and 64 characters.", "", nil)
			return true
		}
		pending := store.GetData(chatID, userID)
		RemoveTemporaryPrompts(b, pending)
		safeDeleteMessage(b, chatID, msg.MessageId)
		store.UpdateData(chatID, userID, map[string]any{"field": "forcejoin_other_link", "forcejoin_other_button_text": value})
		prompt := TrackedAnswer(b, store, chatID, userID, "Send the Other Link URL.", "", nil)
		if prompt != nil {
			store.UpdateData(chatID, userID, map[string]any{"input_prompt_chat_id": prompt.Chat.Id, "input_prompt_message_id": prompt.MessageId})
		}
		return true
	}

	if field == "forcejoin_other_link" {
		u := NormalizeForceJoinOtherURL(value)
		if u == "" {
			safeDeleteMessage(b, chatID, msg.MessageId)
			TrackedAnswer(b, store, chatID, userID, "Invalid link. Send a Telegram link (@username, t.me, telegram.me, tg://) or a valid HTTP(S) URL.", "", nil)
			return true
		}
		pending := store.GetData(chatID, userID)
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "force_join"}).Decode(&cfg)
		var links bson.A
		if existing, ok := database.AsSlice(cfg["other_links"]); ok {
			links = append(links, existing...)
		}
		if len(links) >= 10 {
			TrackedAnswer(b, store, chatID, userID, "Maximum 10 Other Links are allowed.", "", nil)
			return true
		}
		item := bson.M{"url": u}
		if btnTxt, _ := pending["forcejoin_other_button_text"].(string); btnTxt != "" {
			item["button_text"] = btnTxt
		}
		links = append(links, item)
		if _, err := db.DB.Collection("settings").UpdateOne(bg, bson.M{"key": "force_join"}, bson.M{"$set": bson.M{"other_links": links}}, options.UpdateOne().SetUpsert(true)); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		RemoveTemporaryPrompts(b, pending)
		safeDeleteMessage(b, chatID, msg.MessageId)
		pChat, _ := database.ToInt64(pending["forcejoin_panel_chat_id"])
		pMid, _ := database.ToInt64(pending["forcejoin_panel_message_id"])
		ClearStatePreservingPrompts(store, chatID, userID)
		if pChat != 0 && pMid > 0 {
			panelText, panelMarkup := BuildForceJoinPage(bg, db.DB, settings)
			if RefreshSettingsPanel(b, pChat, pMid, panelText, panelMarkup) == 0 {
				_, _ = b.SendMessage(userID, FormatSettingsPage(panelText), &gotgbot.SendMessageOpts{ParseMode: "HTML", ReplyMarkup: panelMarkup})
			}
		}
		TrackedAnswer(b, store, chatID, userID, "✨ Other Link added successfully.", "", nil)
		return true
	}

	if field == "forcejoin_label" {
		ch, _ := data["channel"].(string)
		if ch == "" {
			TrackedAnswer(b, store, chatID, userID, "Channel setting expired. Please reopen it.", "", nil)
			ClearStatePreservingPrompts(store, chatID, userID)
			return true
		}
		SaveForceJoinChannelLabel(bg, b, db.DB, ch, value)
		ClearStatePreservingPrompts(store, chatID, userID)
		TrackedAnswer(b, store, chatID, userID, fmt.Sprintf("✨ Successfully updated button text for %s force-sub button.", ch), "", nil)
		return true
	}

	if field == "forcejoin_message" {
		if err := PatchSetting(bg, db.DB, "force_join", bson.M{"message": FormattedInputText(msg, value)}, nil); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		FinishInputPanel(b, msg, store, "FORCE SUB CAPTION")
		ClearStatePreservingPrompts(store, chatID, userID)
		return true
	}

	if field == "forcejoin_verify_text" {
		if err := PatchSetting(bg, db.DB, "force_join", bson.M{"verify_text": value}, nil); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		ClearStatePreservingPrompts(store, chatID, userID)
		TrackedAnswer(b, store, chatID, userID, "✨ Successfully updated verification button text.", "", nil)
		return true
	}

	if field == "forcejoin_media" || field == "forcejoin_media_replace" {
		var item ForceJoinMedia
		if msg.Animation != nil {
			item = ForceJoinMedia{Type: "animation", FileID: msg.Animation.FileId}
		} else if len(msg.Photo) > 0 {
			item = ForceJoinMedia{Type: "photo", FileID: msg.Photo[len(msg.Photo)-1].FileId}
		} else {
			TrackedAnswer(b, store, chatID, userID, "Only GIFs and images are supported. Send a photo or GIF.", "", nil)
			return true
		}
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "force_join"}).Decode(&cfg)
		items := ForceJoinMediaItems(cfg)
		replacing := field == "forcejoin_media_replace"
		idx := -1
		if replacing {
			if rawIdx, ok := database.ToInt64(data["media_index"]); ok {
				idx = int(rawIdx)
			}
			if idx < 0 || idx >= len(items) {
				ClearStatePreservingPrompts(store, chatID, userID)
				TrackedAnswer(b, store, chatID, userID, "This media item no longer exists. Please open Force Sub Media again.", "", nil)
				return true
			}
			items[idx] = item
		} else {
			if len(items) >= 10 {
				ClearStatePreservingPrompts(store, chatID, userID)
				TrackedAnswer(b, store, chatID, userID, "Maximum 10 media items allowed.", "", nil)
				return true
			}
			items = append(items, item)
		}
		bsonItems := make(bson.A, 0, len(items))
		for _, it := range items {
			bsonItems = append(bsonItems, bson.M{"type": it.Type, "file_id": it.FileID})
		}
		if _, err := db.DB.Collection("settings").UpdateOne(
			bg,
			bson.M{"key": "force_join"},
			bson.M{"$set": bson.M{"media_items": bsonItems}, "$unset": bson.M{"poster_file_id": "", "poster_photo_id": ""}},
			options.UpdateOne().SetUpsert(true),
		); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		pChat, _ := database.ToInt64(data["panel_chat_id"])
		pMid, _ := database.ToInt64(data["panel_message_id"])
		ClearStatePreservingPrompts(store, chatID, userID)
		RefreshMediaParentPanel(bg, b, pChat, pMid, "forcejoin_media", db.DB, settings)
		if replacing {
			TrackedAnswer(b, store, chatID, userID, fmt.Sprintf("<i>✨Media %d Replaced successfully.</i>", idx+1), "HTML", nil)
		} else {
			TrackedAnswer(b, store, chatID, userID, "✨ Force Sub media added successfully.", "", nil)
		}
		return true
	}

	if field == "forcejoin_channel" {
		ClearStatePreservingPrompts(store, chatID, userID)
		TrackedAnswer(b, store, chatID, userID, "Please add a Group or Channel using the chat-selection keyboard from /settings → Force Sub → Add.", "", nil)
		return true
	}

	if field == "start_poster" {
		if msg.Animation != nil {
			if err := PatchSetting(bg, db.DB, "start_message", bson.M{"poster_file_id": msg.Animation.FileId, "poster_photo_id": nil}, bson.M{"enabled": true}); err != nil {
				_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
				return true
			}
		} else if len(msg.Photo) > 0 {
			if err := PatchSetting(bg, db.DB, "start_message", bson.M{"poster_photo_id": msg.Photo[len(msg.Photo)-1].FileId, "poster_file_id": nil}, bson.M{"enabled": true}); err != nil {
				_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
				return true
			}
		} else {
			TrackedAnswer(b, store, chatID, userID, "Only GIFs and images are supported. Send a photo or GIF.", "", nil)
			return true
		}
		pChat, _ := database.ToInt64(data["panel_chat_id"])
		pMid, _ := database.ToInt64(data["panel_message_id"])
		RemoveTemporaryPrompts(b, data)
		safeDeleteMessage(b, chatID, msg.MessageId)
		store.Clear(chatID, userID)
		RefreshMediaParentPanel(bg, b, pChat, pMid, "start", db.DB, settings)
		TrackedAnswer(b, store, chatID, userID, "<i>✨ Start Message media added successfully.</i>", "HTML", nil)
		return true
	}

	if field == "poster" {
		if msg.Animation != nil {
			if err := PatchSetting(bg, db.DB, "invalid_post", bson.M{"poster_file_id": msg.Animation.FileId, "poster_photo_id": nil}, bson.M{"enabled": false}); err != nil {
				_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
				return true
			}
		} else if len(msg.Photo) > 0 {
			if err := PatchSetting(bg, db.DB, "invalid_post", bson.M{"poster_photo_id": msg.Photo[len(msg.Photo)-1].FileId, "poster_file_id": nil}, bson.M{"enabled": false}); err != nil {
				_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
				return true
			}
		} else {
			TrackedAnswer(b, store, chatID, userID, "Only GIFs and images are supported. Send a photo or GIF.", "", nil)
			return true
		}
		pChat, _ := database.ToInt64(data["panel_chat_id"])
		pMid, _ := database.ToInt64(data["panel_message_id"])
		ClearStatePreservingPrompts(store, chatID, userID)
		RemoveTemporaryPrompts(b, data)
		safeDeleteMessage(b, chatID, msg.MessageId)
		store.Clear(chatID, userID)
		RefreshMediaParentPanel(bg, b, pChat, pMid, "invalid_media", db.DB, settings)
		TrackedAnswer(b, store, chatID, userID, "<i>✨ Invalid Message media added successfully.</i>", "HTML", nil)
		return true
	}

	if value == "" {
		TrackedAnswer(b, store, chatID, userID, "Please send a non-empty value.", "", nil)
		return true
	}

	if strings.HasPrefix(field, "auto_button_") && strings.HasSuffix(field, "_text") {
		idx := strings.Split(field, "_")[2]
		store.UpdateData(chatID, userID, map[string]any{"button_text": value, "field": fmt.Sprintf("auto_button_%s_link", idx)})
		TrackedAnswer(b, store, chatID, userID, fmt.Sprintf("Now send the URL for Auto Delete Button %s.", idx), "", nil)
		return true
	}
	if strings.HasPrefix(field, "auto_button_") && strings.HasSuffix(field, "_link") {
		norm := NormalizeHTTPURL(value)
		if norm == "" {
			TrackedAnswer(b, store, chatID, userID, "Button link must be a valid URL, e.g. example.com, t.me/channel, @channel, or https://example.com.", "", nil)
			return true
		}
		idx := strings.Split(field, "_")[2]
		prev := store.GetData(chatID, userID)
		btnTxt, _ := prev["button_text"].(string)
		if err := PatchSetting(bg, db.DB, "auto_delete", bson.M{
			fmt.Sprintf("button%s_text", idx):    btnTxt,
			fmt.Sprintf("button%s_url", idx):     norm,
			fmt.Sprintf("button%s_enabled", idx): true,
		}, bson.M{"enabled": false, "minutes": 5, "notice": DefaultSettingsNotice}); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		pChat, _ := database.ToInt64(prev["panel_chat_id"])
		pMid, _ := database.ToInt64(prev["panel_message_id"])
		RefreshAutoButtonPanel(bg, b, pChat, pMid, db.DB)
		ClearStatePreservingPrompts(store, chatID, userID)
		return true
	}

	if strings.HasPrefix(field, "start_button_") && strings.HasSuffix(field, "_text") {
		idx := strings.Split(field, "_")[2]
		RemoveTemporaryPrompts(b, data)
		safeDeleteMessage(b, chatID, msg.MessageId)
		store.UpdateData(chatID, userID, map[string]any{
			"button_text":          value,
			"field":                fmt.Sprintf("start_button_%s_link", idx),
			"temporary_prompt_ids": []trackedPromptRef{},
		})
		TrackedAnswer(b, store, chatID, userID, fmt.Sprintf("Now send the URL for Start Message Button %s.", idx), "", nil)
		return true
	}
	if strings.HasPrefix(field, "start_button_") && strings.HasSuffix(field, "_link") {
		norm := NormalizeHTTPURL(value)
		if norm == "" {
			TrackedAnswer(b, store, chatID, userID, "Button link must be a valid URL, e.g. example.com, t.me/channel, @channel, or https://example.com.", "", nil)
			return true
		}
		idx := strings.Split(field, "_")[2]
		prev := store.GetData(chatID, userID)
		btnTxt, _ := prev["button_text"].(string)
		if err := PatchSetting(bg, db.DB, "start_message", bson.M{
			fmt.Sprintf("button%s_text", idx):    btnTxt,
			fmt.Sprintf("button%s_url", idx):     norm,
			fmt.Sprintf("button%s_enabled", idx): true,
		}, bson.M{"enabled": true, "text": DefaultSettingsStartText}); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		RemoveTemporaryPrompts(b, prev)
		safeDeleteMessage(b, chatID, msg.MessageId)
		pChat, _ := database.ToInt64(prev["panel_chat_id"])
		pMid, _ := database.ToInt64(prev["panel_message_id"])
		RefreshButtonPanel(bg, b, pChat, pMid, db.DB, "start")
		store.Clear(chatID, userID)
		TrackedAnswer(b, store, chatID, userID, fmt.Sprintf("<i>✨ Start Message Button %s added successfully.</i>", idx), "HTML", nil)
		return true
	}

	if strings.HasPrefix(field, "invalid_button_") && strings.HasSuffix(field, "_text") {
		idx := strings.Split(field, "_")[2]
		RemoveTemporaryPrompts(b, data)
		safeDeleteMessage(b, chatID, msg.MessageId)
		store.UpdateData(chatID, userID, map[string]any{
			"button_text":          value,
			"field":                fmt.Sprintf("invalid_button_%s_link", idx),
			"temporary_prompt_ids": []trackedPromptRef{},
		})
		TrackedAnswer(b, store, chatID, userID, fmt.Sprintf("Now send the URL for Invalid Message Button %s.", idx), "", nil)
		return true
	}
	if strings.HasPrefix(field, "invalid_button_") && strings.HasSuffix(field, "_link") {
		parsed, pErr := url.Parse(value)
		if pErr != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			TrackedAnswer(b, store, chatID, userID, "Please send a valid URL, e.g. https://example.com.", "", nil)
			return true
		}
		idx := strings.Split(field, "_")[2]
		prev := store.GetData(chatID, userID)
		btnTxt, _ := prev["button_text"].(string)
		if err := PatchSetting(bg, db.DB, "invalid_post", bson.M{
			fmt.Sprintf("button%s_text", idx):    btnTxt,
			fmt.Sprintf("button%s_url", idx):     value,
			fmt.Sprintf("button%s_enabled", idx): true,
		}, bson.M{"enabled": true}); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		RemoveTemporaryPrompts(b, prev)
		safeDeleteMessage(b, chatID, msg.MessageId)
		pChat, _ := database.ToInt64(prev["panel_chat_id"])
		pMid, _ := database.ToInt64(prev["panel_message_id"])
		RefreshButtonPanel(bg, b, pChat, pMid, db.DB, "invalid")
		store.Clear(chatID, userID)
		TrackedAnswer(b, store, chatID, userID, fmt.Sprintf("<i>✨ Invalid Message Button %s added successfully.</i>", idx), "HTML", nil)
		return true
	}

	switch field {
	case "start_text":
		if err := PatchSetting(bg, db.DB, "start_message", bson.M{"text": FormattedInputText(msg, value)}, bson.M{"enabled": true}); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		RemoveTemporaryPrompts(b, data)
		safeDeleteMessage(b, chatID, msg.MessageId)
		if pChat, ok1 := database.ToInt64(data["panel_chat_id"]); ok1 && pChat != 0 {
			if pMid, ok2 := database.ToInt64(data["panel_message_id"]); ok2 && pMid > 0 {
				RefreshSettingsPanel(b, pChat, pMid, startCaptionPageText(), SettingsKB([][]kbButton{
					{{"EDIT", "settings:start_text_edit"}, {"SEE", "settings:start_text_see"}},
					{{"DEFAULT", "settings:start_text_default"}},
					{{"❮❮ BACK", "settings:start"}},
				}))
			}
		}
		store.Clear(chatID, userID)
		TrackedAnswer(b, store, chatID, userID, "<i>✨ Successfully Updated New Start Message Caption.</i>", "HTML", nil)
		return true

	case "start_button_text":
		if err := PatchSetting(bg, db.DB, "start_message", bson.M{"button_text": value, "button_enabled": true}, bson.M{"enabled": true, "text": DefaultSettingsStartText, "button_url": "", "about_enabled": true}); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		TrackedAnswer(b, store, chatID, userID, "✨ Successfully updated start message button text.", "", nil)

	case "start_button_link":
		parsed, pErr := url.Parse(value)
		if pErr != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			TrackedAnswer(b, store, chatID, userID, "Button link must be a valid http/https URL.", "", nil)
			return true
		}
		if err := PatchSetting(bg, db.DB, "start_message", bson.M{"button_url": value, "button_enabled": true}, bson.M{"enabled": true, "button_text": "", "button_url": ""}); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		TrackedAnswer(b, store, chatID, userID, "✨ Successfully updated start message button link.", "", nil)

	case "auto_notice":
		noticeText := msg.Text
		if noticeText == "" {
			noticeText = value
		}
		entDocs := make(bson.A, 0, len(msg.Entities))
		for _, ent := range msg.Entities {
			doc := bson.M{
				"type":   ent.Type,
				"offset": ent.Offset,
				"length": ent.Length,
			}
			if ent.Url != "" {
				doc["url"] = ent.Url
			}
			if ent.Language != "" {
				doc["language"] = ent.Language
			}
			if ent.CustomEmojiId != "" {
				doc["custom_emoji_id"] = ent.CustomEmojiId
			}
			if ent.User != nil {
				doc["user"] = bson.M{
					"id":         ent.User.Id,
					"is_bot":     ent.User.IsBot,
					"first_name": ent.User.FirstName,
					"last_name":  ent.User.LastName,
					"username":   ent.User.Username,
				}
			}
			entDocs = append(entDocs, doc)
		}
		if err := PatchSetting(bg, db.DB, "auto_delete", bson.M{"notice": noticeText, "notice_entities": entDocs}, bson.M{"enabled": false, "minutes": 5}); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		TrackedAnswer(b, store, chatID, userID, "✨ Auto-delete message updated successfully.", "", nil)

	case "after_text_message", "after_text_button":
		var successTxt string
		if field == "after_text_message" {
			if err := PatchSetting(bg, db.DB, "after_delete", bson.M{"text": FormattedInputText(msg, value)}, bson.M{"enabled": false, "button_text": DefaultSettingsAfterButton}); err != nil {
				_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
				return true
			}
			successTxt = "✨ After Delete message text updated successfully."
		} else {
			if err := PatchSetting(bg, db.DB, "after_delete", bson.M{"button_text": value}, bson.M{"enabled": false, "text": DefaultSettingsAfterText}); err != nil {
				_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
				return true
			}
			successTxt = "✨ After Delete button text updated successfully."
		}
		RemoveTemporaryPrompts(b, data)
		safeDeleteMessage(b, chatID, msg.MessageId)
		pChat, _ := database.ToInt64(data["panel_chat_id"])
		pMid, _ := database.ToInt64(data["panel_message_id"])
		ClearStatePreservingPrompts(store, chatID, userID)
		var auto, after bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "auto_delete"}).Decode(&auto)
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "after_delete"}).Decode(&after)
		pt, pm := BuildAfterPage(auto, after)
		RefreshSettingsPanel(b, pChat, pMid, pt, pm)
		TrackedAnswer(b, store, chatID, userID, successTxt, "", nil)
		return true

	case "after_callback_button_text":
		if _, err := db.DB.Collection("settings").UpdateOne(
			bg,
			bson.M{"key": "after_delete", "channel": bson.M{"$exists": false}},
			bson.M{"$set": bson.M{"key": "after_delete", "callback_button_text": value, "callback_button_enabled": true}},
			options.UpdateOne().SetUpsert(true),
		); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		RemoveTemporaryPrompts(b, data)
		safeDeleteMessage(b, chatID, msg.MessageId)
		pChat, _ := database.ToInt64(data["panel_chat_id"])
		pMid, _ := database.ToInt64(data["panel_message_id"])
		ClearStatePreservingPrompts(store, chatID, userID)
		var auto, after bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "auto_delete"}).Decode(&auto)
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "after_delete"}).Decode(&after)
		pt, pm := BuildAfterPage(auto, after)
		RefreshSettingsPanel(b, pChat, pMid, pt, pm)
		TrackedAnswer(b, store, chatID, userID, "✨ After Delete callback button saved successfully.", "", nil)
		return true

	case "invalid_text":
		if err := PatchSetting(bg, db.DB, "invalid_post", bson.M{"text": FormattedInputText(msg, value)}, bson.M{"enabled": true, "about_enabled": false}); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		RemoveTemporaryPrompts(b, data)
		safeDeleteMessage(b, chatID, msg.MessageId)
		if pChat, ok1 := database.ToInt64(data["panel_chat_id"]); ok1 && pChat != 0 {
			if pMid, ok2 := database.ToInt64(data["panel_message_id"]); ok2 && pMid > 0 {
				RefreshSettingsPanel(b, pChat, pMid, invalidCaptionPageText(), SettingsKB([][]kbButton{
					{{"EDIT", "settings:invalid_text_edit"}, {"SEE", "settings:invalid_text_see"}},
					{{"DEFAULT", "settings:invalid_text_default"}},
					{{"❮❮ BACK", "settings:invalid"}},
				}))
			}
		}
		store.Clear(chatID, userID)
		TrackedAnswer(b, store, chatID, userID, "<i>✨ Successfully Updated New Invalid Message Caption.</i>", "HTML", nil)
		return true

	case "invalid_button_text":
		store.UpdateData(chatID, userID, map[string]any{"button_text": value, "field": "invalid_button_link"})
		TrackedAnswer(b, store, chatID, userID, "Send new button link for the invalid item.", "", nil)
		return true

	case "invalid_button_link":
		parsed, pErr := url.Parse(value)
		if pErr != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			TrackedAnswer(b, store, chatID, userID, "Button link must be a valid http/https URL.", "", nil)
			return true
		}
		prev := store.GetData(chatID, userID)
		vals := bson.M{"button_url": value}
		if bt, _ := prev["button_text"].(string); bt != "" {
			vals["button_text"] = bt
		}
		if err := PatchSetting(bg, db.DB, "invalid_post", vals, bson.M{"enabled": false}); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return true
		}
		TrackedAnswer(b, store, chatID, userID, "✨ Successfully updated invalid item button link.", "", nil)

	case "shortener_url":
		norm := NormalizeHTTPURL(value)
		if norm == "" {
			TrackedAnswer(b, store, chatID, userID, "Please send a valid shortener URL, e.g. example.com or https://example.com/api.", "", nil)
			return true
		}
		store.UpdateData(chatID, userID, map[string]any{"shortener_url": norm, "field": "shortener_token"})
		TrackedAnswer(b, store, chatID, userID, "Send your API token. It will be masked in settings and never logged.", "", nil)
		return true

	case "shortener_token":
		if msg.Chat.Type != "private" {
			return true
		}
		prev := store.GetData(chatID, userID)
		sURL, _ := prev["shortener_url"].(string)
		if _, err := services.ShortenURL(bg, sURL, value, "https://example.com"); err != nil {
			TrackedAnswer(b, store, chatID, userID, ShortenerValidationError(err, value), "", nil)
			return true
		}
		if err := PatchSetting(bg, db.DB, "shortener", bson.M{"enabled": true, "url": sURL, "token": value}, nil); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save shortener settings.", nil)
			return true
		}
		host := sURL
		if p, err := url.Parse(sURL); err == nil && p.Host != "" {
			host = p.Host
		}
		TrackedAnswer(b, store, chatID, userID, fmt.Sprintf("✨ Successfully added %s as your link shortener provider.", host), "", nil)

	case "mod_id":
		uid, err := strconv.ParseInt(value, 10, 64)
		if err != nil || uid <= 0 {
			TrackedAnswer(b, store, chatID, userID, "Please send a valid numeric Telegram user ID.", "", nil)
			return true
		}
		if services.IsOwner(uid, settings) {
			TrackedAnswer(b, store, chatID, userID, "Owner is not stored as a moderator.", "", nil)
			return true
		}
		if services.IsBanned(uid) {
			TrackedAnswer(b, store, chatID, userID, "Unban this user before adding them as a moderator.", "", nil)
			ClearStatePreservingPrompts(store, chatID, userID)
			return true
		}
		var existing bson.M
		if db.DB.Collection("moderators").FindOne(bg, bson.M{"user_id": uid}).Decode(&existing) == nil {
			TrackedAnswer(b, store, chatID, userID, "This user is already a moderator.", "", nil)
			ClearStatePreservingPrompts(store, chatID, userID)
			return true
		}
		if cnt, _ := db.DB.Collection("moderators").CountDocuments(bg, bson.M{}); cnt >= 3 {
			TrackedAnswer(b, store, chatID, userID, "Maximum 3 moderators allowed.", "", nil)
			ClearStatePreservingPrompts(store, chatID, userID)
			return true
		}
		name := fmt.Sprintf("User %d", uid)
		if _, err := db.DB.Collection("moderators").InsertOne(bg, bson.M{"user_id": uid, "first_name": name}); err != nil {
			TrackedAnswer(b, store, chatID, userID, "Could not save moderator.", "", nil)
			return true
		}
		TrackedAnswer(b, store, chatID, userID, fmt.Sprintf("✨ Successfully added %s as moderator.", name), "", nil)

	default:
		TrackedAnswer(b, store, chatID, userID, "Unknown setting. Open /settings to try again.", "", nil)
	}

	ClearStatePreservingPrompts(store, chatID, userID)
	return true
}

func cancelForceJoinSetup(ctx context.Context, b *gotgbot.Bot, store *fsm.MemoryStorage, db *mongo.Database, settings *config.Settings, chatID, userID int64, notice string) {
	pending := store.GetData(chatID, userID)
	RemoveTemporaryPrompts(b, pending)
	RemoveInputPrompt(b, pending)
	ClearStatePreservingPrompts(store, chatID, userID)
	dismissReplyKeyboard(b, chatID)
	if pChat, ok1 := database.ToInt64(pending["forcejoin_panel_chat_id"]); ok1 && pChat != 0 {
		if pMid, ok2 := database.ToInt64(pending["forcejoin_panel_message_id"]); ok2 && pMid > 0 {
			panelText, panelMarkup := BuildForceJoinPage(ctx, db, settings)
			RefreshSettingsPanel(b, pChat, pMid, panelText, panelMarkup)
		}
	}
	TrackedAnswer(b, store, chatID, userID, notice, "", nil)
}

func splitCommandArg(text string) (string, bool) {
	trimmed := strings.TrimSpace(text)
	idx := strings.IndexAny(trimmed, " \t\n")
	if idx < 0 {
		return "", false
	}
	arg := strings.TrimSpace(trimmed[idx+1:])
	return arg, arg != ""
}

func HandleSetStart(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	arg, ok := splitCommandArg(msg.Text)
	low := strings.ToLower(arg)
	if !ok || (low != "on" && low != "off") {
		_, _ = b.SendMessage(msg.Chat.Id, "Usage: /setstart on|off", nil)
		return nil
	}
	if err := PatchSetting(bg, db.DB, "start_message", bson.M{"enabled": low == "on"}, bson.M{"text": DefaultSettingsStartText, "button_enabled": false, "button_text": "", "button_url": "", "about_enabled": true}); err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
		return err
	}
	_, _ = b.SendMessage(msg.Chat.Id, "✨ Start setting updated.", nil)
	return nil
}

func HandleSetStartText(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	arg, ok := splitCommandArg(msg.Text)
	if !ok {
		_, _ = b.SendMessage(msg.Chat.Id, "Usage: /setstarttext TEXT", nil)
		return nil
	}
	if err := PatchSetting(bg, db.DB, "start_message", bson.M{"text": arg}, bson.M{"enabled": true}); err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
		return err
	}
	_, _ = b.SendMessage(msg.Chat.Id, "✨ Start message text updated.", nil)
	return nil
}

func HandleSetInvalid(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	arg, ok := splitCommandArg(msg.Text)
	low := strings.ToLower(arg)
	if !ok || (low != "on" && low != "off") {
		_, _ = b.SendMessage(msg.Chat.Id, "Usage: /setinvalid on|off", nil)
		return nil
	}
	if err := PatchSetting(bg, db.DB, "invalid_post", bson.M{"enabled": low == "on"}, bson.M{"text": DefaultInvalid, "about_enabled": false}); err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
		return err
	}
	_, _ = b.SendMessage(msg.Chat.Id, "✨ Invalid setting updated.", nil)
	return nil
}

func HandleSetInvalidText(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	arg, ok := splitCommandArg(msg.Text)
	if !ok {
		_, _ = b.SendMessage(msg.Chat.Id, "Usage: /setinvalidtext TEXT", nil)
		return nil
	}
	if err := PatchSetting(bg, db.DB, "invalid_post", bson.M{"text": arg}, bson.M{"enabled": false}); err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
		return err
	}
	_, _ = b.SendMessage(msg.Chat.Id, "✨ Successfully updated your bot's invalid message text.", nil)
	return nil
}

func HandleSetAutoDelete(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	arg, ok := splitCommandArg(msg.Text)
	low := strings.ToLower(arg)
	if !ok || (low != "on" && low != "off") {
		_, _ = b.SendMessage(msg.Chat.Id, "Usage: /setautodelete on|off", nil)
		return nil
	}
	turningOn := low == "on"
	if err := PatchSetting(bg, db.DB, "auto_delete", bson.M{"enabled": turningOn}, bson.M{"minutes": 5, "notice": DefaultSettingsNotice}); err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
		return err
	}
	if !turningOn {
		if err := PatchSetting(bg, db.DB, "after_delete", bson.M{"enabled": false}, bson.M{"text": DefaultSettingsAfterText, "button_text": DefaultSettingsAfterButton}); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return err
		}
		if _, err := db.DB.Collection("tasks").UpdateMany(
			bg,
			bson.M{"kind": "delete_delivery", "status": bson.M{"$in": bson.A{"pending", "processing"}}},
			bson.M{"$set": bson.M{"status": "cancelled", "cancelled_at": time.Now().UTC()}},
		); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return err
		}
	}
	_, _ = b.SendMessage(msg.Chat.Id, "✨ Auto Delete setting updated.", nil)
	return nil
}

func HandleSetAutoDeleteMin(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	parts := strings.Fields(msg.Text)
	valid := false
	var mins int
	if len(parts) == 2 {
		if v, err := strconv.Atoi(parts[1]); err == nil {
			for _, allowedMin := range AutoDeleteMinutes {
				if v == allowedMin {
					valid = true
					mins = v
					break
				}
			}
		}
	}
	if !valid {
		_, _ = b.SendMessage(msg.Chat.Id, "Choose one: 2, 5, 10, 15, 30, 60, 180, 360, 720, or 1440 minutes.", nil)
		return nil
	}
	if err := PatchSetting(bg, db.DB, "auto_delete", bson.M{"minutes": mins}, bson.M{"enabled": false, "notice": DefaultSettingsNotice}); err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
		return err
	}
	_, _ = b.SendMessage(msg.Chat.Id, fmt.Sprintf("✨ Auto-delete time changed to %s.", TimeLabel(mins)), nil)
	return nil
}

func HandleSetNotice(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	arg, ok := splitCommandArg(msg.Text)
	if !ok {
		_, _ = b.SendMessage(msg.Chat.Id, "Usage: /setnotice TEXT", nil)
		return nil
	}
	if err := PatchSetting(bg, db.DB, "auto_delete", bson.M{"notice": arg}, bson.M{"enabled": false, "minutes": 5}); err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
		return err
	}
	_, _ = b.SendMessage(msg.Chat.Id, "✨ Auto-delete message updated successfully.", nil)
	return nil
}

func HandleSetAfterDelete(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	arg, ok := splitCommandArg(msg.Text)
	low := strings.ToLower(arg)
	if !ok || (low != "on" && low != "off") {
		_, _ = b.SendMessage(msg.Chat.Id, "Usage: /setafterdelete on|off", nil)
		return nil
	}
	turningOn := low == "on"
	var auto bson.M
	hasAuto := db.DB.Collection("settings").FindOne(bg, bson.M{"key": "auto_delete", "enabled": true}).Decode(&auto) == nil
	if turningOn && !hasAuto {
		if err := PatchSetting(bg, db.DB, "after_delete", bson.M{"enabled": false}, bson.M{"text": DefaultSettingsAfterText, "button_text": DefaultSettingsAfterButton}); err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
			return err
		}
		_, _ = b.SendMessage(msg.Chat.Id, "Enable Auto Delete before enabling After Delete.", nil)
		return nil
	}
	if err := PatchSetting(bg, db.DB, "after_delete", bson.M{"enabled": turningOn}, bson.M{"text": DefaultSettingsAfterText, "button_text": DefaultSettingsAfterButton}); err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
		return err
	}
	_, _ = b.SendMessage(msg.Chat.Id, "✨ After Delete setting updated.", nil)
	return nil
}

func HandleSetAfterDeleteText(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	arg, ok := splitCommandArg(msg.Text)
	if !ok {
		_, _ = b.SendMessage(msg.Chat.Id, "Usage: /setafterdeletetext TEXT", nil)
		return nil
	}
	if err := PatchSetting(bg, db.DB, "after_delete", bson.M{"text": arg}, bson.M{"enabled": false, "button_text": DefaultSettingsAfterButton}); err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
		return err
	}
	_, _ = b.SendMessage(msg.Chat.Id, "✨ After-delete message text updated successfully.", nil)
	return nil
}

func HandleSetAfterDeleteButton(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	arg, ok := splitCommandArg(msg.Text)
	if !ok {
		_, _ = b.SendMessage(msg.Chat.Id, "Usage: /setafterdeletebutton BUTTON_TEXT", nil)
		return nil
	}
	if !ValidButtonText(arg) {
		_, _ = b.SendMessage(msg.Chat.Id, "Button text must be between 1 and 64 characters.", nil)
		return nil
	}
	if err := PatchSetting(bg, db.DB, "after_delete", bson.M{"button_text": arg}, bson.M{"enabled": false, "text": DefaultSettingsAfterText}); err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "Could not save settings. Please try again.", nil)
		return err
	}
	_, _ = b.SendMessage(msg.Chat.Id, "✨ After-delete button text updated successfully.", nil)
	return nil
}

func HandleSetShortener(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if msg.Chat.Type != "private" || !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	parts := strings.Fields(msg.Text)
	if len(parts) < 3 {
		_, _ = b.SendMessage(msg.Chat.Id, "Usage: /setshortener API_URL API_TOKEN", nil)
		return nil
	}
	apiURL := parts[1]
	apiToken := strings.TrimSpace(strings.Join(parts[2:], " "))
	parsed, err := url.Parse(apiURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		_, _ = b.SendMessage(msg.Chat.Id, "API URL must be a valid http/https URL.", nil)
		return nil
	}
	if _, sErr := services.ShortenURL(bg, apiURL, apiToken, "https://example.com"); sErr != nil {
		_, _ = b.SendMessage(msg.Chat.Id, ShortenerValidationError(sErr, apiToken), nil)
		return nil
	}
	if err := PatchSetting(bg, db.DB, "shortener", bson.M{"enabled": true, "url": apiURL, "token": apiToken}, nil); err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "Could not save shortener settings.", nil)
		return nil
	}
	_, _ = b.SendMessage(msg.Chat.Id, fmt.Sprintf("✨ Shortener provider configured: %s. API token is stored privately.", parsed.Host), nil)
	return nil
}
