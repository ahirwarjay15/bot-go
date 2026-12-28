package handlers

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/url"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func settingsHomeKB() *gotgbot.InlineKeyboardMarkup {
	return SettingsKB([][]kbButton{
		{{"START", "settings:start"}, {"FORCE SUB", "settings:forcejoin"}},
		{{"ANIMATION", "settings:forcejoin_animation"}, {"AUTO DELETE", "settings:auto"}},
		{{"INVALID", "settings:invalid"}, {"SHORTENER", "settings:shortener"}},
		{{"MODERATORS", "settings:mods"}, {"STATS", "settings:stats"}},
		{{"CUSTOM BUTTON", "settings:custom_button"}},
	})
}

func botDisplayNameLink(me *gotgbot.User) string {
	fullName := "Bot"
	username := ""
	if me != nil {
		username = strings.TrimSpace(me.Username)
		if strings.EqualFold(username, "<missing>") {
			username = ""
		}
		fullName = strings.TrimSpace(me.FirstName + " " + me.LastName)
		if fullName == "" || strings.EqualFold(strings.TrimSpace(me.FirstName), "<missing>") {
			fullName = "Bot"
			if username != "" {
				fullName = "@" + username
			}
		}
	}
	esc := html.EscapeString(fullName)
	if username != "" {
		return fmt.Sprintf(`<a href="https://t.me/%s">%s</a>`, html.EscapeString(username), esc)
	}
	return esc
}

func settingsHomeText(me *gotgbot.User) string {
	return FormatSettingsPage(fmt.Sprintf("SETTINGS\n\n<i>✰ Nᴀᴍᴇ: %s</i>\n\n<i>Choose a feature below to review or change its settings.</i>", botDisplayNameLink(me)))
}

func RenderSettingsHome(b *gotgbot.Bot, q *gotgbot.CallbackQuery) {
	me, _ := services.GetBotIdentity(b)
	EditSettingsPage(b, q, settingsHomeText(me), settingsHomeKB())
}

func loadForceJoinSettings(ctx context.Context, db *mongo.Database, settings *config.Settings) (bson.M, []string, map[string]bson.M, error) {
	cfg := bson.M{}
	saved := make(map[string]bson.M)
	cur, err := db.Collection("settings").Find(ctx, bson.M{"key": bson.M{"$in": bson.A{"force_join", "force_join_channel"}}})
	if err != nil {
		return nil, nil, nil, err
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var doc bson.M
		if err := cur.Decode(&doc); err != nil {
			return nil, nil, nil, err
		}
		if doc["key"] == "force_join" {
			cfg = doc
		} else if doc["channel"] != nil {
			saved[fmt.Sprint(doc["channel"])] = doc
		}
	}
	if err := cur.Err(); err != nil {
		return nil, nil, nil, err
	}
	channels, err := EffectiveForceJoinChannels(ctx, db, settings, cfg)
	return cfg, channels, saved, err
}

