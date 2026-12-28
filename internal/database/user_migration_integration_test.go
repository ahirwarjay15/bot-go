//go:build integration

package database

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func migrationFixture(t *testing.T) *mongo.Database {
	t.Helper()
	c, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27099/?replicaSet=local"))
	if err != nil {
		t.Fatal(err)
	}
	db := c.Database("fixture_" + bson.NewObjectID().Hex())
	t.Cleanup(func() { db.Drop(context.Background()); c.Disconnect(context.Background()) })
	if _, err := db.Collection("service_locks").InsertOne(t.Context(), bson.M{"_id": "poll", "owner": "active", "lease_until": time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := initializeUserStorage(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestIndexedUsersMigration(t *testing.T) {
	ctx := t.Context()
	db := migrationFixture(t)
	users := db.Collection("users")
	const first int64 = 6000000000
	var raw strings.Builder
	for i := range 100000 {
		if i > 0 {
			raw.WriteByte(',')
		}
		raw.WriteString(strconv.FormatInt(first+int64(i), 10))
	}
	// Cross a full bucket, overlap IDs, include a banned user, and simulate
	// a restart after some indexed documents were already committed.
	if _, err := users.InsertMany(ctx, []bson.M{{"id": raw.String()}, {"id": "6000000001,6000100000,6000100001"}, {"_id": first}, {"_id": first + 2}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("banned_users").UpdateOne(ctx, bson.M{"_id": BannedDocumentID}, bson.M{"$set": bson.M{"id": "6000100001"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("system_migrations").InsertOne(ctx, bson.M{"_id": "users_comma_string_storage_v2", "completed": true}); err != nil {
		t.Fatal(err)
	}
	if err := PrepareIndexedUsers(ctx, db, "poll", "wrong"); err == nil {
		t.Fatal("accepted expired ownership")
	}
	if n, err := users.CountDocuments(ctx, bson.M{}); err != nil || n != 4 {
		t.Fatal(n, err)
	}
	if err := PrepareIndexedUsers(ctx, db, "poll", "active"); err != nil {
		t.Fatal(err)
	}
	if err := initializeUserStorage(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := PrepareIndexedUsers(ctx, db, "poll", "active"); err != nil {
		t.Fatal(err)
	}
	if n, err := db.Collection("system_migrations").CountDocuments(ctx, bson.M{}); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := CountActiveUsers(ctx, db); n != 100001 || err != nil {
		t.Fatal(n, err)
	}
	if total, banned, err := CountUserTotals(ctx, db); total != 100002 || banned != 1 || err != nil {
		t.Fatal(total, banned, err)
	}
	want := first
	if err := walkIndexedUsers(ctx, users, func(id int64) error {
		if id != want {
			t.Fatalf("missing %d, found %d", want, id)
		}
		want++
		return nil
	}); err != nil || want != first+100001 {
		t.Fatal(err, want)
	}
	if ok, err := RegisterActiveUser(ctx, db, first+100001); ok || err != nil {
		t.Fatal("ban lost", err)
	}
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			if ok, err := RegisterActiveUser(ctx, db, first+100002); !ok || err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for _, ban := range []bool{true, false} {
		if ok, err := SetUserBanned(ctx, db, first, ban); !ok || err != nil || IsBannedCached(first) != ban {
			t.Fatal(ok, err)
		}
		if n, err := users.CountDocuments(ctx, bson.M{"_id": first}); err != nil || (n == 0) != ban {
			t.Fatal(n, err)
		}
	}
	if n, err := CountActiveUsers(ctx, db); n != 100002 || err != nil {
		t.Fatal(n, err)
	}
	// A completed migration must not import legacy documents a second time.
	if _, err := users.InsertOne(ctx, bson.M{"id": "456"}); err != nil {
		t.Fatal(err)
	}
	if err := PrepareIndexedUsers(ctx, db, "poll", "active"); !errors.Is(err, ErrLegacyStorage) {
		t.Fatal(err)
	}
	if err := users.FindOne(ctx, bson.M{"_id": int64(456)}).Err(); err != mongo.ErrNoDocuments {
		t.Fatal(err)
	}
}

func TestIndexedUsersFailureRecovery(t *testing.T) {
	ctx := t.Context()
	db := migrationFixture(t)
	users := db.Collection("users")
	key := bson.NewObjectID()
	if _, err := users.InsertOne(ctx, bson.M{"_id": key, "id": "11,invalid,12"}); err != nil {
		t.Fatal(err)
	}
	if err := PrepareIndexedUsers(ctx, db, "poll", "active"); !errors.Is(err, ErrLegacyStorage) {
		t.Fatal(err)
	}
	if _, err := users.UpdateOne(ctx, bson.M{"_id": key}, bson.M{"$set": bson.M{"id": "11,12"}}); err != nil {
		t.Fatal(err)
	}
	versions := db.Collection("system_migrations")
	if _, err := versions.InsertOne(ctx, bson.M{"_id": userSchema, "completed": false}); err != nil {
		t.Fatal(err)
	}
	if err := PrepareIndexedUsers(ctx, db, "poll", "active"); !mongo.IsDuplicateKeyError(err) {
		t.Fatal(err)
	}
	if err := users.FindOne(ctx, bson.M{"_id": key, "id": "11,12"}).Err(); err != nil {
		t.Fatal("cleanup did not roll back", err)
	}
	if _, err := versions.DeleteOne(ctx, bson.M{"_id": userSchema}); err != nil {
		t.Fatal(err)
	}
	if err := PrepareIndexedUsers(ctx, db, "poll", "active"); err != nil {
		t.Fatal(err)
	}
	if n, err := CountActiveUsers(ctx, db); n != 2 || err != nil {
		t.Fatal(n, err)
	}
}

func TestIndexedUsersEmptyAndUnexpectedData(t *testing.T) {
	ctx := t.Context()
	db := migrationFixture(t)
	for range 2 {
		if err := PrepareIndexedUsers(ctx, db, "poll", "active"); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := CountActiveUsers(ctx, db); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	if err := db.Collection("service_locks").FindOne(ctx, bson.M{"_id": "poll", "user_migration": bson.M{"$exists": false}}).Err(); err != nil {
		t.Fatal(err)
	}
	db = migrationFixture(t)
	if _, err := db.Collection("users").InsertOne(ctx, bson.M{"_id": int64(555), "id": "10,20"}); err != nil {
		t.Fatal(err)
	}
	if err := PrepareIndexedUsers(ctx, db, "poll", "active"); !errors.Is(err, ErrLegacyStorage) {
		t.Fatal(err)
	}
}
