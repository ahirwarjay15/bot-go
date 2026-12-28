package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

var (
	DefaultAnimationFrames = []string{"<i>Cʜᴇᴄᴋɪɴɢ.</i>", "<i>Cʜᴇᴄᴋɪɴɢ..</i>", "<i>Cʜᴇᴄᴋɪɴɢ...</i>"}
	reHTMLTagOrEntity      = regexp.MustCompile(`(?i)</?(?:b|strong|i|em|u|ins|s|strike|del|code|pre|blockquote|tg-spoiler|tg-emoji|a)\b|&(?:amp|lt|gt|quot|#\d+|#x[0-9a-f]+);`)
)

const (
	defaultStartText = "<b>✨ ʜᴇʟʟᴏ</b> <i>{mention}</i>\n\n" +
		"ɪ'm {bot_mention} ꜰɪʟᴇ ʙᴏᴛ ʙʏ <b><a href=\"https://t.me/lexianime\">Lexi Anime</a></b>.\n" +
		"⚡ ᴛᴀᴘ ᴛʜᴇ ʙᴜᴛᴛᴏɴ ʙᴇʟᴏᴡ ᴛᴏ ᴅɪꜱᴄᴏᴠᴇʀ ᴍᴏʀᴇ ᴅᴇᴛᴀɪʟꜱ!"

	defaultForceJoinPromptText = "<blockquote><b><i>⚡ ʜᴇʏ {mention},</i></b></blockquote>\n\n" +
		"<blockquote><i>ᴘʟᴇᴀsᴇ ᴊᴏɪɴ ᴀʟʟ <b><i>ʀᴇǫᴜɪʀᴇᴅ ᴄʜᴀɴɴᴇʟs</i></b> ᴛᴏ ᴜɴʟᴏᴄᴋ ᴀᴄᴄᴇss!</i></blockquote>\n" +
		"<blockquote><i>ᴛᴀᴘ <b>『 𝐓ʀʏ 𝐀ɢᴀɪɴ 』</b> ᴀғᴛᴇʀ ᴊᴏɪɴɪɴɢ ᴛᴏ ᴠᴇʀɪғʏ.</i></blockquote>"

	defaultForceJoinVerifyText = "<blockquote><b><i>⚡ ʜᴇʏ {mention},</i></b></blockquote>\n\n" +
		"<blockquote><i>ᴘʟᴇᴀsᴇ ᴊᴏɪɴ ᴀʟʟ <b><i>ʀᴇǫᴜɪʀᴇᴅ ᴄʜᴀɴɴᴇʟs</i></b> ᴛᴏ ᴜɴʟᴏᴄᴋ ᴀᴄᴄᴇss!</i></blockquote>\n" +
		"<blockquote><i>ᴛᴀᴘ </i><b>『 ᴠᴇʀɪғʏ ᴀɢᴀɪɴ 』</b><i> ᴀғᴛᴇʀ ᴊᴏɪɴɪɴɢ ᴛᴏ ᴠᴇʀɪғʏ.</i></blockquote>"
)

type gateKey struct {
	userID  int64
	payload string
}

type gateAnimState struct {
	stopCh         chan struct{}
	doneCh         chan struct{}
	cycleCh        chan struct{}
	cycleOnce      sync.Once
	stopAfterCycle atomic.Bool
	separateID     int64
}

// Each verification owns its animation, even for overlapping identical links.
func (g *gateAnimState) finish() int64 {
	if g == nil {
		return 0
	}
	close(g.stopCh)
	<-g.doneCh
	return g.separateID
}

func (g *gateAnimState) markCycle() {
	g.cycleOnce.Do(func() { close(g.cycleCh) })
}

var (
	fjLockMu sync.Mutex
	fjLocks  = make(map[gateKey]struct{})
)

// Membership in the set is the lock. Never expose an unlocked entry
// between finishing one verification and removing its key.
func beginVerification(key gateKey) bool {
	fjLockMu.Lock()
	defer fjLockMu.Unlock()
	if _, busy := fjLocks[key]; busy {
		return false
	}
	fjLocks[key] = struct{}{}
	return true
}

func endVerification(key gateKey) {
	fjLockMu.Lock()
	delete(fjLocks, key)
	fjLockMu.Unlock()
}

func BuildStartMarkup(cfg bson.M) *gotgbot.InlineKeyboardMarkup {
	var rows [][]gotgbot.InlineKeyboardButton
	for _, pair := range [][2]int{{1, 2}, {3, 4}} {
		var row []gotgbot.InlineKeyboardButton
		for _, idx := range pair {
			urlStr, _ := cfg[fmt.Sprintf("button%d_url", idx)].(string)
			if urlStr == "" && idx == 1 {
				urlStr, _ = cfg["button_url"].(string)
			}
			text, _ := cfg[fmt.Sprintf("button%d_text", idx)].(string)
			if text == "" && idx == 1 {
				text, _ = cfg["button_text"].(string)
			}
			enabled := false
			if v, ok := cfg[fmt.Sprintf("button%d_enabled", idx)].(bool); ok {
				enabled = v
			} else if idx == 1 {
				enabled, _ = cfg["button_enabled"].(bool)
			}
			parsed, err := url.Parse(urlStr)
			if enabled && text != "" && err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" {
				row = append(row, gotgbot.InlineKeyboardButton{Text: text, Url: urlStr})
			}
		}
		if len(row) > 0 {
			rows = append(rows, row)
		}
	}
	aboutEnabled := true
	if v, ok := cfg["about_enabled"].(bool); ok {
		aboutEnabled = v
	}
	if aboutEnabled {
		rows = append(rows, []gotgbot.InlineKeyboardButton{{Text: "ᴀʙᴏᴜᴛ", CallbackData: "start:about"}})
	}
	if len(rows) == 0 {
		return nil
	}
	return &gotgbot.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func EnsureDefaultQuoteFormat(rawText, kind string) string {
	text := rawText
	if kind == "start" && !strings.Contains(text, "<blockquote>") {
		hello := "<b><i>✨ ʜᴇʟʟᴏ {mention}</i></b>"
		body := "ɪ'm ᴀ ᴘᴇʀᴍᴀɴᴇɴᴛ ꜰɪʟᴇ ꜱᴛᴏʀᴇ ʙᴏᴛ ʙʏ <b><i>{anime}</i></b>."
		if strings.HasPrefix(text, hello+`\n\n`+body) || strings.HasPrefix(text, hello+"\n\n"+body) {
			text = strings.Replace(text, hello, "<blockquote>"+hello+"</blockquote>", 1)
		}
	} else if kind == "force_join" && !strings.Contains(text, "<blockquote>") {
		first := "<b><i>⚡ ʜᴇʏ {mention},</i></b>"
		second := "<i>ᴘʟᴇᴀsᴇ ᴊᴏɪɴ ᴀʟʟ <b><i>ʀᴇǫᴜɪʀᴇᴅ ᴄʜᴀɴɴᴇʟs</i></b> ᴛᴏ ᴜɴʟᴏᴄᴋ ᴀᴄᴄᴇss!</i>"
		third := "<i>ᴛᴀᴘ </i><b>『 ᴠᴇʀɪғʏ ᴀɢᴀɪɴ 』</b><i> ᴀғᴛᴇʀ ᴊᴏɪɴɪɴɢ ᴛᴏ ᴠᴇʀɪғʏ.</i>"
		legacyFirst := "⚡ ʜᴇʏ {mention}, ᴘʟᴇᴀsᴇ ᴊᴏɪɴ ᴀʟʟ ʀᴇQᴜɪʀᴇᴅ ᴄʜᴀɴɴᴇʟꜱ ᴛᴏ ᴜɴʟᴏᴄᴋ ᴀᴄᴄᴇss!"
		legacySecond := "ᴛᴀᴘ <b>『 ♻️ 𝐓ʀʏ 𝐀ɢᴀɪɴ 』</b> ᴀғᴛᴇʀ ᴊᴏɪɴɪɴɢ ᴛᴏ ᴠᴇʀɪғʏ."
		if text == legacyFirst+`\n\n`+legacySecond || text == legacyFirst+"\n\n"+legacySecond {
			text = "<blockquote>" + first + `</blockquote>\n<blockquote>` + second + `</blockquote>\n<blockquote>` + third + "</blockquote>"
		}
	}
	return text
}

func joinSignature(channels []string) string {
	cleaned := make([]string, 0, len(channels))
	for _, c := range channels {
		if t := strings.TrimSpace(c); t != "" {
			cleaned = append(cleaned, t)
		}
	}
	sort.Strings(cleaned)
	sum := sha256.Sum256([]byte(strings.Join(cleaned, ",")))
	return hex.EncodeToString(sum[:])
}