func BuildForceJoinPage(ctx context.Context, db *mongo.Database, settings *config.Settings) (string, *gotgbot.InlineKeyboardMarkup) {
	cfg, channels, channelMap, err := loadForceJoinSettings(ctx, db, settings)
	if err != nil {
		return "FORCE SUB\n\nUnable to load required chats. Please reopen this page.", SettingsKB([][]kbButton{{{"❮❮ BACK", "settings:home"}}})
	}
	limitCh := channels[:min(10, len(channels))]
	var chButtons []kbButton
	for i, ch := range limitCh {
		chCfg := channelMap[ch]
		label, _ := chCfg["channel_title"].(string)
		if label == "" {
			label, _ = chCfg["title"].(string)
		}
		if label == "" {
			label = strings.TrimLeft(ch, "@")
		}
		if r := []rune(label); len(r) > 64 {
			label = string(r[:64])
		}
		chButtons = append(chButtons, kbButton{Label: label, Data: fmt.Sprintf("settings:forcejoin_channel:%d", i)})
	}
	var rows [][]kbButton
	for i := 0; i < len(chButtons); i += 2 {
		end := i + 2
		if end > len(chButtons) {
			end = len(chButtons)
		}
		rows = append(rows, chButtons[i:end])
	}

	if otherLinks, ok := database.AsSlice(cfg["other_links"]); ok {
		var otherBtns []kbButton
		for i, item := range otherLinks {
			if i >= 10 {
				break
			}
			m, ok := database.AsMap(item)
			if !ok {
				continue
			}
			label, _ := m["button_text"].(string)
			if label == "" {
				label = "Other"
			}
			if r := []rune(label); len(r) > 64 {
				label = string(r[:64])
			}
			otherBtns = append(otherBtns, kbButton{Label: label, Data: fmt.Sprintf("settings:forcejoin_other_item:%d", i)})
		}
		for i := 0; i < len(otherBtns); i += 2 {
			end := i + 2
			if end > len(otherBtns) {
				end = len(otherBtns)
			}
			rows = append(rows, otherBtns[i:end])
		}
	}

	if len(channels) < 10 {
		rows = append(rows, []kbButton{{"✚ ADD", "settings:forcejoin_add"}})
	}
	enabled := len(channels) > 0
	if curEn, ok := cfg["enabled"].(bool); !ok || curEn != enabled {
		_, _ = db.Collection("settings").UpdateOne(
			ctx,
			bson.M{"key": "force_join"},
			bson.M{"$set": bson.M{"enabled": enabled}},
			options.UpdateOne().SetUpsert(true),
		)
	}
	rows = append(rows,
		[]kbButton{{"CAPTION", "settings:forcejoin_message"}, {"MEDIA", "settings:forcejoin_media"}},
		[]kbButton{{"VERIFY", "settings:forcejoin_verify_text"}, {"OTHER LINKS", "settings:forcejoin_other_links"}},
		[]kbButton{{"❮❮ BACK", "settings:home"}},
	)
	statusStr := "DISABLED ❌"
	if enabled {
		statusStr = "ENABLED ✅"
	}
	text := fmt.Sprintf("FORCE SUB\n\nStatus: %s\n\nUsers must verify the required channels before receiving files.\n\nYou can add up to 10 force-sub channels.", statusStr)
	return text, SettingsKB(rows)
}

func RenderForceJoin(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database, settings *config.Settings) {
	text, markup := BuildForceJoinPage(ctx, db, settings)
	EditSettingsPage(b, q, text, markup)
}

func RenderForceJoinMedia(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "force_join"}).Decode(&cfg)
	items := ForceJoinMediaItems(cfg)
	var rows [][]kbButton
	for start := 0; start < len(items); start += 2 {
		var row []kbButton
		for i := start; i < start+2 && i < len(items); i++ {
			row = append(row, kbButton{fmt.Sprintf("MEDIA %d", i+1), fmt.Sprintf("settings:forcejoin_media_item:%d", i)})
		}
		rows = append(rows, row)
	}
	if len(items) < 10 {
		rows = append(rows, []kbButton{{"✚ ADD", "settings:forcejoin_media_add"}})
	}
	rows = append(rows, []kbButton{{"❮❮ BACK", "settings:forcejoin"}})
	EditSettingsPage(b, q, "FORCE SUB MEDIA\n\nAdd or remove the image/GIF shown with the Force Sub message.", SettingsKB(rows))
}

func RenderForceJoinMediaItem(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database, index int) {
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "force_join"}).Decode(&cfg)
	items := ForceJoinMediaItems(cfg)
	if index < 0 || index >= len(items) {
		RenderForceJoinMedia(ctx, b, q, db)
		return
	}
	num := index + 1
	EditSettingsPage(b, q,
		fmt.Sprintf("FORCE SUB MEDIA %d\n\n<i>Replace or remove the image/GIF of Force Sub message Media %d.</i>", num, num),
		SettingsKB([][]kbButton{
			{{"SHOW", fmt.Sprintf("settings:forcejoin_media_show:%d", index)}},
			{{"REPLACE", fmt.Sprintf("settings:forcejoin_media_replace:%d", index)}, {"REMOVE", fmt.Sprintf("settings:forcejoin_media_remove:%d", index)}},
			{{"❮❮ BACK", "settings:forcejoin_media"}},
		}),
	)
}

