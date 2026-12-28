package services

import (
	"context"
	"strings"
	"sync"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

type deliveryBlinkContextKey struct{}

// BeginDeliveryBlink overlaps the transient send with the caller's file lookup.
// The caller must defer cleanup, including on invalid links and blocked deliveries.
func BeginDeliveryBlink(ctx context.Context, bot *gotgbot.Bot, userID int64, text string) (context.Context, func()) {
	if strings.TrimSpace(text) == "" {
		return ctx, func() {}
	}
	blinkCtx := deliveryContent(ctx)
	ready := make(chan struct{})
	remove := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		msg, err := bot.SendMessageWithContext(blinkCtx, userID, text, &gotgbot.SendMessageOpts{
			ParseMode: "HTML", LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
		})
		close(ready)
		if err != nil || msg == nil || msg.MessageId <= 0 {
			return
		}
		<-remove
		_, _ = bot.DeleteMessageWithContext(blinkCtx, userID, msg.MessageId, nil)
	}()
	// Wait only for the send, never for the delete response before copying.
	release := sync.OnceFunc(func() { <-ready; close(remove) })
	return context.WithValue(ctx, deliveryBlinkContextKey{}, release), func() { release(); <-done }
}

func releaseDeliveryBlink(ctx context.Context) {
	if release, ok := ctx.Value(deliveryBlinkContextKey{}).(func()); ok {
		release()
	}
}

// IsDeliveryContent separates transient effects and scheduled notices from UI.
func IsDeliveryContent(ctx context.Context) bool { return ctx.Value(deliveryContentKey{}) != nil }

type deliveryContentKey struct{}

func deliveryContent(ctx context.Context) context.Context {
	return context.WithValue(ctx, deliveryContentKey{}, true)
}