func EffectiveForceJoinChannels(ctx context.Context, db *mongo.Database, settings *config.Settings, cfg bson.M) ([]string, error) {
	if cfg == nil {
		var doc bson.M
		if err := db.Collection("settings").FindOne(ctx, bson.M{"key": "force_join"}).Decode(&doc); err == nil {
			cfg = doc
		}
	}
	var rawChannels []string
	if cfg != nil {
		override, _ := cfg["channels_override"].(bool)
		if configured, ok := database.AsSlice(cfg["channels"]); ok {
			if override || len(configured) > 0 {
				for _, item := range configured {
					rawChannels = append(rawChannels, fmt.Sprint(item))
				}
			} else if settings != nil {
				rawChannels = settings.ForceJoinChannels
			}
		} else if settings != nil {
			rawChannels = settings.ForceJoinChannels
		}
	} else if settings != nil {
		rawChannels = settings.ForceJoinChannels
	}

	var channels []string
	for _, raw := range rawChannels {
		ch := strings.TrimSpace(raw)
		lower := strings.ToLower(ch)
		switch {
		case strings.HasPrefix(lower, "https://t.me/"),
			strings.HasPrefix(lower, "http://t.me/"),
			strings.HasPrefix(lower, "https://telegram.me/"),
			strings.HasPrefix(lower, "http://telegram.me/"),
			strings.HasPrefix(lower, "t.me/"),
			strings.HasPrefix(lower, "telegram.me/"):
			uStr := ch
			if !strings.Contains(uStr, "://") {
				uStr = "https://" + uStr
			}
			if parsed, err := url.Parse(uStr); err == nil {
				pathPart := strings.SplitN(strings.Trim(parsed.Path, "/"), "/", 2)[0]
				ch = "@" + strings.TrimLeft(pathPart, "@")
			}
		case strings.HasPrefix(ch, "@"):
			ch = strings.SplitN(ch, "/", 2)[0]
		case strings.HasPrefix(ch, "tg://resolve?domain="):
			rest := strings.SplitN(ch, "domain=", 2)[1]
			ch = "@" + strings.SplitN(rest, "&", 2)[0]
		}
		if ch != "" {
			channels = append(channels, ch)
		}
	}
	return channels, nil
}

func AnimationFrameText(frame string) string {
	if !reHTMLTagOrEntity.MatchString(frame) {
		return html.EscapeString(frame)
	}
	return frame
}

func NormalizeAnimationConfig(cfg bson.M) bson.M {
	normalized := bson.M{}
	for k, v := range cfg {
		normalized[k] = v
	}

	var frames []string
	if rawFrames, ok := database.AsSlice(normalized["frames"]); ok {
		for _, f := range rawFrames {
			if s := fmt.Sprint(f); strings.TrimSpace(s) != "" {
				frames = append(frames, s)
			}
		}
	} else if strFrames, ok := normalized["frames"].([]string); ok {
		for _, s := range strFrames {
			if strings.TrimSpace(s) != "" {
				frames = append(frames, s)
			}
		}
	}

	_, hasPrefix := normalized["prefix"]
	if len(frames) < 1 || len(frames) > 6 || (hasPrefix && len(frames) < 4) {
		frames = append([]string(nil), DefaultAnimationFrames...)
	}
	if len(frames) > 6 {
		frames = frames[:6]
	}
	normalized["frames"] = frames

	modeStr, _ := normalized["mode"].(string)
	switch modeStr {
	case "new_message", "message":
		modeStr = "message"
	case "force_join_poster", "poster":
		modeStr = "poster"
	case "disabled":
		modeStr = "disabled"
	default:
		if en, hasEn := normalized["enabled"].(bool); hasEn {
			if en {
				modeStr = "poster"
			} else {
				modeStr = "disabled"
			}
		} else {
			modeStr = "message"
		}
	}
	normalized["mode"] = modeStr
	normalized["enabled"] = modeStr != "disabled"

	speed := 0.25
	switch sv := normalized["speed"].(type) {
	case float64:
		speed = sv
	case float32:
		speed = float64(sv)
	case int:
		speed = float64(sv)
	case int32:
		speed = float64(sv)
	case int64:
		speed = float64(sv)
	case string:
		if parsed, err := strconv.ParseFloat(sv, 64); err == nil {
			speed = parsed
		}
	}
	if speed < 0.20 {
		speed = 0.20
	}
	if speed > 1.0 {
		speed = 1.0
	}
	normalized["speed"] = speed

	delete(normalized, "prefix")
	delete(normalized, "prefix_enabled")
	delete(normalized, "frames_enabled")
	return normalized
}

type ForceJoinMedia struct {
	Type   string
	FileID string
}

func ForceJoinMediaItems(cfg bson.M) []ForceJoinMedia {
	if cfg == nil {
		return nil
	}
	if rawItems, ok := database.AsSlice(cfg["media_items"]); ok {
		var out []ForceJoinMedia
		for i, item := range rawItems {
			if i >= 10 {
				break
			}
			m, ok := database.AsMap(item)
			if !ok {
				continue
			}
			fid, _ := m["file_id"].(string)
			typ, _ := m["type"].(string)
			if fid != "" && (typ == "animation" || typ == "photo") {
				out = append(out, ForceJoinMedia{Type: typ, FileID: fid})
			}
		}
		return out
	}
	if fid, _ := cfg["poster_file_id"].(string); fid != "" {
		return []ForceJoinMedia{{Type: "animation", FileID: fid}}
	}
	if fid, _ := cfg["poster_photo_id"].(string); fid != "" {
		return []ForceJoinMedia{{Type: "photo", FileID: fid}}
	}
	return nil
}

func SelectForceJoinMedia(cfg bson.M) *ForceJoinMedia {
	items := ForceJoinMediaItems(cfg)
	if len(items) == 0 {
		return nil
	}
	chosen := items[rand.IntN(len(items))]
	return &chosen
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case string:
		p, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return p, err == nil
	default:
		return 0, false
	}
}

func persistNormalizedAnimIfNeeded(ctx context.Context, db *mongo.Database, raw, normalized bson.M) {
	needsSave := false
	for _, k := range []string{"prefix", "prefix_enabled", "frames_enabled"} {
		if _, exists := raw[k]; exists {
			needsSave = true
			break
		}
	}
	if !needsSave {
		var rawFrames []string
		if rf, ok := database.AsSlice(raw["frames"]); ok {
			for _, f := range rf {
				rawFrames = append(rawFrames, fmt.Sprint(f))
			}
		} else if sf, ok := raw["frames"].([]string); ok {
			rawFrames = sf
		}
		normFrames, _ := normalized["frames"].([]string)
		rawMode, hasMode := raw["mode"].(string)
		normMode, _ := normalized["mode"].(string)
		rawEn, hasEn := raw["enabled"].(bool)
		normEn, _ := normalized["enabled"].(bool)
		rawSpeed, hasSpeed := toFloat64(raw["speed"])
		normSpeed, _ := normalized["speed"].(float64)

		if !hasMode || rawMode != normMode ||
			!hasEn || rawEn != normEn ||
			!hasSpeed || rawSpeed != normSpeed ||
			!slices.Equal(rawFrames, normFrames) {
			needsSave = true
		}
	}
	if needsSave {
		_, _ = db.Collection("settings").UpdateOne(
			ctx,
			bson.M{"key": "animation"},
			bson.M{
				"$set": bson.M{
					"frames":  normalized["frames"],
					"speed":   normalized["speed"],
					"mode":    normalized["mode"],
					"enabled": normalized["enabled"],
				},
				"$unset": bson.M{
					"prefix":         "",
					"prefix_enabled": "",
					"frames_enabled": "",
				},
			},
			options.UpdateOne().SetUpsert(true),
		)
	}
}

