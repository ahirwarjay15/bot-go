package database

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	MaxUsersPerDocument = 100_000
	UserMigrationID     = "users_comma_string_storage_v2"
)

var (
	BannedDocumentID = mustObjectID("000000000000000000000001")

	bannedMu      sync.RWMutex
	bannedUserIDs = make(map[int64]struct{})

	userLocks     [256]sync.Mutex
	newBucketLock sync.Mutex
)

func mustObjectID(hex string) bson.ObjectID {
	id, err := bson.ObjectIDFromHex(hex)
	if err != nil {
		panic(err)
	}
	return id
}

func splitIDs(value any) []string {
	switch v := value.(type) {
	case string:
		if v == "" {
			return nil
		}
		parts := strings.Split(v, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if p != "" {
				out = append(out, p)
			}
		}
		return out
	case bson.A:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s := fmt.Sprint(item)
			if s != "" && s != "<nil>" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s := fmt.Sprint(item)
			if s != "" && s != "<nil>" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if item != "" {
				out = append(out, item)
			}
		}
		return out
	default:
		return nil
	}
}

func idPattern(userID int64) string {
	return fmt.Sprintf(`(?:^|,)%s(?:,|$)`, regexp.QuoteMeta(strconv.FormatInt(userID, 10)))
}

func joinWithoutIDExpression(userID int64) bson.M {
	uidStr := strconv.FormatInt(userID, 10)
	return bson.M{
		"$reduce": bson.M{
			"input": bson.M{
				"$filter": bson.M{
					"input": bson.M{"$split": bson.A{bson.M{"$ifNull": bson.A{"$id", ""}}, ","}},
					"as":    "uid",
					"cond": bson.M{
						"$and": bson.A{
							bson.M{"$ne": bson.A{"$$uid", ""}},
							bson.M{"$ne": bson.A{"$$uid", uidStr}},
						},
					},
				},
			},
			"initialValue": "",
			"in": bson.M{
				"$cond": bson.A{
					bson.M{"$eq": bson.A{"$$value", ""}},
					"$$this",
					bson.M{"$concat": bson.A{"$$value", ",", "$$this"}},
				},
			},
		},
	}
}

func countIDsExpression() bson.M {
	return bson.M{
		"$cond": bson.A{
			bson.M{"$eq": bson.A{bson.M{"$ifNull": bson.A{"$id", ""}}, ""}},
			0,
			bson.M{"$size": bson.M{"$split": bson.A{"$id", ","}}},
		},
	}
}

func userLock(userID int64) *sync.Mutex {
	idx := userID % int64(len(userLocks))
	if idx < 0 {
		idx = -idx
	}
	return &userLocks[idx]
}

// IsBannedCached reads the process-local banned-ID cache without querying MongoDB.
func IsBannedCached(userID int64) bool {
	bannedMu.RLock()
	_, ok := bannedUserIDs[userID]
	bannedMu.RUnlock()
	return ok
}

// LoadBannedUserCache loads the comma-separated banned-ID string into memory.
func LoadBannedUserCache(ctx context.Context, db *mongo.Database) (int, error) {
	var record struct {
		ID any `bson:"id"`
	}
	err := db.Collection("banned_users").FindOne(
		ctx,
		bson.M{"_id": BannedDocumentID},
		options.FindOne().SetProjection(bson.M{"id": 1}),
	).Decode(&record)
	if err != nil && err != mongo.ErrNoDocuments {
		return 0, err
	}

	next := make(map[int64]struct{})
	for _, s := range splitIDs(record.ID) {
		if id, parseErr := strconv.ParseInt(s, 10, 64); parseErr == nil {
			next[id] = struct{}{}
		}
	}
	bannedMu.Lock()
	bannedUserIDs = next
	count := len(bannedUserIDs)
	bannedMu.Unlock()
	return count, nil
}

