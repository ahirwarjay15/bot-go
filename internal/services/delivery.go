package services

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const legacyDefaultNotice = "<blockquote><b><i>Tʜɪs ғɪʟᴇ ᴡɪʟʟ ʙᴇ ᴀᴜᴛᴏᴍᴀᴛɪᴄᴀʟʟʏ ᴅᴇʟᴇᴛᴇᴅ ɪɴ 5 ᴍɪɴᴜᴛᴇs.\nMᴀᴋᴇ sᴜʀᴇ ᴛᴏ sᴀᴠᴇ ɪᴛ ʙᴇғᴏʀᴇ ɪᴛ ɢᴇᴛs ᴅᴇʟᴇᴛᴇᴅ..!</i></b></blockquote>"

const DefaultNotice = "<blockquote><b><i>Tʜɪs ғɪʟᴇ ᴡɪʟʟ ʙᴇ ᴀᴜᴛᴏᴍᴀᴛɪᴄᴀʟʟʏ ᴅᴇʟᴇᴛᴇᴅ ɪɴ {auto_delete_time}.\nMᴀᴋᴇ sᴜʀᴇ ᴛᴏ sᴀᴠᴇ ɪᴛ ʙᴇғᴏʀᴇ ɪᴛ ɢᴇᴛs ᴅᴇʟᴇᴛᴇᴅ..!</i></b></blockquote>"

const defaultAfterDeleteText = "<blockquote><i>ʏᴏᴜʀ ғɪʟᴇ ʜᴀs ʙᴇᴇɴ sᴜᴄᴄᴇssғᴜʟʟʏ ᴅᴇʟᴇᴛᴇᴅ! ✅\nᴛᴀᴘ ᴛʜᴇ ʙᴜᴛᴛᴏɴ ʙᴇʟᴏᴡ ᴛᴏ ʀᴇsᴛᴏʀᴇ ʏᴏᴜʀ ғɪʟᴇ.</i></blockquote>"

func randomURLSafeToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func asTimeUTC(v any) (time.Time, bool) {
	switch t := v.(type) {
	case time.Time:
		if t.IsZero() {
			return time.Time{}, false
		}
		return t.UTC(), true
	case bson.DateTime:
		return t.Time().UTC(), true
	default:
		return time.Time{}, false
	}
}

func ClaimDeliveryRequest(ctx context.Context, db *mongo.Database, requestKey string, userID int64, payload string) (bool, error) {
	now := time.Now().UTC()
	_, err := db.Collection("delivery_requests").InsertOne(ctx, bson.M{
		"request_key": requestKey,
		"user_id":     userID,
		"payload":     payload,
		"status":      "processing",
		"created_at":  now,
		"updated_at":  now,
	})
	if err == nil {
		return true, nil
	}
	if !mongo.IsDuplicateKeyError(err) {
		return false, err
	}
	var existing bson.M
	if findErr := db.Collection("delivery_requests").FindOne(ctx, bson.M{"request_key": requestKey}).Decode(&existing); findErr != nil {
		return false, findErr
	}
	status, _ := existing["status"].(string)
	if status != "failed" {
		return false, nil
	}
	res, err := db.Collection("delivery_requests").UpdateOne(
		ctx,
		bson.M{"request_key": requestKey, "status": "failed"},
		bson.M{"$set": bson.M{"status": "processing", "updated_at": now, "last_retry_at": now}},
	)
	if err != nil {
		return false, err
	}
	return res.ModifiedCount > 0, nil
}

func FinishDeliveryRequest(ctx context.Context, db *mongo.Database, requestKey string, sent, failed int, cause error) error {
	status := "unknown"
	if cause == nil {
		switch {
		case sent == 0:
			status = "failed"
		case failed == 0:
			status = "done"
		default:
			status = "partial"
		}
	}
	result, err := db.Collection("delivery_requests").UpdateOne(ctx, bson.M{"request_key": requestKey, "status": "processing"}, bson.M{"$set": bson.M{"status": status, "sent": sent, "failed": failed, "updated_at": time.Now().UTC()}})
	if err == nil && result.MatchedCount != 1 {
		return errors.New("delivery request no longer processing")
	}
	return err
}

func scheduledMessageIDChunks(messageIDs []int64) [][]int64 {
	seen := make(map[int64]struct{}, len(messageIDs))
	unique := make([]int64, 0, len(messageIDs))
	for _, mid := range messageIDs {
		if _, ok := seen[mid]; ok {
			continue
		}
		seen[mid] = struct{}{}
		unique = append(unique, mid)
	}
	var chunks [][]int64
	for offset := 0; offset < len(unique); offset += 100 {
		end := offset + 100
		if end > len(unique) {
			end = len(unique)
		}
		chunks = append(chunks, unique[offset:end])
	}
	return chunks
}

func DeleteScheduledMessages(ctx context.Context, bot *gotgbot.Bot, userID int64, messageIDs []int64) error {
	for _, chunk := range scheduledMessageIDChunks(messageIDs) {
		if _, err := bot.DeleteMessagesWithContext(ctx, userID, chunk, nil); err != nil {
			if IsTelegramBadRequest(err) && strings.Contains(strings.ToLower(err.Error()), "message to delete not found") {
				continue
			}
			return err
		}
	}
	return nil
}

