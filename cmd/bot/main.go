package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/PaulSonOfLars/gotgbot/v2/ext/handlers"
	"github.com/PaulSonOfLars/gotgbot/v2/ext/handlers/filters/callbackquery"
	"github.com/PaulSonOfLars/gotgbot/v2/ext/handlers/filters/message"
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/ahirwarjay15/bot-go/internal/fsm"
	bothandlers "github.com/ahirwarjay15/bot-go/internal/handlers"
	"github.com/ahirwarjay15/bot-go/internal/services"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var (
	handoffUntil      atomic.Int64
	serviceReady      atomic.Bool
	databaseReady     atomic.Bool
	pollingReady      atomic.Bool
	pollFailed        atomic.Bool
	recoveringWorkers atomic.Int32
)

func parseLogLevel(raw string) slog.Level {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "DEBUG":
		return slog.LevelDebug
	case "WARN", "WARNING":
		return slog.LevelWarn
	case "ERROR":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// Render retires the old poller only after the replacement passes health
// checks. Allow time for draining, termination and expiry of a stale lease.
func beginRenderHandoff() {
	if os.Getenv("RENDER_SERVICE_ID") == "" || !databaseReady.Load() {
		return
	}
	if handoffUntil.CompareAndSwap(0, time.Now().Add(4*time.Minute).UnixNano()) {
		slog.Info("Render standby: waiting for previous poller to release lease")
	}
}

func newHealthHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		code, status := http.StatusServiceUnavailable, "starting"
		if !pollFailed.Load() && recoveringWorkers.Load() == 0 {
			switch {
			case serviceReady.Load():
				code, status = http.StatusOK, "ok"
			case (r.URL.Path == "/" || r.URL.Path == "/health") && databaseReady.Load() && time.Now().UnixNano() < handoffUntil.Load():
				code, status = http.StatusOK, "standby"
			}
		}
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": status, "service": "Telegram File Bot"})
	}
}

func startHealthServer() *http.Server {
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "10000"
	}
	mux := http.NewServeMux()
	healthHandler := newHealthHandler()
	mux.HandleFunc("/", healthHandler)
	mux.HandleFunc("/health", healthHandler)
	mux.HandleFunc("/ready", healthHandler)

	srv := &http.Server{
		Addr:              "0.0.0.0:" + port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		slog.Info("Health endpoint started", "port", port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("Health server exited", "err", err)
		}
	}()
	return srv
}

func retryDatabaseConnect(ctx context.Context, connect func(context.Context) error, initialDelay, maxDelay time.Duration) error {
	delay := initialDelay
	for {
		if err := connect(ctx); err == nil {
			return nil
		} else {
			if errors.Is(err, database.ErrLegacyStorage) {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.Error("MongoDB unavailable; retrying", "delay", delay, "err", err)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		delay *= 2
		if delay > maxDelay {
			delay = maxDelay
		}
	}
}

func connectDatabaseWithRetry(ctx context.Context, db *database.Database, initialDelay, maxDelay time.Duration) error {
	return retryDatabaseConnect(ctx, db.Connect, initialDelay, maxDelay)
}

func runWorkerSafely(ctx context.Context, worker func(context.Context) error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("background worker panic: %v", recovered)
		}
	}()
	return worker(ctx)
}

func superviseWorker(ctx context.Context, name string, restartDelay time.Duration, worker func(context.Context) error) {
	for {
		started := time.Now()
		err := runWorkerSafely(ctx, worker)
		if time.Since(started) > time.Minute {
			restartDelay = 5 * time.Second
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Error("Background worker crashed; restarting", "worker", name, "restart_delay", restartDelay, "err", err)
		} else {
			slog.Error("Background worker exited unexpectedly; restarting", "worker", name, "restart_delay", restartDelay)
		}
		recoveringWorkers.Add(1)
		timer := time.NewTimer(restartDelay)
		restartDelay = min(5*time.Minute, restartDelay*2)
		select {
		case <-ctx.Done():
			recoveringWorkers.Add(-1)
			timer.Stop()
			return
		case <-timer.C:
		}
		recoveringWorkers.Add(-1)
	}
}

// Before 04:00 the most recent cleanup was yesterday. Include every
// earlier exhausted task so missed runs cannot strand it indefinitely.
func retryCutoff(now time.Time) time.Time {
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if now.Hour() < 4 {
		day = day.AddDate(0, 0, -1)
	}
	return day.UTC()
}