func LoadGateSettings(ctx context.Context, db *mongo.Database) (bson.M, bson.M, map[string]bson.M, error) {
	forceCfg := bson.M{}
	rawAnim := bson.M{}
	channelConfigs := make(map[string]bson.M)

	cur, err := db.Collection("settings").Find(ctx, bson.M{
		"key": bson.M{"$in": bson.A{"force_join", "animation", "force_join_channel"}},
	})
	if err == nil {
		defer cur.Close(ctx)
		for cur.Next(ctx) {
			var row bson.M
			if err := cur.Decode(&row); err != nil {
				return nil, nil, nil, err
			}
			k, _ := row["key"].(string)
			switch k {
			case "force_join":
				forceCfg = row
			case "animation":
				rawAnim = row
			case "force_join_channel":
				if ch := row["channel"]; ch != nil {
					channelConfigs[fmt.Sprint(ch)] = row
				}
			}
		}
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if err := cur.Err(); err != nil {
		return nil, nil, nil, err
	}
	animCfg := NormalizeAnimationConfig(rawAnim)
	persistNormalizedAnimIfNeeded(ctx, db, rawAnim, animCfg)
	return forceCfg, animCfg, channelConfigs, nil
}

func LoadAnimationConfig(ctx context.Context, db *mongo.Database) bson.M {
	var raw bson.M
	_ = db.Collection("settings").FindOne(ctx, bson.M{"key": "animation"}).Decode(&raw)
	if raw == nil {
		raw = bson.M{}
	}
	norm := NormalizeAnimationConfig(raw)
	persistNormalizedAnimIfNeeded(ctx, db, raw, norm)
	return norm
}

func LoadForceJoinInviteLinks(ctx context.Context, db *mongo.Database, channels []string) map[string]bson.M {
	out := make(map[string]bson.M)
	if len(channels) == 0 {
		return out
	}
	seen := make(map[string]struct{}, len(channels))
	unique := make([]string, 0, len(channels))
	for _, c := range channels {
		if _, ok := seen[c]; !ok {
			seen[c] = struct{}{}
			unique = append(unique, c)
		}
	}
	cur, err := db.Collection("force_join_links").Find(ctx, bson.M{
		"channel":     bson.M{"$in": unique},
		"invite_link": bson.M{"$exists": true},
		"expires_at":  bson.M{"$exists": false},
	}, options.Find().SetProjection(bson.M{"channel": 1, "invite_link": 1, "_id": 0}))
	if err != nil {
		return out
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var row bson.M
		if cur.Decode(&row) == nil && row["channel"] != nil {
			out[fmt.Sprint(row["channel"])] = row
		}
	}
	return out
}

func ForceJoinButtonLabel(channelCfg bson.M, position int) string {
	custom := ""
	if channelCfg != nil {
		if s, ok := channelCfg["button_text"].(string); ok {
			custom = strings.TrimSpace(s)
		}
	}
	if custom == "" {
		custom = fmt.Sprintf("Join %d", position)
	}
	runes := []rune(custom)
	if len(runes) > 64 {
		return string(runes[:64])
	}
	return custom
}

func BuildForceJoinChannelButton(channelCfg bson.M, position int, target, channel string) *gotgbot.InlineKeyboardButton {
	label := ForceJoinButtonLabel(channelCfg, position)
	if target != "" {
		return &gotgbot.InlineKeyboardButton{Text: label, Url: target}
	}
	if channel != "" {
		return &gotgbot.InlineKeyboardButton{Text: label, CallbackData: "forcejoin:repair:" + channel}
	}
	return nil
}

func BuildForceJoinOtherLinkButtons(otherLinks any, missingCount int) []gotgbot.InlineKeyboardButton {
	if missingCount < 1 {
		return nil
	}
	arr, ok := database.AsSlice(otherLinks)
	if !ok {
		return nil
	}
	var buttons []gotgbot.InlineKeyboardButton
	for idx, item := range arr {
		m, ok := database.AsMap(item)
		if !ok {
			continue
		}
		u, _ := m["url"].(string)
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		custom, _ := m["button_text"].(string)
		custom = strings.TrimSpace(custom)
		if custom == "" {
			custom = fmt.Sprintf("Join %d", missingCount+idx+1)
		}
		runes := []rune(custom)
		if len(runes) > 64 {
			custom = string(runes[:64])
		}
		buttons = append(buttons, gotgbot.InlineKeyboardButton{Text: custom, Url: u})
	}
	return buttons
}

func retireLegacyForceJoinLinks(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database, channel string) {
	cur, err := db.Collection("force_join_links").Find(ctx, bson.M{
		"channel":    channel,
		"expires_at": bson.M{"$exists": true},
	})
	if err != nil {
		return
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var rec bson.M
		if cur.Decode(&rec) != nil {
			continue
		}
		link, _ := rec["invite_link"].(string)
		chatID, ok := database.ToInt64(rec["chat_id"])
		if link != "" && ok && chatID != 0 {
			if _, revErr := bot.RevokeChatInviteLinkWithContext(ctx, chatID, link, nil); revErr != nil && !services.IsUnusableInviteError(revErr) {
				slog.Warn("Could not revoke retired Force Sub invite", "channel", channel, "err", revErr)
				continue
			}
		}
		_, _ = db.Collection("force_join_links").DeleteOne(ctx, bson.M{"_id": rec["_id"]})
	}
}

// Older saved chats have a numeric channel key and a stable invite or public URL.
func forceJoinPrivacy(channel string, cfg bson.M) (bool, bool) {
	if private, ok := cfg["is_private"].(bool); ok {
		return private, true
	}
	if strings.HasPrefix(channel, "@") {
		return false, true
	}
	url, _ := cfg["button_url"].(string)
	if name, ok := strings.CutPrefix(url, "https://t.me/"); ok && name != "" {
		return strings.HasPrefix(name, "+") || strings.HasPrefix(name, "joinchat/"), true
	}
	return true, false
}

func savedForceJoinID(channel string, cfg bson.M) int64 {
	if id, err := strconv.ParseInt(channel, 10, 64); err == nil {
		return id
	}
	id, _ := database.ToInt64(cfg["chat_id"])
	return id
}

// Upgrade saved username buttons once under the polling lease, outside verification.
func UpgradePublicForceJoinLinks(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database, settings *config.Settings) {
	_, channels, saved, err := loadForceJoinSettings(ctx, db, settings)
	if err != nil {
		slog.Warn("Cannot load Force Sub links", "err", err)
		return
	}
	for _, ch := range channels {
		cfg := saved[ch]
		url, _ := cfg["button_url"].(string)
		if !strings.HasPrefix(url, "https://t.me/") || isForceJoinInvite(url) {
			continue
		}
		if !EnsureForceJoinLink(ctx, bot, db, ch, cfg) {
			slog.Warn("Public Force Sub invite upgrade pending, check invite permission", "channel", ch)
		}
	}
}

func EnsureForceJoinLink(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database, channel string, channelCfg bson.M) bool {
	var legacy bson.M
	hasLegacy := db.Collection("force_join_links").FindOne(ctx, bson.M{
		"channel":    channel,
		"expires_at": bson.M{"$exists": true},
	}).Decode(&legacy) == nil

	hasLegacySettings := channelCfg["expires_at"] != nil || channelCfg["refresh_at"] != nil || channelCfg["link_mode"] != nil
	oldURL, _ := channelCfg["button_url"].(string)
	if channelCfg["managed_invite"] == true && isForceJoinInvite(oldURL) && !hasLegacy && !hasLegacySettings {
		return true
	}

	private, known := forceJoinPrivacy(channel, channelCfg)
	id := savedForceJoinID(channel, channelCfg)
	title, _ := channelCfg["channel_title"].(string)
	kind, _ := channelCfg["chat_type"].(string)
	chat := &gotgbot.ChatFullInfo{Id: id, Type: kind, Title: title}
	if !private {
		url, _ := channelCfg["button_url"].(string)
		chat.Username = strings.TrimPrefix(url, "https://t.me/")
		if chat.Username == "" {
			chat.Username = strings.TrimPrefix(channel, "@")
		}
	}
	// Only incomplete legacy entries lack an ID or enough information to rebuild the link.
	if !known || id == 0 {
		resolved, err := services.GetChatByRef(ctx, bot, channel)
		if err != nil || resolved == nil {
			slog.Warn("Could not resolve Force Sub chat", "channel", channel, "err", err)
			return false
		}
		chat = resolved
		if title != "" {
			chat.Title = title
		}
	}
	defaultMode := "join_request"
	if chat.Username != "" {
		defaultMode = "normal"
	}
	mode, _ := channelCfg["mode"].(string)
	if mode == "request" {
		mode = "join_request"
	}
	if mode != "normal" && mode != "join_request" {
		mode = defaultMode
	}

	var existing bson.M
	err := db.Collection("force_join_links").FindOne(ctx, bson.M{
		"channel": channel, "expires_at": bson.M{"$exists": false}, "mode": mode,
		"invite_link": bson.M{"$regex": `^https://t[.]me/([+]|joinchat/)`},
	}).Decode(&existing)
	if err != nil && err != mongo.ErrNoDocuments {
		return false
	}
	target, _ := existing["invite_link"].(string)
	session, err := db.Client().StartSession()
	if err != nil {
		return false
	}
	defer session.EndSession(ctx)
	created := target == ""
	if created {
		target, err = newForceJoinInvite(ctx, bot, chat.Id, mode)
		if err != nil {
			slog.Warn("Could not create Force Sub invite", "channel", channel, "err", err)
			return false
		}
	}
	title = chat.Title
	if title == "" {
		title = strings.TrimSpace(chat.FirstName + " " + chat.LastName)
	}
	if title == "" {
		title = strconv.FormatInt(chat.Id, 10)
	}

	// Match the original setting so a concurrent removal or replacement wins.
	filter := bson.M{"key": "force_join_channel", "channel": channel, "button_url": channelCfg["button_url"]}
	if id, ok := channelCfg["_id"]; ok {
		filter["_id"] = id
	}
	ready := false
	_, err = session.WithTransaction(ctx, func(tx context.Context) (any, error) {
		ready = false
		if created {
			if _, err := db.Collection("force_join_links").InsertOne(tx, bson.M{"channel": channel, "chat_id": chat.Id, "invite_link": target, "mode": mode, "created_at": time.Now().UTC()}); err != nil {
				return nil, err
			}
		}
		result, err := db.Collection("settings").UpdateOne(tx, filter,
			bson.M{
				"$set": bson.M{
					"key":        "force_join_channel",
					"channel":    channel,
					"button_url": target, "managed_invite": true,
					"channel_title":      title,
					"chat_id":            chat.Id,
					"is_private":         chat.Username == "",
					"chat_type":          chat.Type,
					"mode":               mode,
					"metadata_cached_at": time.Now().UTC(),
				},
				"$unset": bson.M{"link_mode": "", "refresh_at": "", "expires_at": ""},
			},
			options.UpdateOne().SetUpsert(channelCfg["_id"] == nil && oldURL == ""))
		if err != nil {
			return nil, err
		}
		if result.MatchedCount == 0 && result.UpsertedCount == 0 {
			return nil, fmt.Errorf("force sub chat changed")
		}
		ready = true
		return nil, nil
	})
	if err != nil {
		if created && !ready {
			revokeUnusedInvite(ctx, bot, chat.Id, target)
		}
		return false
	}
	if channelCfg != nil {
		channelCfg["button_url"] = target
		channelCfg["managed_invite"] = true
	}
	retireLegacyForceJoinLinks(ctx, bot, db, channel)
	return true
}

// Atomic writes already saved both copies. Legacy invites still require a matching record.
func directForceJoinURL(cfg bson.M) string {
	target, _ := cfg["button_url"].(string)
	if isForceJoinInvite(target) && cfg["managed_invite"] != true {
		return ""
	}
	return target
}

func ResolveForceJoinButtonTarget(ctx context.Context, db *mongo.Database, channel string, channelCfg bson.M, savedLinks map[string]bson.M) string {
	if direct := directForceJoinURL(channelCfg); direct != "" {
		return direct
	}
	target, _ := channelCfg["button_url"].(string)
	var saved bson.M
	if savedLinks == nil {
		_ = db.Collection("force_join_links").FindOne(ctx, bson.M{
			"channel":     channel,
			"invite_link": bson.M{"$exists": true},
			"expires_at":  bson.M{"$exists": false},
		}).Decode(&saved)
	} else {
		saved = savedLinks[channel]
	}
	if saved != nil {
		if link, ok := saved["invite_link"].(string); ok && link != "" {
			if target == "" || target == link {
				return link
			}
		}
	}
	return ""
}

func isPrivateChatType(chatType, username string) bool {
	return (chatType == "channel" || chatType == "group" || chatType == "supergroup") && username == ""
}

// CleanupExpiredPendingJoinRequests removes pending join request entries older than 15 days (called by 04:00 worker).
func CleanupExpiredPendingJoinRequests(ctx context.Context, db *mongo.Database) (int64, error) {
	cutoff := time.Now().UTC().Add(-15 * 24 * time.Hour)
	res, err := db.Collection("pending_join_requests").UpdateMany(
		ctx,
		bson.M{"users.t": bson.M{"$lte": cutoff}},
		mongo.Pipeline{
			{{Key: "$set", Value: bson.M{
				"users": bson.M{
					"$filter": bson.M{
						"input": bson.M{"$ifNull": bson.A{"$users", bson.A{}}},
						"as":    "entry",
						"cond":  bson.M{"$gt": bson.A{"$$entry.t", cutoff}},
					},
				},
			}}},
		},
	)
	if err != nil {
		return 0, err
	}
	_, _ = db.Collection("pending_join_requests").DeleteMany(ctx, bson.M{"users": bson.M{"$size": 0}})
	return res.ModifiedCount, nil
}

func isForceJoinInvite(link string) bool {
	return strings.HasPrefix(link, "https://t.me/+") || strings.HasPrefix(link, "https://t.me/joinchat/")
}

// Save the exact old invites before dropping their settings. A transaction
// retry must never call Telegram or switch to a different chat at the same index.
func removeForceJoinChat(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database, settings *config.Settings, idx int) error {
	_, channels, saved, err := loadForceJoinSettings(ctx, db, settings)
	if err != nil || idx < 0 || idx >= len(channels) {
		return err
	}
	channel := channels[idx]
	fallbackID := savedForceJoinID(channel, saved[channel])
	if fallbackID == 0 {
		if chat, err := services.GetChatByRef(ctx, bot, channel); err == nil && chat != nil {
			fallbackID = chat.Id
		}
	}
	session, err := db.Client().StartSession()
	if err != nil {
		return err
	}
	defer session.EndSession(ctx)
	_, err = session.WithTransaction(ctx, func(tx context.Context) (any, error) {
		_, current, configs, err := loadForceJoinSettings(tx, db, settings)
		if err != nil {
			return nil, err
		}
		previousURL, _ := saved[channel]["button_url"].(string)
		currentURL, _ := configs[channel]["button_url"].(string)
		if !slices.Equal(current, channels) || previousURL != currentURL {
			return nil, fmt.Errorf("force sub chat list changed")
		}
		remaining := slices.Delete(current, idx, idx+1)
		if err := PatchSetting(tx, db, "force_join", bson.M{"channels": remaining, "channels_override": true, "enabled": len(remaining) > 0}, nil); err != nil {
			return nil, err
		}
		cfg := configs[channel]
		chatID := savedForceJoinID(channel, cfg)
		if chatID == 0 {
			chatID = fallbackID
		}
		filter := bson.M{"channel": channel}
		cur, err := db.Collection("force_join_links").Find(tx, filter)
		if err != nil {
			return nil, err
		}
		var links []bson.M
		if err := cur.All(tx, &links); err != nil {
			return nil, err
		}
		targets := make(map[string]int64)
		ids := make(map[int64]bool)
		if chatID != 0 {
			ids[chatID] = true
		}
		for _, record := range links {
			id, _ := database.ToInt64(record["chat_id"])
			if id == 0 {
				id = chatID
			}
			if id != 0 {
				ids[id] = true
			}
			if link, _ := record["invite_link"].(string); isForceJoinInvite(link) {
				targets[link] = id
			}
		}
		if url, _ := cfg["button_url"].(string); isForceJoinInvite(url) {
			if targets[url] == 0 {
				targets[url] = chatID
			}
		}
		for link, id := range targets {
			if id == 0 {
				return nil, fmt.Errorf("missing chat ID for Force Sub invite")
			}
			if err := services.QueueInviteRevocation(tx, db, id, link); err != nil {
				return nil, err
			}
		}
		if len(links) > 0 {
			if _, err := db.Collection("force_join_links").DeleteMany(tx, filter); err != nil {
				return nil, err
			}
		}
		if len(ids) > 0 {
			list := make([]int64, 0, len(ids))
			for id := range ids {
				list = append(list, id)
			}
			if _, err := db.Collection("pending_join_requests").DeleteMany(tx, bson.M{"_id": bson.M{"$in": list}}); err != nil {
				return nil, err
			}
		}
		_, err = db.Collection("settings").DeleteOne(tx, bson.M{"key": "force_join_channel", "channel": channel})
		return nil, err
	})
	return err
}

func pendingRequestIsRecent(pending bson.M, now time.Time) bool {
	if pending == nil {
		return false
	}
	var ts time.Time
	switch v := pending["t"].(type) {
	case time.Time:
		ts = v.UTC()
	case bson.DateTime:
		ts = v.Time().UTC()
	default:
		return false
	}
	age := now.Sub(ts)
	return age >= 0 && age < 15*24*time.Hour
}

// JoinStatus concurrently checks required Force Sub channels and batches pending-request lookups.
func JoinStatus(ctx context.Context, bot *gotgbot.Bot, userID int64, channels []string, db *mongo.Database, channelConfigs map[string]bson.M) []string {
	if len(channels) == 0 {
		return nil
	}
	if channelConfigs == nil && db != nil {
		channelConfigs = make(map[string]bson.M)
		unique := make([]string, 0, len(channels))
		seen := make(map[string]struct{})
		for _, c := range channels {
			t := strings.TrimSpace(c)
			if t != "" {
				if _, ok := seen[t]; !ok {
					seen[t] = struct{}{}
					unique = append(unique, t)
				}
			}
		}
		if cur, err := db.Collection("settings").Find(ctx, bson.M{
			"key":     "force_join_channel",
			"channel": bson.M{"$in": unique},
		}); err == nil {
			defer cur.Close(ctx)
			for cur.Next(ctx) {
				var doc bson.M
				if cur.Decode(&doc) == nil && doc["channel"] != nil {
					channelConfigs[fmt.Sprint(doc["channel"])] = doc
				}
			}
		}
	}

	type checkResult struct {
		channel string
		chatID  *int64
	}
	results := make([]checkResult, len(channels))
	var wg sync.WaitGroup
	for i, raw := range channels {
		wg.Add(1)
		go func(idx int, rawCh string) {
			defer wg.Done()
			ch := strings.TrimSpace(rawCh)
			if ch == "" {
				return
			}
			cfg := channelConfigs[ch]
			cid := savedForceJoinID(ch, cfg)
			ref := ch
			if cid != 0 && strings.HasPrefix(ch, "@") {
				ref = strconv.FormatInt(cid, 10)
			}
			member, err := services.GetChatMemberByRef(ctx, bot, ref, userID)
			if err != nil {
				// Fail closed on API errors.
				results[idx] = checkResult{channel: ch}
				return
			}
			if member.IsJoined() {
				return
			}
			mode, _ := cfg["mode"].(string)
			if mode == "" {
				private, known := forceJoinPrivacy(ch, cfg)
				if !known || private {
					mode = "join_request"
				}
			}
			if (mode == "join_request" || mode == "request") && db != nil && cid != 0 {
				results[idx] = checkResult{channel: ch, chatID: &cid}
				return
			}
			results[idx] = checkResult{channel: ch}
		}(i, raw)
	}
	wg.Wait()

	pendingIDSet := make(map[int64]struct{})
	for _, r := range results {
		if r.channel != "" && r.chatID != nil {
			pendingIDSet[*r.chatID] = struct{}{}
		}
	}
	acceptedPending := make(map[int64]bool)
	if len(pendingIDSet) > 0 && db != nil {
		ids := make([]int64, 0, len(pendingIDSet))
		for id := range pendingIDSet {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		now := time.Now().UTC()
		if cur, err := db.Collection("pending_join_requests").Find(
			ctx,
			bson.M{"_id": bson.M{"$in": ids}, "users.id": userID},
			options.Find().SetProjection(bson.M{"_id": 1, "users.$": 1}),
		); err == nil {
			defer cur.Close(ctx)
			for cur.Next(ctx) {
				var rec bson.M
				if cur.Decode(&rec) != nil {
					continue
				}
				cid, _ := database.ToInt64(rec["_id"])
				if entries, ok := database.AsSlice(rec["users"]); ok {
					for _, e := range entries {
						if em, ok := database.AsMap(e); ok {
							if eid, ok := database.ToInt64(em["id"]); ok && eid == userID {
								if pendingRequestIsRecent(em, now) {
									acceptedPending[cid] = true
								}
								break
							}
						}
					}
				}
			}
		}
	}

	var missing []string
	for _, r := range results {
		if r.channel == "" {
			continue
		}
		if r.chatID == nil || !acceptedPending[*r.chatID] {
			missing = append(missing, r.channel)
		}
	}
	return missing
}

func startGateAnimation(bot *gotgbot.Bot, userID int64, gateMessage *gotgbot.Message, baseText string, markup *gotgbot.InlineKeyboardMarkup, cfg bson.M, animationOnly bool) *gateAnimState {
	en, _ := cfg["enabled"].(bool)
	mode, _ := cfg["mode"].(string)
	if !en || mode == "disabled" {
		return nil
	}
	if mode == "" {
		mode = "poster"
	}

	frames, ok := cfg["frames"].([]string)
	if !ok || len(frames) < 1 || len(frames) > 6 {
		frames = append([]string(nil), DefaultAnimationFrames...)
	}
	speed := 0.25
	if sv, ok := cfg["speed"].(float64); ok {
		speed = sv
	}
	if speed < 0.20 {
		speed = 0.20
	}
	if speed > 1.0 {
		speed = 1.0
	}
	speedDur := time.Duration(speed * float64(time.Second))

	var separateID int64
	var firstSend time.Time
	if mode == "message" {
		first := AnimationFrameText(frames[0])
		firstSend = time.Now()
		msg, err := bot.SendMessage(userID, first, &gotgbot.SendMessageOpts{
			ParseMode:          "HTML",
			LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
		})
		if err != nil {
			slog.Warn("Could not send separate Force Sub animation", "err", err)
			return nil
		}
		separateID = msg.MessageId
	}

	st := &gateAnimState{
		stopCh:     make(chan struct{}),
		doneCh:     make(chan struct{}),
		cycleCh:    make(chan struct{}),
		separateID: separateID,
	}
	go func() {
		defer func() {
			st.markCycle()
			close(st.doneCh)
		}()
		if len(frames) == 1 {
			st.markCycle()
			return
		}
		targetID := separateID
		if mode != "message" && gateMessage != nil {
			targetID = gateMessage.MessageId
		}
		if targetID == 0 {
			return
		}
		frameIdx := 0
		const maxMessageRounds = 10
		rounds := 0
		nextBeat := time.Now().Add(speedDur)
		// Message speed is the interval between requests. Include the time
		// spent waiting for Telegram, even on the initial send.
		if mode == "message" {
			nextBeat = firstSend.Add(speedDur)
		}

		for {
			select {
			case <-st.stopCh:
				return
			default:
			}
			wait := time.Until(nextBeat)
			if wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-st.stopCh:
					timer.Stop()
					return
				case <-timer.C:
				}
			}
			select {
			case <-st.stopCh:
				return
			default:
			}

			frameIdx = (frameIdx + 1) % len(frames)
			animated := AnimationFrameText(frames[frameIdx])
			content := animated
			if !animationOnly && baseText != "" {
				content = baseText + "\n\n" + animated
			}

			for {
				var editErr error
				if mode == "message" {
					opts := &gotgbot.EditMessageTextOpts{
						ChatId:             userID,
						MessageId:          targetID,
						ParseMode:          "HTML",
						LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
					}
					if markup != nil {
						opts.ReplyMarkup = *markup
					}
					nextBeat = time.Now().Add(speedDur)
					_, _, editErr = editMessageText(bot, content, opts)
				} else if gateMessage != nil && (gateMessage.Animation != nil || len(gateMessage.Photo) > 0 || gateMessage.Document != nil) {
					opts := &gotgbot.EditMessageCaptionOpts{
						ChatId:    userID,
						MessageId: targetID,
						Caption:   content,
						ParseMode: "HTML",
					}
					if markup != nil {
						opts.ReplyMarkup = *markup
					}
					_, _, editErr = bot.EditMessageCaption(opts)
				} else {
					opts := &gotgbot.EditMessageTextOpts{
						ChatId:             userID,
						MessageId:          targetID,
						ParseMode:          "HTML",
						LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
					}
					if markup != nil {
						opts.ReplyMarkup = *markup
					}
					_, _, editErr = editMessageText(bot, content, opts)
				}

				if editErr != nil {
					if retrySec, isRetry := services.RetryAfterSeconds(editErr); isRetry {
						retryDur := time.Duration(retrySec) * time.Second
						if retryDur < speedDur {
							retryDur = speedDur
						}
						t := time.NewTimer(retryDur)
						select {
						case <-st.stopCh:
							t.Stop()
							return
						case <-t.C:
						}
						nextBeat = time.Now()
						continue
					}
					if !services.IsTelegramBadRequest(editErr) || !strings.Contains(strings.ToLower(editErr.Error()), "message is not modified") {
						return
					}
					// Adjacent identical frames already display the intended content.
				}
				break
			}

			if frameIdx == len(frames)-1 {
				st.markCycle()
				if mode == "message" {
					rounds++
					if rounds >= maxMessageRounds || st.stopAfterCycle.Load() {
						return
					}
				}
			}

			if mode != "message" {
				nextBeat = nextBeat.Add(speedDur)
				if !nextBeat.After(time.Now()) {
					nextBeat = time.Now().Add(speedDur)
				}
			}
		}
	}()
	return st
}

