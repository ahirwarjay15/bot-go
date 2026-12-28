package database

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

const userSchema = "users_indexed_v3"

// PrepareIndexedUsers runs under the polling lease. No handler can read a
// partially copied collection. Source buckets stay intact until verification.
func PrepareIndexedUsers(ctx context.Context, db *mongo.Database, leaseID, owner string) error {
	// The previous poller could have changed bans while this instance waited.
	if _, err := LoadBannedUserCache(ctx, db); err != nil {
		return err
	}
	users := db.Collection("users")
	versions := db.Collection("system_migrations")
	old := bson.M{"_id": bson.M{"$type": "objectId"}}
	err := versions.FindOne(ctx, bson.M{"_id": userSchema, "completed": true}).Err()
	if err == nil {
		// A rollback must never silently reintroduce string buckets.
		err = users.FindOne(ctx, old, options.FindOne().SetProjection(bson.M{"_id": 1}).SetHint("_id_")).Err()
		if err == mongo.ErrNoDocuments {
			return nil
		}
		if err == nil {
			return ErrLegacyStorage
		}
		return err
	}
	if err != mongo.ErrNoDocuments {
		return err
	}

	// Read original buckets first. Duplicate tokens are one account, and a
	// banned ID remains exclusively in the existing ban list.
	buckets := map[bson.ObjectID]string{}
	expected := make(map[int64]bool)
	cur, err := users.Find(ctx, old, options.Find().SetBatchSize(1))
	if err != nil {
		return err
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var row bson.M
		if err := cur.Decode(&row); err != nil {
			return err
		}
		key, ok := row["_id"].(bson.ObjectID)
		raw, valid := row["id"].(string)
		if !ok || !valid || len(row) != 2 {
			return ErrLegacyStorage
		}
		buckets[key] = raw
		if raw == "" {
			continue
		}
		for token := range strings.SplitSeq(raw, ",") {
			id, err := strconv.ParseInt(token, 10, 64)
			if err != nil || id <= 0 || strconv.FormatInt(id, 10) != token {
				return fmt.Errorf("%w: invalid ID in bucket %s", ErrLegacyStorage, key.Hex())
			}
			if !IsBannedCached(id) {
				expected[id] = false
			}
		}
	}
	if err := cur.Err(); err != nil {
		return err
	}
	// A retry may already have persisted some IDs. Never discard an
	// unexpected document just because it wasn't present in a bucket.
	if err := walkIndexedUsers(ctx, users, func(id int64) error {
		if _, ok := expected[id]; (!ok && len(buckets) != 0) || IsBannedCached(id) {
			return ErrLegacyStorage
		}
		expected[id] = true
		return nil
	}); err != nil {
		return err
	}
	ids := make([]int64, 0, len(expected))
	for id := range expected {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	session, err := db.Client().StartSession()
	if err != nil {
		return err
	}
	defer session.EndSession(ctx)
	// Fence every write against a stalled process that lost its lease.
	commit := func(write func(context.Context) error) error {
		_, err := session.WithTransaction(ctx, func(tx context.Context) (any, error) {
			res, err := db.Collection("service_locks").UpdateOne(tx,
				bson.M{"_id": leaseID, "owner": owner, "lease_until": bson.M{"$gt": time.Now().UTC()}},
				bson.M{"$set": bson.M{"user_migration": bson.NewObjectID()}})
			if err != nil {
				return nil, err
			}
			if res.MatchedCount != 1 {
				return nil, fmt.Errorf("polling lease lost during user migration")
			}
			return nil, write(tx)
		}, options.Transaction().SetWriteConcern(writeconcern.Majority()))
		return err
	}
	batch := make([]bson.M, 0, 4000)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		err := commit(func(tx context.Context) error {
			_, err := users.InsertMany(tx, batch)
			return err
		})
		batch = batch[:0]
		return err
	}
	for _, id := range ids {
		if expected[id] {
			continue
		}
		batch = append(batch, bson.M{"_id": id})
		if len(batch) == cap(batch) {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}
	// Compare the exact sorted set, not just the number of inserted rows.
	n := 0
	if err := walkIndexedUsers(ctx, users, func(id int64) error {
		if n >= len(ids) || ids[n] != id {
			return fmt.Errorf("indexed user mismatch at position %d", n)
		}
		n++
		return nil
	}); err != nil {
		return err
	}
	if n != len(ids) {
		return fmt.Errorf("verified %d of %d users", n, len(ids))
	}
	err = commit(func(tx context.Context) error {
		for key, raw := range buckets {
			res, err := users.DeleteOne(tx, bson.M{"_id": key, "id": raw})
			if err != nil {
				return err
			}
			if res.DeletedCount != 1 {
				return fmt.Errorf("user bucket changed during migration")
			}
		}
		if err := users.FindOne(tx, old, options.FindOne().SetProjection(bson.M{"_id": 1})).Err(); err != mongo.ErrNoDocuments {
			if err != nil {
				return err
			}
			return fmt.Errorf("new user bucket during migration")
		}
		if _, err := versions.DeleteOne(tx, bson.M{"_id": "users_comma_string_storage_v2"}); err != nil {
			return err
		}
		if _, err := db.Collection("service_locks").UpdateOne(tx, bson.M{"_id": leaseID, "owner": owner}, bson.M{"$unset": bson.M{"user_migration": ""}}); err != nil {
			return err
		}
		// Keep only the schema version. No job, checkpoint or user list survives.
		_, err := versions.InsertOne(tx, bson.M{"_id": userSchema, "completed": true})
		return err
	})
	if err == nil {
		slog.Info("Verified indexed users and removed legacy buckets", "active_users", n, "buckets", len(buckets))
	}
	return err
}

func walkIndexedUsers(ctx context.Context, users *mongo.Collection, visit func(int64) error) error {
	cur, err := users.Find(ctx, bson.M{"_id": bson.M{"$not": bson.M{"$type": "objectId"}}}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetBatchSize(10000))
	if err != nil {
		return err
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		key := cur.Current.Lookup("_id")
		// A numeric key with legacy fields must never be mistaken for an indexed account.
		if cur.Current.Lookup("id").Type != 0 || cur.Current.Lookup("ids").Type != 0 || cur.Current.Lookup("user_id").Type != 0 || cur.Current.Lookup("banned").Type != 0 {
			return ErrLegacyStorage
		}
		id, ok := key.Int64OK()
		if !ok || id <= 0 {
			return ErrLegacyStorage
		}
		if err := visit(id); err != nil {
			return err
		}
	}
	return cur.Err()
}
