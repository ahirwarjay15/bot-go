//go:build integration

package handlers

import (
	"context"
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
		name                                      string
		owner, on, missing, blocked, retry, gated bool
	}{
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
				if started.Add(1) == 4 {
					close(allStarted)
				}
				wait(allStarted, "parallel verification")
			}
			checkAccess := func() {
				if tc.gated && (blocked || members.Load() != 2 || cleaned.Load() != 1) {
					t.Error("premature blink or file lookup")
				}
			}
			var reads, settings, sends, deletes, copies, notices atomic.Int32
			monitor := &event.CommandMonitor{Started: func(_ context.Context, e *event.CommandStartedEvent) {
				if e.CommandName != "find" {
					return
				}
				switch e.Command.Lookup("find").StringValue() {
				case "users":
					if tc.gated {
						arrive()
					}
				case "files":
					checkAccess()
					if reads.Add(1) == 1 {
						close(lookup)
						if tc.on {
							wait(send, "send")
						}
					}
				case "settings":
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
				if tc.gated {
					anim["mode"] = "message"
					anim["frames"] = bson.A{"FIRST", "LAST"}
					anim["speed"] = 0.2
				}
				if err := PatchSetting(ctx, db.DB, "animation", anim, nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := PatchSetting(ctx, db.DB, "auto_delete", bson.M{"enabled": true, "minutes": 5}, nil); err != nil {
				t.Fatal(err)
			}
			settings.Store(0)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				id := 100
				switch path.Base(r.URL.Path) {
				case "editMessageText":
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
					if blocked && tc.name != "membership-error" && r.FormValue("chat_id") == "@OtherChannel" {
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
						if edits.Load() < 1 || !strings.Contains(r.FormValue("reply_markup"), "forcejoin:check:") {
							t.Error("missing verification panel or minimum round")
						}
						prompts.Add(1)
					} else if !noDelivery {
						notices.Add(1)
						if copies.Load() != 2 {
							t.Error("notice before final copy")
						}
					}
				case "deleteMessage":
					if r.FormValue("message_id") == "8" {
						cleaned.Add(1)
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
			if retry {
				data := "forcejoin:check:AbC1234abcdefghijklmno"
				msg.ReplyMarkup = &gotgbot.InlineKeyboardMarkup{InlineKeyboard: [][]gotgbot.InlineKeyboardButton{{{Text: "Retry", CallbackData: data}}}}
				q := &gotgbot.CallbackQuery{Id: "test", From: *msg.From, Data: data, Message: msg}
				if err := HandleForceJoinCheck(bot, &ext.Context{Update: &gotgbot.Update{CallbackQuery: q}}, cfg, db); err != nil {
					t.Fatal(err)
				}
			} else if err := HandleStartCommand(bot, &ext.Context{EffectiveMessage: msg}, cfg, db, fsm.NewMemoryStorage()); err != nil {
				t.Fatal(err)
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
			if tc.gated && (edits.Load() < 1 || cleaned.Load() != 1 || members.Load() != 2 || started.Load() != 4) {
				t.Errorf("edits=%d cleanup=%d members=%d started=%d", edits.Load(), cleaned.Load(), members.Load(), started.Load())
			}
			if reads.Load() != wantReads || settings.Load() != wantSettings || sends.Load() != wantBlink || deletes.Load() != wantBlink || copies.Load() != wantCopies || notices.Load() != wantNotices {
				t.Fatalf("lookups=%d settings=%d sends=%d deletes=%d copies=%d notices=%d", reads.Load(), settings.Load(), sends.Load(), deletes.Load(), copies.Load(), notices.Load())
			}
		})
	}
}