func RenderForceJoinMessage(b *gotgbot.Bot, q *gotgbot.CallbackQuery) {
	EditSettingsPage(b, q, "FORCE SUB CAPTION\nCustomize the caption shown to users who still need to join required channels.", SettingsKB([][]kbButton{
		{{"EDIT", "settings:forcejoin_message_edit"}, {"SEE", "settings:forcejoin_message_see"}},
		{{"DEFAULT", "settings:forcejoin_message_default"}},
		{{"❮❮ BACK", "settings:forcejoin"}},
	}))
}

func invalidCaptionPageText() string {
	return "<b>CAPTION</b>\n\n<i>Edit the text and formatting of your bot’s invalid message caption.</i>"
}

func startCaptionPageText() string {
	return "<b>CAPTION</b>\n\n<i>Edit the text and formatting of your bot’s start message caption.</i>"
}

func RenderInvalidText(b *gotgbot.Bot, q *gotgbot.CallbackQuery) {
	EditSettingsPage(b, q, invalidCaptionPageText(), SettingsKB([][]kbButton{
		{{"EDIT", "settings:invalid_text_edit"}, {"SEE", "settings:invalid_text_see"}},
		{{"DEFAULT", "settings:invalid_text_default"}},
		{{"❮❮ BACK", "settings:invalid"}},
	}))
}

func StartStatusLines(cfg bson.M) (string, string, string) {
	caption, _ := cfg["text"].(string)
	capStatus := "Added ✅"
	if caption == "" || caption == DefaultSettingsStartText {
		capStatus = "Default ✨"
	}
	mediaStatus := "None ❌"
	if hasMediaPoster(cfg) {
		mediaStatus = "Added ✅"
	}
	aboutEnabled := true
	if v, ok := cfg["about_enabled"].(bool); ok {
		aboutEnabled = v
	}
	aboutStatus := "Disabled ❌"
	if aboutEnabled {
		aboutStatus = "Enabled ✅"
	}
	return capStatus, mediaStatus, aboutStatus
}

func RenderStart(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "start_message"}).Decode(&cfg)
	capS, medS, abS := StartStatusLines(cfg)
	enabled := true
	if v, ok := cfg["enabled"].(bool); ok {
		enabled = v
	}
	status, toggle := "Enabled", "DISABLE"
	if !enabled {
		status, toggle = "Disabled", "ENABLE"
	}
	text := fmt.Sprintf("START MESSAGE\n\nCustomize bot's start message using the following options.\n\nStatus: %s\nCaption: %s\nMedia: %s\nAbout: %s", status, capS, medS, abS)
	EditSettingsPage(b, q, text, SettingsKB([][]kbButton{
		{{"CAPTION", "settings:start_text"}, {"MEDIA", "settings:start_poster"}},
		{{"BUTTONS", "settings:start_button"}, {"ABOUT", "settings:start_about_toggle"}},
		{{toggle, "settings:start_toggle"}},
		{{"❮❮ BACK", "settings:home"}},
	}))
}

func RenderStartText(b *gotgbot.Bot, q *gotgbot.CallbackQuery) {
	EditSettingsPage(b, q, startCaptionPageText(), SettingsKB([][]kbButton{
		{{"EDIT", "settings:start_text_edit"}, {"SEE", "settings:start_text_see"}},
		{{"DEFAULT", "settings:start_text_default"}},
		{{"❮❮ BACK", "settings:start"}},
	}))
}

