package handlers

import (
	"context"
	"fmt"
	"html"
	"math"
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
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func userFullName(u *gotgbot.User) string {
	if u == nil {
		return "User"
	}
	full := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if full != "" {
		return full
	}
	if u.Username != "" {
		return u.Username
	}
	return "User"
}

func botFullName(me *gotgbot.User) string {
	if me == nil {
		return "Bot"
	}
	full := strings.TrimSpace(me.FirstName + " " + me.LastName)
	if full != "" {
		return full
	}
	if me.Username != "" {
		return me.Username
	}
	return "Bot"
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) > max {
		return string(r[:max])
	}
	return s
}

func HandleSettingsCallback(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) error {
	q := ctx.CallbackQuery
	if q == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(q.From.Id, settings) {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Not authorized.", ShowAlert: true})
		return nil
	}

	parts := strings.SplitN(q.Data, ":", 2)
	if len(parts) < 2 {
		_, _ = q.Answer(b, nil)
		return nil
	}
	action := parts[1]

	var qMsg *gotgbot.Message
	chatID := q.From.Id
	if q.Message != nil {
		qMsg = MaybeInaccessibleToMessage(q.Message)
		if qMsg != nil {
			chatID = qMsg.Chat.Id
		}
	}
	if qMsg == nil || !hasCallback(qMsg, q.Data) {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "This panel has expired."})
		return nil
	}
	userID := q.From.Id

	pending := store.GetData(chatID, userID)
	if state := store.GetState(chatID, userID); strings.HasPrefix(state, "AnimeStates:") || strings.HasPrefix(state, "FileStates:") || state == StateShortenerWaitingURL || strings.HasPrefix(state, "BatchState:") {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Finish or cancel the active operation first."})
		return nil
	}
	if fieldStr, _ := pending["field"].(string); fieldStr == "forcejoin_wait_chat" && qMsg != nil {
		dismissReplyKeyboard(b, qMsg.Chat.Id)
	}

	store.SetState(chatID, userID, "")
	RemoveTemporaryPrompts(b, pending)
	RemoveInputPrompt(b, pending)
	store.UpdateData(chatID, userID, map[string]any{
		"temporary_prompt_ids":    []trackedPromptRef{},
		"input_prompt_chat_id":    nil,
		"input_prompt_message_id": nil,
	})

	clearActions := map[string]bool{
		"home": true, "home_back": true, "start": true, "start_text": true,
		"start_button": true, "start_poster": true, "start_about": true,
		"auto": true, "auto_time": true, "auto_message": true, "auto_buttons": true,
		"after": true, "after_text": true, "invalid": true, "invalid_text": true,
		"invalid_button": true, "invalid_poster": true, "invalid_about": true,
		"forcejoin": true, "forcejoin_add": true, "forcejoin_message": true,
		"forcejoin_media": true, "forcejoin_animation": true, "animation_mode": true,
		"mods": true, "shortener": true, "custom_button": true,
	}
	if clearActions[action] {
		ClearStatePreservingPrompts(store, chatID, userID)
	}

	if strings.HasPrefix(action, "forcejoin_mode:") {
		mode := strings.SplitN(action, ":", 2)[1]
		if mode != "normal" && mode != "join_request" {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Invalid mode.", ShowAlert: true})
			return nil
		}
		p := store.GetData(chatID, userID)
		pChatID, okChat := database.ToInt64(p["pending_forcejoin_chat_id"])
		channelID, _ := p["pending_forcejoin_channel_id"].(string)
		if !okChat || pChatID == 0 || channelID == "" {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Selection expired. Please add the chat again.", ShowAlert: true})
			return nil
		}
		channels, _ := EffectiveForceJoinChannels(bg, db.DB, settings, nil)
		found := false
		for _, ch := range channels {
			if ch == channelID {
				found = true
				break
			}
		}
		if !found {
			channels = append(channels, channelID)
		}
		if err := PatchSetting(bg, db.DB, "force_join", bson.M{
			"channels":          channels,
			"channels_override": true,
			"enabled":           len(channels) > 0,
		}, nil); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		title, _ := p["pending_forcejoin_chat_title"].(string)
		if title == "" {
			title = strconv.FormatInt(pChatID, 10)
		}
		if _, err := db.DB.Collection("settings").UpdateOne(
			bg,
			bson.M{"key": "force_join_channel", "channel": channelID},
			bson.M{"$set": bson.M{
				"key":                "force_join_channel",
				"channel":            channelID,
				"button_url":         nil,
				"channel_title":      title,
				"chat_type":          p["pending_forcejoin_chat_type"],
				"mode":               mode,
				"metadata_cached_at": time.Now().UTC(),
			}},
			options.UpdateOne().SetUpsert(true),
		); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		var chCfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "force_join_channel", "channel": channelID}).Decode(&chCfg)
		if chCfg == nil {
			chCfg = bson.M{}
		}
		EnsureForceJoinLink(bg, b, db.DB, channelID, chCfg)
		RemoveTemporaryPrompts(b, p)
		if selMid, ok := database.ToInt64(p["pending_forcejoin_selected_message_id"]); ok && selMid > 0 {
			safeDeleteMessage(b, userID, selMid)
		}
		dismissReplyKeyboard(b, userID)
		if qMsg != nil {
			safeDeleteMessage(b, qMsg.Chat.Id, qMsg.MessageId)
		}
		store.Clear(chatID, userID)
		if panChat, ok1 := database.ToInt64(p["pending_forcejoin_panel_chat_id"]); ok1 && panChat != 0 {
			if panMid, ok2 := database.ToInt64(p["pending_forcejoin_panel_message_id"]); ok2 && panMid > 0 {
				panelText, panelMarkup := BuildForceJoinPage(bg, db.DB, settings)
				if RefreshSettingsPanel(b, panChat, panMid, panelText, panelMarkup) == 0 {
					_, _ = b.SendMessage(userID, FormatSettingsPage(panelText), &gotgbot.SendMessageOpts{
						ParseMode:   "HTML",
						ReplyMarkup: panelMarkup,
					})
				}
			}
		}
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Access mode saved."})
		return nil
	}

	switch {
	case action == "home" || action == "home_back":
		RenderSettingsHome(b, q)

	case action == "forcejoin":
		RenderForceJoin(bg, b, q, db.DB, settings)

	case action == "forcejoin_add":
		panelMsg := EditSettingsPage(b, q,
			"ADD FORCE SUB\n\n<i>Choose Group or Channel from the keyboard below.\nOr forward any message from the target Group/Channel here with its Forward tag.\n\nPublic chats use Normal Mode automatically; private chats use Join Request Mode automatically.</i>",
			SettingsKB([][]kbButton{{{"❮❮ BACK", "settings:forcejoin"}}}),
		)
		if panelMsg != nil {
			store.UpdateData(chatID, userID, map[string]any{
				"forcejoin_panel_chat_id":    panelMsg.Chat.Id,
				"forcejoin_panel_message_id": panelMsg.MessageId,
			})
		}
		if qMsg != nil {
			carrier := TrackedAnswer(b, store, qMsg.Chat.Id, userID, "<i>Select A Option Below 👇</i>", "HTML", forceJoinChatPickerKeyboard())
			if carrier != nil {
				store.UpdateData(chatID, userID, map[string]any{
					"forcejoin_carrier_chat_id":    carrier.Chat.Id,
					"forcejoin_carrier_message_id": carrier.MessageId,
				})
			}
		}
		store.SetState(chatID, userID, StateSettingWaiting)
		store.UpdateData(chatID, userID, map[string]any{"field": "forcejoin_wait_chat"})

	case action == "forcejoin_join_request":
		store.SetState(chatID, userID, StateSettingWaiting)
		store.UpdateData(chatID, userID, map[string]any{"field": "forcejoin_wait_chat"})
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Choose Group or Channel below.", "", forceJoinChatPickerKeyboard())
		}

	case strings.HasPrefix(action, "forcejoin_channel:"):
		channels, _ := EffectiveForceJoinChannels(bg, db.DB, settings, nil)
		idx, err := strconv.Atoi(strings.SplitN(action, ":", 2)[1])
		if err == nil && idx >= 0 && idx < len(channels) {
			ch := channels[idx]
			var cfg bson.M
			_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "force_join_channel", "channel": ch}).Decode(&cfg)
			chTitle, _ := cfg["channel_title"].(string)
			if chTitle == "" {
				chTitle = strings.TrimLeft(ch, "@")
			}
			chatType, _ := cfg["chat_type"].(string)
			isPrivate := !strings.HasPrefix(ch, "@")
			if chatObj, gErr := services.GetChatByRef(bg, b, ch); gErr == nil && chatObj != nil {
				if chatObj.Title != "" {
					chTitle = chatObj.Title
				}
				if chatObj.Type != "" {
					chatType = chatObj.Type
				}
				isPrivate = chatObj.Username == ""
			}
			mode, _ := cfg["mode"].(string)
			if mode == "" {
				mode = "normal"
			}
			modeLabel := "Normal Mode"
			if mode == "join_request" || mode == "request" {
				modeLabel = "Request Mode"
			}
			chatKind := "Channel"
			if chatType == "group" || chatType == "supergroup" {
				chatKind = "Group"
			}
			details := "Chat: " + html.EscapeString(chTitle)
			if isPrivate {
				details += "\nMode: " + modeLabel
			}
			EditSettingsPage(b, q, fmt.Sprintf("%s SETTINGS\n\n%s\n\nSelect an option below.", chatKind, details), SettingsKB([][]kbButton{
				{{"BUTTON TEXT", fmt.Sprintf("settings:forcejoin_label:%d", idx)}, {"REMOVE", fmt.Sprintf("settings:forcejoin_remove_one:%d", idx)}},
				{{"❮❮ BACK", "settings:forcejoin"}},
			}))
		}

	case strings.HasPrefix(action, "forcejoin_label:"):
		channels, _ := EffectiveForceJoinChannels(bg, db.DB, settings, nil)
		idx, err := strconv.Atoi(strings.SplitN(action, ":", 2)[1])
		if err == nil && idx >= 0 && idx < len(channels) {
			store.SetState(chatID, userID, StateSettingWaiting)
			store.UpdateData(chatID, userID, map[string]any{"field": "forcejoin_label", "channel": channels[idx]})
			if qMsg != nil {
				TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Send new button text for force-sub channel button.", "", nil)
			}
		}

	case strings.HasPrefix(action, "forcejoin_remove_one:"):
		channels, _ := EffectiveForceJoinChannels(bg, db.DB, settings, nil)
		idx, err := strconv.Atoi(strings.SplitN(action, ":", 2)[1])
		if err == nil && idx >= 0 && idx < len(channels) {
			ch := channels[idx]
			channels = append(channels[:idx], channels[idx+1:]...)
			if err := PatchSetting(bg, db.DB, "force_join", bson.M{
				"channels":          channels,
				"channels_override": true,
				"enabled":           len(channels) > 0,
			}, nil); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
			CleanupPendingJoinRequestsForChannel(bg, b, db.DB, ch, nil)
		}
		RenderForceJoin(bg, b, q, db.DB, settings)

	case strings.HasPrefix(action, "forcejoin_other_item:"):
		idx, err := strconv.Atoi(strings.SplitN(action, ":", 2)[1])
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "force_join"}).Decode(&cfg)
		if err == nil {
			if links, ok := database.AsSlice(cfg["other_links"]); ok && idx >= 0 && idx < len(links) {
				if item, ok := database.AsMap(links[idx]); ok {
					label, _ := item["button_text"].(string)
					if label == "" {
						label = "Other"
					}
					uStr, _ := item["url"].(string)
					EditSettingsPage(b, q,
						fmt.Sprintf("OTHER LINK SETTINGS\n\nButton: %s\nURL: <code>%s</code>\n\nThis optional link is not verified by Force Sub.", html.EscapeString(label), html.EscapeString(uStr)),
						SettingsKB([][]kbButton{
							{{"REMOVE", fmt.Sprintf("settings:forcejoin_other_remove:%d", idx)}},
							{{"❮❮ BACK", "settings:forcejoin"}},
						}),
					)
				}
			}
		}

	case action == "forcejoin_other_links":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "force_join"}).Decode(&cfg)
		rows := [][]kbButton{{{"✚ ADD LINK", "settings:forcejoin_other_add"}}}
		if links, ok := database.AsSlice(cfg["other_links"]); ok {
			for idx, raw := range links {
				if item, ok := database.AsMap(raw); ok {
					label, _ := item["button_text"].(string)
					if label == "" {
						label = "Other"
					}
					rows = append(rows, []kbButton{{truncateRunes(label, 64), fmt.Sprintf("settings:forcejoin_other_remove:%d", idx)}})
				}
			}
		}
		rows = append(rows, []kbButton{{"❮❮ BACK", "settings:forcejoin"}})
		EditSettingsPage(b, q, "FORCE SUB OTHER LINKS\n\nAdd optional links shown only while at least one required chat is still pending. These links are never verified.", SettingsKB(rows))

	case action == "forcejoin_other_add":
		store.SetState(chatID, userID, StateSettingWaiting)
		patch := map[string]any{"field": "forcejoin_other_label"}
		if qMsg != nil {
			patch["forcejoin_panel_chat_id"] = qMsg.Chat.Id
			patch["forcejoin_panel_message_id"] = qMsg.MessageId
		}
		store.UpdateData(chatID, userID, patch)
		if qMsg != nil {
			kb := &gotgbot.InlineKeyboardMarkup{
				InlineKeyboard: [][]gotgbot.InlineKeyboardButton{{{Text: "DEFAULT", CallbackData: "settings:forcejoin_other_default"}}},
			}
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Send a custom button text, or choose DEFAULT to use Other.", "", kb)
		}

	case action == "forcejoin_other_default":
		p := store.GetData(chatID, userID)
		store.SetState(chatID, userID, StateSettingWaiting)
		store.UpdateData(chatID, userID, map[string]any{
			"field":                       "forcejoin_other_link",
			"forcejoin_other_button_text": nil,
			"forcejoin_panel_chat_id":     p["forcejoin_panel_chat_id"],
			"forcejoin_panel_message_id":  p["forcejoin_panel_message_id"],
		})
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Send the Other Link URL.", "", nil)
		}

	case strings.HasPrefix(action, "forcejoin_other_remove:"):
		idx, err := strconv.Atoi(strings.SplitN(action, ":", 2)[1])
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "force_join"}).Decode(&cfg)
		if err == nil {
			if links, ok := database.AsSlice(cfg["other_links"]); ok && idx >= 0 && idx < len(links) {
				next := append(bson.A{}, links[:idx]...)
				next = append(next, links[idx+1:]...)
				if _, err := db.DB.Collection("settings").UpdateOne(bg, bson.M{"key": "force_join"}, bson.M{"$set": bson.M{"other_links": next}}, options.UpdateOne().SetUpsert(true)); err != nil {
					_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
					return err
				}
				cfg["other_links"] = next
			}
		}
		rows := [][]kbButton{{{"✚ ADD LINK", "settings:forcejoin_other_add"}}}
		if links, ok := database.AsSlice(cfg["other_links"]); ok {
			for i, raw := range links {
				if item, ok := database.AsMap(raw); ok {
					label, _ := item["button_text"].(string)
					if label == "" {
						label = "Other"
					}
					rows = append(rows, []kbButton{{truncateRunes(label, 64), fmt.Sprintf("settings:forcejoin_other_remove:%d", i)}})
				}
			}
		}
		rows = append(rows, []kbButton{{"❮❮ BACK", "settings:forcejoin"}})
		EditSettingsPage(b, q, "FORCE SUB OTHER LINKS\n\nThese optional links are shown only while a required chat is pending.", SettingsKB(rows))

	case action == "forcejoin_message":
		RenderForceJoinMessage(b, q)

	case action == "forcejoin_message_edit":
		ShowInputPrompt(b, q, store, "forcejoin_message",
			"Send the Force Sub message. Telegram bold, italic, quotes and monospace formatting will be preserved.\n\n<code>{bot_mention}</code> — mention your bot\n<code>{mention}</code> — mention the user\n<code>{owner}</code> — owner link\n<code>{hindi_anime}</code> — Lexi Anime Hindi link\n<code>{remaining_count}</code> — remaining channels count",
			"forcejoin", nil)

	case action == "forcejoin_message_see":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "force_join"}).Decode(&cfg)
		me, _ := services.GetBotIdentity(b)
		preview, _ := cfg["message"].(string)
		if preview == "" {
			preview = DefaultSettingsForceJoinMessage
		}
		botLabel := botFullName(me)
		uLabel := userFullName(&q.From)
		for _, pair := range [][2]string{
			{"{bot_mention}", botLabel},
			{"{mention}", uLabel}, {"{user_mention}", uLabel}, {"{user}", uLabel},
			{"{owner}", "Lexi"}, {"{hindi_anime}", "Lexi Anime Hindi"}, {"{remaining_count}", "3"},
		} {
			preview = strings.ReplaceAll(preview, pair[0], pair[1])
		}
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: truncateRunes(PlainPreview(preview), 190), ShowAlert: true})
		return nil

	case action == "forcejoin_message_default":
		if err := PatchSetting(bg, db.DB, "force_join", bson.M{"message": DefaultSettingsForceJoinMessage}, bson.M{"enabled": false, "channels": bson.A{}}); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		me, _ := services.GetBotIdentity(b)
		preview := strings.ReplaceAll(DefaultSettingsForceJoinMessage, "{mention}", userFullName(&q.From))
		preview = strings.ReplaceAll(preview, "{remaining_count}", "3")
		preview = strings.ReplaceAll(preview, "{bot_mention}", botFullName(me))
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{
			Text:      "✅ Force Sub message restored to the recommended default.\n\n" + truncateRunes(PlainPreview(preview), 130),
			ShowAlert: true,
		})
		RenderForceJoinMessage(b, q)
		return nil

	case action == "forcejoin_media":
		RenderForceJoinMedia(bg, b, q, db.DB)

	case action == "forcejoin_media_add":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "force_join"}).Decode(&cfg)
		if len(ForceJoinMediaItems(cfg)) >= 10 {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Maximum 10 media items allowed.", ShowAlert: true})
			RenderForceJoinMedia(bg, b, q, db.DB)
			return nil
		}
		store.SetState(chatID, userID, StateSettingWaiting)
		patch := map[string]any{"field": "forcejoin_media", "panel_kind": "forcejoin_media"}
		if qMsg != nil {
			patch["panel_chat_id"] = qMsg.Chat.Id
			patch["panel_message_id"] = qMsg.MessageId
		}
		store.UpdateData(chatID, userID, patch)
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Only GIFs and images are supported. Send the new force-sub poster here.", "", nil)
		}

	case strings.HasPrefix(action, "forcejoin_media_item:"):
		idx, _ := strconv.Atoi(action[strings.LastIndex(action, ":")+1:])
		RenderForceJoinMediaItem(bg, b, q, db.DB, idx)

	case strings.HasPrefix(action, "forcejoin_media_show:"):
		idx, _ := strconv.Atoi(action[strings.LastIndex(action, ":")+1:])
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "force_join"}).Decode(&cfg)
		items := ForceJoinMediaItems(cfg)
		if idx < 0 || idx >= len(items) {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "This media item no longer exists.", ShowAlert: true})
			RenderForceJoinMedia(bg, b, q, db.DB)
			return nil
		}
		if qMsg != nil {
			item := items[idx]
			var sent *gotgbot.Message
			if item.Type == "animation" {
				sent, _ = b.SendAnimation(qMsg.Chat.Id, gotgbot.InputFileByID(item.FileID), nil)
			} else {
				sent, _ = b.SendPhoto(qMsg.Chat.Id, gotgbot.InputFileByID(item.FileID), nil)
			}
			TrackTemporaryPrompt(store, chatID, userID, sent)
		}

	case strings.HasPrefix(action, "forcejoin_media_replace:"):
		idx, _ := strconv.Atoi(action[strings.LastIndex(action, ":")+1:])
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "force_join"}).Decode(&cfg)
		items := ForceJoinMediaItems(cfg)
		if idx < 0 || idx >= len(items) {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "This media item no longer exists.", ShowAlert: true})
			RenderForceJoinMedia(bg, b, q, db.DB)
			return nil
		}
		store.SetState(chatID, userID, StateSettingWaiting)
		patch := map[string]any{"field": "forcejoin_media_replace", "media_index": idx, "panel_kind": "forcejoin_media"}
		if qMsg != nil {
			patch["panel_chat_id"] = qMsg.Chat.Id
			patch["panel_message_id"] = qMsg.MessageId
		}
		store.UpdateData(chatID, userID, patch)
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, fmt.Sprintf("<i>Only GIFs and images are supported. Send the new Media %d.</i>", idx+1), "HTML", nil)
		}

	case strings.HasPrefix(action, "forcejoin_media_remove:"):
		idx, _ := strconv.Atoi(action[strings.LastIndex(action, ":")+1:])
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "force_join"}).Decode(&cfg)
		items := ForceJoinMediaItems(cfg)
		if idx >= 0 && idx < len(items) {
			items = append(items[:idx], items[idx+1:]...)
			next := make(bson.A, 0, len(items))
			for _, it := range items {
				next = append(next, bson.M{"type": it.Type, "file_id": it.FileID})
			}
			if _, err := db.DB.Collection("settings").UpdateOne(
				bg,
				bson.M{"key": "force_join"},
				bson.M{"$set": bson.M{"media_items": next}, "$unset": bson.M{"poster_file_id": "", "poster_photo_id": ""}},
				options.UpdateOne().SetUpsert(true),
			); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
			if qMsg != nil {
				TrackedAnswer(b, store, qMsg.Chat.Id, userID, "✨ Force-join poster removed successfully.", "", nil)
			}
		}
		RenderForceJoinMedia(bg, b, q, db.DB)

	case action == "forcejoin_verify_text":
		store.SetState(chatID, userID, StateSettingWaiting)
		store.UpdateData(chatID, userID, map[string]any{"field": "forcejoin_verify_text"})
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Send your new verification button text.", "", nil)
		}

	case action == "forcejoin_remove":
		channels, _ := EffectiveForceJoinChannels(bg, db.DB, settings, nil)
		var rows [][]kbButton
		for i, ch := range channels {
			rows = append(rows, []kbButton{{ch, fmt.Sprintf("settings:forcejoin_del:%d", i)}})
		}
		rows = append(rows, []kbButton{{"❮❮ BACK", "settings:forcejoin"}})
		EditSettingsPage(b, q, "REMOVE FORCE SUB CHANNEL\nSelect a channel to remove.", SettingsKB(rows))

	case strings.HasPrefix(action, "forcejoin_del:"):
		channels, _ := EffectiveForceJoinChannels(bg, db.DB, settings, nil)
		idx, err := strconv.Atoi(strings.SplitN(action, ":", 2)[1])
		if err == nil && idx >= 0 && idx < len(channels) {
			ch := channels[idx]
			channels = append(channels[:idx], channels[idx+1:]...)
			if err := PatchSetting(bg, db.DB, "force_join", bson.M{
				"channels":          channels,
				"channels_override": true,
				"enabled":           len(channels) > 0,
			}, nil); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
			CleanupPendingJoinRequestsForChannel(bg, b, db.DB, ch, nil)
		}
		RenderForceJoin(bg, b, q, db.DB, settings)

	case action == "custom_button":
		RenderCustomButtons(bg, b, q, db.DB)

	case action == "custom_button_add":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "custom_buttons"}).Decode(&cfg)
		if len(customButtonsSlice(cfg)) >= 2 {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Maximum 2 custom buttons allowed.", ShowAlert: true})
			RenderCustomButtons(bg, b, q, db.DB)
			return nil
		}
		extra := map[string]any{}
		if qMsg != nil {
			extra["custom_panel_chat_id"] = qMsg.Chat.Id
			extra["custom_panel_message_id"] = qMsg.MessageId
		}
		ShowInputPrompt(b, q, store, "custom_button_text", "Send the custom button text.", "custom_button", extra)

	case strings.HasPrefix(action, "custom_button_remove:"):
		idx, err := strconv.Atoi(action[strings.LastIndex(action, ":")+1:])
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "custom_buttons"}).Decode(&cfg)
		btns := customButtonsSlice(cfg)
		if err == nil && idx >= 0 && idx < len(btns) {
			btns = append(btns[:idx], btns[idx+1:]...)
			if err := PatchSetting(bg, db.DB, "custom_buttons", bson.M{"buttons": btns}, nil); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
		}
		RenderCustomButtons(bg, b, q, db.DB)

	case action == "custom_button_unused":
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "This button is a preview of the saved label.", ShowAlert: false})
		return nil

	case action == "start":
		RenderStart(bg, b, q, db.DB)

	case action == "start_text":
		RenderStartText(b, q)

	case action == "start_text_edit":
		var lines []string
		for _, pair := range StartVariables {
			lines = append(lines, fmt.Sprintf("<code>%s</code><i> — %s</i>", html.EscapeString(pair[0]), html.EscapeString(pair[1])))
		}
		extra := map[string]any{}
		if qMsg != nil {
			extra["panel_chat_id"] = qMsg.Chat.Id
			extra["panel_message_id"] = qMsg.MessageId
		}
		ShowInputPrompt(b, q, store, "start_text",
			"<i>Send The New Caption text.</i>\n\n<i>Available variables (tap any code to copy):</i>\n"+strings.Join(lines, "\n"),
			"start_text", extra)

	case action == "start_text_see":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "start_message"}).Decode(&cfg)
		rawText, _ := cfg["text"].(string)
		if rawText == "" {
			rawText = DefaultSettingsStartText
		}
		preview := services.NormalizeTelegramText(rawText)
		me, _ := services.GetBotIdentity(b)
		botLabel := botFullName(me)
		uLabel := userFullName(&q.From)
		first := q.From.FirstName
		if first == "" {
			first = "User"
		}
		for _, pair := range [][2]string{
			{"{bot_mention}", botLabel}, {"{bot_name}", botLabel}, {"{bot}", botLabel},
			{"{mention}", uLabel}, {"{user_mention}", uLabel}, {"{user}", uLabel},
			{"{first_name}", first}, {"{last_name}", q.From.LastName},
			{"{owner}", "Lexi"}, {"{hindi_anime}", "Lexi Anime Hindi"}, {"{anime}", "Lexi Anime"},
		} {
			preview = strings.ReplaceAll(preview, pair[0], pair[1])
		}
		preview = reMarkdownChars.ReplaceAllString(PlainPreview(preview), "")
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: truncateRunes(preview, 190), ShowAlert: true})
		return nil

	case action == "start_text_default":
		if err := PatchSetting(bg, db.DB, "start_message", bson.M{"text": DefaultSettingsStartText}, bson.M{"enabled": true}); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "✨ Successfully Restored to default.", ShowAlert: true})
		RenderStartText(b, q)
		return nil

	case action == "start_button":
		store.UpdateData(chatID, userID, map[string]any{"button_panel_kind": "start"})
		if panel := RenderStartButton(bg, b, q, db.DB); panel != nil {
			store.UpdateData(chatID, userID, map[string]any{
				"button_panel_chat_id":    panel.Chat.Id,
				"button_panel_message_id": panel.MessageId,
			})
		}

	case strings.HasPrefix(action, "start_button_toggle:"):
		idx := action[strings.LastIndex(action, ":")+1:]
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "start_message"}).Decode(&cfg)
		key := fmt.Sprintf("button%s_enabled", idx)
		enabled := false
		if v, ok := cfg[key].(bool); ok {
			enabled = v
		} else if idx == "1" {
			enabled, _ = cfg["button_enabled"].(bool)
		}
		if enabled {
			unsetFields := bson.M{
				fmt.Sprintf("button%s_text", idx): "",
				fmt.Sprintf("button%s_url", idx):  "",
			}
			if idx == "1" {
				unsetFields["button_text"] = ""
				unsetFields["button_url"] = ""
				unsetFields["button_enabled"] = ""
			}
			if _, err := db.DB.Collection("settings").UpdateOne(bg, bson.M{"key": "start_message"}, bson.M{"$set": bson.M{key: false}, "$unset": unsetFields}); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
			RenderStartButton(bg, b, q, db.DB)
		} else {
			store.SetState(chatID, userID, StateSettingWaiting)
			patch := map[string]any{"field": fmt.Sprintf("start_button_%s_text", idx), "button_index": idx, "panel_kind": "start"}
			if qMsg != nil {
				patch["panel_chat_id"] = qMsg.Chat.Id
				patch["panel_message_id"] = qMsg.MessageId
			}
			store.UpdateData(chatID, userID, patch)
			if qMsg != nil {
				TrackedAnswer(b, store, qMsg.Chat.Id, userID, fmt.Sprintf("Send text for Start Message Button %s.", idx), "", nil)
			}
		}

	case action == "start_button_1" || action == "start_button_2" || action == "start_button_3" || action == "start_button_4":
		idx := action[strings.LastIndex(action, "_")+1:]
		store.SetState(chatID, userID, StateSettingWaiting)
		patch := map[string]any{"field": fmt.Sprintf("start_button_%s_text", idx), "button_index": idx, "panel_kind": "start"}
		if qMsg != nil {
			patch["panel_chat_id"] = qMsg.Chat.Id
			patch["panel_message_id"] = qMsg.MessageId
		}
		store.UpdateData(chatID, userID, patch)
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, fmt.Sprintf("Send text for Start Message Button %s.", idx), "", nil)
		}

	case action == "start_button_text" || action == "start_button_link":
		store.SetState(chatID, userID, StateSettingWaiting)
		field := "start_button_1_text"
		prompt := "Send text for Start Button 1."
		if action == "start_button_link" {
			field = "start_button_1_link"
			prompt = "Now send the URL for Start Button 1."
		}
		patch := map[string]any{"field": field, "button_index": "1", "panel_kind": "start"}
		if qMsg != nil {
			patch["panel_chat_id"] = qMsg.Chat.Id
			patch["panel_message_id"] = qMsg.MessageId
		}
		store.UpdateData(chatID, userID, patch)
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, prompt, "", nil)
		}

	case action == "start_poster":
		RenderStartPoster(bg, b, q, db.DB)

	case action == "start_poster_add":
		store.SetState(chatID, userID, StateSettingWaiting)
		patch := map[string]any{"field": "start_poster", "panel_kind": "start"}
		if qMsg != nil {
			patch["panel_chat_id"] = qMsg.Chat.Id
			patch["panel_message_id"] = qMsg.MessageId
		}
		store.UpdateData(chatID, userID, patch)
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Only GIFs and images are supported. Send the new start media here.", "", nil)
		}

	case action == "start_poster_remove":
		if _, err := db.DB.Collection("settings").UpdateOne(bg, bson.M{"key": "start_message"}, bson.M{"$unset": bson.M{"poster_file_id": "", "poster_photo_id": ""}}, options.UpdateOne().SetUpsert(true)); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, "✨ Successfully removed your bot start poster.", "", nil)
		}
		RenderStartPoster(bg, b, q, db.DB)

	case action == "start_about" || action == "start_about_text":
		RenderStart(bg, b, q, db.DB)

	case action == "start_about_toggle":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "start_message"}).Decode(&cfg)
		cur := true
		if v, ok := cfg["about_enabled"].(bool); ok {
			cur = v
		}
		if err := PatchSetting(bg, db.DB, "start_message", bson.M{"about_enabled": !cur}, bson.M{"enabled": true, "text": DefaultSettingsStartText}); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		RenderStart(bg, b, q, db.DB)

	case action == "auto":
		RenderAuto(bg, b, q, db.DB)

	case action == "auto_toggle":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "auto_delete"}).Decode(&cfg)
		curEn, _ := cfg["enabled"].(bool)
		if !curEn {
			_ = PatchSetting(bg, db.DB, "auto_delete", bson.M{"enabled": true}, bson.M{"minutes": 5, "notice": DefaultSettingsNotice})
			_ = PatchSetting(bg, db.DB, "after_delete", bson.M{"enabled": false}, bson.M{"text": DefaultSettingsAfterText, "button_text": DefaultSettingsAfterButton})
		} else {
			var afterCfg bson.M
			_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "after_delete", "channel": bson.M{"$exists": false}}).Decode(&afterCfg)
			aText, _ := afterCfg["text"].(string)
			if aText == "" {
				aText = DefaultSettingsAfterText
			}
			aBtn, _ := afterCfg["button_text"].(string)
			if aBtn == "" {
				aBtn = DefaultSettingsAfterButton
			}
			aEn, _ := afterCfg["enabled"].(bool)
			cbEn, _ := afterCfg["callback_button_enabled"].(bool)
			cbText, _ := afterCfg["callback_button_text"].(string)
			snapshot := bson.M{
				"enabled":                 aEn,
				"text":                    aText,
				"button_text":             aBtn,
				"callback_button_enabled": cbEn,
				"callback_button_text":    cbText,
			}
			if _, err := db.DB.Collection("tasks").UpdateMany(
				bg,
				bson.M{"status": bson.M{"$in": bson.A{"pending", "processing"}}, "after_delete_snapshot": bson.M{"$exists": false}},
				bson.M{"$set": bson.M{"after_delete_snapshot": snapshot}},
			); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
			if err := PatchSetting(bg, db.DB, "auto_delete", bson.M{"enabled": false}, nil); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
			if err := PatchSetting(bg, db.DB, "after_delete", bson.M{"enabled": false}, nil); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
		}
		RenderAuto(bg, b, q, db.DB)

	case action == "auto_time":
		RenderAutoTime(bg, b, q, db.DB)

	case action == "auto_time_change":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "auto_delete"}).Decode(&cfg)
		cur := getAutoDeleteMinutesInt(cfg)
		nextVal := 2
		for i, m := range AutoDeleteMinutes {
			if m == cur {
				nextVal = AutoDeleteMinutes[(i+1)%len(AutoDeleteMinutes)]
				break
			}
		}
		if err := PatchSetting(bg, db.DB, "auto_delete", bson.M{"minutes": nextVal}, bson.M{"enabled": false, "notice": DefaultSettingsNotice}); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		RenderAutoTime(bg, b, q, db.DB)

	case action == "auto_message":
		RenderAutoMessage(b, q)

	case action == "auto_buttons":
		RenderAutoButtons(bg, b, q, db.DB)

	case strings.HasPrefix(action, "auto_button_toggle:"):
		idx := action[strings.LastIndex(action, ":")+1:]
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "auto_delete"}).Decode(&cfg)
		key := fmt.Sprintf("button%s_enabled", idx)
		if en, _ := cfg[key].(bool); en {
			if err := PatchSetting(bg, db.DB, "auto_delete", bson.M{key: false}, bson.M{"enabled": false, "minutes": 5, "notice": DefaultSettingsNotice}); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
			RenderAutoButtons(bg, b, q, db.DB)
		} else {
			store.SetState(chatID, userID, StateSettingWaiting)
			patch := map[string]any{"field": fmt.Sprintf("auto_button_%s_text", idx), "button_index": idx, "panel_kind": "auto"}
			if qMsg != nil {
				patch["panel_chat_id"] = qMsg.Chat.Id
				patch["panel_message_id"] = qMsg.MessageId
			}
			store.UpdateData(chatID, userID, patch)
			if qMsg != nil {
				TrackedAnswer(b, store, qMsg.Chat.Id, userID, fmt.Sprintf("Send text for Auto Delete Button %s.", idx), "", nil)
			}
		}

	case action == "auto_message_edit":
		store.SetState(chatID, userID, StateSettingWaiting)
		store.UpdateData(chatID, userID, map[string]any{"field": "auto_notice"})
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Send your new auto-delete message. Use {auto_delete_time} to insert the timer.", "", nil)
		}

	case action == "auto_message_see":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "auto_delete"}).Decode(&cfg)
		saved, _, _ := services.FormatNotice(cfg, getAutoDeleteMinutesInt(cfg), DefaultSettingsNotice)
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: truncateRunes(PlainPreview(saved), 190), ShowAlert: true})
		return nil

	case action == "auto_message_default":
		if err := PatchSetting(bg, db.DB, "auto_delete", bson.M{"notice": DefaultSettingsNotice}, bson.M{"enabled": false, "minutes": 5}); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		if _, err := db.DB.Collection("settings").UpdateOne(bg, bson.M{"key": "auto_delete"}, bson.M{"$unset": bson.M{"notice_entities": ""}}); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "auto_delete"}).Decode(&cfg)
		defText := strings.ReplaceAll(DefaultSettingsNotice, "{auto_delete_time}", TimeWords(getAutoDeleteMinutesInt(cfg)))
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{
			Text:      "✅ Default successfully set!\n\n" + truncateRunes(PlainPreview(defText), 145),
			ShowAlert: true,
		})
		RenderAutoMessage(b, q)
		return nil

	case action == "after" || action == "after_text":
		RenderAfter(bg, b, q, db.DB)

	case action == "after_toggle":
		var auto bson.M
		if db.DB.Collection("settings").FindOne(bg, bson.M{"key": "auto_delete", "enabled": true}).Decode(&auto) != nil {
			if qMsg != nil {
				TrackedAnswer(b, store, qMsg.Chat.Id, userID, "After Delete only works when Auto Delete is enabled.", "", nil)
			}
			RenderAfter(bg, b, q, db.DB)
			return nil
		}
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "after_delete"}).Decode(&cfg)
		if en, _ := cfg["enabled"].(bool); en {
			aText, _ := cfg["text"].(string)
			if aText == "" {
				aText = DefaultSettingsAfterText
			}
			aBtn, _ := cfg["button_text"].(string)
			if aBtn == "" {
				aBtn = DefaultSettingsAfterButton
			}
			cbEn, _ := cfg["callback_button_enabled"].(bool)
			cbText, _ := cfg["callback_button_text"].(string)
			snapshot := bson.M{
				"enabled":                 true,
				"text":                    aText,
				"button_text":             aBtn,
				"callback_button_enabled": cbEn,
				"callback_button_text":    cbText,
			}
			if _, err := db.DB.Collection("tasks").UpdateMany(
				bg,
				bson.M{"status": bson.M{"$in": bson.A{"pending", "processing"}}, "after_delete_snapshot": bson.M{"$exists": false}},
				bson.M{"$set": bson.M{"after_delete_snapshot": snapshot}},
			); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
			if err := PatchSetting(bg, db.DB, "after_delete", bson.M{"enabled": false}, nil); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
		} else {
			_ = PatchSetting(bg, db.DB, "after_delete", bson.M{"enabled": true}, bson.M{"text": DefaultSettingsAfterText, "button_text": DefaultSettingsAfterButton})
		}
		RenderAfter(bg, b, q, db.DB)

	case action == "after_callback_toggle":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "after_delete", "channel": bson.M{"$exists": false}}).Decode(&cfg)
		if en, _ := cfg["callback_button_enabled"].(bool); en {
			if _, err := db.DB.Collection("settings").UpdateOne(
				bg,
				bson.M{"key": "after_delete", "channel": bson.M{"$exists": false}},
				bson.M{"$set": bson.M{"callback_button_enabled": false}, "$unset": bson.M{"callback_button_text": ""}},
			); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
			RenderAfter(bg, b, q, db.DB)
		} else {
			store.SetState(chatID, userID, StateSettingWaiting)
			patch := map[string]any{"field": "after_callback_button_text"}
			if qMsg != nil {
				patch["panel_chat_id"] = qMsg.Chat.Id
				patch["panel_message_id"] = qMsg.MessageId
			}
			store.UpdateData(chatID, userID, patch)
			if qMsg != nil {
				TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Send the text for the After Delete callback button.", "", nil)
			}
		}

	case action == "after_text_message" || action == "after_text_button":
		store.SetState(chatID, userID, StateSettingWaiting)
		patch := map[string]any{"field": action}
		if qMsg != nil {
			patch["panel_chat_id"] = qMsg.Chat.Id
			patch["panel_message_id"] = qMsg.MessageId
		}
		store.UpdateData(chatID, userID, patch)
		if qMsg != nil {
			prompt := "Send the new After Delete button text."
			if action == "after_text_message" {
				prompt = "Send the new After Delete message text."
			}
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, prompt, "", nil)
		}

	case action == "invalid":
		RenderInvalid(bg, b, q, db.DB)

	case action == "invalid_toggle":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "invalid_post"}).Decode(&cfg)
		cur, _ := cfg["enabled"].(bool)
		if err := PatchSetting(bg, db.DB, "invalid_post", bson.M{"enabled": !cur}, bson.M{"text": DefaultInvalid, "about_enabled": false}); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		RenderInvalid(bg, b, q, db.DB)

	case action == "invalid_text":
		RenderInvalidText(b, q)

	case action == "invalid_text_edit":
		var lines []string
		for _, pair := range StartVariables {
			lines = append(lines, fmt.Sprintf("<code>%s</code><i> — %s</i>", html.EscapeString(pair[0]), html.EscapeString(pair[1])))
		}
		extra := map[string]any{}
		if qMsg != nil {
			extra["panel_chat_id"] = qMsg.Chat.Id
			extra["panel_message_id"] = qMsg.MessageId
		}
		ShowInputPrompt(b, q, store, "invalid_text",
			"<i>Send The New Caption text.</i>\n\n<i>Available variables (tap any code to copy):</i>\n"+strings.Join(lines, "\n"),
			"invalid_text", extra)

	case action == "invalid_text_see":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "invalid_post"}).Decode(&cfg)
		me, _ := services.GetBotIdentity(b)
		preview, _ := cfg["text"].(string)
		if preview == "" {
			preview = DefaultInvalid
		}
		botLabel := botFullName(me)
		uLabel := userFullName(&q.From)
		first := q.From.FirstName
		if first == "" {
			first = "User"
		}
		for _, pair := range [][2]string{
			{"{bot_mention}", botLabel}, {"{bot_name}", botLabel}, {"{bot}", botLabel},
			{"{mention}", uLabel}, {"{user_mention}", uLabel}, {"{user}", uLabel},
			{"{first_name}", first}, {"{last_name}", q.From.LastName},
			{"{owner}", "Lexi"}, {"{anime}", "Lexi Anime"}, {"{hindi_anime}", "Lexi Anime Hindi"},
		} {
			preview = strings.ReplaceAll(preview, pair[0], pair[1])
		}
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: truncateRunes(PlainPreview(preview), 190), ShowAlert: true})
		return nil

	case action == "invalid_text_default":
		if err := PatchSetting(bg, db.DB, "invalid_post", bson.M{"text": DefaultInvalid}, bson.M{"enabled": true, "about_enabled": false}); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "✨ Successfully Restored to default.", ShowAlert: true})
		RenderInvalidText(b, q)
		return nil

	case action == "invalid_button":
		store.UpdateData(chatID, userID, map[string]any{"button_panel_kind": "invalid"})
		if panel := RenderInvalidButton(bg, b, q, db.DB); panel != nil {
			store.UpdateData(chatID, userID, map[string]any{
				"button_panel_chat_id":    panel.Chat.Id,
				"button_panel_message_id": panel.MessageId,
			})
		}

	case strings.HasPrefix(action, "invalid_button_toggle:"):
		idx := action[strings.LastIndex(action, ":")+1:]
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "invalid_post"}).Decode(&cfg)
		key := fmt.Sprintf("button%s_enabled", idx)
		enabled := false
		if v, ok := cfg[key].(bool); ok {
			enabled = v
		} else if idx == "1" {
			bt, _ := cfg["button_text"].(string)
			bu, _ := cfg["button_url"].(string)
			enabled = bt != "" && bu != ""
		}
		if enabled {
			unsetFields := bson.M{
				fmt.Sprintf("button%s_text", idx): "",
				fmt.Sprintf("button%s_url", idx):  "",
			}
			if idx == "1" {
				unsetFields["button_text"] = ""
				unsetFields["button_url"] = ""
			}
			if _, err := db.DB.Collection("settings").UpdateOne(bg, bson.M{"key": "invalid_post"}, bson.M{"$set": bson.M{key: false}, "$unset": unsetFields}, options.UpdateOne().SetUpsert(true)); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
			RenderInvalidButton(bg, b, q, db.DB)
		} else {
			store.SetState(chatID, userID, StateSettingWaiting)
			patch := map[string]any{"field": fmt.Sprintf("invalid_button_%s_text", idx), "button_index": idx, "panel_kind": "invalid"}
			if qMsg != nil {
				patch["panel_chat_id"] = qMsg.Chat.Id
				patch["panel_message_id"] = qMsg.MessageId
			}
			store.UpdateData(chatID, userID, patch)
			if qMsg != nil {
				TrackedAnswer(b, store, qMsg.Chat.Id, userID, fmt.Sprintf("Send text for Invalid Message Button %s.", idx), "", nil)
			}
		}

	case action == "invalid_button_1" || action == "invalid_button_2" || action == "invalid_button_3" || action == "invalid_button_4":
		idx := action[strings.LastIndex(action, "_")+1:]
		store.SetState(chatID, userID, StateSettingWaiting)
		patch := map[string]any{"field": fmt.Sprintf("invalid_button_%s_text", idx), "button_index": idx, "panel_kind": "invalid"}
		if qMsg != nil {
			patch["panel_chat_id"] = qMsg.Chat.Id
			patch["panel_message_id"] = qMsg.MessageId
		}
		store.UpdateData(chatID, userID, patch)
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, fmt.Sprintf("Send text for Invalid Button %s.", idx), "", nil)
		}

	case action == "invalid_button_text" || action == "invalid_button_link":
		store.SetState(chatID, userID, StateSettingWaiting)
		field := "invalid_button_1_text"
		prompt := "Send text for Invalid Button 1."
		if action == "invalid_button_link" {
			field = "invalid_button_1_link"
			prompt = "Now send the URL for Invalid Button 1."
		}
		patch := map[string]any{"field": field, "button_index": "1", "panel_kind": "invalid"}
		if qMsg != nil {
			patch["panel_chat_id"] = qMsg.Chat.Id
			patch["panel_message_id"] = qMsg.MessageId
		}
		store.UpdateData(chatID, userID, patch)
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, prompt, "", nil)
		}

	case action == "invalid_poster":
		RenderPoster(bg, b, q, db.DB)

	case action == "poster_add":
		store.SetState(chatID, userID, StateSettingWaiting)
		patch := map[string]any{"field": "poster", "panel_kind": "invalid_media"}
		if qMsg != nil {
			patch["panel_chat_id"] = qMsg.Chat.Id
			patch["panel_message_id"] = qMsg.MessageId
		}
		store.UpdateData(chatID, userID, patch)
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Only GIFs and images are supported. Send the new Invalid Message media here.", "", nil)
		}

	case action == "poster_remove":
		if _, err := db.DB.Collection("settings").UpdateOne(bg, bson.M{"key": "invalid_post"}, bson.M{"$unset": bson.M{"poster_file_id": "", "poster_photo_id": ""}}, options.UpdateOne().SetUpsert(true)); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, "✨ Successfully removed your bot Invalid Message poster.", "", nil)
		}
		RenderPoster(bg, b, q, db.DB)

	case action == "invalid_about":
		RenderAbout(bg, b, q, db.DB)

	case action == "invalid_about_toggle":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "invalid_post"}).Decode(&cfg)
		cur, _ := cfg["about_enabled"].(bool)
		if err := PatchSetting(bg, db.DB, "invalid_post", bson.M{"about_enabled": !cur}, bson.M{"enabled": false}); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		RenderInvalid(bg, b, q, db.DB)

	case action == "forcejoin_animation" || action == "animation_mode":
		RenderAnimation(bg, b, q, db.DB)

	case action == "file_animation":
		var cfg bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "animation"}).Decode(&cfg)
		if s, _ := cfg["file_animation_text"].(string); s != "" {
			if _, err := db.DB.Collection("settings").UpdateOne(bg, bson.M{"key": "animation"}, bson.M{"$unset": bson.M{"file_animation_text": ""}}); err != nil {
				_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
				return err
			}
			RenderAnimation(bg, b, q, db.DB)
		} else {
			store.SetState(chatID, userID, StateSettingWaiting)
			patch := map[string]any{"field": "file_animation_text"}
			if qMsg != nil {
				patch["animation_panel_chat_id"] = qMsg.Chat.Id
				patch["animation_panel_message_id"] = qMsg.MessageId
			}
			store.UpdateData(chatID, userID, patch)
			if qMsg != nil {
				TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Send the Blink text. It will briefly appear before each file or batch delivery.", "", nil)
			}
		}

	case action == "animation_frames":
		store.SetState(chatID, userID, StateSettingWaiting)
		patch := map[string]any{"field": "animation_frames_collect", "pending_frames": []string{}}
		if qMsg != nil {
			patch["animation_panel_chat_id"] = qMsg.Chat.Id
			patch["animation_panel_message_id"] = qMsg.MessageId
		}
		store.UpdateData(chatID, userID, patch)
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Send frame 1 of 6. Send at least 1 frame, then /done to save (maximum 6).", "", nil)
		}

	case action == "animation_mode_toggle":
		var raw bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "animation"}).Decode(&raw)
		cfg := NormalizeAnimationConfig(raw)
		cur, _ := cfg["mode"].(string)
		nextMode := NextAnimationMode(cur)
		if _, err := db.DB.Collection("settings").UpdateOne(
			bg,
			bson.M{"key": "animation"},
			bson.M{
				"$set":   bson.M{"mode": nextMode, "enabled": nextMode != "disabled"},
				"$unset": bson.M{"prefix": "", "prefix_enabled": "", "frames_enabled": ""},
			},
			options.UpdateOne().SetUpsert(true),
		); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		RenderAnimation(bg, b, q, db.DB)

	case action == "animation_speed":
		var raw bson.M
		_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "animation"}).Decode(&raw)
		cfg := NormalizeAnimationConfig(raw)
		speed, _ := cfg["speed"].(float64)
		steps := int(math.Round((speed - 0.20) / 0.05))
		nextSpeed := math.Round((0.20+float64((steps+1)%17)*0.05)*100) / 100
		if _, err := db.DB.Collection("settings").UpdateOne(bg, bson.M{"key": "animation"}, bson.M{"$set": bson.M{"speed": nextSpeed}}, options.UpdateOne().SetUpsert(true)); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		RenderAnimation(bg, b, q, db.DB)

	case action == "shortener":
		RenderShortener(bg, b, q, db.DB)

	case action == "shortener_add":
		store.SetState(chatID, userID, StateSettingWaiting)
		store.UpdateData(chatID, userID, map[string]any{"field": "shortener_url"})
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Send your shortener website URL here (for example https://gplinks.com). Compatible provider API endpoints are also accepted.", "", nil)
		}

	case action == "shortener_remove":
		if _, err := db.DB.Collection("settings").UpdateOne(bg, bson.M{"key": "shortener"}, bson.M{"$set": bson.M{"enabled": false}, "$unset": bson.M{"token": ""}}); err != nil {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not save settings.", ShowAlert: true})
			return err
		}
		RenderShortener(bg, b, q, db.DB)

	case action == "mods":
		RenderMods(bg, b, q, db.DB)

	case action == "mod_add":
		if !services.IsOwner(userID, settings) {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Only the owner can add moderators.", ShowAlert: true})
			return nil
		}
		if cnt, _ := db.DB.Collection("moderators").CountDocuments(bg, bson.M{}); cnt >= 3 {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Maximum 3 moderators allowed.", ShowAlert: true})
			return nil
		}
		store.SetState(chatID, userID, StateSettingWaiting)
		store.UpdateData(chatID, userID, map[string]any{"field": "mod_id"})
		if qMsg != nil {
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, "Please send the Telegram user ID of the new moderator.", "", nil)
		}

	case action == "mod_remove":
		if !services.IsOwner(userID, settings) {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Only the owner can remove moderators.", ShowAlert: true})
			return nil
		}
		var mods []bson.M
		if cur, err := db.DB.Collection("moderators").Find(bg, bson.M{}, options.Find().SetSort(bson.D{{Key: "user_id", Value: 1}}).SetLimit(3)); err == nil {
			_ = cur.All(bg, &mods)
			cur.Close(bg)
		}
		var rows [][]kbButton
		for _, m := range mods {
			uid, _ := database.ToInt64(m["user_id"])
			fname, _ := m["first_name"].(string)
			if fname == "" {
				fname = fmt.Sprintf("User %d", uid)
			}
			rows = append(rows, []kbButton{{fname, fmt.Sprintf("settings:mod_del:%d", uid)}})
		}
		rows = append(rows, []kbButton{{"❮❮ BACK", "settings:mods"}})
		EditSettingsPage(b, q, "REMOVE MODERATOR\nSelect the moderator you want to remove.", SettingsKB(rows))

	case strings.HasPrefix(action, "mod_del:"):
		if !services.IsOwner(userID, settings) {
			_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Only the owner can remove moderators.", ShowAlert: true})
			return nil
		}
		uid, _ := strconv.ParseInt(strings.SplitN(action, ":", 2)[1], 10, 64)
		res, _ := db.DB.Collection("moderators").DeleteOne(bg, bson.M{"user_id": uid})
		if qMsg != nil {
			msgTxt := "Moderator not found."
			if res != nil && res.DeletedCount > 0 {
				msgTxt = "✨ Successfully removed moderator."
			}
			TrackedAnswer(b, store, qMsg.Chat.Id, userID, msgTxt, "", nil)
		}
		RenderMods(bg, b, q, db.DB)

	case action == "stats":
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: BuildStatsText(bg, db.DB), ShowAlert: true})
		return nil
	}

	_, _ = q.Answer(b, nil)
	return nil
}
