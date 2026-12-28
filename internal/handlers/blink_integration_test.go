//go:build integration

package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Each side waits for the other request to arrive, never for its response.
func TestLocalBlinkDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, media                               string
		owner, on, missing, blocked, retry, gated bool
		single, poster, disabled                  bool
	}{
		{name: "direct-photo", media: "photo", gated: true, blocked: true, on: true},
		{name: "direct-gif", media: "animation", gated: true, blocked: true, on: true},
		{name: "retry-photo", media: "photo", gated: true, blocked: true, on: true, retry: true},
		{name: "retry-gif", media: "animation", gated: true, blocked: true, on: true, retry: true},
		{name: "plain-start", media: "photo", gated: true, blocked: true, on: true},
		{name: "A2", gated: true, disabled: true, on: true},
		{name: "A9", gated: true, poster: true, blocked: true, on: true},
		{name: "B1", gated: true, disabled: true, on: true, retry: true},
		{name: "B2", gated: true, disabled: true, blocked: true, on: true, retry: true},
		{name: "B4", gated: true, single: true, blocked: true, on: true, retry: true},
		{name: "B8", gated: true, poster: true, blocked: true, on: true, retry: true},
		{name: "A3", gated: true, blocked: true, disabled: true, on: true},
		{name: "A4", gated: true, single: true, on: true},
		{name: "A5", gated: true, single: true, blocked: true, on: true},
		{name: "A8", gated: true, poster: true, on: true},
		{name: "B3", gated: true, single: true, on: true, retry: true},
		{name: "B7", gated: true, poster: true, on: true, retry: true},
		{name: "B7-off", gated: true, poster: true, retry: true},
		{name: "public", on: true},
		{name: "owner", owner: true, on: true},
		{name: "off"},
		{name: "missing", on: true, missing: true},
		{name: "blocked", on: true, gated: true, blocked: true},
		{name: "blocked-off", blocked: true, gated: true},
		{name: "membership-error", blocked: true, gated: true, on: true},
		{name: "joined", on: true, gated: true},
		{name: "joined-off", gated: true},
		{name: "retry", on: true, gated: true, retry: true},
		{name: "retry-blocked", on: true, gated: true, retry: true, blocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blocked, retry := tc.blocked, tc.retry
			noDelivery := blocked || tc.missing
			animated := tc.gated && !tc.disabled
			requireRound := animated && !tc.single && !tc.poster && (blocked || retry)
			frameDelete := make(chan struct{})
			participants := int32(4)
			if tc.disabled || tc.name == "plain-start" {
				participants = 3
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			lookup, send, remove, copyStarted := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			wait := func(ch chan struct{}, what string) {
				select {
				case <-ch:
				case <-time.After(3 * time.Second):
					t.Errorf("no overlap with %s", what)
				}
			}
			// Hold the first frame, both membership requests and user save (or
			// callback acknowledgement) until all four have started.
			var started, members, edits, cleaned, prompts atomic.Int32
			allStarted := make(chan struct{})
			arrive := func() {
				if started.Add(1) == participants {
					close(allStarted)
				}
				wait(allStarted, "parallel verification")
			}
			checkAccess := func() {
				if tc.gated && (blocked || members.Load() != 2 || (requireRound && edits.Load() == 0)) {
					t.Error("premature blink or file lookup")
				}
			}
			var reads, settings, sends, deletes, copies, notices atomic.Int32
			monitor := &event.CommandMonitor{Started: func(_ context.Context, e *event.CommandStartedEvent) {
				if e.CommandName != "find" && e.CommandName != "update" {
					return
				}
				switch e.Command.Lookup(e.CommandName).StringValue() {
				case "users":
					if e.CommandName != "update" || !e.Command.Lookup("updates", "0", "upsert").Boolean() {
						t.Error("expected indexed registration upsert")
					}
					if tc.gated && tc.name != "plain-start" {
						arrive()
					}
				case "files":
					if e.CommandName != "find" {
						return
					}
					checkAccess()
					if reads.Add(1) == 1 {
						close(lookup)
						if animated {
							wait(frameDelete, "frame delete")
						}
						if tc.on {
							wait(send, "send")
						}
					}
				case "settings":
					if e.CommandName != "find" {
						return
					}
					settings.Add(1)
				}
			}}
			client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27099/?replicaSet=local").SetMonitor(monitor))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Disconnect(context.Background())
			source := int64(-1234)
			cfg := &config.Settings{SourceChannelID: &source}
			if tc.gated {
				cfg.ForceJoinChannels = []string{"@FixtureChannel", "@OtherChannel"}
			}
			if tc.owner {
				cfg.OwnerIDs = []int64{15}
			}
			db := &database.Database{Client: client, DB: client.Database("fixture_" + bson.NewObjectID().Hex()), Settings: cfg}
			defer db.DB.Drop(context.Background())
			if !tc.missing {
				if _, err := db.DB.Collection("files").InsertOne(ctx, bson.M{"key": "AbC1234", "id": "81,82"}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.on || tc.gated {
				anim := bson.M{"mode": "disabled"}
				if tc.on {
					anim["file_animation_text"] = "BLINK"
				}
				if animated {
					anim["mode"] = "message"
					anim["frames"] = bson.A{"FIRST", "LAST"}
					anim["speed"] = 0.2
					if tc.single {
						anim["frames"] = bson.A{"FIRST"}
					}
					if tc.poster {
						anim["mode"] = "poster"
						if err := PatchSetting(ctx, db.DB, "force_join", bson.M{"poster_photo_id": "photo"}, nil); err != nil {
							t.Fatal(err)
						}
					}
				}
				if err := PatchSetting(ctx, db.DB, "animation", anim, nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := PatchSetting(ctx, db.DB, "auto_delete", bson.M{"enabled": true, "minutes": 5}, nil); err != nil {
				t.Fatal(err)
			}
			if blocked {
				for _, ch := range cfg.ForceJoinChannels {
					if _, err := db.DB.Collection("force_join_links").InsertOne(ctx, bson.M{"channel": ch, "invite_link": "https://t.me/" + strings.TrimPrefix(ch, "@")}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.media != "" {
				if err := PatchSetting(ctx, db.DB, "force_join", bson.M{"media_items": bson.A{bson.M{"type": tc.media, "file_id": "fixture"}}}, nil); err != nil {
					t.Fatal(err)
				}
			}
			settings.Store(0)
			var batches, oldDeletes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				id := 100
				switch path.Base(r.URL.Path) {
				case "deleteMessages":
					batches.Add(1)
					ids := r.FormValue("message_ids")
					if tc.name == "A3" {
						if prompts.Load() != 1 || ids != "[7,6]" {
							t.Errorf("A3 expected command + old post after replacement, got %s", ids)
						}
					} else if ids != "[7]" {
						t.Errorf("unexpected cleanup %s", ids)
					}
					io.WriteString(w, `{"ok":true,"result":true}`)
					return
				case "sendPhoto":
					arrive()
					io.WriteString(w, `{"ok":true,"result":{"message_id":8,"chat":{"id":15,"type":"private"},"photo":[{"file_id":"photo"}]}}`)
					return
				case "editMessageCaption":
					if strings.Contains(r.FormValue("reply_markup"), "forcejoin:check:") {
						prompts.Add(1)
					}
					io.WriteString(w, `{"ok":true,"result":true}`)
					return
				case "editMessageMedia", "editMessageText":
					if strings.Contains(r.FormValue("reply_markup"), "forcejoin:check:") || tc.name == "plain-start" && path.Base(r.URL.Path) == "editMessageMedia" {
						if !blocked || r.FormValue("message_id") != "8" || (requireRound && edits.Load() < 1) || !strings.Contains(r.FormValue("reply_markup"), "url") {
							t.Error("incorrect frame, missing join buttons or early conversion")
						}
						if tc.media != "" {
							var m struct {
								Type, Media, Caption string
								ParseMode            string `json:"parse_mode"`
							}
							if err := json.Unmarshal([]byte(r.FormValue("media")), &m); err != nil || m.Type != tc.media || m.Media != "fixture" || m.Caption == "" || m.ParseMode != "HTML" {
								t.Errorf("wrong media %s: %v", r.FormValue("media"), err)
							}
						} else if r.FormValue("text") == "" || r.FormValue("parse_mode") != "HTML" {
							t.Error("missing text prompt")
						}
						prompts.Add(1)
						io.WriteString(w, `{"ok":true,"result":{"message_id":8,"chat":{"id":15,"type":"private"}}}`)
						return
					}

					if !strings.Contains(r.FormValue("text"), "LAST") && !strings.Contains(r.FormValue("text"), "FIRST") {
						t.Error("unexpected frame")
					}
					edits.Add(1)
					io.WriteString(w, `{"ok":true,"result":true}`)
					return
				case "answerCallbackQuery":
					arrive()
					io.WriteString(w, `{"ok":true,"result":true}`)
					return
				case "getChat":
					io.WriteString(w, `{"ok":true,"result":{"id":-1234,"type":"channel","username":"FixtureChannel"}}`)
					return
				case "getChatMember":
					arrive()
					members.Add(1)
					if tc.name == "membership-error" && r.FormValue("chat_id") == "@OtherChannel" {
						w.WriteHeader(http.StatusBadRequest)
						io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`)
						return
					}
					status := "member"
					if blocked && tc.name != "membership-error" && (tc.media != "" || r.FormValue("chat_id") == "@OtherChannel") {
						status = "left"
					}
					fmt.Fprintf(w, `{"ok":true,"result":{"status":%q,"user":{"id":15,"first_name":"test"}}}`, status)
					return
				case "sendMessage":
					if strings.Contains(r.FormValue("text"), "FIRST") {
						arrive()
						id = 8
					} else if strings.Contains(r.FormValue("text"), "BLINK") {
						checkAccess()
						if sends.Add(1) == 1 {
							close(send)
						}
						wait(lookup, "lookup")
						id = 9
					} else if blocked {
						if (requireRound && edits.Load() < 1) || !strings.Contains(r.FormValue("reply_markup"), "forcejoin:check:") {
							t.Error("missing verification panel or minimum round")
						}
						prompts.Add(1)
						if animated {
							t.Error("sent a separate post instead of editing frame")
						}
					} else if !noDelivery {
						notices.Add(1)
						if copies.Load() != 2 {
							t.Error("notice before final copy")
						}
					}
				case "deleteMessage":
					if retry && r.FormValue("message_id") == "7" {
						oldDeletes.Add(1)
						if (blocked && prompts.Load() != 1) || (!blocked && notices.Load() != 1) {
							t.Error("deleted old prompt before replacement or delivery")
						}
					}
					if r.FormValue("message_id") == "8" {
						if cleaned.Add(1) == 1 {
							close(frameDelete)
						}
						if blocked {
							t.Error("deleted converted prompt")
						} else {
							wait(lookup, "file lookup")
							if tc.on {
								wait(send, "blink")
							}
						}
					}
					if r.FormValue("message_id") == "9" {
						if deletes.Add(1) == 1 {
							close(remove)
						}
						if !noDelivery {
							wait(copyStarted, "copy")
						}
					}
					io.WriteString(w, `{"ok":true,"result":true}`)
					return
				case "copyMessage":
					n := copies.Add(1)
					if n == 1 {
						close(copyStarted)
						if tc.on {
							wait(remove, "delete")
						}
					}
					id += int(n)
				default:
					t.Error("unexpected request", r.URL.Path)
				}
				fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d,"chat":{"id":15,"type":"private"}}}`, id)
			}))
			defer srv.Close()
			cl := services.NewNoPreviewBotClient()
			cl.DefaultRequestOpts = &gotgbot.RequestOpts{APIURL: srv.URL}
			bot := &gotgbot.Bot{User: gotgbot.User{Id: 1, Username: "FixtureBot"}, Token: "1:TEST", BotClient: cl}
			msg := &gotgbot.Message{From: &gotgbot.User{Id: 15}, Chat: gotgbot.Chat{Id: 15, Type: "private"}, MessageId: 7, Text: "/start AbC1234abcdefghijklmno"}
			if tc.name == "plain-start" {
				msg.Text = "/start"
			}
			var pages CommandPages
			key := fsm.Key{ChatID: 15, UserID: 15}
			if tc.name == "A3" {
				pages.pages = map[fsm.Key][]int64{key: {6}}
			}
			if retry {
				pages.pages = map[fsm.Key][]int64{key: {7}}
				data := "forcejoin:check:AbC1234abcdefghijklmno"
				msg.ReplyMarkup = &gotgbot.InlineKeyboardMarkup{InlineKeyboard: [][]gotgbot.InlineKeyboardButton{{{Text: "Retry", CallbackData: data}}}}
				q := &gotgbot.CallbackQuery{Id: "test", From: *msg.From, Data: data, Message: msg}
				if err := pages.HandleForceJoinCheck(bot, &ext.Context{Update: &gotgbot.Update{CallbackQuery: q}}, cfg, db); err != nil {
					t.Fatal(err)
				}
				if oldDeletes.Load() != 1 {
					t.Errorf("old post deletes=%d", oldDeletes.Load())
				}
				tracked := pages.pages[key]
				wantPost := int64(100)
				if animated {
					wantPost = 8
				}
				if (blocked && (len(tracked) != 1 || tracked[0] != wantPost)) || (!blocked && len(tracked) > 0) {
					t.Errorf("stale page %v", tracked)
				}
			} else {
				store := fsm.NewMemoryStorage()
				local, finish := pages.Begin(bot, msg, store, "start")
				err := HandleStartCommand(local, &ext.Context{EffectiveMessage: msg}, cfg, db, store)
				finish()
				if blocked && animated && fmt.Sprint(pages.pages[key]) != "[8]" {
					t.Errorf("wrong tracked post %v", pages.pages[key])
				}
				if err != nil {
					t.Fatal(err)
				}
				if batches.Load() != 1 {
					t.Errorf("cleanup batches %d", batches.Load())
				}
			}
			wantBlink, wantSettings, wantCopies, wantNotices := int32(0), int32(2), int32(2), int32(1)
			if tc.on {
				wantBlink = 1
			}
			if tc.owner {
				wantSettings = 1
			}
			if noDelivery {
				wantSettings, wantCopies, wantNotices = 1, 0, 0
			}
			wantReads := int32(1)
			if blocked {
				wantReads, wantBlink = 0, 0
				if prompts.Load() != 1 {
					t.Error("missing force sub prompt")
				}
			}
			wantCleanup := int32(0)
			if animated && !blocked {
				wantCleanup = 1
			}
			if tc.gated && ((requireRound && edits.Load() < 1) || cleaned.Load() != wantCleanup || members.Load() != 2 || started.Load() != participants) {
				t.Errorf("edits=%d cleanup=%d members=%d started=%d", edits.Load(), cleaned.Load(), members.Load(), started.Load())
			}
			if reads.Load() != wantReads || settings.Load() != wantSettings || sends.Load() != wantBlink || deletes.Load() != wantBlink || copies.Load() != wantCopies || notices.Load() != wantNotices {
				t.Fatalf("lookups=%d settings=%d sends=%d deletes=%d copies=%d notices=%d", reads.Load(), settings.Load(), sends.Load(), deletes.Load(), copies.Load(), notices.Load())
			}
		})
	}
}