func autoDeleteMinutes(cfg bson.M) int {
	allowed := map[int]bool{
		2: true, 5: true, 10: true, 15: true, 30: true,
		60: true, 180: true, 360: true, 720: true, 1440: true,
	}
	if cfg == nil {
		return 5
	}
	raw, exists := cfg["minutes"]
	if !exists || raw == nil {
		return 5
	}
	v, ok := database.ToInt64(raw)
	if !ok {
		return 10
	}
	if allowed[int(v)] {
		return int(v)
	}
	return 10
}

func utf16Units(s string) int64 {
	return int64(len(utf16.Encode([]rune(s))))
}

// FormatNotice substitutes {auto_delete_time} while shifting UTF-16 Telegram MessageEntity offsets.
func FormatNotice(cfg bson.M, minutes int, defaultNotice string) (string, []gotgbot.MessageEntity, bool) {
	if defaultNotice == "" {
		defaultNotice = DefaultNotice
	}
	value := defaultNotice
	if cfg != nil {
		if n, ok := cfg["notice"].(string); ok && n != "" {
			value = n
		}
	}
	var label string
	if minutes%60 == 0 && minutes >= 60 {
		hours := minutes / 60
		if hours == 1 {
			label = "1 hour"
		} else {
			label = fmt.Sprintf("%d hours", hours)
		}
	} else if minutes < 60 {
		label = fmt.Sprintf("%d ᴍɪɴᴜᴛᴇs", minutes)
	} else {
		label = fmt.Sprintf("%dh %dm", minutes/60, minutes%60)
	}

	var entities []gotgbot.MessageEntity
	custom := false
	if cfg != nil {
		if rawEnts, exists := cfg["notice_entities"]; exists && rawEnts != nil {
			custom = true
			if b, err := database.BSONToJSON(rawEnts); err == nil {
				_ = json.Unmarshal(b, &entities)
			}
		}
	}

	const marker = "{auto_delete_time}"
	// Keep existing saved defaults dynamic without touching custom notices.
	if !custom && (value == DefaultNotice || value == legacyDefaultNotice) {
		defaultLabel := fmt.Sprintf("%d ᴍɪɴᴜᴛᴇs", minutes)
		if minutes >= 60 && minutes%60 == 0 {
			hours := minutes / 60
			if hours == 1 {
				defaultLabel = "1 ʜᴏᴜʀ"
			} else {
				defaultLabel = fmt.Sprintf("%d ʜᴏᴜʀs", hours)
			}
		}
		return strings.ReplaceAll(DefaultNotice, marker, defaultLabel), nil, false
	}
	var positions []int
	cursor := 0
	for {
		idx := strings.Index(value[cursor:], marker)
		if idx < 0 {
			break
		}
		pos := cursor + idx
		positions = append(positions, pos)
		cursor = pos + len(marker)
	}

	oldLen := utf16Units(marker)
	newLen := utf16Units(label)
	delta := newLen - oldLen

	text := value
	for i := len(positions) - 1; i >= 0; i-- {
		pos := positions[i]
		start := utf16Units(value[:pos])
		end := start + oldLen
		for idx := range entities {
			es := entities[idx].Offset
			ee := es + entities[idx].Length
			if es >= end {
				entities[idx].Offset = es + delta
			} else if es <= start && ee >= end {
				entities[idx].Length = entities[idx].Length + delta
			} else if es < start && start < ee && ee < end {
				entities[idx].Length = start - es
			} else if start < es && es < end && end < ee {
				entities[idx].Offset = start + newLen
				entities[idx].Length = ee - end
			}
		}
		text = text[:pos] + label + text[pos+len(marker):]
		value = value[:pos] + label + value[pos+len(marker):]
	}
	return text, entities, custom
}

// CompactButtonsMarkup builds an InlineKeyboardMarkup from flat rows: message_id|row|col|text|url|color.
func CompactButtonsMarkup(buttons []string) *gotgbot.InlineKeyboardMarkup {
	if len(buttons) == 0 {
		return nil
	}
	type positionedBtn struct {
		col int
		btn gotgbot.InlineKeyboardButton
	}
	rows := make(map[int][]positionedBtn)
	seen := make(map[string]struct{})
	styleMap := map[string]string{"D": "danger", "S": "success", "P": "primary"}

	for _, entry := range buttons {
		parts := strings.SplitN(entry, "|", 6)
		if len(parts) != 6 {
			continue
		}
		rowIdx, err1 := strconv.Atoi(parts[1])
		colIdx, err2 := strconv.Atoi(parts[2])
		text, urlStr, color := parts[3], parts[4], strings.ToUpper(parts[5])
		if err1 != nil || err2 != nil || rowIdx < 1 || colIdx < 0 || text == "" || urlStr == "" {
			continue
		}
		ident := fmt.Sprintf("%d|%d|%s|%s|%s", rowIdx, colIdx, text, urlStr, color)
		if _, dup := seen[ident]; dup {
			continue
		}
		seen[ident] = struct{}{}
		btn := gotgbot.InlineKeyboardButton{
			Text:  text,
			Url:   urlStr,
			Style: styleMap[color],
		}
		rows[rowIdx] = append(rows[rowIdx], positionedBtn{col: colIdx, btn: btn})
	}
	if len(rows) == 0 {
		return nil
	}
	rowKeys := make([]int, 0, len(rows))
	for k := range rows {
		rowKeys = append(rowKeys, k)
	}
	sort.Ints(rowKeys)
	keyboard := make([][]gotgbot.InlineKeyboardButton, 0, len(rowKeys))
	for _, rk := range rowKeys {
		list := rows[rk]
		sort.Slice(list, func(i, j int) bool { return list[i].col < list[j].col })
		row := make([]gotgbot.InlineKeyboardButton, len(list))
		for i, item := range list {
			row[i] = item.btn
		}
		keyboard = append(keyboard, row)
	}
	return &gotgbot.InlineKeyboardMarkup{InlineKeyboard: keyboard}
}