func sendForceJoinPost(ctx context.Context, bot *gotgbot.Bot, userID int64, cfg bson.M, selectedMedia *ForceJoinMedia, text string, markup *gotgbot.InlineKeyboardMarkup) *gotgbot.Message {
	media := selectedMedia
	if media == nil {
		media = SelectForceJoinMedia(cfg)
	}
	if media != nil && media.Type == "animation" {
		opts := &gotgbot.SendAnimationOpts{Caption: text, ParseMode: "HTML"}
		if markup != nil {
			opts.ReplyMarkup = markup
		}
		if m, err := bot.SendAnimationWithContext(ctx, userID, gotgbot.InputFileByID(media.FileID), opts); err == nil {
			return m
		} else if !services.IsTelegramBadRequest(err) {
			return nil
		}
	} else if media != nil && media.Type == "photo" {
		opts := &gotgbot.SendPhotoOpts{Caption: text, ParseMode: "HTML"}
		if markup != nil {
			opts.ReplyMarkup = markup
		}
		if m, err := bot.SendPhotoWithContext(ctx, userID, gotgbot.InputFileByID(media.FileID), opts); err == nil {
			return m
		} else if !services.IsTelegramBadRequest(err) {
			return nil
		}
	}
	opts := &gotgbot.SendMessageOpts{
		ParseMode:          "HTML",
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	}
	if markup != nil {
		opts.ReplyMarkup = markup
	}
	m, _ := bot.SendMessageWithContext(ctx, userID, text, opts)
	return m
}

