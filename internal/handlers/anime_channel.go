package handlers

import (
	"context"
	"errors"
	"fmt"
	"html"
	"sync"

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

const StateAnimeChannel = "AnimeChannel:waiting"
const animeChannelRequestID = 5201

var animeChannelCache sync.Map

func animeChannelFilter(botID int64) bson.M {
	return bson.M{"key": "anime_links_channel", "channel": fmt.Sprintf("bot:%d", botID)}
}

// Only called at startup or when an owner explicitly requests an anime operation.
func LoadAnimeLinksChannel(ctx context.Context, db *mongo.Database, botID int64) (int64, error) {
	var row bson.M
	err := db.Collection("settings").FindOne(ctx, animeChannelFilter(botID)).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		animeChannelCache.Delete(botID)
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	id, _ := database.ToInt64(row["chat_id"])
	if id >= 0 {
		return 0, errors.New("invalid saved anime links channel")
	}
	animeChannelCache.Store(botID, id)
	return id, nil
}

func IsAnimeLinksChannel(botID, chatID int64) bool {
	v, ok := animeChannelCache.Load(botID)
	return ok && v == chatID
}

func animeChannelPickerKeyboard() *gotgbot.ReplyKeyboardMarkup {
	return chatPicker(animeChannelRequestID, 5202)
}

func beginAnimeChannelSetup(b *gotgbot.Bot, msg *gotgbot.Message, store *fsm.MemoryStorage, resume bool) error {
	id := msg.From.Id
	data := store.GetData(id, id)
	if running, _ := data["generation_running"].(bool); running {
		return nil
	}
	state := store.GetState(id, id)
	if state != "" && state != StateAnimeChannel && !(resume && state == StateAnimeGenerating) {
		_, err := b.SendMessage(id, "<i>Finish or cancel the active operation before setting the links channel.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	prompt, err := b.SendMessage(id, "<i>"+pickerHelp+" The bot must be an administrator and able to post links. To recover a collection, select its original destination. Send /cancel to stop.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	if err != nil || prompt == nil {
		return err
	}
	opening, err := b.SendMessage(id, pickerOpening, &gotgbot.SendMessageOpts{ParseMode: "HTML", ReplyMarkup: animeChannelPickerKeyboard()})
	if err != nil || opening == nil {
		safeDeleteMessage(b, id, prompt.MessageId)
		return err
	}
	RemoveTemporaryPrompts(b, data)
	store.UpdateData(id, id, map[string]any{"temporary_prompt_ids": []trackedPromptRef{}})
	TrackTemporaryPrompt(store, id, id, opening)
	if old, ok := database.ToInt64(data["anime_channel_prompt_id"]); ok && old > 0 {
		safeDeleteMessage(b, id, old)
	}
	store.SetState(id, id, StateAnimeChannel)
	store.UpdateData(id, id, map[string]any{"anime_channel_prompt_id": prompt.MessageId, "anime_channel_resume": resume})
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	return nil
}

func HandleLinkChannelCommand(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil || msg.Chat.Type != "private" || !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	state := store.GetState(msg.Chat.Id, msg.From.Id)
	if state != "" && state != StateAnimeChannel {
		_, err := b.SendMessage(msg.Chat.Id, "<i>Finish or cancel the active operation before changing the links channel.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	return beginAnimeChannelSetup(b, msg, store, false)
}

func HandleAnimeChannelCancel(b *gotgbot.Bot, ctx *ext.Context, store *fsm.MemoryStorage) bool {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil || store.GetState(msg.Chat.Id, msg.From.Id) != StateAnimeChannel {
		return false
	}
	id := msg.From.Id
	data := store.GetData(id, id)
	if _, err := b.SendMessage(id, "<i>Links channel setup cancelled.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"}); err != nil {
		return true
	}
	dismissReplyKeyboard(b, id)
	RemoveTemporaryPrompts(b, data)
	if p, ok := database.ToInt64(data["anime_channel_prompt_id"]); ok {
		safeDeleteMessage(b, id, p)
	}
	store.Clear(id, id)
	safeDeleteMessage(b, id, msg.MessageId)
	return true
}

func HandleAnimeChannelInput(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) bool {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil || msg.Chat.Type != "private" || !services.IsOwner(msg.From.Id, settings) || store.GetState(msg.Chat.Id, msg.From.Id) != StateAnimeChannel {
		return false
	}
	id := msg.From.Id
	data := store.GetData(id, id)
	answer := func(text string) { TrackedAnswer(b, store, id, id, text, "", nil) }
	chat, err := selectedChat(b, msg, animeChannelRequestID, 5202)
	if err != nil {
		answer(err.Error())
		return true
	}
	channelID := chat.Id
	if settings.SourceChannelID != nil && channelID == *settings.SourceChannelID {
		answer("Choose a links channel different from the file storage channel.")
		return true
	}
	bg := context.Background()
	me, err := services.GetBotIdentity(b)
	if err != nil || me == nil {
		answer("Could not verify bot identity. Please try again.")
		return true
	}
	member, err := b.GetChatMemberWithContext(bg, chat.Id, me.Id, nil)
	if err != nil || member == nil {
		answer("Could not verify bot permissions in this channel.")
		return true
	}
	rights := member.MergeChatMember()
	if rights.Status != "creator" && (rights.Status != "administrator" || (chat.Type == "channel" && !rights.CanPostMessages)) {
		answer("Make the bot an administrator with permission to post links.")
		return true
	}
	dismissReplyKeyboard(b, id)
	RemoveTemporaryPrompts(b, data)
	store.UpdateData(id, id, map[string]any{"temporary_prompt_ids": []trackedPromptRef{}})
	// For old unfinished sessions, bind the explicitly selected original destination.
	// Existing new-format sessions retain their own destination even after updates.
	var pending animeGenerationSession
	sessions := db.DB.Collection("anime_generation_sessions")
	err = sessions.FindOne(bg, bson.M{"_id": animeSessionKey(b.Id, id)}).Decode(&pending)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		answer("Could not check the pending collection. Please try again.")
		return true
	}
	if err == nil && pending.DestinationChatID == 0 {
		if _, err := sessions.UpdateOne(bg, bson.M{"_id": animeSessionKey(b.Id, id), "$or": bson.A{bson.M{"destination_chat_id": bson.M{"$exists": false}}, bson.M{"destination_chat_id": 0}}}, bson.M{"$set": bson.M{"destination_chat_id": chat.Id}}); err != nil {
			answer("Could not bind the previous collection. Please try again.")
			return true
		}
	}
	filter := animeChannelFilter(b.Id)
	_, err = db.DB.Collection("settings").UpdateOne(bg, filter, bson.M{"$set": bson.M{"chat_id": chat.Id, "title": chat.Title}}, options.UpdateOne().SetUpsert(true))
	if err != nil {
		answer("Could not save the channel. Please try again.")
		return true
	}
	animeChannelCache.Store(b.Id, chat.Id)
	success, err := b.SendMessage(id, fmt.Sprintf("<i>✨ Links channel saved: %s.</i>", html.EscapeString(chat.Title)), &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	if err != nil || success == nil {
		return true
	}
	if p, ok := database.ToInt64(data["anime_channel_prompt_id"]); ok {
		safeDeleteMessage(b, id, p)
	}
	resume, _ := data["anime_channel_resume"].(bool)
	store.Clear(id, id)
	if resume {
		_ = HandleAnimeCommand(b, ctx, settings, db, store)
	} else {
		safeDeleteMessage(b, id, msg.MessageId)
	}
	return true
}