func RenderStartButton(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) *gotgbot.Message {
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "start_message"}).Decode(&cfg)
	st := func(i int) string {
		en := false
		if v, ok := cfg[fmt.Sprintf("button%d_enabled", i)].(bool); ok {
			en = v
		} else if i == 1 {
			en, _ = cfg["button_enabled"].(bool)
		}
		if en {
			return "ON ✅"
		}
		return "OFF ❌"
	}
	s1, s2, s3, s4 := st(1), st(2), st(3), st(4)
	text := fmt.Sprintf("START BUTTONS\n\nCustomize buttons shown with your start message.\n\n<i>Button 1: %s\nButton 2: %s\nButton 3: %s\nButton 4: %s</i>", s1, s2, s3, s4)
	return EditSettingsPage(b, q, text, SettingsKB([][]kbButton{
		{{"1 " + s1, "settings:start_button_toggle:1"}, {"2 " + s2, "settings:start_button_toggle:2"}},
		{{"3 " + s3, "settings:start_button_toggle:3"}, {"4 " + s4, "settings:start_button_toggle:4"}},
		{{"❮❮ BACK", "settings:start"}},
	}))
}

func RenderStartPoster(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "start_message"}).Decode(&cfg)
	row := []kbButton{{"✚ ADD", "settings:start_poster_add"}}
	if hasMediaPoster(cfg) {
		row = append(row, kbButton{"REMOVE", "settings:start_poster_remove"})
	}
	EditSettingsPage(b, q, "MEDIA\n\nChoose a photo or GIF to include in the welcome message.", SettingsKB([][]kbButton{
		row,
		{{"❮❮ BACK", "settings:start"}},
	}))
}

func BuildAnimationPage(cfg bson.M) (string, *gotgbot.InlineKeyboardMarkup) {
	norm := NormalizeAnimationConfig(cfg)
	frames, _ := norm["frames"].([]string)
	framesText := strings.Join(frames, ", ")
	speed, _ := norm["speed"].(float64)
	mode, _ := norm["mode"].(string)
	statusMap := map[string]string{"disabled": "Disabled ❌", "message": "Message", "poster": "Poster"}
	status := statusMap[mode]
	if status == "" {
		status = "Disabled ❌"
	}
	blinkStatus := "Disabled ❌"
	if s, _ := norm["file_animation_text"].(string); s != "" {
		blinkStatus = "Enabled ✅"
	}
	text := fmt.Sprintf("ANIMATION\n\n<i>Add a custom animation for the verification process.</i>\n\n<i>Status: %s\nFrames: %s\nSpeed: %.2fs per frame\nBlink: %s</i>", status, framesText, speed, blinkStatus)
	markup := SettingsKB([][]kbButton{
		{{"FRAMES", "settings:animation_frames"}, {"SPEED", "settings:animation_speed"}},
		{{"MODE", "settings:animation_mode_toggle"}, {"BLINK", "settings:file_animation"}},
		{{"❮❮ BACK", "settings:home"}},
	})
	return text, markup
}

func RenderAnimation(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	var raw bson.M
	if err := db.Collection("settings").FindOne(ctx, bson.M{"key": "animation"}).Decode(&raw); err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return
	}
	cfg := NormalizeAnimationConfig(raw)
	persistNormalizedAnimIfNeeded(ctx, db, raw, cfg)
	renderAnimationConfig(b, q, cfg)
}

func renderAnimationConfig(b *gotgbot.Bot, q *gotgbot.CallbackQuery, cfg bson.M) {
	text, markup := BuildAnimationPage(cfg)
	EditSettingsPage(b, q, text, markup)
}

func getAutoDeleteMinutesInt(cfg bson.M) int {
	if cfg == nil {
		return 5
	}
	if v, ok := database.ToInt64(cfg["minutes"]); ok && v > 0 {
		return int(v)
	}
	return 5
}

func RenderAuto(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "auto_delete"}).Decode(&cfg)
	renderAutoConfig(b, q, cfg)
}

