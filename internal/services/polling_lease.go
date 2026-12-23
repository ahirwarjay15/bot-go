package services

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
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

// RunPollingWithLease acquires sole MongoDB polling ownership and runs gotgbot Updater safely.
func RunPollingWithLease(ctx context.Context, updater *ext.Updater, bot *gotgbot.Bot, db *mongo.Database, allowedUpdates []string, onStarted ...func()) error {
	owner := strings.ReplaceAll(uuid.NewString(), "-", "")
	for {
		ok, err := claimPollingLease(ctx, db, owner)
		if err != nil {
			return err
		}
		if ok {
			break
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
		if err := client.attachLease(leaseCtx, db); err != nil {
			return err
		}
	}
	// Validate the token only after restoring the previous owner's wait.
	if !validBotIdentity(&bot.User) {
		me, err := bot.GetMeWithContext(leaseCtx, &gotgbot.GetMeOpts{RequestOpts: &gotgbot.RequestOpts{Timeout: 10 * time.Second}})
		if err != nil {
			return err
		}
		if !validBotIdentity(me) || me.Id != bot.Id || !me.IsBot {
			return errors.New("invalid Telegram bot identity")
		}
		bot.User = *me
	}
	if _, err := bot.DeleteWebhookWithContext(leaseCtx, &gotgbot.DeleteWebhookOpts{DropPendingUpdates: false}); err != nil {
		return err
	}

	if leaseCtx.Err() != nil {
		return context.Cause(leaseCtx)
	}
	if err := RecoverDeliveries(leaseCtx, db); err != nil {
		return err
	}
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
		return err
	}
	defer func() { _ = updater.Stop() }()
	if len(onStarted) > 0 && onStarted[0] != nil {
		onStarted[0]()
	}

	<-leaseCtx.Done()
	if len(onStarted) > 1 && onStarted[1] != nil {
		onStarted[1]()
	}
	return context.Cause(leaseCtx)
}
