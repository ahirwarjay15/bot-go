package handlers

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func loadDeleteSettings(ctx context.Context, db *mongo.Database) (bson.M, bson.M, error) {
	cur, err := db.Collection("settings").Find(ctx, bson.M{"key": bson.M{"$in": bson.A{"auto_delete", "after_delete"}}, "channel": bson.M{"$exists": false}})
	if err != nil {
		return nil, nil, err
	}
	defer cur.Close(ctx)
	auto, after := bson.M{}, bson.M{}
	for cur.Next(ctx) {
		var doc bson.M
		if err := cur.Decode(&doc); err != nil {
			return nil, nil, err
		}
		if doc["key"] == "auto_delete" {
			auto = doc
		} else {
			after = doc
		}
	}
	return auto, after, cur.Err()
}

func preserveAfterDeleteTasks(ctx context.Context, db *mongo.Database, cfg bson.M) error {
	text, _ := cfg["text"].(string)
	if text == "" {
		text = DefaultSettingsAfterText
	}
	button, _ := cfg["button_text"].(string)
	if button == "" {
		button = DefaultSettingsAfterButton
	}
	enabled, _ := cfg["enabled"].(bool)
	cb, _ := cfg["callback_button_enabled"].(bool)
	cbText, _ := cfg["callback_button_text"].(string)
	_, err := db.Collection("tasks").UpdateMany(ctx, bson.M{"status": bson.M{"$in": bson.A{"pending", "processing"}}, "after_delete_snapshot": bson.M{"$exists": false}}, bson.M{"$set": bson.M{"after_delete_snapshot": bson.M{"enabled": enabled, "text": text, "button_text": button, "callback_button_enabled": cb, "callback_button_text": cbText}}})
	return err
}

func setAutoDeleteEnabled(ctx context.Context, db *mongo.Database, enabled bool) error {
	var after bson.M
	if !enabled {
		_, cfg, err := loadDeleteSettings(ctx, db)
		if err != nil {
			return err
		}
		after = cfg
	}
	return applyAutoDeleteEnabled(ctx, db, enabled, after)
}

func applyAutoDeleteEnabled(ctx context.Context, db *mongo.Database, enabled bool, after bson.M) error {
	if !enabled {
		if err := preserveAfterDeleteTasks(ctx, db, after); err != nil {
			return err
		}
	}
	if err := PatchSetting(ctx, db, "auto_delete", bson.M{"enabled": enabled}, bson.M{"minutes": 5, "notice": DefaultSettingsNotice}); err != nil {
		return err
	}
	if !enabled {
		return PatchSetting(ctx, db, "after_delete", bson.M{"enabled": false}, bson.M{"text": DefaultSettingsAfterText, "button_text": DefaultSettingsAfterButton})
	}
	return nil
}

func setAfterDeleteEnabled(ctx context.Context, db *mongo.Database, enabled bool) error {
	auto, after, err := loadDeleteSettings(ctx, db)
	if err != nil {
		return err
	}
	return applyAfterDeleteEnabled(ctx, db, enabled, auto, after)
}

func applyAfterDeleteEnabled(ctx context.Context, db *mongo.Database, enabled bool, auto, after bson.M) error {
	if enabled {
		if auto["enabled"] != true {
			return mongo.ErrNoDocuments
		}
	} else if err := preserveAfterDeleteTasks(ctx, db, after); err != nil {
		return err
	}
	return PatchSetting(ctx, db, "after_delete", bson.M{"enabled": enabled}, bson.M{"text": DefaultSettingsAfterText, "button_text": DefaultSettingsAfterButton})
}

type directSettingPrompt struct { Field, Text string }

