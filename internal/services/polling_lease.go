package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	LeaseID      = "telegram-get-updates"
	LeaseSeconds = 90
	RenewSeconds = 20
)

func pollingLeaseClaimFilter(now time.Time) bson.M {
	return bson.M{"_id": LeaseID, "lease_until": bson.M{"$lte": now}}
}

func pollingLeaseRenewFilter(owner string, now time.Time) bson.M {
	return bson.M{"_id": LeaseID, "owner": owner, "lease_until": bson.M{"$gt": now}}
}

func claimPollingLease(ctx context.Context, db *mongo.Database, owner string) (bool, error) {
	now := time.Now().UTC()
	locks := db.Collection("service_locks")

	var current struct {
		Owner string `bson:"owner"`
	}
	err := locks.FindOneAndUpdate(
		ctx,
		pollingLeaseClaimFilter(now),
		bson.M{"$set": bson.M{"owner": owner, "lease_until": now.Add(LeaseSeconds * time.Second)}},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&current)
	if err == nil && current.Owner == owner {
		return true, nil
	}
	if err != nil && err != mongo.ErrNoDocuments {
		return false, err
	}

	_, err = locks.InsertOne(ctx, bson.M{
		"_id":         LeaseID,
		"owner":       owner,
		"lease_until": now.Add(LeaseSeconds * time.Second),
	})
	if err == nil {
		return true, nil
	}
	if mongo.IsDuplicateKeyError(err) {
		return false, nil
	}
	return false, err
}

func renewPollingLease(ctx context.Context, db *mongo.Database, owner string) error {
	ticker := time.NewTicker(RenewSeconds * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			now := time.Now().UTC()
			// A local cancellation timer bounds a stalled renewal without adding
			// a maxTimeMS field to every recurring MongoDB request.
			renewCtx, cancel := context.WithCancel(ctx)
			timer := time.AfterFunc(time.Duration(RenewSeconds)*time.Second, cancel)
			res, err := db.Collection("service_locks").UpdateOne(
				renewCtx,
				pollingLeaseRenewFilter(owner, now),
				bson.M{"$set": bson.M{"lease_until": now.Add(LeaseSeconds * time.Second)}},
			)
			timer.Stop()
			cancel()
			if err != nil {
				return err
			}
			if res.ModifiedCount != 1 {
				return errors.New("Telegram polling lease lost; stopping this poller")
			}
		}
	}
}

type PollingHooks struct {
	Waiting func() // First confirmed contention only.
	Started func()
	Stopped func()
}

// RunPollingWithLease acquires sole MongoDB polling ownership and runs gotgbot Updater safely.
func RunPollingWithLease(ctx context.Context, updater *ext.Updater, bot *gotgbot.Bot, db *mongo.Database, allowedUpdates []string, hooks PollingHooks) error {
	owner := strings.ReplaceAll(uuid.NewString(), "-", "")
	started := time.Now()
	waitingLogged := false
	slog.Info("Acquiring Telegram polling lease", "bot_id", bot.Id)
	for {
		ok, err := claimPollingLease(ctx, db, owner)
		if err != nil {
			return fmt.Errorf("acquire polling lease: %w", err)
		}
		if ok {
			slog.Info("Telegram polling lease acquired", "bot_id", bot.Id, "elapsed", time.Since(started))
			break
		}
		if !waitingLogged {
			slog.Warn("Waiting for Telegram polling lease; another lease is active", "bot_id", bot.Id, "retry_interval", 10*time.Second)
			waitingLogged = true
			if hooks.Waiting != nil {
				hooks.Waiting()
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}

	defer func() {
		relCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = db.Collection("service_locks").UpdateOne(
			relCtx,
			bson.M{"_id": LeaseID, "owner": owner},
			bson.M{"$set": bson.M{"lease_until": time.Now().UTC()}},
		)
	}()

	// Renew while startup calls are waiting on Telegram too.
	leaseCtx, cancelLease := context.WithCancelCause(ctx)
	defer cancelLease(context.Canceled)
	go func() { cancelLease(renewPollingLease(leaseCtx, db, owner)) }()
	if client, ok := bot.BotClient.(*NoPreviewBotClient); ok {
		slog.Info("Restoring Telegram retry deadlines", "bot_id", bot.Id)
		if err := client.attachLease(leaseCtx, db); err != nil {
			return fmt.Errorf("restore Telegram retry deadlines: %w", err)
		}
		slog.Info("Telegram retry deadlines loaded", "bot_id", bot.Id)
	}
	// Validate the token only after restoring the previous owner's wait.
	if !validBotIdentity(&bot.User) {
		slog.Info("Verifying Telegram bot identity", "bot_id", bot.Id)
		me, err := bot.GetMeWithContext(leaseCtx, &gotgbot.GetMeOpts{RequestOpts: &gotgbot.RequestOpts{Timeout: 10 * time.Second}})
		if err != nil {
			return fmt.Errorf("verify Telegram bot identity: %w", err)
		}
		if !validBotIdentity(me) || me.Id != bot.Id || !me.IsBot {
			return errors.New("invalid Telegram bot identity")
		}
		bot.User = *me
		slog.Info("Telegram bot identity verified", "bot_id", bot.Id)
	}
	// Only the active poller may switch user storage, before handlers and workers start.
	if err := database.PrepareIndexedUsers(leaseCtx, db, LeaseID, owner); err != nil {
		return fmt.Errorf("prepare indexed users: %w", err)
	}
	slog.Info("Preparing Telegram polling; clearing webhook without dropping updates", "bot_id", bot.Id)
	if _, err := bot.DeleteWebhookWithContext(leaseCtx, &gotgbot.DeleteWebhookOpts{DropPendingUpdates: false}); err != nil {
		return fmt.Errorf("prepare Telegram polling webhook: %w", err)
	}
	slog.Info("Telegram webhook preparation completed", "bot_id", bot.Id)

	if leaseCtx.Err() != nil {
		return context.Cause(leaseCtx)
	}
	slog.Info("Recovering pending delivery checkpoints", "bot_id", bot.Id)
	if err := recoverFloodDeliveries(leaseCtx, bot, db); err != nil {
		return fmt.Errorf("recover interrupted copies: %w", err)
	}
	if err := RecoverDeliveries(leaseCtx, db); err != nil {
		return fmt.Errorf("recover delivery checkpoints: %w", err)
	}
	slog.Info("Delivery checkpoint recovery completed", "bot_id", bot.Id)
	slog.Info("Starting Telegram updater polling", "bot_id", bot.Id)
	if err := updater.StartPolling(bot, &ext.PollingOpts{
		DropPendingUpdates: false,
		GetUpdatesOpts: &gotgbot.GetUpdatesOpts{
			Timeout: 25,
			RequestOpts: &gotgbot.RequestOpts{
				// gotgbot defaults HTTP requests to 5s; long polling needs a larger HTTP deadline.
				Timeout: 35 * time.Second,
			},
			AllowedUpdates: allowedUpdates,
		},
	}); err != nil {
		return fmt.Errorf("start Telegram updater polling: %w", err)
	}
	slog.Info("Telegram updater started", "bot_id", bot.Id, "startup_elapsed", time.Since(started))
	defer func() { _ = updater.Stop() }()
	if hooks.Started != nil {
		hooks.Started()
	}

	<-leaseCtx.Done()
	if hooks.Stopped != nil {
		hooks.Stopped()
	}
	return context.Cause(leaseCtx)
}