func addActiveUser(ctx context.Context, db *mongo.Database, userID int64) (bool, error) {
	token := strconv.FormatInt(userID, 10)
	var existing bson.M
	err := db.Collection("users").FindOne(
		ctx,
		bson.M{"id": bson.M{"$regex": idPattern(userID)}},
		options.FindOne().SetProjection(bson.M{"_id": 1}),
	).Decode(&existing)
	if err == nil {
		return false, nil
	}
	if err != mongo.ErrNoDocuments {
		return false, err
	}

	capacityFilter := bson.M{
		"$expr": bson.M{"$lt": bson.A{countIDsExpression(), MaxUsersPerDocument}},
	}
	updatePipeline := mongo.Pipeline{
		{{Key: "$set", Value: bson.M{
			"id": bson.M{
				"$cond": bson.A{
					bson.M{"$eq": bson.A{bson.M{"$ifNull": bson.A{"$id", ""}}, ""}},
					token,
					bson.M{"$concat": bson.A{"$id", ",", token}},
				},
			},
		}}},
	}

	newBucketLock.Lock()
	defer newBucketLock.Unlock()

	res, err := db.Collection("users").UpdateOne(ctx, capacityFilter, updatePipeline)
	if err != nil {
		return false, err
	}
	if res.MatchedCount > 0 {
		return true, nil
	}
	_, err = db.Collection("users").InsertOne(ctx, bson.M{
		"_id": bson.NewObjectID(),
		"id":  token,
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

// RegisterActiveUser saves an active user ID; returns false for cached banned users.
func RegisterActiveUser(ctx context.Context, db *mongo.Database, userID int64) (bool, error) {
	mu := userLock(userID)
	mu.Lock()
	defer mu.Unlock()

	if IsBannedCached(userID) {
		return false, nil
	}
	if _, err := addActiveUser(ctx, db, userID); err != nil {
		return false, err
	}
	return true, nil
}

// SetUserBanned atomically moves an ID between active and banned buckets.
func SetUserBanned(ctx context.Context, db *mongo.Database, userID int64, banned bool) (bool, error) {
	mu := userLock(userID)
	mu.Lock()
	defer mu.Unlock()

	token := strconv.FormatInt(userID, 10)
	pattern := idPattern(userID)

	session, err := db.Client().StartSession()
	if err != nil {
		return false, err
	}
	defer session.EndSession(ctx)

	changed := false
	_, err = session.WithTransaction(ctx, func(sessCtx context.Context) (any, error) {
		if banned {
			if IsBannedCached(userID) {
				changed = false
				return nil, nil
			}
			_, err := db.Collection("users").UpdateMany(
				sessCtx,
				bson.M{"id": bson.M{"$regex": pattern}},
				mongo.Pipeline{{{Key: "$set", Value: bson.M{"id": joinWithoutIDExpression(userID)}}}},
			)
			if err != nil {
				return nil, err
			}
			if _, err := db.Collection("users").DeleteMany(sessCtx, bson.M{"id": ""}); err != nil {
				return nil, err
			}
			banPipeline := mongo.Pipeline{
				{{Key: "$set", Value: bson.M{
					"id": bson.M{
						"$cond": bson.A{
							bson.M{
								"$or": bson.A{
									bson.M{"$eq": bson.A{bson.M{"$ifNull": bson.A{"$id", ""}}, ""}},
									bson.M{"$not": bson.A{bson.M{"$in": bson.A{token, bson.M{"$split": bson.A{"$id", ","}}}}}},
								},
							},
							bson.M{
								"$cond": bson.A{
									bson.M{"$eq": bson.A{bson.M{"$ifNull": bson.A{"$id", ""}}, ""}},
									token,
									bson.M{"$concat": bson.A{"$id", ",", token}},
								},
							},
							"$id",
						},
					},
				}}},
			}
			if _, err := db.Collection("banned_users").UpdateOne(
				sessCtx,
				bson.M{"_id": BannedDocumentID},
				banPipeline,
				options.UpdateOne().SetUpsert(true),
			); err != nil {
				return nil, err
			}
			if _, err := db.Collection("broadcast_recipients").UpdateMany(
				sessCtx,
				bson.M{"user_id": userID, "status": "pending"},
				bson.M{"$set": bson.M{
					"status":      "skipped_banned",
					"finished_at": time.Now().UTC(),
				}},
			); err != nil {
				return nil, err
			}
			changed = true
			return nil, nil
		}

		res, err := db.Collection("banned_users").UpdateOne(
			sessCtx,
			bson.M{"_id": BannedDocumentID, "id": bson.M{"$regex": pattern}},
			mongo.Pipeline{{{Key: "$set", Value: bson.M{"id": joinWithoutIDExpression(userID)}}}},
		)
		if err != nil {
			return nil, err
		}
		if res.MatchedCount == 0 {
			changed = false
			return nil, nil
		}
		if _, err := addActiveUser(sessCtx, db, userID); err != nil {
			return nil, err
		}
		changed = true
		return nil, nil
	})
	if err != nil {
		return false, err
	}
	if !changed {
		return false, nil
	}

	bannedMu.Lock()
	if banned {
		bannedUserIDs[userID] = struct{}{}
	} else {
		delete(bannedUserIDs, userID)
	}
	bannedMu.Unlock()
	return true, nil
}

// CountActiveUsers counts comma-delimited active user IDs across all buckets.
func CountActiveUsers(ctx context.Context, db *mongo.Database) (int64, error) {
	cur, err := db.Collection("users").Aggregate(ctx, mongo.Pipeline{
		{{Key: "$group", Value: bson.M{"_id": nil, "total": bson.M{"$sum": countIDsExpression()}}}},
	})
	if err != nil {
		return 0, err
	}
	defer cur.Close(ctx)
	var rows []struct {
		Total int64 `bson:"total"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	return rows[0].Total, nil
}

// CountUserTotals returns (total registered, banned) in a single aggregate command.
func CountUserTotals(ctx context.Context, db *mongo.Database) (int64, int64, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"_id": BannedDocumentID}}},
		{{Key: "$lookup", Value: bson.M{
			"from": "users",
			"pipeline": mongo.Pipeline{
				{{Key: "$group", Value: bson.M{"_id": nil, "total": bson.M{"$sum": countIDsExpression()}}}},
			},
			"as": "active",
		}}},
		{{Key: "$project", Value: bson.M{
			"_id": 0,
			"total": bson.M{"$add": bson.A{
				bson.M{"$ifNull": bson.A{bson.M{"$arrayElemAt": bson.A{"$active.total", 0}}, 0}},
				countIDsExpression(),
			}},
			"banned": countIDsExpression(),
		}}},
	}
	cur, err := db.Collection("banned_users").Aggregate(ctx, pipeline)
	if err != nil {
		return 0, 0, err
	}
	defer cur.Close(ctx)
	var rows []struct {
		Total  int64 `bson:"total"`
		Banned int64 `bson:"banned"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return 0, 0, err
	}
	if len(rows) == 0 {
		return 0, 0, nil
	}
	return rows[0].Total, rows[0].Banned, nil
}

func indexNames(ctx context.Context, coll *mongo.Collection) (map[string]bson.M, error) {
	cur, err := coll.Indexes().List(ctx)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	out := make(map[string]bson.M)
	for cur.Next(ctx) {
		var doc bson.M
		if err := cur.Decode(&doc); err != nil {
			return nil, err
		}
		if name, ok := doc["name"].(string); ok {
			out[name] = doc
		}
	}
	return out, cur.Err()
}

var ErrLegacyStorage = fmt.Errorf("legacy user storage requires operator review before migration")

// initializeUserStorage never rewrites collections to repair a missing marker.
// Legacy user buckets need an approved, backed-up migration before polling.
// Serving with a partly loaded ban list would be unsafe.
func initializeUserStorage(ctx context.Context, db *mongo.Database) error {
	for _, name := range []string{"users", "banned_users"} {
		incompatible := bson.A{bson.M{"user_id": bson.M{"$exists": true}}, bson.M{"ids": bson.M{"$exists": true}}, bson.M{"$expr": bson.M{"$ne": bson.A{bson.M{"$type": "$id"}, "string"}}}}
		if name == "banned_users" {
			incompatible = append(incompatible, bson.M{"_id": bson.M{"$ne": BannedDocumentID}})
		}
		err := db.Collection(name).FindOne(ctx, bson.M{"$or": incompatible}, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
		if err == nil {
			return fmt.Errorf("%s: %w", name, ErrLegacyStorage)
		}
		if err != mongo.ErrNoDocuments {
			return err
		}
	}
	if _, err := db.Collection("banned_users").UpdateOne(ctx, bson.M{"_id": BannedDocumentID}, bson.M{"$setOnInsert": bson.M{"id": ""}}, options.UpdateOne().SetUpsert(true)); err != nil {
		return err
	}
	_, err := LoadBannedUserCache(ctx, db)
	return err
}

// MigrateUserStorage converts legacy user/ban representations to comma-separated strings.
func MigrateUserStorage(ctx context.Context, db *mongo.Database) (int64, error) {
	var oldUsers, oldBans int64
	for {
		var marker struct {
			Completed bool `bson:"completed"`
		}
		markerErr := db.Collection("system_migrations").FindOne(ctx, bson.M{"_id": UserMigrationID}).Decode(&marker)
		hasMarker := markerErr == nil && marker.Completed

		var err error
		oldUsers, err = db.Collection("users").CountDocuments(ctx, bson.M{
			"$or": bson.A{
				bson.M{"ids": bson.M{"$exists": true}},
				bson.M{"user_id": bson.M{"$exists": true}},
			},
		})
		if err != nil {
			return 0, err
		}
		oldBans, err = db.Collection("banned_users").CountDocuments(ctx, bson.M{
			"ids": bson.M{"$exists": true},
		})
		if err != nil {
			return 0, err
		}
		if hasMarker && oldUsers == 0 && oldBans == 0 {
			break
		}

		now := time.Now().UTC()
		lockToken := strings.ReplaceAll(uuid.NewString(), "-", "")
		staleBefore := now.Add(-2 * time.Minute)
		var claim struct {
			LockToken string `bson:"lock_token"`
		}
		err = db.Collection("system_migrations").FindOneAndUpdate(
			ctx,
			bson.M{
				"_id": UserMigrationID,
				"$or": bson.A{
					bson.M{"status": bson.M{"$ne": "running"}},
					bson.M{"started_at": bson.M{"$lte": staleBefore}},
				},
			},
			bson.M{"$set": bson.M{
				"status":     "running",
				"started_at": now,
				"lock_token": lockToken,
				"completed":  false,
			}},
			options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After),
		).Decode(&claim)
		ownsLock := err == nil && claim.LockToken == lockToken
		if err != nil && !mongo.IsDuplicateKeyError(err) && err != mongo.ErrNoDocuments {
			return 0, err
		}
		if !ownsLock {
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-time.After(1 * time.Second):
			}
			continue
		}

		runErr := func() error {
			for _, pair := range []struct {
				coll     *mongo.Collection
				obsolete []string
			}{
				{db.Collection("users"), []string{"active_user_ids_unique", "ids_1"}},
				{db.Collection("banned_users"), []string{"banned_user_ids_unique", "ids_1"}},
			} {
				info, err := indexNames(ctx, pair.coll)
				if err != nil {
					return err
				}
				for _, idx := range pair.obsolete {
					if _, exists := info[idx]; exists {
						if err := pair.coll.Indexes().DropOne(ctx, idx); err != nil {
							return err
						}
					}
				}
			}

			session, err := db.Client().StartSession()
			if err != nil {
				return err
			}
			defer session.EndSession(ctx)

			_, err = session.WithTransaction(ctx, func(sessCtx context.Context) (any, error) {
				uCur, err := db.Collection("users").Find(sessCtx, bson.M{})
				if err != nil {
					return nil, err
				}
				var userDocs []bson.M
				if err := uCur.All(sessCtx, &userDocs); err != nil {
					return nil, err
				}

				bCur, err := db.Collection("banned_users").Find(sessCtx, bson.M{})
				if err != nil {
					return nil, err
				}
				var banDocs []bson.M
				if err := bCur.All(sessCtx, &banDocs); err != nil {
					return nil, err
				}

				activeSet := make(map[string]struct{})
				bannedSet := make(map[string]struct{})

				for _, rec := range userDocs {
					if uidVal, hasUID := rec["user_id"]; hasUID && uidVal != nil {
						s := fmt.Sprint(uidVal)
						if b, ok := rec["banned"].(bool); ok && b {
							bannedSet[s] = struct{}{}
						} else {
							activeSet[s] = struct{}{}
						}
					} else {
						for _, s := range splitIDs(rec["id"]) {
							activeSet[s] = struct{}{}
						}
						for _, s := range splitIDs(rec["ids"]) {
							activeSet[s] = struct{}{}
						}
					}
				}
				for _, rec := range banDocs {
					for _, s := range splitIDs(rec["id"]) {
						bannedSet[s] = struct{}{}
					}
					for _, s := range splitIDs(rec["ids"]) {
						bannedSet[s] = struct{}{}
					}
				}
				for s := range bannedSet {
					delete(activeSet, s)
				}

				sortNumStrings := func(m map[string]struct{}) []string {
					out := make([]string, 0, len(m))
					for s := range m {
						out = append(out, s)
					}
					sort.Slice(out, func(i, j int) bool {
						ai, _ := strconv.ParseInt(out[i], 10, 64)
						aj, _ := strconv.ParseInt(out[j], 10, 64)
						return ai < aj
					})
					return out
				}

				orderedActive := sortNumStrings(activeSet)
				orderedBanned := sortNumStrings(bannedSet)

				if _, err := db.Collection("users").DeleteMany(sessCtx, bson.M{}); err != nil {
					return nil, err
				}
				for offset := 0; offset < len(orderedActive); offset += MaxUsersPerDocument {
					end := offset + MaxUsersPerDocument
					if end > len(orderedActive) {
						end = len(orderedActive)
					}
					if _, err := db.Collection("users").InsertOne(sessCtx, bson.M{
						"_id": bson.NewObjectID(),
						"id":  strings.Join(orderedActive[offset:end], ","),
					}); err != nil {
						return nil, err
					}
				}

				if _, err := db.Collection("banned_users").DeleteMany(sessCtx, bson.M{}); err != nil {
					return nil, err
				}
				if _, err := db.Collection("banned_users").InsertOne(sessCtx, bson.M{
					"_id": BannedDocumentID,
					"id":  strings.Join(orderedBanned, ","),
				}); err != nil {
					return nil, err
				}

				_, err = db.Collection("system_migrations").UpdateOne(
					sessCtx,
					bson.M{"_id": UserMigrationID},
					bson.M{
						"$set": bson.M{
							"status":       "completed",
							"completed":    true,
							"completed_at": time.Now().UTC(),
							"active_users": len(orderedActive),
							"banned_users": len(orderedBanned),
						},
						"$unset": bson.M{"lock_token": ""},
					},
				)
				return nil, err
			})
			return err
		}()

		if runErr != nil {
			_, _ = db.Collection("system_migrations").UpdateOne(
				ctx,
				bson.M{"_id": UserMigrationID},
				bson.M{
					"$set":   bson.M{"status": "failed", "failed_at": time.Now().UTC()},
					"$unset": bson.M{"lock_token": ""},
				},
			)
			return 0, runErr
		}
		break
	}

	if _, err := db.Collection("banned_users").UpdateOne(
		ctx,
		bson.M{"_id": BannedDocumentID},
		bson.M{"$setOnInsert": bson.M{"id": ""}},
		options.UpdateOne().SetUpsert(true),
	); err != nil {
		return 0, err
	}
	if _, err := LoadBannedUserCache(ctx, db); err != nil {
		return 0, err
	}
	return oldUsers + oldBans, nil
}
