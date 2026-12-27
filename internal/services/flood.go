package services

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type preserveFormat struct{}

// CustomContent keeps plain user text and captions plain, even without entities.
func CustomContent(ctx context.Context) context.Context {
	return context.WithValue(ctx, preserveFormat{}, true)
}

type queuedRetry struct{}

var errRetryCheckpoint = errors.New("delivery retry checkpoint failed")

// DurableRetry lets an existing queue reschedule its own rejected mutation.
func DurableRetry(ctx context.Context) context.Context {
	return context.WithValue(ctx, queuedRetry{}, true)
}

type floodGate struct{ outgoing, pollingGate deadlineGate }
type deadlineGate struct {
	mu          sync.Mutex
	until       time.Time
	save        func(context.Context, time.Time) error
	scope       string
	loggedUntil time.Time
}

func (g *deadlineGate) wait(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		g.mu.Lock()
		wait := time.Until(g.until)
		// Log state transitions only, never every request waiting on this gate.
		if wait > 0 && g.until.After(g.loggedUntil) {
			slog.Warn("Waiting for Telegram FloodWait deadline", "scope", g.scope, "retry_at", g.until.UTC(), "remaining", wait)
			g.loggedUntil = g.until
		} else if wait <= 0 && !g.loggedUntil.IsZero() {
			slog.Info("Telegram FloodWait completed; requests may resume", "scope", g.scope)
			g.loggedUntil = time.Time{}
		}
		g.mu.Unlock()
		if wait <= 0 {
			return nil
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Only a confirmed Telegram rejection is replayable. Recheck the shared
// deadline after every wake because another request can extend the wait.
func (g *deadlineGate) do(ctx context.Context, send func() (json.RawMessage, error)) (json.RawMessage, error) {
	checkpoint, tracked := ctx.Value(floodCheckpoint{}).(retryCheckpoint)
	paused := false
	for {
		if err := g.wait(ctx); err != nil {
			return nil, err
		}
		if paused {
			if err := checkpoint.claim(ctx); err != nil {
				return nil, errors.Join(errRetryCheckpoint, err)
			}
			paused = false
			if err := g.wait(ctx); err != nil {
				return nil, err
			}
		}
		result, err := send()
		seconds, limited := RetryAfterSeconds(err)
		if !limited {
			return result, err
		}
		until := time.Now().UTC().Add(time.Duration(seconds) * time.Second)
		g.mu.Lock()
		later := until.After(g.until)
		if later {
			g.until = until
			slog.Warn("Telegram returned FloodWait", "scope", g.scope, "retry_after_seconds", seconds, "retry_at", until)
		}
		g.mu.Unlock()
		if later && g.save != nil {
			checkpointCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			saveErr := g.save(checkpointCtx, until)
			cancel()
			if saveErr != nil {
				slog.Error("Could not persist Telegram retry deadline", "err", saveErr)
			}
		}
		if tracked {
			saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			saveErr := checkpoint.save(saveCtx, until)
			cancel()
			if saveErr != nil {
				return nil, errors.Join(errRetryCheckpoint, saveErr)
			}
			paused = true
		}
		if ctx.Value(queuedRetry{}) != nil {
			return nil, err
		}
	}
}

func (c *NoPreviewBotClient) attachLease(ctx context.Context, db *mongo.Database) error {
	c.lifetime = ctx
	locks := db.Collection("service_locks")
	key := bson.M{"_id": "telegram-retry-after"}
	var record bson.M
	err := locks.FindOne(ctx, key).Decode(&record)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	for field, g := range map[string]*deadlineGate{"outgoing": &c.flood.outgoing, "polling": &c.flood.pollingGate} {
		if until, ok := asTimeUTC(record[field]); ok && until.After(g.until) {
			g.until = until
			if remaining := time.Until(until); remaining > 0 {
				slog.Warn("Restored active Telegram FloodWait", "scope", field, "retry_at", until.UTC(), "remaining", remaining)
			}
		}
		g.save = func(ctx context.Context, until time.Time) error {
			// Round up to MongoDB millisecond precision.
			_, err := locks.UpdateOne(ctx, key, bson.M{"$max": bson.M{field: until.Add(time.Millisecond - time.Nanosecond)}}, options.UpdateOne().SetUpsert(true))
			return err
		}
	}
	return nil
}

// RetryDeadline rounds up only to the resolution supported by BSON dates.
func RetryDeadline(now time.Time, seconds int64) time.Time {
	return now.Add(time.Duration(seconds)*time.Second + time.Millisecond - time.Nanosecond).Truncate(time.Millisecond)
}
