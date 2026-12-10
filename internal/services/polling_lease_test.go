package services

import (
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestPythonParityPollingLeaseConstantsAndClaimFilter(t *testing.T) {
	if LeaseID != "telegram-get-updates" || LeaseSeconds != 90 || RenewSeconds != 20 {
		t.Fatalf("polling lease constants changed: id=%q lease=%d renew=%d", LeaseID, LeaseSeconds, RenewSeconds)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	filter := pollingLeaseClaimFilter(now)
	if filter["_id"] != LeaseID || filter["lease_until"].(bson.M)["$lte"] != now {
		t.Fatalf("unexpected polling lease claim filter: %#v", filter)
	}
}

func TestPythonParityPollingLeaseRenewRequiresCurrentOwnerAndUnexpiredLease(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	filter := pollingLeaseRenewFilter("owner-a", now)
	if filter["_id"] != LeaseID || filter["owner"] != "owner-a" || filter["lease_until"].(bson.M)["$gt"] != now {
		t.Fatalf("unexpected polling lease renewal filter: %#v", filter)
	}
}
