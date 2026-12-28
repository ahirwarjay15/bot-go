package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

// DeleteLinkInputs is only for disposable owner DM inputs. Scheduled deletions
// have separate durable checkpoints and must keep their own error semantics.
func DeleteLinkInputs(ctx context.Context, bot *gotgbot.Bot, owner int64, ids []int64) error {
	if owner <= 0 {
		return errors.New("link cleanup requires a private chat")
	}
	var first error
	for _, chunk := range scheduledMessageIDChunks(ids) {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := retryLinkDelete(ctx, func() (bool, error) { return bot.DeleteMessagesWithContext(ctx, owner, chunk, nil) })
		if err == nil {
			continue
		}
		if !DefiniteRejection(err) {
			// Do not fan out a transport outage into 100 individual requests.
			if first == nil {
				first = err
			}
			continue
		}
		for _, id := range chunk {
			if err := ctx.Err(); err != nil {
				return err
			}
			err := retryLinkDelete(ctx, func() (bool, error) { return bot.DeleteMessageWithContext(ctx, owner, id, nil) })
			if err != nil && IsTelegramBadRequest(err) && strings.Contains(strings.ToLower(err.Error()), "message to delete not found") {
				continue
			}
			if err != nil && first == nil {
				first = fmt.Errorf("delete input %d: %w", id, err)
			}
		}
	}
	return first
}

func retryLinkDelete(ctx context.Context, send func() (bool, error)) error {
	retries := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ok, err := send()
		if err == nil && ok {
			return nil
		}
		if err == nil {
			err = errors.New("delete not confirmed")
		}
		var delay time.Duration
		if seconds, limited := RetryAfterSeconds(err); limited {
			delay = time.Duration(seconds) * time.Second
		} else {
			if DefiniteRejection(err) || errors.Is(err, context.Canceled) || retries >= 2 {
				return err
			}
			delay = (250 * time.Millisecond) << retries
			retries++
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}