func renderAutoConfig(b *gotgbot.Bot, q *gotgbot.CallbackQuery, cfg bson.M) {
	minutes := getAutoDeleteMinutesInt(cfg)
	enabled, _ := cfg["enabled"].(bool)
	status := "DISABLED ❌"
	toggleLabel := "ENABLE"
	if enabled {
		status = "ENABLED ✅"
		toggleLabel = "DISABLE"
	}
	EditSettingsPage(b, q,
		fmt.Sprintf("AUTO DELETE\nAutomatically delete delivered files and the auto-delete message after %s.\nStatus: %s", TimeLabel(minutes), status),
		SettingsKB([][]kbButton{
			{{"TIME", "settings:auto_time"}, {"MESSAGE", "settings:auto_message"}},
			{{toggleLabel, "settings:auto_toggle"}, {"AFTER DELETE", "settings:after"}},
			{{"❮❮ BACK", "settings:home"}},
		}),
	)
}

func RenderAutoTime(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "auto_delete"}).Decode(&cfg)
	renderAutoMinutes(b, q, getAutoDeleteMinutesInt(cfg))
}

func renderAutoMinutes(b *gotgbot.Bot, q *gotgbot.CallbackQuery, minutes int) {
	label := TimeLabel(minutes)
	EditSettingsPage(b, q,
		fmt.Sprintf("AUTO DELETE TIME\nCurrent time: %s\nTap below to change the auto-delete time.", label),
		SettingsKB([][]kbButton{
			{{"CHANGE TIME", "settings:auto_time_change"}},
			{{"❮❮ BACK", "settings:auto"}},
		}),
	)
}

func RenderAutoMessage(b *gotgbot.Bot, q *gotgbot.CallbackQuery) {
	EditSettingsPage(b, q,
		"AUTO DELETE MESSAGE\nCustomize the message and buttons sent after file delivery.",
		SettingsKB([][]kbButton{
			{{"EDIT", "settings:auto_message_edit"}, {"SEE", "settings:auto_message_see"}},
			{{"BUTTONS", "settings:auto_buttons"}, {"DEFAULT", "settings:auto_message_default"}},
			{{"❮❮ BACK", "settings:auto"}},
		}),
	)
}

func RenderAutoButtons(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "auto_delete"}).Decode(&cfg)
	renderAutoButtonsConfig(b, q, cfg)
}

func renderAutoButtonsConfig(b *gotgbot.Bot, q *gotgbot.CallbackQuery, cfg bson.M) {
	s1 := "OFF ❌"
	if en, _ := cfg["button1_enabled"].(bool); en {
		s1 = "ON ✅"
	}
	s2 := "OFF ❌"
	if en, _ := cfg["button2_enabled"].(bool); en {
		s2 = "ON ✅"
	}
	EditSettingsPage(b, q,
		fmt.Sprintf("AUTO DELETE MESSAGE BUTTONS\nCustomize the two buttons shown with the auto-delete notice.\n\nButton 1: %s\nButton 2: %s", s1, s2),
		SettingsKB([][]kbButton{
			{{"1 " + s1, "settings:auto_button_toggle:1"}, {"2 " + s2, "settings:auto_button_toggle:2"}},
			{{"❮❮ BACK", "settings:auto_message"}},
		}),
	)
}

func BuildAfterPage(auto, after bson.M) (string, *gotgbot.InlineKeyboardMarkup) {
	autoEn, _ := auto["enabled"].(bool)
	afterEn, _ := after["enabled"].(bool)
	enabled := autoEn && afterEn
	cbStatus := "OFF ❌"
	if cbEn, _ := after["callback_button_enabled"].(bool); cbEn {
		cbStatus = "ON ✅"
	}
	status := "DISABLED ❌"
	toggleLabel := "ENABLE"
	if enabled {
		status = "ENABLED ✅"
		toggleLabel = "DISABLE"
	}
	text := fmt.Sprintf("AFTER DELETE\nCustomize the message and button shown after delivered files are deleted.\nStatus: %s", status)
	markup := SettingsKB([][]kbButton{
		{{toggleLabel, "settings:after_toggle"}, {"CLEAR CALLBACK: " + cbStatus, "settings:after_callback_toggle"}},
		{{"TEXT", "settings:after_text_message"}, {"BUTTON", "settings:after_text_button"}},
		{{"❮❮ BACK", "settings:auto"}},
	})
	return text, markup
}

