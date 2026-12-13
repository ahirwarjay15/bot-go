package handlers

import (
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestPythonParityBroadcastRecipientRetryEligibility(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	filter := eligibleBroadcastRecipientFilter("job-1", now)
	if filter["job_id"] != "job-1" || filter["status"] != "pending" {
		t.Fatalf("unexpected broadcast recipient filter: %#v", filter)
	}
	conditions, ok := filter["$or"].(bson.A)
	if !ok || len(conditions) != 2 {
		t.Fatalf("retry eligibility must include missing and elapsed retry_at branches: %#v", filter["$or"])
	}
	first, ok := conditions[0].(bson.M)
	if !ok || first["retry_at"].(bson.M)["$exists"] != false {
		t.Fatalf("first retry branch should match recipients without retry_at: %#v", conditions[0])
	}
	second, ok := conditions[1].(bson.M)
	if !ok || second["retry_at"].(bson.M)["$lte"] != now {
		t.Fatalf("second retry branch should match elapsed retry_at: %#v", conditions[1])
	}
}

func TestPythonParityBroadcastRetryWaitUsesUTCAndMinimumDelay(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	deadline := now.Add(3 * time.Second)
	if got := broadcastRetryWaitDuration(deadline, now); got != 3*time.Second {
		t.Fatalf("future retry deadline wait = %s, want 3s", got)
	}
	if got := broadcastRetryWaitDuration(bson.DateTime(deadline.UnixMilli()), now); got != 3*time.Second {
		t.Fatalf("BSON retry deadline wait = %s, want 3s", got)
	}
	if got := broadcastRetryWaitDuration(now.Add(-time.Second), now); got != 100*time.Millisecond {
		t.Fatalf("expired retry deadline should use 100ms floor, got %s", got)
	}
	if got := broadcastRetryWaitDuration(nil, now); got != 100*time.Millisecond {
		t.Fatalf("unknown retry deadline should use 100ms floor, got %s", got)
	}
}

func TestPythonParityBroadcastReportSeparatesBlockedAndOtherErrors(t *testing.T) {
	report := FormatBroadcastReport(map[string]int64{
		"sent": 5, "failed": 4, "blocked": 1, "unknown": 2, "skipped_banned": 3,
	})
	for _, want := range []string{
		"Recipients processed: 15",
		"Failed: 4",
		"Blocked/unreachable in this broadcast: 1",
		"Delivery unknown: 2",
		"Skipped (banned during broadcast): 3",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("broadcast report missing %q: %s", want, report)
		}
	}
	if strings.Contains(report, "Recipients processed: 14") {
		t.Fatal("delivery failures must not be counted as blocked")
	}
}

func TestPythonParityBroadcastConfirmationHasOnlyConfirmAndCancel(t *testing.T) {
	markup := BroadcastConfirmationKeyboard("draft-123")
	if markup == nil || len(markup.InlineKeyboard) != 1 || len(markup.InlineKeyboard[0]) != 2 {
		t.Fatalf("broadcast confirmation must have one row with two buttons: %#v", markup)
	}
	row := markup.InlineKeyboard[0]
	if row[0].CallbackData != "broadcast:yes:draft-123" || row[1].CallbackData != "broadcast:no:draft-123" {
		t.Fatalf("unexpected broadcast confirmation callbacks: %#v", row)
	}
}


func TestPythonParityBroadcastFailedRetryIsIsolatedFromSuccessfulAndBlockedRecipients(t *testing.T) {
	id := bson.NewObjectID()
	markup := retryFailedBroadcastKeyboard(id)
	if markup == nil || len(markup.InlineKeyboard) != 1 || len(markup.InlineKeyboard[0]) != 1 {
		t.Fatalf("retry keyboard must contain exactly one retry action: %#v", markup)
	}
	if got, want := markup.InlineKeyboard[0][0].CallbackData, "broadcast:retryfailed:"+id.Hex(); got != want {
		t.Fatalf("retry callback = %q, want %q", got, want)
	}
}

func TestPythonParityBroadcastRetryReportMergesPriorSuccessfulCounts(t *testing.T) {
	got := mergeBroadcastCounts(
		map[string]int64{"sent": 8, "failed": 3, "blocked": 2},
		map[string]int64{"sent": 2, "failed": 1},
	)
	if got["sent"] != 10 || got["failed"] != 1 || got["blocked"] != 2 {
		t.Fatalf("unexpected merged retry report: %#v", got)
	}
}
