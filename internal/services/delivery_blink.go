package services

import (
	"context"
	"strings"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

type deliveryBlinkContextKey struct{}

// WithDeliveryBlink requests the configured blink only for a public file delivery.
func WithDeliveryBlink(ctx context.Context) context.Context {
	return context.WithValue(ctx, deliveryBlinkContextKey{}, true)
}

// The delivery service calls this immediately before the first copyMessage,
// after all required settings and task preparation. No DB work occurs between
// the delete acknowledgement and the first actual file request.
func sendDeliveryBlink(ctx context.Context, bot *gotgbot.Bot, userID int64, text string) {
	ctx = deliveryContent(ctx)
	if strings.TrimSpace(text) == "" {
		return
	}
	msg, err := bot.SendMessageWithContext(ctx, userID, text, &gotgbot.SendMessageOpts{
		ParseMode: "HTML", LinkPreviewOptions: &gotgbot.LinkPreviewOptions{IsDisabled: true},
	})
	if err != nil || msg == nil || msg.MessageId <= 0 {
		return
	}
	timer := time.NewTimer(10 * time.Millisecond)
	select {
	case <-timer.C:
	case <-ctx.Done():
		timer.Stop()
	}
	_, _ = bot.DeleteMessageWithContext(ctx, userID, msg.MessageId, nil)
}

// IsDeliveryContent separates transient effects and scheduled notices from UI.
func IsDeliveryContent(ctx context.Context) bool { return ctx.Value(deliveryContentKey{}) != nil }

type deliveryContentKey struct{}

func deliveryContent(ctx context.Context) context.Context {
	return context.WithValue(ctx, deliveryContentKey{}, true)
}