func RenderAfter(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	auto, after, err := loadDeleteSettings(ctx, db)
	if err != nil {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Could not load settings.", ShowAlert: true})
		return
	}
	renderAfterConfig(b, q, auto, after)
}

func renderAfterConfig(b *gotgbot.Bot, q *gotgbot.CallbackQuery, auto, after bson.M) {
	text, markup := BuildAfterPage(auto, after)
	EditSettingsPage(b, q, text, markup)
}

func RenderInvalid(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "invalid_post"}).Decode(&cfg)
	enabled, _ := cfg["enabled"].(bool)
	status, toggle := "Disabled", "ENABLE"
	if enabled {
		status, toggle = "Enabled", "DISABLE"
	}
	capText, _ := cfg["text"].(string)
	capStatus := "Added ✅"
	if capText == "" || capText == DefaultInvalid {
		capStatus = "Default ✨"
	}
	mediaStatus := "None ❌"
	if hasMediaPoster(cfg) {
		mediaStatus = "Added ✅"
	}
	aboutStatus := "Disabled ❌"
	if en, _ := cfg["about_enabled"].(bool); en {
		aboutStatus = "Enabled ✅"
	}
	text := fmt.Sprintf("INVALID MESSAGE\n\n<i>Customize your bot's Invalid Message using the following options.</i>\n\n<i>Status: %s\nCaption: %s\nMedia: %s\nAbout: %s</i>", status, capStatus, mediaStatus, aboutStatus)
	EditSettingsPage(b, q, text, SettingsKB([][]kbButton{
		{{"CAPTION", "settings:invalid_text"}, {"MEDIA", "settings:invalid_poster"}},
		{{"BUTTONS", "settings:invalid_button"}, {"ABOUT", "settings:invalid_about_toggle"}},
		{{toggle, "settings:invalid_toggle"}},
		{{"❮❮ BACK", "settings:home"}},
	}))
}

func RenderInvalidButton(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) *gotgbot.Message {
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "invalid_post"}).Decode(&cfg)
	st := func(i int) string {
		en := false
		if v, ok := cfg[fmt.Sprintf("button%d_enabled", i)].(bool); ok {
			en = v
		} else if i == 1 {
			bt, _ := cfg["button_text"].(string)
			bu, _ := cfg["button_url"].(string)
			en = bt != "" && bu != ""
		}
		if en {
			return "ON ✅"
		}
		return "OFF ❌"
	}
	s1, s2, s3, s4 := st(1), st(2), st(3), st(4)
	text := fmt.Sprintf("INVALID MESSAGE BUTTONS\n\n<i>Customize buttons shown with your Invalid Message.</i>\n\nButton 1: %s\nButton 2: %s\nButton 3: %s\nButton 4: %s", s1, s2, s3, s4)
	return EditSettingsPage(b, q, text, SettingsKB([][]kbButton{
		{{"1 " + s1, "settings:invalid_button_toggle:1"}, {"2 " + s2, "settings:invalid_button_toggle:2"}},
		{{"3 " + s3, "settings:invalid_button_toggle:3"}, {"4 " + s4, "settings:invalid_button_toggle:4"}},
		{{"❮❮ BACK", "settings:invalid"}},
	}))
}

func RenderPoster(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "invalid_post"}).Decode(&cfg)
	row := []kbButton{{"✚ ADD", "settings:poster_add"}}
	if hasMediaPoster(cfg) {
		row = append(row, kbButton{"REMOVE", "settings:poster_remove"})
	}
	EditSettingsPage(b, q, "MEDIA\n\n<i>Include an image or GIF with your Invalid Message.</i>", SettingsKB([][]kbButton{
		row,
		{{"❮❮ BACK", "settings:invalid"}},
	}))
}

func RenderAbout(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "invalid_post"}).Decode(&cfg)
	en, _ := cfg["about_enabled"].(bool)
	status := "DISABLED ❌"
	toggleLabel := "ENABLE"
	if en {
		status = "ENABLED ✅"
		toggleLabel = "DISABLE"
	}
	EditSettingsPage(b, q,
		fmt.Sprintf("ABOUT BUTTON\n\nChoose whether to show the About button with invalid items.\n\nStatus: %s", status),
		SettingsKB([][]kbButton{
			{{toggleLabel, "settings:invalid_about_toggle"}},
			{{"❮❮ BACK", "settings:invalid"}},
		}),
	)
}