func stringSlice(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return v
	case bson.A:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func StoredMessageIDs(raw any) []int64 {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case string:
		parts := strings.Split(v, ",")
		out := make([]int64, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if id, err := strconv.ParseInt(p, 10, 64); err == nil && id >= 0 {
				out = append(out, id)
			}
		}
		return out
	case []int64:
		return append([]int64(nil), v...)
	case []int:
		out := make([]int64, len(v))
		for i, id := range v {
			out[i] = int64(id)
		}
		return out
	case bson.A:
		out := make([]int64, 0, len(v))
		for _, item := range v {
			if id, ok := database.ToInt64(item); ok {
				out = append(out, id)
			}
		}
		return out
	case []any:
		out := make([]int64, 0, len(v))
		for _, item := range v {
			if id, ok := database.ToInt64(item); ok {
				out = append(out, id)
			}
		}
		return out
	case bson.D:
		out := make([]int64, 0, len(v))
		for _, elem := range v {
			if id, ok := database.ToInt64(elem.Value); ok {
				out = append(out, id)
			}
		}
		return out
	case bson.M:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			ai, errI := strconv.ParseInt(keys[i], 10, 64)
			aj, errJ := strconv.ParseInt(keys[j], 10, 64)
			if errI == nil && errJ == nil {
				return ai < aj
			}
			return keys[i] < keys[j]
		})
		out := make([]int64, 0, len(keys))
		for _, k := range keys {
			if id, ok := database.ToInt64(v[k]); ok {
				out = append(out, id)
			}
		}
		return out
	default:
		if id, ok := database.ToInt64(v); ok {
			return []int64{id}
		}
		return nil
	}
}

func parseMarkupFromBSON(raw any) *gotgbot.InlineKeyboardMarkup {
	if raw == nil {
		return nil
	}
	if m, ok := raw.(*gotgbot.InlineKeyboardMarkup); ok {
		return m
	}
	b, err := database.BSONToJSON(raw)
	if err != nil {
		return nil
	}
	var kb gotgbot.InlineKeyboardMarkup
	if err := json.Unmarshal(b, &kb); err != nil || len(kb.InlineKeyboard) == 0 {
		return nil
	}
	return &kb
}

type DeliveryItem struct {
	SourceChatID    int64
	SourceMessageID int64
	ReplyMarkup     *gotgbot.InlineKeyboardMarkup
}

// DeliverReference delivers a single compact file record.
func DeliverReference(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database, settings *config.Settings, userID int64, fileDoc bson.M, deeplink, requestKey string) (int, int, error) {
	var sourceChatID int64
	if v, ok := database.ToInt64(fileDoc["chat"]); ok && v != 0 {
		sourceChatID = v
	} else if v, ok := database.ToInt64(fileDoc["source_chat_id"]); ok && v != 0 {
		sourceChatID = v
	} else if settings != nil && settings.SourceChannelID != nil {
		sourceChatID = *settings.SourceChannelID
	}
	if sourceChatID == 0 {
		slog.Error("Source channel is missing for compact file record")
		return 0, 1, nil
	}

	rawID := fileDoc["id"]
	if rawID == nil {
		rawID = fileDoc["source_message_id"]
	}
	storedIDs := StoredMessageIDs(rawID)
	var messageID int64
	if len(storedIDs) > 0 {
		messageID = storedIDs[0]
	} else if v, ok := database.ToInt64(fileDoc["source_message_id"]); ok {
		messageID = v
	}

	markup := parseMarkupFromBSON(fileDoc["reply_markup"])
	if btns := stringSlice(fileDoc["buttons"]); len(btns) > 0 {
		midStr := strconv.FormatInt(messageID, 10)
		var matched []string
		for _, entry := range btns {
			if strings.SplitN(entry, "|", 2)[0] == midStr {
				matched = append(matched, entry)
			}
		}
		if saved := CompactButtonsMarkup(matched); saved != nil {
			markup = saved
		}
	}

	items := []DeliveryItem{{
		SourceChatID:    sourceChatID,
		SourceMessageID: messageID,
		ReplyMarkup:     markup,
	}}
	return DeliverItems(ctx, bot, db, userID, items, deeplink, requestKey)
}