func editForceJoinPost(bot *gotgbot.Bot, msg *gotgbot.Message, text string, markup *gotgbot.InlineKeyboardMarkup) bool {
	if msg == nil {
		return false
	}
	if msg.Animation != nil || len(msg.Photo) > 0 || msg.Document != nil {
		opts := &gotgbot.EditMessageCaptionOpts{
			ChatId:    msg.Chat.Id,
			MessageId: msg.MessageId,
			Caption:   text,
			ParseMode: "HTML",
		}
		if markup != nil {
			opts.ReplyMarkup = *markup
		}
		_, _, err := bot.EditMessageCaption(opts)
		return err == nil
	}
	opts := &gotgbot.EditMessageTextOpts{
		ChatId:             msg.Chat.Id,
		MessageId:          msg.MessageId,
		ParseMode:          "HTML",
		LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	}
	if markup != nil {
		opts.ReplyMarkup = *markup
	}
	_, _, err := editMessageText(bot, text, opts)
	return err == nil
}

func buildForceJoinMarkup(ctx context.Context, db *mongo.Database, missing []string, channelConfigs map[string]bson.M, forceCfg bson.M, payload string, verifyButton bool, defaultVerifyLabel string) *gotgbot.InlineKeyboardMarkup {
	var needLinks []string
	for _, ch := range missing {
		if directForceJoinURL(channelConfigs[ch]) == "" {
			needLinks = append(needLinks, ch)
		}
	}
	savedLinks := LoadForceJoinInviteLinks(ctx, db, needLinks)
	var joinButtons []gotgbot.InlineKeyboardButton
	for idx, ch := range missing {
		chCfg := channelConfigs[ch]
		if chCfg == nil {
			chCfg = bson.M{}
		}
		target := ResolveForceJoinButtonTarget(ctx, db, ch, chCfg, savedLinks)
		if btn := BuildForceJoinChannelButton(chCfg, idx+1, target, ch); btn != nil {
			joinButtons = append(joinButtons, *btn)
		}
	}
	joinButtons = append(joinButtons, BuildForceJoinOtherLinkButtons(forceCfg["other_links"], len(missing))...)

	var rows [][]gotgbot.InlineKeyboardButton
	for i := 0; i < len(joinButtons); i += 2 {
		end := i + 2
		if end > len(joinButtons) {
			end = len(joinButtons)
		}
		rows = append(rows, joinButtons[i:end])
	}
	if verifyButton {
		verifyLabel, _ := forceCfg["verify_text"].(string)
		if verifyLabel == "" {
			verifyLabel = defaultVerifyLabel
		}
		rows = append(rows, []gotgbot.InlineKeyboardButton{{
			Text:         verifyLabel,
			CallbackData: "forcejoin:check:" + payload,
		}})
	}
	return &gotgbot.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func GateOrPrompt(ctx context.Context, bot *gotgbot.Bot, msg *gotgbot.Message, payload string, settings *config.Settings, db *database.Database, verifyButton bool) (blocked, responded bool) {
	if msg == nil || msg.From == nil {
		return false, false
	}
	user := msg.From
	if services.IsOwner(user.Id, settings) {
		return false, false
	}

	return checkGate(ctx, bot, msg, payload, settings, db, verifyButton, readGate(ctx, db.DB), nil)
}

type gateSnapshot struct {
	force, animation bson.M
	channels         map[string]bson.M
	err              error
}

func readGate(ctx context.Context, db *mongo.Database) gateSnapshot {
	var gate gateSnapshot
	gate.force, gate.animation, gate.channels, gate.err = LoadGateSettings(ctx, db)
	return gate
}

// Start membership requests before waiting for Telegram to send the first frame.
// JoinStatus fans out one temporary check per chat and batches pending requests.
func verifyWithAnimation(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database, userID int64, msg *gotgbot.Message, channels []string, channelConfigs map[string]bson.M, animCfg bson.M, selectedMedia *ForceJoinMedia, directDeeplink bool) ([]string, *gotgbot.Message, *gateAnimState) {
	var anim *gateAnimState
	animEnabled, _ := animCfg["enabled"].(bool)
	animMode, _ := animCfg["mode"].(string)
	var missing []string
	var checks sync.WaitGroup
	if len(channels) > 0 {
		checks.Go(func() { missing = JoinStatus(ctx, bot, userID, channels, db, channelConfigs) })
	}
	var animPost *gotgbot.Message
	if msg != nil && animEnabled {
		if animMode == "message" {
			anim = startGateAnimation(bot, userID, msg, "", &gotgbot.InlineKeyboardMarkup{}, animCfg, false)
		} else if selectedMedia != nil {
			frames, _ := animCfg["frames"].([]string)
			if len(frames) == 0 {
				frames = DefaultAnimationFrames
			}
			first := AnimationFrameText(frames[0])
			var err error
			if selectedMedia.Type == "animation" {
				animPost, err = bot.SendAnimation(userID, gotgbot.InputFileByID(selectedMedia.FileID), &gotgbot.SendAnimationOpts{Caption: first, ParseMode: "HTML"})
			} else if selectedMedia.Type == "photo" {
				animPost, err = bot.SendPhoto(userID, gotgbot.InputFileByID(selectedMedia.FileID), &gotgbot.SendPhotoOpts{Caption: first, ParseMode: "HTML"})
			}
			if err == nil && animPost != nil {
				anim = startGateAnimation(bot, userID, animPost, "", &gotgbot.InlineKeyboardMarkup{}, animCfg, true)
			}
		}
	}

	checks.Wait()
	// Only a successful direct file link can stop mid-round. Plain /start,
	// missing subscriptions and Verify callbacks still wait for the first round.
	if anim != nil && animMode == "message" && (!directDeeplink || len(missing) > 0) {
		// A slow last edit can leave no timer gap before the next round.
		anim.stopAfterCycle.Store(true)
		<-anim.cycleCh
	}
	return missing, animPost, anim
}

func checkGate(ctx context.Context, bot *gotgbot.Bot, msg *gotgbot.Message, payload string, settings *config.Settings, db *database.Database, verifyButton bool, gate gateSnapshot, deliveryTasks *sync.WaitGroup) (blocked, responded bool) {
	user := msg.From
	cfg, animCfg, channelConfigs, gateErr := gate.force, gate.animation, gate.channels, gate.err
	if gateErr != nil {
		m, _ := bot.SendMessage(msg.Chat.Id, "Could not verify subscriptions. Please try again.", nil)
		return true, m != nil
	}
	channels, _ := EffectiveForceJoinChannels(ctx, db.DB, settings, cfg)
	if len(channels) == 0 {
		return false, false
	}
	selectedMedia := SelectForceJoinMedia(cfg)
	animEnabled, _ := animCfg["enabled"].(bool)
	animMode, _ := animCfg["mode"].(string)
	if animMode == "" {
		animMode = "poster"
	}

	missing, animPost, anim := verifyWithAnimation(ctx, bot, db.DB, user.Id, msg, channels, channelConfigs, animCfg, selectedMedia, payload != "")
	if len(missing) == 0 {
		frameID := anim.finish()
		if animPost != nil {
			frameID = animPost.MessageId
		}
		if deliveryTasks != nil {
			deleteGateFrame(deliveryTasks, bot, user.Id, frameID)
		} else {
			safeDeleteMessage(bot, user.Id, frameID)
		}
		return false, false
	}

	markup := buildForceJoinMarkup(ctx, db.DB, missing, channelConfigs, cfg, payload, verifyButton, "♻️ 𝐓ʀʏ 𝐀ɢᴀɪɴ")
	rawMsg, _ := cfg["message"].(string)
	if rawMsg == "" {
		rawMsg = defaultForceJoinPromptText
	}
	rawText := EnsureDefaultQuoteFormat(rawMsg, "force_join")
	me, _ := services.GetBotIdentity(bot)
	rendered := strings.ReplaceAll(RenderCommonVariables(rawText, user, me), "{remaining_count}", strconv.Itoa(len(missing)))

	sepAnimID := anim.finish()
	if animEnabled && animMode == "poster" && animPost != nil {
		return true, editForceJoinPost(bot, animPost, rendered, markup)
	}
	postID := replaceGateFrame(bot, user.Id, sepAnimID, cfg, selectedMedia, rendered, markup)
	return true, postID > 0
}

// Turn the final message-mode frame into the prompt. The frame is already
// tracked by /start, and a retry must keep its old prompt until this succeeds.
func replaceGateFrame(bot *gotgbot.Bot, userID, frameID int64, cfg bson.M, media *ForceJoinMedia, text string, markup *gotgbot.InlineKeyboardMarkup) int64 {
	ctx := services.CustomContent(context.Background())
	if frameID > 0 {
		err := editGateFrame(ctx, bot, userID, frameID, media, text, markup)
		if err == nil {
			return frameID
		}
		if c, ok := bot.BotClient.(*commandClient); ok && c.chat == userID {
			c.forgetGateFrame(frameID)
		}
		// Only a confirmed missing target is safe to replace with a fresh send.
		if !services.IsTelegramBadRequest(err) || !strings.Contains(strings.ToLower(err.Error()), "message to edit not found") {
			return 0
		}
	}
	if post := sendForceJoinPost(ctx, bot, userID, cfg, media, text, markup); post != nil {
		return post.MessageId
	}
	return 0
}

func editGateFrame(ctx context.Context, bot *gotgbot.Bot, chatID, id int64, media *ForceJoinMedia, text string, markup *gotgbot.InlineKeyboardMarkup) error {
	var keyboard gotgbot.InlineKeyboardMarkup
	if markup != nil {
		keyboard = *markup
	}
	if media != nil {
		file := gotgbot.InputFileByID(media.FileID)
		var input gotgbot.InputMedia
		switch media.Type {
		case "photo":
			input = gotgbot.InputMediaPhoto{Media: file, Caption: text, ParseMode: "HTML"}
		case "animation":
			input = gotgbot.InputMediaAnimation{Media: file, Caption: text, ParseMode: "HTML"}
		}
		if input != nil {
			_, _, err := bot.EditMessageMediaWithContext(ctx, input, &gotgbot.EditMessageMediaOpts{ChatId: chatID, MessageId: id, ReplyMarkup: keyboard})
			if err == nil || !services.IsTelegramBadRequest(err) || strings.Contains(strings.ToLower(err.Error()), "message to edit not found") {
				return err
			}
			// A rejected file or overlong caption can still use the same text frame.
		}
	}
	_, _, err := bot.EditMessageTextWithContext(ctx, &gotgbot.EditMessageTextOpts{Text: text, ChatId: chatID, MessageId: id, ParseMode: "HTML", LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true}, ReplyMarkup: keyboard})
	return err
}