func runDailyDatabaseCleanupWorker(ctx context.Context, db *mongo.Database, bot *gotgbot.Bot) error {
	tz, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		tz = time.FixedZone("IST", 5*3600+30*60)
	}
	if _, err := services.RetryExhaustedAutoDeleteTasks(ctx, db, bot, retryCutoff(time.Now().In(tz))); err != nil {
		return err
	}
	for {
		nowLocal := time.Now().In(tz)
		nextRun := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 4, 0, 0, 0, tz)
		if !nextRun.After(nowLocal) {
			nextRun = nextRun.Add(24 * time.Hour)
		}
		wait := time.Until(nextRun)
		if wait < time.Second {
			wait = time.Second
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}

		retried, retryErr := services.RetryExhaustedAutoDeleteTasks(ctx, db, bot, retryCutoff(time.Now().In(tz)))
		cutoff := time.Now().UTC().Add(-24 * time.Hour)
		transients, tErr := database.CleanupCompletedTransients(ctx, db)
		draftRes, dErr := db.Collection("broadcast_drafts").DeleteMany(ctx, bson.M{
			"status":     "draft",
			"created_at": bson.M{"$lte": cutoff},
		})
		expiredReqs, eErr := bothandlers.CleanupExpiredPendingJoinRequests(ctx, db)
		if retryErr != nil || tErr != nil || dErr != nil || eErr != nil {
			slog.Error("Daily database retention cleanup failed; will retry next day at 04:00",
				"auto_delete_retry_err", retryErr, "transients_err", tErr, "drafts_err", dErr, "requests_err", eErr)
			continue
		}
		var deletedDrafts int64
		if draftRes != nil {
			deletedDrafts = draftRes.DeletedCount
		}
		slog.Info("04:00 daily cleanup finished",
			"auto_delete_final_retries", retried,
			"transients", transients,
			"old_drafts", deletedDrafts,
			"expired_join_requests", expiredReqs,
		)
	}
}

func isAnimeChat(b *gotgbot.Bot, ctx *ext.Context) bool {
	if ctx.EffectiveChat != nil && bothandlers.IsAnimeLinksChannel(b.Id, ctx.EffectiveChat.Id) {
		return true
	}
	if ctx.CallbackQuery != nil && ctx.CallbackQuery.Message != nil {
		if bothandlers.IsAnimeLinksChannel(b.Id, ctx.CallbackQuery.Message.GetChat().Id) {
			return true
		}
	}
	return false
}