// DeliverBatch resolves compact/legacy batch documents and delivers all items sequentially.
func DeliverBatch(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database, settings *config.Settings, userID int64, batch bson.M, deeplink, requestKey string) (int, int, error) {
	var items []DeliveryItem
	defaultChat := int64(0)
	if settings != nil && settings.SourceChannelID != nil {
		defaultChat = *settings.SourceChannelID
	}

	if rawItems, ok := database.AsSlice(batch["items"]); ok && len(rawItems) > 0 {
		for _, ri := range rawItems {
			m, ok := database.AsMap(ri)
			if !ok {
				items = append(items, DeliveryItem{})
				continue
			}
			cid, _ := database.ToInt64(m["source_chat_id"])
			if cid == 0 {
				cid = defaultChat
			}
			mid, _ := database.ToInt64(m["source_message_id"])
			items = append(items, DeliveryItem{
				SourceChatID:    cid,
				SourceMessageID: mid,
				ReplyMarkup:     parseMarkupFromBSON(m["reply_markup"]),
			})
		}
	} else {
		cid, _ := database.ToInt64(batch["chat"])
		if cid == 0 {
			cid, _ = database.ToInt64(batch["source_chat_id"])
		}
		if cid == 0 {
			cid, _ = database.ToInt64(batch["_source_chat_id"])
		}
		if cid == 0 {
			cid = defaultChat
		}
		rawIDs := batch["id"]
		if rawIDs == nil {
			rawIDs = batch["source_message_id"]
		}
		mids := StoredMessageIDs(rawIDs)
		byID := make(map[string][]string)
		for _, entry := range stringSlice(batch["buttons"]) {
			id, _, ok := strings.Cut(entry, "|")
			if ok {
				byID[id] = append(byID[id], entry)
			}
		}
		for _, mid := range mids {
			matched := byID[strconv.FormatInt(mid, 10)]
			items = append(items, DeliveryItem{
				SourceChatID:    cid,
				SourceMessageID: mid,
				ReplyMarkup:     CompactButtonsMarkup(matched),
			})
		}
	}
	return deliverItems(ctx, bot, db, userID, items, deeplink, requestKey, true)
}

// DeliverItems sends delivery items sequentially, schedules Auto Delete tasks, and sends the notice.
func DeliverItems(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database, userID int64, items []DeliveryItem, deeplink, requestKey string) (int, int, error) {
	return deliverItems(ctx, bot, db, userID, items, deeplink, requestKey, false)
}

// Telegram uses the same non-copyable response for service messages and some
// other unsupported message types. Do not suppress access, markup or transport errors.
func skippableBatchCopyError(err error) bool {
	var tgErr *gotgbot.TelegramError
	if !errors.As(err, &tgErr) || tgErr.Code != 400 || tgErr.Method != "copyMessage" {
		return false
	}
	description := strings.TrimSpace(strings.ToLower(tgErr.Description))
	description = strings.TrimSpace(strings.TrimPrefix(description, "bad request:"))
	description = strings.TrimSuffix(description, ".")
	description = strings.ReplaceAll(description, "’", "'")
	switch description {
	case "message to copy not found", "message to forward not found", "message not found",
		"message_id_invalid", "message id invalid", "message to copy was deleted",
		"message can't be copied", "message cannot be copied",
		"service message can't be copied", "service message cannot be copied",
		"service messages can't be copied", "service messages cannot be copied",
		"service message can't be forwarded", "service message cannot be forwarded",
		"service messages can't be forwarded", "service messages cannot be forwarded":
		return true
	}
	return false
}

type deliverySettingsKey struct{}

// Owners bypass gate settings. Move their existing delivery settings read
// ahead of lookup and reuse the same snapshot when copying.
func PrepareOwnerDelivery(ctx context.Context, db *mongo.Database) (context.Context, string, error) {
	cfg, err := loadDeliverySettings(ctx, db, true)
	if err != nil {
		return ctx, "", err
	}
	text, _ := cfg["animation"]["file_animation_text"].(string)
	delete(cfg, "animation")
	return context.WithValue(ctx, deliverySettingsKey{}, cfg), text, nil
}

func loadDeliverySettings(ctx context.Context, db *mongo.Database, blinkEnabled bool) (map[string]bson.M, error) {
	settingsByKey := make(map[string]bson.M)
	filters := bson.A{
		bson.M{"key": "auto_delete", "enabled": true},
		bson.M{"key": "after_delete", "enabled": true},
		bson.M{"key": "custom_buttons"},
	}
	if blinkEnabled {
		filters = append(filters, bson.M{"key": "animation", "file_animation_text": bson.M{"$exists": true, "$ne": ""}})
	}
	cur, err := db.Collection("settings").Find(ctx, bson.M{"$or": filters})
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var doc bson.M
		if err := cur.Decode(&doc); err != nil {
			return nil, err
		}
		if k, ok := doc["key"].(string); ok {
			settingsByKey[k] = doc
		}
	}
	if err := cur.Err(); err != nil {
		return nil, err
	}

	return settingsByKey, nil
}