func RenderShortener(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	var cfg bson.M
	err := db.Collection("settings").FindOne(ctx, bson.M{"key": "shortener", "enabled": true}).Decode(&cfg)
	if err != nil {
		EditSettingsPage(b, q, "LINK SHORTENER\nConnect a provider to shorten links with the /shortener command.", SettingsKB([][]kbButton{
			{{"✚ ADD", "settings:shortener_add"}},
			{{"❮❮ BACK", "settings:home"}},
		}))
		return
	}
	rawURL, _ := cfg["url"].(string)
	host := "Configured provider"
	if p, pErr := url.Parse(rawURL); pErr == nil && p.Host != "" {
		host = p.Host
	}
	masked := "••••••"
	EditSettingsPage(b, q,
		fmt.Sprintf("LINK SHORTENER\nShortener: %s\nShortener API: %s\nYou can now use /shortener to shorten links.", host, masked),
		SettingsKB([][]kbButton{
			{{"REMOVE", "settings:shortener_remove"}},
			{{"❮❮ BACK", "settings:home"}},
		}),
	)
}

func customButtonsSlice(cfg bson.M) []bson.M {
	if cfg == nil {
		return nil
	}
	arr, ok := database.AsSlice(cfg["buttons"])
	if !ok {
		return nil
	}
	out := make([]bson.M, 0, len(arr))
	for _, item := range arr {
		if m, ok := database.AsMap(item); ok {
			out = append(out, m)
		}
	}
	return out
}

func RenderCustomButtons(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "custom_buttons"}).Decode(&cfg)
	buttons := customButtonsSlice(cfg)
	if len(buttons) > 2 {
		buttons = buttons[:2]
	}
	rows := CustomButtonSettingsRows(buttons)
	if len(buttons) < 2 {
		rows = append(rows, []gotgbot.InlineKeyboardButton{{Text: "✚", CallbackData: "settings:custom_button_add"}})
	}
	rows = append(rows, []gotgbot.InlineKeyboardButton{{Text: UnicodeButtons("❮❮ BACK"), CallbackData: "settings:home"}})
	EditSettingsPage(b, q, "CUSTOM BUTTON\n\nAdd up to two link buttons to the files delivered by the bot.", &gotgbot.InlineKeyboardMarkup{InlineKeyboard: rows})
}

func RenderMods(ctx context.Context, b *gotgbot.Bot, q *gotgbot.CallbackQuery, db *mongo.Database) {
	var mods []bson.M
	if cur, err := db.Collection("moderators").Find(ctx, bson.M{}, options.Find().SetSort(bson.D{{Key: "user_id", Value: 1}}).SetLimit(3)); err == nil {
		_ = cur.All(ctx, &mods)
		cur.Close(ctx)
	}
	var lines []string
	for _, m := range mods {
		uid, _ := database.ToInt64(m["user_id"])
		fname, _ := m["first_name"].(string)
		if fname == "" {
			fname = fmt.Sprintf("User %d", uid)
		}
		lines = append(lines, fmt.Sprintf("• %s — %d", fname, uid))
	}
	var rows [][]kbButton
	if len(mods) < 3 {
		rows = append(rows, []kbButton{{"✚ ADD", "settings:mod_add"}})
	}
	if len(mods) > 0 {
		rows = append(rows, []kbButton{{"REMOVE", "settings:mod_remove"}})
	}
	rows = append(rows, []kbButton{{"❮❮ BACK", "settings:home"}})
	body := "No moderators added."
	if len(lines) > 0 {
		body = strings.Join(lines, "\n")
	}
	EditSettingsPage(b, q, "MODERATORS\nManage the moderator list. Only owners can change bot settings or send broadcasts.\n\nModerators List\n"+body, SettingsKB(rows))
}

