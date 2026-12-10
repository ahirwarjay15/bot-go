package handlers

import (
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
