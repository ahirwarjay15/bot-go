package services

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Only a confirmed 429 can create a replayable checkpoint. Normal deliveries
// do not serialize the batch or require extra database round trips.
type deliveryResume struct {
	Bot       int64             `bson:"bot"`
	Chat      int64             `bson:"chat"`
	Key       string            `bson:"key"`
	Link      string            `bson:"link"`
	Due       time.Time         `bson:"due"`
	Remaining []byte            `bson:"remaining"`
	Settings  map[string]bson.M `bson:"settings"`
	Sent      int               `bson:"sent"`
	Failed    int               `bson:"failed"`
	Delivered []int64           `bson:"delivered"`
	Skip      bool              `bson:"skip"`
	Notice    bool              `bson:"notice"`
	Unknown   bool              `bson:"unknown"`
}

var errInactiveDelivery = errors.New("delivery was cancelled or already claimed")

type resumeContext struct{}
type floodCheckpoint struct{}
type retryCheckpoint struct {
	save  func(context.Context, time.Time) error
	claim func(context.Context) error
}

func (c *deliveryResume) claim(ctx context.Context, db *mongo.Database) error {
	result, err := db.Collection("delivery_requests").UpdateOne(ctx, bson.M{"request_key": c.Key, "status": "flood_wait", "resume.bot": c.Bot, "resume.due": c.Due, "updated_at": bson.M{"$exists": true}}, bson.M{"$set": bson.M{"status": "processing", "updated_at": time.Now().UTC()}, "$unset": bson.M{"resume": ""}})
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return errInactiveDelivery
	}
	return nil
}

func (c *deliveryResume) track(ctx context.Context, db *mongo.Database, items []DeliveryItem) context.Context {
	if c.Key == "" {
		return ctx
	}
	return context.WithValue(ctx, floodCheckpoint{}, retryCheckpoint{
		save: func(ctx context.Context, due time.Time) error {
			var err error
			c.Remaining, err = json.Marshal(items)
			if err != nil {
				return err
			}
			c.Due = RetryDeadline(due, 0)
			result, err := db.Collection("delivery_requests").UpdateOne(ctx, bson.M{"request_key": c.Key, "status": "processing"}, bson.M{"$set": bson.M{"status": "flood_wait", "resume": c, "updated_at": time.Now().UTC()}})
			if err != nil {
				return err
			}
			if result.MatchedCount != 1 {
				return errInactiveDelivery
			}
			return nil
		},
		claim: func(ctx context.Context) error { return c.claim(ctx, db) },
	})
}

// Called once under the exclusive lease before orphaned expiry tasks are
// finalized. Unknown sends and cancelled requests are never selected.
func recoverFloodDeliveries(ctx context.Context, bot *gotgbot.Bot, db *mongo.Database) error {
	cur, err := db.Collection("delivery_requests").Find(ctx, bson.M{"status": "flood_wait", "resume.bot": bot.Id}, options.Find().SetSort(bson.D{{Key: "updated_at", Value: 1}}))
	if err != nil {
		return err
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var row struct {
			Resume deliveryResume `bson:"resume"`
		}
		if err := cur.Decode(&row); err != nil {
			return err
		}
		r := &row.Resume
		var items []DeliveryItem
		if err := json.Unmarshal(r.Remaining, &items); err != nil {
			return err
		}
		if len(items) == 0 && !r.Notice {
			return errors.New("empty delivery checkpoint")
		}
		if wait := time.Until(r.Due); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		if err := r.claim(ctx, db); err != nil {
			if errors.Is(err, errInactiveDelivery) {
				continue
			}
			return err
		}
		sent, failed, cause := deliverItems(context.WithValue(ctx, resumeContext{}, r), bot, db, r.Chat, items, r.Link, r.Key, r.Skip)
		if err := FinishDeliveryRequest(ctx, db, r.Key, sent, failed, cause); err != nil {
			return err
		}
	}
	return cur.Err()
}
