package database

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var (
	BannedDocumentID = mustObjectID("000000000000000000000001")

	bannedMu      sync.RWMutex
	bannedUserIDs = make(map[int64]struct{})

	userLocks [256]sync.Mutex
)

func mustObjectID(hex string) bson.ObjectID {
	id, err := bson.ObjectIDFromHex(hex)
	if err != nil {
		panic(err)
	}
	return id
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
		ID string `bson:"id"`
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
	if record.ID != "" {
		for token := range strings.SplitSeq(record.ID, ",") {
			id, err := strconv.ParseInt(token, 10, 64)
			if err != nil || id <= 0 || strconv.FormatInt(id, 10) != token {
				return 0, fmt.Errorf("invalid banned user ID: %w", ErrLegacyStorage)
			}
			next[id] = struct{}{}
		}
	}
	bannedMu.Lock()
	bannedUserIDs = next
	count := len(bannedUserIDs)
	bannedMu.Unlock()
	return count, nil
}

func indexedUser(id int64) bson.M { return bson.M{"_id": id} }

func addActiveUser(ctx context.Context, db *mongo.Database, userID int64) error {
	if userID <= 0 {
		return fmt.Errorf("invalid user ID")
	}
	_, err := db.Collection("users").UpdateOne(ctx, indexedUser(userID),
		bson.M{"$setOnInsert": indexedUser(userID)}, options.UpdateOne().SetUpsert(true))
	return err
}

// RegisterActiveUser saves an active user ID; returns false for cached banned users.
func RegisterActiveUser(ctx context.Context, db *mongo.Database, userID int64) (bool, error) {
	mu := userLock(userID)
	mu.Lock()
	defer mu.Unlock()

	if IsBannedCached(userID) {
		return false, nil
	}
	if err := addActiveUser(ctx, db, userID); err != nil {
		return false, err
	}
	return true, nil
}

// SetUserBanned atomically moves an ID between the active index and the ban list.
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
			if _, err := db.Collection("users").DeleteOne(sessCtx, bson.M{"_id": userID}); err != nil {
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
		if err := addActiveUser(sessCtx, db, userID); err != nil {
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

// CountActiveUsers counts one indexed document per active user.
func CountActiveUsers(ctx context.Context, db *mongo.Database) (int64, error) {
	return db.Collection("users").CountDocuments(ctx, bson.M{}, options.Count().SetHint("_id_"))
}

// CountUserTotals returns (total registered, banned) in a single aggregate command.
func CountUserTotals(ctx context.Context, db *mongo.Database) (int64, int64, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"_id": BannedDocumentID}}},
		{{Key: "$lookup", Value: bson.M{
			"from": "users",
			"pipeline": mongo.Pipeline{
				{{Key: "$count", Value: "total"}},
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

var ErrLegacyStorage = fmt.Errorf("unrecognized user data, migration stopped without removing source records")

// Connection can precede handoff from the old bot. Do not convert users here.
func initializeUserStorage(ctx context.Context, db *mongo.Database) error {
	incompatible := bson.A{bson.M{"user_id": bson.M{"$exists": true}}, bson.M{"ids": bson.M{"$exists": true}}, bson.M{"$expr": bson.M{"$ne": bson.A{bson.M{"$type": "$id"}, "string"}}}}
	for _, name := range []string{"users", "banned_users"} {
		filter := bson.M{"_id": bson.M{"$type": "objectId"}, "$or": incompatible}
		if name == "banned_users" {
			filter = bson.M{"$or": append(incompatible, bson.M{"_id": bson.M{"$ne": BannedDocumentID}})}
		}
		opts := options.FindOne().SetProjection(bson.M{"_id": 1})
		if name == "users" {
			opts.SetHint("_id_")
		}
		err := db.Collection(name).FindOne(ctx, filter, opts).Err()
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