func deliverItems(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database, userID int64, items []DeliveryItem, deeplink, requestKey string, skipUnavailable bool) (int, int, error) {
	resume, _ := ctx.Value(resumeContext{}).(*deliveryResume)
	if len(items) == 0 && resume == nil {
		return 0, 0, nil
	}

	settingsByKey, _ := ctx.Value(deliverySettingsKey{}).(map[string]bson.M)
	if resume != nil {
		settingsByKey = resume.Settings
	} else if settingsByKey == nil {
		var err error
		settingsByKey, err = loadDeliverySettings(ctx, db, false)
		if err != nil {
			return 0, 0, err
		}
	}
	auto := settingsByKey["auto_delete"]
	var taskKey string
	var minutes int
	if auto != nil {
		minutes = autoDeleteMinutes(auto)
		suffix := requestKey
		if suffix == "" {
			suffix = fmt.Sprintf("%d:%s", userID, randomURLSafeToken(12))
		}
		taskKey = "batch-expiry:" + suffix
		if resume == nil {
			afterCfg := settingsByKey["after_delete"]
			afterText, _ := afterCfg["text"].(string)
			afterBtnText, _ := afterCfg["button_text"].(string)
			cbEnabled, _ := afterCfg["callback_button_enabled"].(bool)
			cbText, _ := afterCfg["callback_button_text"].(string)

			task := bson.M{
				"user_id":                userID,
				"message_ids":            bson.A{},
				"deadline":               nil,
				"interval_minutes":       minutes,
				"deeplink":               deeplink,
				"status":                 "delivering",
				"updated_at":             time.Now().UTC(),
				"messages_deleted":       false,
				"after_delete_attempted": false,
				"after_delete_snapshot": bson.M{
					"enabled":                 afterCfg != nil,
					"text":                    afterText,
					"button_text":             afterBtnText,
					"callback_button_enabled": cbEnabled,
					"callback_button_text":    cbText,
				},
				"request_key": taskKey,
			}
			created, err := db.Collection("tasks").UpdateOne(
				ctx,
				bson.M{"request_key": taskKey},
				bson.M{"$setOnInsert": task},
				options.UpdateOne().SetUpsert(true),
			)
			if err != nil {
				return 0, 0, err
			}
			if created.UpsertedCount != 1 {
				return 0, 0, errors.New("delivery already scheduled")
			}
		}

	}
	// Build fallback custom buttons (max 2)
	var fallbackMarkup *gotgbot.InlineKeyboardMarkup
	if customCfg := settingsByKey["custom_buttons"]; customCfg != nil {
		if rawBtns, ok := database.AsSlice(customCfg["buttons"]); ok {
			var row []gotgbot.InlineKeyboardButton
			for i, rb := range rawBtns {
				if i >= 2 {
					break
				}
				if bm, ok := database.AsMap(rb); ok {
					t, _ := bm["text"].(string)
					u, _ := bm["url"].(string)
					if t != "" && u != "" {
						row = append(row, gotgbot.InlineKeyboardButton{Text: t, Url: u})
					}
				}
			}
			if len(row) > 0 {
				fallbackMarkup = &gotgbot.InlineKeyboardMarkup{InlineKeyboard: [][]gotgbot.InlineKeyboardButton{row}}
			}
		}
	}

	var deliveryErr error
	blinkPending := resume == nil
	var delivered []int64
	sentCount, failedCount := 0, 0
	if resume != nil {
		sentCount, failedCount, delivered = resume.Sent, resume.Failed, resume.Delivered
		if resume.Unknown {
			deliveryErr = errors.New("earlier copy not confirmed")
		}
	}
	track := func(remaining []DeliveryItem, notice bool) context.Context {
		c := &deliveryResume{Bot: bot.Id, Chat: userID, Key: requestKey, Link: deeplink, Settings: settingsByKey, Sent: sentCount, Failed: failedCount, Delivered: delivered, Skip: skipUnavailable, Notice: notice, Unknown: deliveryErr != nil}
		return c.track(ctx, db, remaining)
	}
	for index, item := range items {
		if item.SourceChatID == 0 || item.SourceMessageID <= 0 || (userID < 0 && item.SourceChatID == userID) {
			failedCount++
			continue
		}
		markup := item.ReplyMarkup
		if markup == nil && fallbackMarkup != nil {
			markup = fallbackMarkup
		}
		opts := &gotgbot.CopyMessageOpts{}
		if markup != nil {
			opts.ReplyMarkup = markup
		}
		if blinkPending {
			blinkPending = false
			releaseDeliveryBlink(ctx)
		}
		sent, copyErr := bot.CopyMessageWithContext(track(items[index:], false), userID, item.SourceChatID, item.SourceMessageID, opts)
		if copyErr == nil && (sent == nil || sent.MessageId <= 0) {
			copyErr = errors.New("missing Telegram copy confirmation")
		}
		if copyErr != nil {
			if skipUnavailable && skippableBatchCopyError(copyErr) {
				continue
			}
			if !DefiniteRejection(copyErr) {
				if ctx.Err() != nil || errors.Is(copyErr, context.Canceled) || errors.Is(copyErr, errInactiveDelivery) || errors.Is(copyErr, errRetryCheckpoint) {
					return sentCount, failedCount, copyErr
				}
				deliveryErr = copyErr
			}
			slog.Warn("Delivery item failed", "source_message_id", item.SourceMessageID, "user_id", userID, "err", copyErr)
			failedCount++
			continue
		}
		sentCount++
		if taskKey != "" {
			delivered = append(delivered, sent.MessageId)
			res, err := db.Collection("tasks").UpdateOne(ctx, bson.M{"request_key": taskKey, "status": "delivering"}, bson.M{"$addToSet": bson.M{"message_ids": sent.MessageId}, "$set": bson.M{"updated_at": time.Now().UTC()}})
			if err != nil || res.MatchedCount != 1 {
				deliveryErr = errors.New("failed to checkpoint delivered copy")
				break
			}
		}
	}

	if taskKey != "" {
		if sentCount == 0 && deliveryErr != nil {
			return 0, failedCount, deliveryErr
		}
		if sentCount == 0 {
			_, _ = db.Collection("tasks").DeleteOne(ctx, bson.M{"request_key": taskKey})
		} else {
			deadline := time.Now().UTC().Add(time.Duration(minutes) * time.Minute)
			noticeText, noticeEntities, customFormat := FormatNotice(auto, minutes, DefaultNotice)
			var noticeBtns []gotgbot.InlineKeyboardButton
			for _, i := range []int{1, 2} {
				en, _ := auto[fmt.Sprintf("button%d_enabled", i)].(bool)
				t, _ := auto[fmt.Sprintf("button%d_text", i)].(string)
				u, _ := auto[fmt.Sprintf("button%d_url", i)].(string)
				if en && t != "" && (strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")) {
					noticeBtns = append(noticeBtns, gotgbot.InlineKeyboardButton{Text: t, Url: u})
				}
			}
			var noticeMarkup *gotgbot.InlineKeyboardMarkup
			if len(noticeBtns) > 0 {
				noticeMarkup = &gotgbot.InlineKeyboardMarkup{InlineKeyboard: [][]gotgbot.InlineKeyboardButton{noticeBtns}}
			}
			sendOpts := &gotgbot.SendMessageOpts{
				LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
			}
			if noticeMarkup != nil {
				sendOpts.ReplyMarkup = noticeMarkup
			}
			if customFormat {
				sendOpts.Entities = noticeEntities
			} else {
				sendOpts.ParseMode = "HTML"
			}
			updates := bson.M{"status": "pending", "deadline": deadline, "updated_at": time.Now().UTC(), "message_ids": delivered}
			alert, sendErr := bot.SendMessageWithContext(CustomContent(deliveryContent(track(nil, true))), userID, noticeText, sendOpts)
			if sendErr != nil {
				if errors.Is(sendErr, context.Canceled) || errors.Is(sendErr, errInactiveDelivery) || errors.Is(sendErr, errRetryCheckpoint) {
					return sentCount, failedCount, sendErr
				}
				slog.Warn("Auto-delete notice could not be sent; file delivery remains successful", "err", sendErr)
			} else if alert != nil && alert.MessageId > 0 {
				updates["notice_message_id"] = alert.MessageId
			}
			res, err := db.Collection("tasks").UpdateOne(ctx, bson.M{"request_key": taskKey, "status": "delivering"}, bson.M{"$set": updates})
			if err != nil || res.MatchedCount != 1 {
				return sentCount, failedCount, errors.New("delivery expiry checkpoint unresolved")
			}
		}
	}
	return sentCount, failedCount, deliveryErr
}