func buildDispatcher(settings *config.Settings, db *database.Database, store *fsm.MemoryStorage) *ext.Dispatcher {
	dispatcher := ext.NewDispatcher(&ext.DispatcherOpts{
		Error: func(_ *gotgbot.Bot, _ *ext.Context, err error) ext.DispatcherAction {
			slog.Error("Update handler error", "err", err)
			return ext.DispatcherActionNoop
		},
		MaxRoutines: ext.DefaultMaxRoutines,
	})

	guardNonAnime := func(fn func(*gotgbot.Bot, *ext.Context) error) func(*gotgbot.Bot, *ext.Context) error {
		return func(b *gotgbot.Bot, ctx *ext.Context) error {
			if isAnimeChat(b, ctx) {
				return ext.EndGroups
			}
			return fn(b, ctx)
		}
	}

	// Group 0: ChatJoinRequest & ChatMember (Force Sub)
	dispatcher.AddHandlerToGroup(handlers.NewChatJoinRequest(nil, func(b *gotgbot.Bot, ctx *ext.Context) error {
		return bothandlers.HandleChatJoinRequest(b, ctx, db)
	}), 0)
	dispatcher.AddHandlerToGroup(handlers.NewChatMember(nil, func(b *gotgbot.Bot, ctx *ext.Context) error {
		return bothandlers.HandleChatMember(b, ctx, db)
	}), 0)

	var pages bothandlers.CommandPages
	// Group 1: Callback queries
	dispatcher.AddHandlerToGroup(handlers.NewCallback(callbackquery.Prefix("anime:"), func(b *gotgbot.Bot, ctx *ext.Context) error {
		if q := ctx.CallbackQuery; q != nil && services.IsOwner(q.From.Id, settings) {
			defer store.LockOwner(q.From.Id)()
		}
		return bothandlers.HandleAnimeCallback(b, ctx, settings, db, store)
	}), 1)
	dispatcher.AddHandlerToGroup(handlers.NewCallback(callbackquery.Equal("afterdelete:remove"), guardNonAnime(func(b *gotgbot.Bot, ctx *ext.Context) error {
		return bothandlers.HandleAfterDeleteRemove(b, ctx)
	})), 1)
	dispatcher.AddHandlerToGroup(handlers.NewCallback(callbackquery.Equal("start:about"), guardNonAnime(func(b *gotgbot.Bot, ctx *ext.Context) error {
		return bothandlers.HandleStartAbout(b, ctx, db)
	})), 1)
	dispatcher.AddHandlerToGroup(handlers.NewCallback(callbackquery.Equal("start:about_back"), guardNonAnime(func(b *gotgbot.Bot, ctx *ext.Context) error {
		return bothandlers.HandleStartAboutBack(b, ctx, db)
	})), 1)
	dispatcher.AddHandlerToGroup(handlers.NewCallback(callbackquery.Prefix("forcejoin:repair:"), guardNonAnime(func(b *gotgbot.Bot, ctx *ext.Context) error {
		return bothandlers.HandleForceJoinRepair(b, ctx, db)
	})), 1)
	dispatcher.AddHandlerToGroup(handlers.NewCallback(callbackquery.Prefix("forcejoin:check:"), guardNonAnime(func(b *gotgbot.Bot, ctx *ext.Context) error {
		return pages.HandleForceJoinCheck(b, ctx, settings, db)
	})), 1)
	dispatcher.AddHandlerToGroup(handlers.NewCallback(callbackquery.Prefix("file:"), guardNonAnime(func(b *gotgbot.Bot, ctx *ext.Context) error {
		if q := ctx.CallbackQuery; q != nil && services.IsOwner(q.From.Id, settings) {
			defer store.LockOwner(q.From.Id)()
		}
		return bothandlers.HandleFileCallback(b, ctx, settings, db, store)
	})), 1)
	dispatcher.AddHandlerToGroup(handlers.NewCallback(callbackquery.Equal("stats:show"), guardNonAnime(func(b *gotgbot.Bot, ctx *ext.Context) error {
		return bothandlers.HandleStatsCallback(b, ctx, settings, db)
	})), 1)
	dispatcher.AddHandlerToGroup(handlers.NewCallback(callbackquery.Equal("stats:ok"), guardNonAnime(func(b *gotgbot.Bot, ctx *ext.Context) error {
		return bothandlers.HandleStatsCallback(b, ctx, settings, db)
	})), 1)
	dispatcher.AddHandlerToGroup(handlers.NewCallback(callbackquery.Prefix("settings:"), guardNonAnime(func(b *gotgbot.Bot, ctx *ext.Context) error {
		if q := ctx.CallbackQuery; q != nil && services.IsOwner(q.From.Id, settings) {
			defer store.LockOwner(q.From.Id)()
		}
		return bothandlers.HandleSettingsCallback(b, ctx, settings, db, store)
	})), 1)
	dispatcher.AddHandlerToGroup(handlers.NewCallback(callbackquery.Prefix("broadcast:"), guardNonAnime(func(b *gotgbot.Bot, ctx *ext.Context) error {
		return bothandlers.HandleBroadcastCallback(b, ctx, settings, db)
	})), 1)
	dispatcher.AddHandlerToGroup(handlers.NewCallback(callbackquery.Equal("invalid:about"), guardNonAnime(func(b *gotgbot.Bot, ctx *ext.Context) error {
		return bothandlers.HandleInvalidAbout(b, ctx, db)
	})), 1)
	dispatcher.AddHandlerToGroup(handlers.NewCallback(callbackquery.Equal("invalid:about_back"), guardNonAnime(func(b *gotgbot.Bot, ctx *ext.Context) error {
		return bothandlers.HandleInvalidAboutBack(b, ctx, settings, db)
	})), 1)

	// Pin service notifications can be authored by this bot. gotgbot's Message
	// handler ignores bot-authored messages by default, so register this narrow
	// filter separately and explicitly allow bot messages. This must run before
	// the general message router.
	dispatcher.AddHandlerToGroup(
		handlers.NewMessage(message.PinnedMessage, func(b *gotgbot.Bot, ctx *ext.Context) error {
			return bothandlers.HandleRemoveBotPinServiceMessage(b, ctx)
		}).SetAllowBot(true),
		2,
	)

	// Group 2: Unified message router preserving Python router order:
	// start -> file -> anime -> batch -> admin -> settings -> broadcast -> shortener -> misc
	dispatcher.AddHandlerToGroup(handlers.NewMessage(message.All, func(b *gotgbot.Bot, ctx *ext.Context) error {
		msg := ctx.EffectiveMessage
		if msg == nil {
			return nil
		}
		if isAnimeChat(b, ctx) {
			return nil
		}
		isCommand := strings.HasPrefix(msg.Text, "/")
		cmd := ""
		if isCommand {
			first := strings.Fields(msg.Text)[0]
			cmd = services.CanonicalCommand(strings.ToLower(strings.TrimPrefix(strings.SplitN(first, "@", 2)[0], "/")))
		}

		if msg.From == nil {
			return nil
		}
		owner := services.IsOwner(msg.From.Id, settings)
		if owner {
			defer store.LockOwner(msg.From.Id)()
		}
		if cmd != "" {
			var finish func()
			b, finish = pages.Begin(b, msg, store, cmd)
			defer finish()
		}
		if owner {
			if running, _ := store.GetData(msg.Chat.Id, msg.From.Id)["generation_running"].(bool); running && cmd != "start" && cmd != "cancel" {
				if cmd != "" {
					_, _ = b.SendMessage(msg.Chat.Id, "Anime link generation is still running.", nil)
				}
				return nil
			}
		}
		if cmd == "start" {
			return bothandlers.HandleStartCommand(b, ctx, settings, db, store)
		}

		if cmd == "cancel" {
			if !services.IsOwner(msg.From.Id, settings) {
				return bothandlers.CancelFallback(b, ctx)
			}
			if bothandlers.CancelGeneration(b, msg, db, store) {
				return nil
			}
			if bothandlers.HandleFileCancel(b, ctx, store) {
				return nil
			}
			if bothandlers.HandleAnimeChannelCancel(b, ctx, store) {
				return nil
			}
			if bothandlers.HandleAnimeCancel(b, ctx, store) {
				return nil
			}
			if bothandlers.HandleBatchCancel(b, ctx, store) {
				return nil
			}
			if bothandlers.HandleSettingsCancel(b, ctx, store) {
				return nil
			}
			if bothandlers.HandleShortenerCancel(b, ctx, store) {
				return nil
			}
			return bothandlers.CancelFallback(b, ctx)
		}

		if cmd == "done" && bothandlers.HandleSettingsInput(b, ctx, settings, db, store) {
			return nil
		}

		if isCommand {

			if handled, err := bothandlers.HandleDirectSettingPrompt(b, ctx, settings, db, store, cmd); handled {
				return err
			}
			switch cmd {
			case "file":
				return bothandlers.HandleFileCommand(b, ctx, settings, db, store)
			case "anime":
				return bothandlers.HandleAnimeCommand(b, ctx, settings, db, store)
			case "link_channel":
				return bothandlers.HandleLinkChannelCommand(b, ctx, settings, db, store)
			case "batch":
				return bothandlers.HandleBatchCommand(b, ctx, settings, db, store)
			case "ban":
				return bothandlers.HandleBanUser(b, ctx, settings, db)
			case "unban":
				return bothandlers.HandleUnbanUser(b, ctx, settings, db)
			case "add_mod":
				return bothandlers.HandleAddMod(b, ctx, settings, db)
			case "del_mod":
				return bothandlers.HandleDelMod(b, ctx, settings, db)
			case "stats":
				return bothandlers.HandleStatsCommand(b, ctx, settings, db)
			case "export":
				return bothandlers.HandleExportDatabase(b, ctx, settings, db)
			case "export_files":
				return bothandlers.HandleExportFiles(b, ctx, settings, db)
			case "settings", "commands":
				return bothandlers.HandleSettingsCommand(b, ctx, settings, db)
			case "broadcast", "pin_broadcast":
				return bothandlers.HandleBroadcastCommand(b, ctx, settings, db)
			case "shortener":
				return bothandlers.HandleShortenerCommand(b, ctx, settings, db, store)
			case "set_start":
				return bothandlers.HandleSetStart(b, ctx, settings, db)
			case "set_start_text":
				return bothandlers.HandleSetStartText(b, ctx, settings, db)
			case "set_invalid":
				return bothandlers.HandleSetInvalid(b, ctx, settings, db)
			case "set_invalid_text":
				return bothandlers.HandleSetInvalidText(b, ctx, settings, db)
			case "set_auto_delete":
				return bothandlers.HandleSetAutoDelete(b, ctx, settings, db)
			case "set_auto_delete_time":
				return bothandlers.HandleSetAutoDeleteMin(b, ctx, settings, db)
			case "set_notice":
				return bothandlers.HandleSetNotice(b, ctx, settings, db)
			case "set_after_delete":
				return bothandlers.HandleSetAfterDelete(b, ctx, settings, db)
			case "set_after_delete_text":
				return bothandlers.HandleSetAfterDeleteText(b, ctx, settings, db)
			case "set_after_delete_button":
				return bothandlers.HandleSetAfterDeleteButton(b, ctx, settings, db)
			case "set_shortener":
				return bothandlers.HandleSetShortener(b, ctx, settings, db)
			default:
				return nil
			}
		}

		if bothandlers.HandleFileMessageInput(b, ctx, settings, store) {
			return nil
		}
		if bothandlers.HandleAnimeChannelInput(b, ctx, settings, db, store) {
			return nil
		}
		if bothandlers.HandleAnimeMessageInput(b, ctx, settings, store) {
			return nil
		}
		if bothandlers.HandleBatchInput(b, ctx, settings, db, store) {
			return nil
		}
		if bothandlers.HandleButtonSettingsReplyKeyboard(b, ctx, settings, db, store) {
			return nil
		}
		if bothandlers.HandleSettingsInput(b, ctx, settings, db, store) {
			return nil
		}
		if bothandlers.HandleShortenerURLInput(b, ctx, settings, db, store) {
			return nil
		}

		return bothandlers.HandleInvalidPost(b, ctx, settings, db, false)
	}), 2)

	return dispatcher
}

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: parseLogLevel(os.Getenv("LOG_LEVEL")),
	})))

	healthSrv := startHealthServer()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	defer func() {
		serviceReady.Store(false)
		pollingReady.Store(false)
		databaseReady.Store(false)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = healthSrv.Shutdown(shutdownCtx)
	}()

	settings, err := config.GetSettings()
	if err != nil {
		slog.Error("Configuration error", "err", err)
		os.Exit(1)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: parseLogLevel(settings.LogLevel),
	})))
	slog.Info("Starting bot")

	client := services.NewNoPreviewBotClient()
	client.OnPollResult = func(ok bool) { pollFailed.Store(!ok) }
	// RunPollingWithLease validates getMe after loading the durable retry deadline.
	bot, err := gotgbot.NewBot(settings.BotToken, &gotgbot.BotOpts{BotClient: client, DisableTokenCheck: true})
	if err != nil {
		slog.Error("Failed to initialize Telegram bot", "err", err)
		os.Exit(1)
	}

	db := database.NewDatabase(settings, true, false)
	if err := connectDatabaseWithRetry(ctx, db, 5*time.Second, 60*time.Second); err != nil {
		slog.Error("Stopped before MongoDB became ready", "err", err)
		return
	}
	databaseReady.Store(true)
	slog.Info("MongoDB is ready; starting polling initialization", "bot_id", bot.Id)
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = db.Close(closeCtx)
	}()

	var wg sync.WaitGroup
	startWorkers := func() {
		workers := []struct {
			name string
			fn   func(context.Context) error
		}{
			{
				name: "delivery-task-worker",
				fn:   func(c context.Context) error { return services.RunTaskWorker(c, bot, db.DB) },
			},
			{
				name: "broadcast-worker",
				fn:   func(c context.Context) error { return bothandlers.RunBroadcastWorker(c, bot, db.DB) },
			},
			{
				name: "daily-database-cleanup-worker",
				fn:   func(c context.Context) error { return runDailyDatabaseCleanupWorker(c, db.DB, bot) },
			},
		}
		for _, w := range workers {
			wg.Add(1)
			go func(name string, fn func(context.Context) error) {
				defer wg.Done()
				superviseWorker(ctx, name, 5*time.Second, fn)
			}(w.name, w.fn)
		}
	}

	{
		store := fsm.NewMemoryStorage()
		dispatcher := buildDispatcher(settings, db, store)
		updater := ext.NewUpdater(newOrderedOwnerDispatcher(dispatcher, settings), nil)
		allowedUpdates := []string{"message", "callback_query", "chat_join_request", "chat_member"}
		if err := services.RunPollingWithLease(ctx, updater, bot, db.DB, allowedUpdates, services.PollingHooks{Waiting: beginRenderHandoff, Started: func() {
			slog.Info("Loading anime links channel configuration", "bot_id", bot.Id)
			if _, err := bothandlers.LoadAnimeLinksChannel(ctx, db.DB, bot.Id); err != nil {
				slog.Warn("Could not load anime links channel", "err", err)
			}
			startWorkers()
			pollingReady.Store(true)
			serviceReady.Store(databaseReady.Load() && pollingReady.Load())
			handoffUntil.Store(0)
			slog.Info("Bot polling is ready")
			wg.Add(1)
			go func() {
				defer wg.Done()
				services.ConfigureBotCommands(ctx, bot, settings, db.DB)
				bothandlers.UpgradePublicForceJoinLinks(ctx, bot, db.DB, settings)
			}()
		}, Stopped: func() { serviceReady.Store(false); pollingReady.Store(false); stop() }}); err != nil && !errors.Is(err, context.Canceled) {
			slog.Error("Polling exited with error", "err", err)
		}
		handoffUntil.Store(0)
		pollingReady.Store(false)
		serviceReady.Store(false)
		stop()
	}

	wg.Wait()
}
