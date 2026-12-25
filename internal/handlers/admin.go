package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func parsePositiveIDArg(text string) (int64, bool) {
	parts := strings.Fields(text)
	if len(parts) != 2 {
		return 0, false
	}
	for _, r := range parts[1] {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func HandleBanUser(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	uid, ok := parsePositiveIDArg(msg.Text)
	if !ok {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Usage: /ban <code>TELEGRAM_USER_ID</code></i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	var existingMod bson.M
	isModTarget := db.DB.Collection("moderators").FindOne(bg, bson.M{"user_id": uid}).Decode(&existingMod) == nil
	if services.IsOwner(uid, settings) || isModTarget {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Owners and moderators cannot be banned.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	changed, err := database.SetUserBanned(bg, db.DB, uid, true)
	if err != nil {
		return err
	}
	if !changed {
		_, _ = b.SendMessage(msg.Chat.Id, fmt.Sprintf("<i>User <code>%d</code> is already banned.</i>", uid), &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	_, _ = b.SendMessage(msg.Chat.Id, fmt.Sprintf("<i>✨ User <code>%d</code> has been banned.</i>", uid), &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	return nil
}

func HandleUnbanUser(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	uid, ok := parsePositiveIDArg(msg.Text)
	if !ok {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Usage: /unban <code>TELEGRAM_USER_ID</code></i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	changed, err := database.SetUserBanned(bg, db.DB, uid, false)
	if err != nil {
		return err
	}
	if !changed {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>That user is not currently banned.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	_, _ = b.SendMessage(msg.Chat.Id, fmt.Sprintf("<i>✨ User <code>%d</code> has been unbanned.</i>", uid), &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	return nil
}

func HandleAddMod(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil || !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	uid, ok := parsePositiveIDArg(msg.Text)
	if !ok {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Usage: /add_mod <code>TELEGRAM_USER_ID</code></i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	if services.IsOwner(uid, settings) {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>The owner is not stored as a moderator.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	if services.IsBanned(uid) {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Unban this user before adding them as a moderator.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	bg := context.Background()
	var existing bson.M
	if db.DB.Collection("moderators").FindOne(bg, bson.M{"user_id": uid}).Decode(&existing) == nil {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>This user is already a moderator.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	cnt, _ := db.DB.Collection("moderators").CountDocuments(bg, bson.M{})
	if cnt >= 3 {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>A maximum of 3 moderators is allowed.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	_, err := db.DB.Collection("moderators").InsertOne(bg, bson.M{
		"user_id":    uid,
		"first_name": fmt.Sprintf("User %d", uid),
	})
	if err != nil {
		return err
	}
	_ = services.SetUserCommands(b, uid)
	_, _ = b.SendMessage(msg.Chat.Id, fmt.Sprintf("<i>✨ User <code>%d</code> was successfully added as a moderator.</i>", uid), &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	return nil
}

func HandleDelMod(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil || !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	parts := strings.Fields(msg.Text)
	isDigits := len(parts) == 2 && len(parts[1]) > 0
	if isDigits {
		for _, r := range parts[1] {
			if r < '0' || r > '9' {
				isDigits = false
				break
			}
		}
	}
	if !isDigits {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Usage: /del_mod <code>TELEGRAM_USER_ID</code></i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	uid, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || uid < 0 {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Usage: /del_mod <code>TELEGRAM_USER_ID</code></i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	res, err := db.DB.Collection("moderators").DeleteOne(context.Background(), bson.M{"user_id": uid})
	if err != nil {
		return err
	}
	if res != nil && res.DeletedCount > 0 {
		if !services.IsOwner(uid, settings) {
			_ = services.SetUserCommands(b, uid)
		}
		_, _ = b.SendMessage(msg.Chat.Id, "<i>✨ Moderator removed.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	} else {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>That user is not a moderator.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	}
	return nil
}

func BuildStatsText(ctx context.Context, db *mongo.Database) string {
	total, banned, err := database.CountUserTotals(ctx, db)
	if err != nil {
		return "Statistics temporarily unavailable."
	}
	return fmt.Sprintf("⛦ Total Users: %d\n⛦ Banned Users: %d", total, banned)
}

func HandleStatsCommand(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	msg := ctx.EffectiveMessage
	if msg == nil || msg.From == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	if _, err := b.SendMessage(msg.Chat.Id, BuildStatsText(bg, db.DB), nil); err != nil {
		return err
	}
	_, _ = b.DeleteMessage(msg.Chat.Id, msg.MessageId, nil)
	return nil
}

func HandleStatsCallback(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	q := ctx.CallbackQuery
	if q == nil {
		return nil
	}
	bg := context.Background()
	if !services.IsOwner(q.From.Id, settings) {
		_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: "Not authorized.", ShowAlert: true})
		return nil
	}
	_, _ = q.Answer(b, &gotgbot.AnswerCallbackQueryOpts{Text: BuildStatsText(bg, db.DB), ShowAlert: true})
	return nil
}

func exportDatabaseCollections(b *gotgbot.Bot, msg *gotgbot.Message, settings *config.Settings, db *database.Database, filesOnly bool) error {
	if msg == nil || msg.From == nil || msg.Chat.Type != "private" || msg.Chat.Id != msg.From.Id || !services.IsOwner(msg.From.Id, settings) {
		return nil
	}
	const maxBytes = 25_000_000
	bg := context.Background()
	exportedAt := time.Now().UTC().Format(time.RFC3339Nano)

	type exportPart struct {
		filename string
		path     string
		docCount int
	}
	dir, err := os.MkdirTemp("", "file-bot-export-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	var parts []exportPart
	documentCount := 0

	startPart := func(partNum int) *bytes.Buffer {
		prefix, _ := json.Marshal(map[string]any{
			"database":    db.DB.Name(),
			"exported_at": exportedAt,
			"part":        partNum,
		})
		buf := bytes.NewBuffer(nil)
		buf.Write(prefix[:len(prefix)-1])
		buf.WriteString(`, "collections": {`)
		return buf
	}

	availNames, err := db.DB.ListCollectionNames(bg, bson.M{})
	if err != nil {
		_, _ = b.SendMessage(msg.Chat.Id, "<i>Database export failed. Please check the bot logs and try again.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
		return nil
	}
	var collectionNames []string
	if filesOnly {
		for _, n := range availNames {
			if n == "files" {
				collectionNames = []string{"files"}
				break
			}
		}
	} else {
		collectionNames = append([]string(nil), availNames...)
		sort.Strings(collectionNames)
	}

	output := startPart(1)
	partNumber := 1
	partDocuments := 0
	openCollection := ""
	firstCollection := true
	firstDocument := true

	finishCollection := func() {
		if openCollection != "" {
			output.WriteByte(']')
			openCollection = ""
			firstDocument = true
		}
	}
	savePart := func() error {
		output.WriteString("}}")
		path := fmt.Sprintf("%s/part-%d", dir, partNumber)
		if err := os.WriteFile(path, output.Bytes(), 0600); err != nil {
			return err
		}
		parts = append(parts, exportPart{
			filename: fmt.Sprintf("database_export_part_%d.txt", partNumber),
			path:     path,
			docCount: partDocuments,
		})
		partNumber++
		output = startPart(partNumber)
		partDocuments = 0
		firstCollection = true
		return nil
	}

	for _, collName := range collectionNames {
		cur, err := db.DB.Collection(collName).Find(bg, bson.M{})
		if err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "<i>Database export failed. Please check the bot logs and try again.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
			return nil
		}
		for cur.Next(bg) {
			var rec bson.D
			if err := cur.Decode(&rec); err != nil {
				cur.Close(bg)
				_, _ = b.SendMessage(msg.Chat.Id, "<i>Database export failed. Please check the bot logs and try again.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
				return nil
			}
			if collName == "settings" {
				for i := range rec {
					if rec[i].Key == "token" {
						rec[i].Value = "[redacted]"
					}
				}
			}
			encoded, err := bson.MarshalExtJSON(rec, false, false)
			if err != nil {
				cur.Close(bg)
				_, _ = b.SendMessage(msg.Chat.Id, "<i>Database export failed. Please check the bot logs and try again.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
				return nil
			}
			if len(encoded)+512 > maxBytes {
				cur.Close(bg)
				_, _ = b.SendMessage(msg.Chat.Id, "A single document exceeds 25 MB and cannot be exported as a valid JSON TXT part within the 25 MB limit. The export was not sent.", nil)
				return nil
			}

			if openCollection != collName {
				finishCollection()
				nameJSON, _ := json.Marshal(collName)
				if !firstCollection {
					output.WriteByte(',')
				}
				output.WriteString("\n    ")
				output.Write(nameJSON)
				output.WriteString(": [")
				firstCollection = false
				openCollection = collName
				firstDocument = true
			}

			indented := bytes.ReplaceAll(encoded, []byte("\n"), []byte("\n      "))
			var docBytes []byte
			if !firstDocument {
				docBytes = append(docBytes, ',')
			}
			docBytes = append(docBytes, []byte("\n      ")...)
			docBytes = append(docBytes, indented...)

			if output.Len()+len(docBytes)+32 > maxBytes {
				finishCollection()
				if err := savePart(); err != nil {
					cur.Close(bg)
					return err
				}
				nameJSON, _ := json.Marshal(collName)
				output.WriteString("\n    ")
				output.Write(nameJSON)
				output.WriteString(": [")
				firstCollection = false
				openCollection = collName
				firstDocument = true
				docBytes = append([]byte("\n      "), indented...)
			}

			output.Write(docBytes)
			firstDocument = false
			partDocuments++
			documentCount++
		}
		if err := cur.Err(); err != nil {
			cur.Close(bg)
			_, _ = b.SendMessage(msg.Chat.Id, "Export interrupted. No incomplete export was sent.", nil)
			return err
		}
		cur.Close(bg)
		finishCollection()
	}

	if len(parts) == 0 || partDocuments > 0 || len(collectionNames) > 0 {
		if err := savePart(); err != nil {
			return err
		}
	}

	totalParts := len(parts)
	for i, part := range parts {
		caption := fmt.Sprintf("MongoDB export — Part %d/%d\nDocuments in this part: %d", i+1, totalParts, part.docCount)
		file, err := os.Open(part.path)
		if err != nil {
			return err
		}
		_, err = b.SendDocument(msg.Chat.Id, gotgbot.InputFileByReader(part.filename, file), &gotgbot.SendDocumentOpts{
			Caption: caption,
		})
		file.Close()
		if err != nil {
			_, _ = b.SendMessage(msg.Chat.Id, "<i>Database export failed. Please check the bot logs and try again.</i>", &gotgbot.SendMessageOpts{ParseMode: "HTML"})
			return nil
		}
	}
	_, _ = b.SendMessage(msg.Chat.Id, fmt.Sprintf("<i>✨ Database export completed.\nCollections: %d | Documents: %d | Files: %d</i>", len(collectionNames), documentCount, totalParts), &gotgbot.SendMessageOpts{ParseMode: "HTML"})
	return nil
}

func HandleExportDatabase(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	return exportDatabaseCollections(b, ctx.EffectiveMessage, settings, db, false)
}

func HandleExportFiles(b *gotgbot.Bot, ctx *ext.Context, settings *config.Settings, db *database.Database) error {
	return exportDatabaseCollections(b, ctx.EffectiveMessage, settings, db, true)
}