// RetryExhaustedAutoDeleteTasks includes missed days, exactly once per failed task.
func RetryExhaustedAutoDeleteTasks(ctx context.Context, db *mongo.Database, _ *gotgbot.Bot, currentDayStart time.Time) (int64, error) {
	res, err := db.Collection("tasks").UpdateMany(
		ctx,
		bson.M{"status": "failed", "retry_count": bson.M{"$gte": 3}, "final_retry_at": bson.M{"$exists": false}, "exhausted_at": bson.M{"$lt": currentDayStart}},
		bson.M{"$set": bson.M{"status": "pending", "deadline": time.Now().UTC(), "final_retry_at": time.Now().UTC()}, "$unset": bson.M{"claimed_at": ""}},
	)
	if err != nil {
		return 0, err
	}
	return res.ModifiedCount, nil
}

// RecoverDeliveries runs once under the polling lease, before new updates.
// No active delivery can be mistaken for an interrupted one during a long wait.
func RecoverDeliveries(ctx context.Context, db *mongo.Database) error {
	_, err := db.Collection("tasks").UpdateMany(ctx, bson.M{"status": "delivering", "message_ids.0": bson.M{"$exists": true}}, mongo.Pipeline{
		{{Key: "$set", Value: bson.M{"status": "pending", "deadline": bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$updated_at", "$$NOW"}}, bson.M{"$multiply": bson.A{60000, bson.M{"$ifNull": bson.A{"$interval_minutes", 5}}}}}}}}},
	})
	return err
}

var errUnknownSend = errors.New("after-delete completion unconfirmed")

// RunTaskWorker watches MongoDB Change Streams for pending expiry tasks and executes bulk deletions + after-delete updates.
func RunTaskWorker(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database) error {
	now := time.Now().UTC()
	// Only the lease holder runs this worker. Recover interrupted deletion
	// attempts, but never replay an unconfirmed standalone After Delete send.
	if _, err := db.Collection("tasks").UpdateMany(ctx, bson.M{"status": "processing", "after_sending": true}, bson.M{"$set": bson.M{"status": "unknown", "updated_at": now}}); err != nil {
		return err
	}
	if _, err := db.Collection("tasks").UpdateMany(ctx, bson.M{"status": "processing"}, bson.M{"$set": bson.M{"status": "pending", "deadline": now, "updated_at": now}, "$unset": bson.M{"claimed_at": ""}}); err != nil {
		return err
	}

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"$or": bson.A{
			bson.M{"operationType": "insert", "fullDocument.status": "pending"},
			bson.M{"operationType": "replace", "fullDocument.status": "pending"},
			bson.M{"operationType": "update", "updateDescription.updatedFields.status": "pending"},
		}}}},
	}
	// Only the wake-up matters. Keep the resume token and omit document bodies.
	pipeline = append(pipeline, bson.D{{Key: "$project", Value: bson.M{"_id": 1}}})
	streamOpts := options.ChangeStream().SetMaxAwaitTime(10 * time.Minute)
	stream, err := db.Collection("tasks").Watch(ctx, pipeline, streamOpts)
	if err != nil {
		return fmt.Errorf("delivery task change stream startup failed: %w", err)
	}
	defer stream.Close(context.Background())

	wakeCh := make(chan struct{}, 1)
	streamErrCh := make(chan error, 1)
	watchCtx, cancelWatch := context.WithCancel(ctx)
	stopped := make(chan struct{})
	defer func() { cancelWatch(); <-stopped }()
	go func() {
		defer close(stopped)
		for stream.Next(watchCtx) {
			select {
			case wakeCh <- struct{}{}:
			default:
			}
		}
		if err := stream.Err(); err != nil {
			streamErrCh <- err
		} else {
			streamErrCh <- errors.New("delivery task change stream stopped unexpectedly")
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-streamErrCh:
			return err
		default:
		}

		now = time.Now().UTC()
		var nextTask bson.M
		err := db.Collection("tasks").FindOne(
			ctx,
			bson.M{"status": "pending", "deadline": bson.M{"$exists": true}},
			options.FindOne().SetSort(bson.D{{Key: "deadline", Value: 1}}).SetProjection(bson.M{"deadline": 1}),
		).Decode(&nextTask)
		if err != nil && err != mongo.ErrNoDocuments {
			return err
		}

		deadline, hasDeadline := asTimeUTC(nextTask["deadline"])
		if !hasDeadline || deadline.After(now) {
			if !hasDeadline {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case err := <-streamErrCh:
					return err
				case <-wakeCh:
				}
			} else {
				wait := time.Until(deadline)
				if wait < 100*time.Millisecond {
					wait = 100 * time.Millisecond
				}
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case err := <-streamErrCh:
					timer.Stop()
					return err
				case <-wakeCh:
					timer.Stop()
				case <-timer.C:
				}
			}
			continue
		}

		cur, err := db.Collection("tasks").Find(
			ctx,
			bson.M{"status": "pending", "deadline": bson.M{"$lte": now}},
			options.Find().SetSort(bson.D{{Key: "deadline", Value: 1}}).SetLimit(100),
		)
		if err != nil {
			return err
		}
		var dueTasks []bson.M
		if err := cur.All(ctx, &dueTasks); err != nil {
			cur.Close(ctx)
			return err
		}
		cur.Close(ctx)

		for _, task := range dueTasks {
			claimed, err := db.Collection("tasks").UpdateOne(
				ctx,
				bson.M{"_id": task["_id"], "status": "pending"},
				bson.M{"$set": bson.M{"status": "processing", "claimed_at": time.Now().UTC()}},
			)
			if err != nil {
				return err
			}
			if claimed.ModifiedCount == 0 {
				continue
			}

			if task["kind"] == inviteRevocationKind {
				if err := runInviteRevocation(ctx, bot, db, task); err != nil {
					return err
				}
				continue
			}
			execErr := func() error {
				userID, _ := database.ToInt64(task["user_id"])
				if userID == 0 {
					return errors.New("invalid expiry destination")
				}
				if deleted, _ := task["messages_deleted"].(bool); !deleted {
					msgIDs := StoredMessageIDs(task["message_ids"])
					if len(msgIDs) == 0 {
						return errors.New("missing delivered message IDs")
					}
					chunks := scheduledMessageIDChunks(msgIDs)
					next, _ := database.ToInt64(task["next_delete_chunk"])
					if next < 0 || next > int64(len(chunks)) {
						return errors.New("invalid delete checkpoint")
					}
					for i := int(next); i < len(chunks); i++ {
						if err := DeleteScheduledMessages(DurableRetry(ctx), bot, userID, chunks[i]); err != nil {
							slog.Warn("Could not bulk-delete messages; task will retry", "user_id", userID, "err", err)
							return err
						}
						fields := bson.M{"next_delete_chunk": i + 1, "messages_deleted": i+1 == len(chunks)}
						result, err := db.Collection("tasks").UpdateOne(ctx, bson.M{"_id": task["_id"], "status": "processing"}, bson.M{"$set": fields})
						if err != nil {
							return err
						}
						if result.MatchedCount != 1 {
							return errors.New("lost deletion claim")
						}
					}
				}

				var after bson.M
				if snapRaw, hasSnap := task["after_delete_snapshot"]; hasSnap {
					if snap, ok := database.AsMap(snapRaw); ok {
						if en, _ := snap["enabled"].(bool); en {
							after = snap
						}
					}
				} else {
					var doc bson.M
					if err := db.Collection("settings").FindOne(ctx, bson.M{"key": "after_delete", "enabled": true}).Decode(&doc); err == nil {
						after = doc
					} else if err != mongo.ErrNoDocuments {
						return err
					}
				}

				noticeID, hasNotice := database.ToInt64(task["notice_message_id"])
				attempted, _ := task["after_delete_attempted"].(bool)
				if after != nil && !attempted {
					text, _ := after["text"].(string)
					if text == "" {
						text = defaultAfterDeleteText
					}
					link, _ := task["deeplink"].(string)
					var afterBtns []gotgbot.InlineKeyboardButton
					if link != "" {
						btnText, _ := after["button_text"].(string)
						if btnText == "" {
							btnText = "↻ ʀᴇsᴛᴏʀᴇ ғɪʟᴇ ɴᴏᴡ!"
						}
						afterBtns = append(afterBtns, gotgbot.InlineKeyboardButton{Text: btnText, Url: link})
					}
					cbEn, _ := after["callback_button_enabled"].(bool)
					cbText, _ := after["callback_button_text"].(string)
					if cbEn && cbText != "" {
						afterBtns = append(afterBtns, gotgbot.InlineKeyboardButton{Text: cbText, CallbackData: "afterdelete:remove"})
					}
					var markup *gotgbot.InlineKeyboardMarkup
					if len(afterBtns) > 0 {
						markup = &gotgbot.InlineKeyboardMarkup{InlineKeyboard: [][]gotgbot.InlineKeyboardButton{afterBtns}}
					}
					if hasNotice && noticeID > 0 {
						opts := &gotgbot.EditMessageTextOpts{
							Text:               text,
							ChatId:             userID,
							MessageId:          noticeID,
							ParseMode:          "HTML",
							LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
						}
						if markup != nil {
							opts.ReplyMarkup = *markup
						}
						if _, _, err := bot.EditMessageTextWithContext(CustomContent(DurableRetry(ctx)), opts); err != nil && !(IsTelegramBadRequest(err) && strings.Contains(strings.ToLower(err.Error()), "message is not modified")) {
							slog.Error("After-delete replacement failed; expiry task will retry", "err", err)
							return err
						}
					} else {
						opts := &gotgbot.SendMessageOpts{
							ParseMode:          "HTML",
							LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
						}
						if markup != nil {
							opts.ReplyMarkup = markup
						}
						claimed, err := db.Collection("tasks").UpdateOne(ctx, bson.M{"_id": task["_id"], "status": "processing", "after_sending": bson.M{"$ne": true}}, bson.M{"$set": bson.M{"after_sending": true}})
						if err != nil {
							return err
						}
						if claimed.ModifiedCount != 1 {
							return errUnknownSend
						}
						if _, err := bot.SendMessageWithContext(CustomContent(DurableRetry(ctx)), userID, text, opts); err != nil {
							if !DefiniteRejection(err) {
								return errUnknownSend
							}
							if _, clearErr := db.Collection("tasks").UpdateOne(ctx, bson.M{"_id": task["_id"]}, bson.M{"$unset": bson.M{"after_sending": ""}}); clearErr != nil {
								return errUnknownSend
							}
							return err
						}
					}
				} else if after == nil && hasNotice && noticeID > 0 {
					if _, err := bot.DeleteMessageWithContext(DurableRetry(ctx), userID, noticeID, nil); err != nil && !(IsTelegramBadRequest(err) && strings.Contains(strings.ToLower(err.Error()), "message to delete not found")) {
						return err
					}
				}
				if _, err := db.Collection("tasks").UpdateOne(ctx, bson.M{"_id": task["_id"]}, bson.M{"$set": bson.M{"status": "done", "finished_at": time.Now().UTC(), "after_delete_attempted": after != nil}, "$unset": bson.M{"after_sending": ""}}); err != nil {
					return errUnknownSend
				}
				_, _ = db.Collection("tasks").DeleteOne(ctx, bson.M{"_id": task["_id"], "status": "done"})
				return nil
			}()

			if execErr != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				update := expiryFailure(task, execErr, time.Now().UTC())
				if _, err := db.Collection("tasks").UpdateOne(ctx, bson.M{"_id": task["_id"], "status": "processing"}, update); err != nil {
					return err
				}
			}
		}
	}
}

func expiryFailure(task bson.M, err error, now time.Time) bson.M {
	count, _ := database.ToInt64(task["retry_count"])
	set := bson.M{"last_error_at": now}
	unset := bson.M{"claimed_at": ""}
	switch {
	case errors.Is(err, errUnknownSend):
		set["status"] = "unknown"
	default:
		if seconds, limited := RetryAfterSeconds(err); limited {
			set["status"] = "pending"
			set["deadline"] = RetryDeadline(now, seconds)
		} else if count < 3 {
			set["status"] = "pending"
			set["retry_count"] = count + 1
			set["deadline"] = now.Add(time.Minute)
		} else {
			set["status"] = "failed"
			set["exhausted_at"] = now
			unset["deadline"] = ""
			if task["final_retry_at"] != nil {
				set["status"] = "exhausted"
			}
		}
	}
	return bson.M{"$set": set, "$unset": unset}
}