var directSettingPrompts = map[string]directSettingPrompt{
	"set_start": {"direct_start", "Send on or off to enable or disable the Start message."},
	"set_start_text": {"start_text", "Send the new Start message caption."},
	"set_invalid": {"direct_invalid", "Send on or off to enable or disable the Invalid message."},
	"set_invalid_text": {"invalid_text", "Send the new Invalid message caption."},
	"set_auto_delete": {"direct_auto_delete", "Send on or off to enable or disable Auto Delete."},
	"set_auto_delete_time": {"direct_auto_time", "Send the Auto Delete time in minutes: 2, 5, 10, 15, 30, 60, 180, 360, 720 or 1440."},
	"set_notice": {"auto_notice", "Send the new Auto Delete message. Use {auto_delete_time} for the timer."},
	"set_after_delete": {"direct_after_delete", "Send on or off to enable or disable After Delete."},
	"set_after_delete_text": {"after_text_message", "Send the new After Delete message text."},
	"set_after_delete_button": {"after_text_button", "Send the new After Delete button text."},
	"set_shortener": {"shortener_url", "Send the shortener website URL."},
}

func HandleDirectSettingPrompt(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage, command string) (bool, error) {
	p, ok := directSettingPrompts[command]
	if !ok { return false, nil }
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil || !services.IsOwner(msg.From.Id, settings) { return true, nil }
	if msg.Chat.Type != "private" { return true, nil }
	state := store.GetState(msg.Chat.Id, msg.From.Id)
	if state != "" && state != StateSettingWaiting {
		_, err := b.SendMessage(msg.Chat.Id, "<i>Finish or cancel the active operation first.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return true, err
	}
	if _, hasArg := splitCommandArg(msg.Text); hasArg { return false, nil }
	old := store.GetData(msg.Chat.Id, msg.From.Id)
	prompt, err := b.SendMessage(msg.Chat.Id, FormatInputPrompt(p.Text), &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	if err != nil || prompt == nil { return true, err }
	RemoveTemporaryPrompts(b, old)
	store.Clear(msg.Chat.Id, msg.From.Id)
	store.SetState(msg.Chat.Id, msg.From.Id, StateSettingWaiting)
	TrackTemporaryPrompt(store, msg.Chat.Id, msg.From.Id, prompt)
	store.UpdateData(msg.Chat.Id, msg.From.Id, map[string]any{"field": p.Field, "input_prompt_chat_id": msg.Chat.Id, "input_prompt_message_id": prompt.MessageId})
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	return true, nil
}

func handleDirectSettingInput(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage, field, value string) bool {
	msg := ctx.EffectiveMessage
	bg := context.Background()
	id := msg.From.Id
	answer := func(s string) { _, _ = b.SendMessage(msg.Chat.Id, FormatInputPrompt(s), &gotgbot.SendMessageOpts{ParseMode: "HTML"}) }
	var err error
	if field == "direct_auto_time" {
		min, parseErr := strconv.Atoi(value)
		allowed := false
		for _, v := range AutoDeleteMinutes { if min == v { allowed = true } }
		if parseErr != nil || !allowed { answer(directSettingPrompts["set_auto_delete_time"].Text); return true }
		err = PatchSetting(bg, db.DB, "auto_delete", bson.M{"minutes": min}, bson.M{"enabled": false, "notice": DefaultSettingsNotice})
	} else {
		low := strings.ToLower(value)
		if low != "on" && low != "off" { answer("Send on or off."); return true }
		enabled := low == "on"
		switch field {
		case "direct_start":
			err = PatchSetting(bg, db.DB, "start_message", bson.M{"enabled": enabled}, bson.M{"text": DefaultSettingsStartText})
		case "direct_invalid":
			err = PatchSetting(bg, db.DB, "invalid_post", bson.M{"enabled": enabled}, bson.M{"text": DefaultInvalid})
		case "direct_auto_delete":
			err = setAutoDeleteEnabled(bg, db.DB, enabled)
		case "direct_after_delete":
			err = setAfterDeleteEnabled(bg, db.DB, enabled)
		default:
			err = fmt.Errorf("unknown direct setting")
		}
	}
	if err != nil { answer("Could not save setting. If enabling After Delete, enable Auto Delete first. Please try again."); return true }
	answer("✨ Successfully updated setting.")
	RemoveTemporaryPrompts(b, store.GetData(msg.Chat.Id, id))
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	store.Clear(msg.Chat.Id, id)
	return true
}