func SendButtonSettingsReplyPanel(ctx context.Context, b *gotgbot.Bot, msg *gotgbot.Message, db *mongo.Database, kind string, panelChatID, panelMessageID int64) {
	isStart := kind == "start"
	key := "invalid_post"
	if isStart {
		key = "start_message"
	}
	var cfg bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": key}).Decode(&cfg)
	st := func(i int) string {
		en := false
		if v, ok := cfg[fmt.Sprintf("button%d_enabled", i)].(bool); ok {
			en = v
		} else if i == 1 {
			if isStart {
				en, _ = cfg["button_enabled"].(bool)
			} else {
				bt, _ := cfg["button_text"].(string)
				bu, _ := cfg["button_url"].(string)
				en = bt != "" && bu != ""
			}
		}
		if en {
			return "ON ✅"
		}
		return "OFF ❌"
	}
	s1, s2, s3 := st(1), st(2), st(3)
	title, body := "INVALID BUTTONS", "Customize buttons shown with invalid items."
	if isStart {
		title, body = "START BUTTONS", "Customize buttons shown with your start message."
	}
	markup := &gotgbot.ReplyKeyboardMarkup{
		Keyboard: [][]gotgbot.KeyboardButton{
			{{Text: UnicodeButtons("1 " + s1)}, {Text: UnicodeButtons("2 " + s2)}},
			{{Text: UnicodeButtons("3 " + s3)}},
			{{Text: UnicodeButtons("❮❮ BACK")}},
		},
		ResizeKeyboard: true,
	}
	pageText := FormatSettingsPage(fmt.Sprintf("%s\n%s\n\nButton 1: %s\nButton 2: %s\nButton 3: %s", title, body, s1, s2, s3))
	edited := false
	if panelChatID != 0 && panelMessageID > 0 {
		_, _, err := editMessageText(b, pageText, &gotgbot.EditMessageTextOpts{
			ChatId:    panelChatID,
			MessageId: panelMessageID,
			ParseMode: "HTML",
		})
		if err == nil || (services.IsTelegramBadRequest(err) && strings.Contains(strings.ToLower(err.Error()), "message is not modified")) {
			edited = true
		}
	}
	if !edited && msg != nil {
		_, _ = b.SendMessage(msg.Chat.Id, pageText, &gotgbot.SendMessageOpts{
			ParseMode:   "HTML",
			ReplyMarkup: markup,
		})
	}
}

// HandleSettingsCommand handles /settings and /commands.
func HandleSettingsCommand(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	me, _ := services.GetBotIdentity(b)

	panel, err := b.SendMessage(msg.Chat.Id,
		settingsHomeText(me),
		&gotgbot.SendMessageOpts{
			ParseMode:          "HTML",
			LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
			ReplyMarkup:        settingsHomeKB(),
		},
	)
	if err != nil || panel == nil {
		return nil
	}
	// Swap only after Telegram confirms the new panel. The pre-image identifies the old one.
	var previous bson.M
	err = db.DB.Collection("settings").FindOneAndUpdate(
		bg,
		bson.M{"key": "settings_panel", "owner_id": msg.From.Id, "chat_id": msg.Chat.Id},
		bson.M{"$set": bson.M{
			"key":        "settings_panel",
			"owner_id":   msg.From.Id,
			"channel":    fmt.Sprintf("settings_panel:%d:%d", msg.From.Id, msg.Chat.Id),
			"chat_id":    msg.Chat.Id,
			"message_id": panel.MessageId,
			"updated_at": time.Now().UTC(),
		}},
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.Before),
	).Decode(&previous)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	if err == nil {
		prevChat, ok1 := database.ToInt64(previous["chat_id"])
		if !ok1 || prevChat == 0 {
			prevChat = msg.Chat.Id
		}
		if prevMid, ok2 := database.ToInt64(previous["message_id"]); ok2 && prevMid > 0 && prevMid != panel.MessageId {
			safeDeleteMessage(b, prevChat, prevMid)
		}
	}
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	return nil
}