func cleanupPreviousFileCollection(bot *gotgbot.Bot, store *fsm.MemoryStorage, chatID, userID int64) {
	if store == nil {
		return
	}
	cur := store.GetState(chatID, userID)
	if !strings.HasPrefix(cur, "FileStates:") {
		return
	}
	data := store.GetData(chatID, userID)
	store.Clear(chatID, userID)
	for _, pair := range [][2]string{{"prompt_chat_id", "prompt_message_id"}, {"panel_chat_id", "panel_message_id"}} {
		cid, ok1 := database.ToInt64(data[pair[0]])
		if !ok1 || cid == 0 {
			cid = chatID
		}
		mid, ok2 := database.ToInt64(data[pair[1]])
		if ok2 && mid > 0 {
			_, _ = bot.DeleteMessage(cid, mid, nil)
		}
	}
}

func DeliverPayload(ctx context.Context, bot *gotgbot.Bot, db *database.Database, settings *config.Settings, userID int64, payload string, record bson.M, requestKey string) (int, int, error) {
	me, err := services.GetBotIdentity(bot)
	if err != nil || me == nil {
		return 0, 1, err
	}
	link := fmt.Sprintf("https://t.me/%s?start=%s", me.Username, payload)
	if database.IsBatchRecord(record) {
		return services.DeliverBatch(ctx, bot, db.DB, settings, userID, record, link, requestKey)
	}
	return services.DeliverReference(ctx, bot, db.DB, settings, userID, record, link, requestKey)
}

const unavailableBatch = "<i>No files are available in this batch. The source messages may have been deleted or cannot be copied.</i>"

