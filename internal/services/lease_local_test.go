//go:build integration

package services

import (
	"context"
	"encoding/json"
	"errors"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"testing"
	"time"
)

func TestLocalLeaseAndRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27099/?replicaSet=local"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Disconnect(context.Background())
	db := client.Database("fixture_" + bson.NewObjectID().Hex())
	defer db.Drop(context.Background())
	if ok, e := claimPollingLease(ctx, db, "first"); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if ok, e := claimPollingLease(ctx, db, "second"); ok || e != nil {
		t.Fatal(ok, e)
	}
	first := NewNoPreviewBotClient()
	if err := first.attachLease(ctx, db); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(24 * time.Hour)
	_, err = first.flood.outgoing.do(DurableRetry(ctx), func() (json.RawMessage, error) { return nil, rejected(86400) })
	if _, ok := RetryAfterSeconds(err); !ok {
		t.Fatal(err)
	}
	locks := db.Collection("service_locks")
	if _, e := locks.UpdateOne(ctx, bson.M{"_id": LeaseID}, bson.M{"$set": bson.M{"lease_until": time.Now().Add(-time.Minute)}}); e != nil {
		t.Fatal(e)
	}
	if ok, e := claimPollingLease(ctx, db, "second"); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if e := locks.FindOne(ctx, pollingLeaseRenewFilter("first", time.Now())).Err(); !errors.Is(e, mongo.ErrNoDocuments) {
		t.Fatal(e)
	}
	second := NewNoPreviewBotClient()
	if e := second.attachLease(ctx, db); e != nil {
		t.Fatal(e)
	}
	if second.flood.outgoing.until.Before(deadline) {
		t.Fatal("shortened restart wait")
	}
	wait, stop := context.WithCancel(ctx)
	stop()
	if e := second.flood.outgoing.wait(wait); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