// HandleStartCommand processes /start with optional 22-char deeplink payloads.
func HandleStartCommand(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	user := msg.From
	bg := context.Background()
	repo := database.NewFileRepository(db.DB)
	if repo.IsBanned(user.Id) {
		return nil
	}
	// Register concurrently with settings, animation and membership checks.
	// Keep registration and the ban check mandatory before file access.
	var registration sync.WaitGroup
	var active bool
	registration.Go(func() {
		ok, err := repo.SaveUser(bg, user)
		active = err == nil && ok
	})
	defer registration.Wait()
	registered := func() bool {
		registration.Wait()
		return active && !repo.IsBanned(user.Id)
	}

	payload := ""
	if parts := strings.Fields(msg.Text); len(parts) > 1 {
		payload = strings.TrimSpace(parts[1])
	}

	if payload != "" {
		var record bson.M
		deliveryCtx := bg
		valid := len(payload) == 22 && database.IsAlphaNumASCII(payload)
		var text string
		if valid {
			owner := services.IsOwner(user.Id, settings)
			if owner {
				var err error
				deliveryCtx, text, err = services.PrepareOwnerDelivery(bg, db.DB)
				if err != nil {
					_, _ = b.SendMessage(user.Id, "File delivery is temporarily unavailable.", nil)
					return err
				}
			} else {
				gate := readGate(bg, db.DB)
				var deliveryTasks sync.WaitGroup
				defer deliveryTasks.Wait()
				if blocked, responded := checkGate(bg, b, msg, payload, settings, db, true, gate, &deliveryTasks); blocked {
					if !responded {
						return nil
					}
					cleanupPreviousFileCollection(b, store, msg.Chat.Id, user.Id)
					safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
					return nil
				}
				text, _ = gate.animation["file_animation_text"].(string)
			}
		}
		if !registered() {
			return nil
		}
		if valid {
			var cleanup func()
			deliveryCtx, cleanup = services.BeginDeliveryBlink(deliveryCtx, b, msg.Chat.Id, text)
			defer cleanup()
			var lookupErr error
			record, lookupErr = repo.GetFile(bg, payload[:7])
			if lookupErr != nil {
				_, _ = b.SendMessage(user.Id, "File lookup is temporarily unavailable.", nil)
				return lookupErr
			}
		}
		if record == nil {
			if _, err := b.SendMessage(msg.Chat.Id, "<i>This link is invalid or has expired.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"}); err != nil {
				return err
			}
			cleanupPreviousFileCollection(b, store, msg.Chat.Id, user.Id)
			safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
			return nil
		}
		requestKey := fmt.Sprintf("start:%d:%d", msg.Chat.Id, msg.MessageId)
		claimed, claimErr := services.ClaimDeliveryRequest(bg, db.DB, requestKey, user.Id, payload)
		if claimErr != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "Could not start delivery. Please try again.", nil)
			return claimErr
		}
		if !claimed {
			return nil
		}
		sent, failed, err := DeliverPayload(deliveryCtx, b, db, settings, msg.Chat.Id, payload, record, requestKey)
		if finishErr := services.FinishDeliveryRequest(bg, db.DB, requestKey, sent, failed, err); finishErr != nil {
			slog.Error("Delivery checkpoint failed", "err", finishErr)
		}
		if sent > 0 {
			cleanupPreviousFileCollection(b, store, msg.Chat.Id, user.Id)
			safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
		}
		if err != nil {
			if services.IsTelegramAPIError(err) {
				_, _ = b.SendMessage(msg.Chat.Id, "This file is currently unavailable. Please contact the bot owner.", nil)
			} else {
				_, _ = b.SendMessage(msg.Chat.Id, "<i>Delivery could not be confirmed. Check the received files before retrying.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
			}
			return nil
		}
		isBatch := database.IsBatchRecord(record)
		if isBatch && sent == 0 {
			_, _ = b.SendMessage(msg.Chat.Id, unavailableBatch, &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		} else if isBatch && failed > 0 {
			_, _ = b.SendMessage(msg.Chat.Id, fmt.Sprintf("Delivered %d files. %d could not be delivered.", sent, failed), nil)
		} else if !isBatch && sent == 0 {
			_, _ = b.SendMessage(msg.Chat.Id, "<i>This file is currently unavailable. The source message may have been deleted or become inaccessible.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		}
		return nil
	}

	if !registered() {
		return nil
	}
	if services.IsOwner(user.Id, settings) {
		_, err := b.SendMessage(user.Id, "Open /settings to manage the bot, or send /file, /batch or /anime to create links.", nil)
		return err
	}
	if blocked, responded := GateOrPrompt(bg, b, msg, "", settings, db, false); blocked {
		if !responded {
			return nil
		}
		cleanupPreviousFileCollection(b, store, msg.Chat.Id, user.Id)
		safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
		return nil
	}

	var cfg bson.M
	_ = db.DB.Collection("settings").FindOne(bg, bson.M{"key": "start_message"}).Decode(&cfg)
	if cfg == nil {
		cfg = bson.M{}
	}
	enabled := true
	if en, ok := cfg["enabled"].(bool); ok {
		enabled = en
	}
	if enabled {
		markup := BuildStartMarkup(cfg)
		rawStr, _ := cfg["text"].(string)
		if rawStr == "" {
			rawStr = defaultStartText
		}
		rawText := services.NormalizeTelegramText(EnsureDefaultQuoteFormat(rawStr, "start"))
		me, _ := services.GetBotIdentity(b)
		text := RenderCommonVariables(rawText, user, me)
		if fid, _ := cfg["poster_file_id"].(string); fid != "" {
			opts := &gotgbot.SendAnimationOpts{Caption: text, ParseMode: "HTML"}
			if markup != nil {
				opts.ReplyMarkup = markup
			}
			if _, err := b.SendAnimationWithContext(services.CustomContent(bg), msg.Chat.Id, gotgbot.InputFileByID(fid), opts); err != nil {
				return err
			}
		} else if pid, _ := cfg["poster_photo_id"].(string); pid != "" {
			opts := &gotgbot.SendPhotoOpts{Caption: text, ParseMode: "HTML"}
			if markup != nil {
				opts.ReplyMarkup = markup
			}
			if _, err := b.SendPhotoWithContext(services.CustomContent(bg), msg.Chat.Id, gotgbot.InputFileByID(pid), opts); err != nil {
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
			if _, err := b.SendMessageWithContext(services.CustomContent(bg), msg.Chat.Id, text, opts); err != nil {
				return err
			}
		}
	}
	cleanupPreviousFileCollection(b, store, msg.Chat.Id, user.Id)
	safeDeleteMessage(b, msg.Chat.Id, msg.MessageId)
	return nil
}

func HandleAfterDeleteRemove(b *gotgbot.Bot, ctx *ext.Context) error {
	q := ctx.CallbackQuery
	if q == nil {
		return nil
	}
	_, _ = q.Answer(b, nil)
	if q.Message != nil {
		if msg := MaybeInaccessibleToMessage(q.Message); msg != nil && hasCallback(msg, "afterdelete:remove") && (msg.Chat.Id < 0 || msg.Chat.Id == q.From.Id) {
			_, _ = b.DeleteMessage(msg.Chat.Id, msg.MessageId, nil)
		}
	}
	return nil
}

func HandleStartAbout(b *gotgbot.Bot, ctx *ext.Context, db *database.Database) error {
	q := ctx.CallbackQuery
	if q == nil {
		return nil
	}
	_, _ = q.Answer(b, nil)
	if q.Message == nil || services.IsBanned(q.From.Id) {
		return nil
	}
	msg := MaybeInaccessibleToMessage(q.Message)
	if msg == nil {
		return nil
	}
	var cfg bson.M
	_ = db.DB.Collection("settings").FindOne(context.Background(), bson.M{"key": "start_message"}).Decode(&cfg)
	enabled := true
	if v, ok := cfg["enabled"].(bool); ok {
		enabled = v
	}
	aboutEnabled := true
	if v, ok := cfg["about_enabled"].(bool); ok {
		aboutEnabled = v
	}
	if !enabled || !aboutEnabled {
		return nil
	}
	me, _ := services.GetBotIdentity(b)
	rendered := RenderCommonVariables(DefaultAbout, &q.From, me)
	editAboutPost(b, msg, rendered, aboutBackMarkup("start:about_back"))
	return nil
}

func HandleStartAboutBack(b *gotgbot.Bot, ctx *ext.Context, db *database.Database) error {
	q := ctx.CallbackQuery
	if q == nil {
		return nil
	}
	_, _ = q.Answer(b, nil)
	if q.Message == nil || services.IsBanned(q.From.Id) {
		return nil
	}
	msg := MaybeInaccessibleToMessage(q.Message)
	if msg == nil {
		return nil
	}
	var cfg bson.M
	_ = db.DB.Collection("settings").FindOne(context.Background(), bson.M{"key": "start_message"}).Decode(&cfg)
	enabled := true
	if v, ok := cfg["enabled"].(bool); ok {
		enabled = v
	}
	if !enabled {
		return nil
	}
	me, _ := services.GetBotIdentity(b)
	markup := BuildStartMarkup(cfg)
	raw, _ := cfg["text"].(string)
	if raw == "" {
		raw = defaultStartText
	}
	rendered := RenderCommonVariables(raw, &q.From, me)
	editAboutPost(b, msg, rendered, markup)
	return nil
}

func HandleChatJoinRequest(b *gotgbot.Bot, ctx *ext.Context, db *database.Database) error {
	ev := ctx.ChatJoinRequest
	if ev == nil {
		return nil
	}
	chatID := ev.Chat.Id
	userID := ev.From.Id
	requestedAt := time.Now().UTC()
	_, err := db.DB.Collection("pending_join_requests").UpdateOne(
		context.Background(),
		bson.M{"_id": chatID},
		mongo.Pipeline{
			{{Key: "$set", Value: bson.M{
				"users": bson.M{
					"$concatArrays": bson.A{
						bson.M{
							"$filter": bson.M{
								"input": bson.M{"$ifNull": bson.A{"$users", bson.A{}}},
								"as":    "entry",
								"cond":  bson.M{"$ne": bson.A{"$$entry.id", userID}},
							},
						},
						bson.A{bson.M{"id": userID, "t": requestedAt}},
					},
				},
			}}},
		},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func HandleChatMember(b *gotgbot.Bot, ctx *ext.Context, db *database.Database) error {
	ev := ctx.ChatMember
	if ev == nil {
		return nil
	}
	if ev.Chat.Type != "channel" && ev.Chat.Type != "group" && ev.Chat.Type != "supergroup" {
		return nil
	}
	oldMerged := ev.OldChatMember.MergeChatMember()
	newMerged := ev.NewChatMember.MergeChatMember()
	oldJoined := services.ChatMemberStatus{Status: oldMerged.Status, IsMember: oldMerged.IsMember}.IsJoined()
	newJoined := services.ChatMemberStatus{Status: newMerged.Status, IsMember: newMerged.IsMember}.IsJoined()
	if oldJoined || !newJoined {
		return nil
	}
	bg := context.Background()
	chatID := ev.Chat.Id
	_, _ = db.DB.Collection("pending_join_requests").UpdateOne(
		bg,
		bson.M{"_id": chatID},
		bson.M{"$pull": bson.M{"users": bson.M{"id": newMerged.User.Id}}},
	)
	_, _ = db.DB.Collection("pending_join_requests").DeleteOne(
		bg,
		bson.M{"_id": chatID, "users": bson.M{"$size": 0}},
	)
	return nil
}

func hasCallback(msg *gotgbot.Message, data string) bool {
	if msg == nil || msg.ReplyMarkup == nil {
		return false
	}
	for _, row := range msg.ReplyMarkup.InlineKeyboard {
		for _, button := range row {
			if button.CallbackData == data {
				return true
			}
		}
	}
	return false
}

func HandleForceJoinRepair(b *gotgbot.Bot, ctx *ext.Context, db *database.Database) error {
	q := ctx.CallbackQuery
	if q == nil {
		return nil
	}
	if q.Message == nil {
		_, _ = q.Answer(b, nil)
		return nil
	}
	msg := MaybeInaccessibleToMessage(q.Message)
	if msg == nil || msg.ReplyMarkup == nil {
		_, _ = q.Answer(b, nil)
		return nil
	}
	parts := strings.SplitN(q.Data, ":", 3)
	if len(parts) < 3 {
		_, _ = q.Answer(b, nil)
		return nil
	}
	channel := parts[2]
	if services.IsBanned(q.From.Id) || !hasCallback(msg, q.Data) {
		_, _ = q.Answer(b, nil)
		return nil
	}
	bg := context.Background()
	_, channels, saved, err := loadForceJoinSettings(bg, db.DB, db.Settings)
	if err != nil {
		return err
	}
	if !slices.Contains(channels, channel) {
		_, _ = q.Answer(b, nil)
		return nil
	}
	channelCfg := saved[channel]
	if channelCfg == nil {
		channelCfg = bson.M{}
	}
	if !EnsureForceJoinLink(bg, b, db.DB, channel, channelCfg) {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{
			Text:      "Could not prepare this channel link. Please try again.",
			ShowAlert: true,
		})
		return nil
	}

	target := ResolveForceJoinButtonTarget(bg, db.DB, channel, channelCfg, nil)
	if target != "" {
		var rows [][]gotgbot.InlineKeyboardButton
		for _, row := range msg.ReplyMarkup.InlineKeyboard {
			updatedRow := make([]gotgbot.InlineKeyboardButton, len(row))
			for i, btn := range row {
				if btn.CallbackData == q.Data {
					updatedRow[i] = gotgbot.InlineKeyboardButton{Text: btn.Text, Url: target}
				} else {
					updatedRow[i] = btn
				}
			}
			rows = append(rows, updatedRow)
		}
		_, _, _ = b.EditMessageReplyMarkup(&gotgbot.EditMessageReplyMarkupOpts{
			ChatId:      msg.Chat.Id,
			MessageId:   msg.MessageId,
			ReplyMarkup: gotgbot.InlineKeyboardMarkup{InlineKeyboard: rows},
		})
	}
	_, _ = q.Answer(b, nil)
	return nil
}

func HandleForceJoinCheck(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	return (*CommandPages)(nil).HandleForceJoinCheck(b, ctx, settings, db)
}

func (pages *CommandPages) HandleForceJoinCheck(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	q := ctx.CallbackQuery
	if q == nil {
		return nil
	}
	parts := strings.SplitN(q.Data, ":", 3)
	if len(parts) < 3 {
		_, _ = q.Answer(b, nil)
		return nil
	}
	if q.Message == nil || !hasCallback(MaybeInaccessibleToMessage(q.Message), q.Data) {
		_, _ = q.Answer(b, nil)
		return nil
	}
	payload := parts[2]
	key := gateKey{userID: q.From.Id, payload: payload}

	if !beginVerification(key) {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "ᴠᴇʀɪꜰʏɪɴɢ...", ShowAlert: false})
		return nil
	}
	defer endVerification(key)

	var sideTasks sync.WaitGroup
	defer sideTasks.Wait()
	sideTasks.Go(func() { _, _ = q.Answer(b, nil) })
	if services.IsBanned(q.From.Id) {
		return nil
	}

	bg := context.Background()
	userID := q.From.Id
	var oldPost *gotgbot.Message
	if q.Message != nil {
		oldPost = MaybeInaccessibleToMessage(q.Message)
	}

	forceCfg, animCfg, channelConfigs, gateErr := LoadGateSettings(bg, db.DB)
	if gateErr != nil {
		_, _ = b.SendMessage(userID, "Could not verify subscriptions. Please try again.", nil)
		return nil
	}
	channels, _ := EffectiveForceJoinChannels(bg, db.DB, settings, forceCfg)
	selectedMedia := SelectForceJoinMedia(forceCfg)
	forceSubEnabled := len(channels) > 0
	if curEn, exists := forceCfg["enabled"].(bool); !exists || curEn != forceSubEnabled {
		sideTasks.Go(func() {
			_, _ = db.DB.Collection("settings").UpdateOne(
				bg,
				bson.M{"key": "force_join"},
				bson.M{"$set": bson.M{"enabled": forceSubEnabled}},
				options.UpdateOne().SetUpsert(true),
			)
		})
	}

	animEnabled, _ := animCfg["enabled"].(bool)
	animMode, _ := animCfg["mode"].(string)
	if animMode == "" {
		animMode = "poster"
	}
	if services.IsOwner(userID, settings) {
		channels = nil
	}
	missing, animPost, anim := verifyWithAnimation(bg, b, db.DB, userID, oldPost, channels, channelConfigs, animCfg, selectedMedia, false)

	retireOld := func(next int64) {
		if oldPost != nil && oldPost.MessageId != next {
			pages.replaceGatePost(userID, oldPost.MessageId, next)
			safeDeleteMessage(b, userID, oldPost.MessageId)
		}
	}

	if len(missing) > 0 {
		markup := buildForceJoinMarkup(bg, db.DB, missing, channelConfigs, forceCfg, payload, true, "♻️ 𝐕ᴇʀɪғʏ 𝐀ɢᴀɪɴ")
		me, _ := services.GetBotIdentity(b)
		rawMsg, _ := forceCfg["message"].(string)
		if rawMsg == "" {
			rawMsg = defaultForceJoinVerifyText
		}
		rawText := EnsureDefaultQuoteFormat(rawMsg, "force_join")
		rendered := strings.ReplaceAll(RenderCommonVariables(services.NormalizeTelegramText(rawText), &q.From, me), "{remaining_count}", strconv.Itoa(len(missing)))

		sepAnimID := anim.finish()

		if animEnabled && animMode == "poster" && animPost != nil {
			if editForceJoinPost(b, animPost, rendered, markup) {
				retireOld(animPost.MessageId)
			}
			return nil
		}
		if next := replaceGateFrame(b, userID, sepAnimID, forceCfg, selectedMedia, rendered, markup); next > 0 {
			retireOld(next)
		}
		return nil
	}

	frameID := anim.finish()
	if animPost != nil && (oldPost == nil || animPost.MessageId != oldPost.MessageId) {
		frameID = animPost.MessageId
	}
	deleteGateFrame(&sideTasks, b, userID, frameID)

	repo := database.NewFileRepository(db.DB)
	var record bson.M
	deliveryCtx := bg
	if len(payload) == 22 && database.IsAlphaNumASCII(payload) {
		text, _ := animCfg["file_animation_text"].(string)
		var cleanup func()
		deliveryCtx, cleanup = services.BeginDeliveryBlink(bg, b, userID, text)
		defer cleanup()
		var lookupErr error
		record, lookupErr = repo.GetFile(bg, payload[:7])
		if lookupErr != nil {
			_, _ = b.SendMessage(userID, "File lookup is temporarily unavailable.", nil)
			return lookupErr
		}
	}
	if record == nil {
		retireOld(0)
		_, _ = b.SendMessage(userID, "<i>This link is invalid or has expired.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}

	anchor := q.Id
	if oldPost != nil {
		anchor = strconv.FormatInt(oldPost.MessageId, 10)
	}
	requestKey := fmt.Sprintf("forcejoin:%d:%s:%s", userID, anchor, payload)
	claimed, claimErr := services.ClaimDeliveryRequest(bg, db.DB, requestKey, userID, payload)
	if claimErr != nil {
		return claimErr
	}
	if !claimed {
		return nil
	}

	sent, failed, err := DeliverPayload(deliveryCtx, b, db, settings, userID, payload, record, requestKey)
	if finishErr := services.FinishDeliveryRequest(bg, db.DB, requestKey, sent, failed, err); finishErr != nil {
		slog.Error("Delivery checkpoint failed", "err", finishErr)
	}
	if sent > 0 {
		retireOld(0)
	}
	if err != nil {
		if services.IsTelegramAPIError(err) {
			_, _ = b.SendMessage(userID, "<i>File delivery failed. Contact the owner.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		} else {
			_, _ = b.SendMessage(userID, "<i>Delivery failed due to a temporary error.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		}
		return nil
	}
	isBatch := database.IsBatchRecord(record)
	if isBatch && sent == 0 {
		_, _ = b.SendMessage(userID, unavailableBatch, &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	} else if !isBatch && sent == 0 {
		_, _ = b.SendMessage(userID, "<i>This file is currently unavailable. The source message may have been deleted or become inaccessible.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	}
	if sent > 0 && failed > 0 {
		_, _ = b.SendMessage(userID, fmt.Sprintf("Delivered %d files. %d could not be delivered.", sent, failed), nil)
	}
	return nil
}
