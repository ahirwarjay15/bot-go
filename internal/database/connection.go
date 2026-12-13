package database

import (
	"context"
	"log/slog"
	"time"

	"github.com/ahirwarjay15/bot-go/internal/config"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

func CleanupCompletedTransients(ctx context.Context, db *mongo.Database) (map[string]int64, error) {
	result := map[string]int64{
		"done_tasks":                 0,
		"done_batch_deliveries":      0,
		"finished_delivery_requests": 0,
		"broadcast_recipients":       0,
		"broadcast_jobs":             0,
	}

	r1, err := db.Collection("tasks").DeleteMany(ctx, bson.M{"status": "done"})
	if err != nil {
		return result, err
	}
	result["done_tasks"] = r1.DeletedCount

	r2, err := db.Collection("delivery_requests").DeleteMany(ctx, bson.M{"status": bson.M{"$in": bson.A{"done", "failed"}}})
	if err != nil {
		return result, err
	}
	result["finished_delivery_requests"] = r2.DeletedCount

	cur, err := db.Collection("broadcast_jobs").Find(
		ctx,
		bson.M{"status": "completed"},
		options.Find().SetProjection(bson.M{"_id": 1}),
	)
	if err != nil {
		return result, err
	}
	defer cur.Close(ctx)

	var completedJobs []any
	for cur.Next(ctx) {
		var row struct {
			ID any `bson:"_id"`
		}
		if err := cur.Decode(&row); err != nil {
			return result, err
		}
		completedJobs = append(completedJobs, row.ID)
	}
	if err := cur.Err(); err != nil {
		return result, err
	}

	if len(completedJobs) > 0 {
		r3, err := db.Collection("broadcast_recipients").DeleteMany(ctx, bson.M{"job_id": bson.M{"$in": completedJobs}})
		if err != nil {
			return result, err
		}
		result["broadcast_recipients"] = r3.DeletedCount

		r4, err := db.Collection("broadcast_jobs").DeleteMany(ctx, bson.M{"_id": bson.M{"$in": completedJobs}})
		if err != nil {
			return result, err
		}
		result["broadcast_jobs"] = r4.DeletedCount
	}
	return result, nil
}

type Database struct {
	Settings               *config.Settings
	InitializeSchema       bool
	RecoverInterruptedJobs bool
	Client                 *mongo.Client
	DB                     *mongo.Database
}

func NewDatabase(settings *config.Settings, initializeSchema, recoverInterruptedJobs bool) *Database {
	return &Database{
		Settings:               settings,
		InitializeSchema:       initializeSchema,
		RecoverInterruptedJobs: recoverInterruptedJobs,
	}
}

func (d *Database) Connect(ctx context.Context) error {
	clientOpts := options.Client().
		ApplyURI(d.Settings.MongoDBURI).
		SetAppName("File-Bot").
		SetServerSelectionTimeout(8 * time.Second).
		SetConnectTimeout(8 * time.Second).
		SetRetryWrites(true).
		SetBSONOptions(&options.BSONOptions{DefaultDocumentM: true})

	client, err := mongo.Connect(clientOpts)
	if err != nil {
		return err
	}
	d.Client = client

	cleanupOnFail := func(cause error) error {
		_ = d.Close(context.Background())
		slog.Error("MongoDB startup check failed", "err", cause)
		return cause
	}

	if err := d.Client.Ping(ctx, readpref.Primary()); err != nil {
		return cleanupOnFail(err)
	}
	d.DB = d.Client.Database(d.Settings.MongoDBDBName)

	if _, err := MigrateUserStorage(ctx, d.DB); err != nil {
		return cleanupOnFail(err)
	}
	if !d.InitializeSchema {
		slog.Info("MongoDB ready; schema initialization complete")
		return nil
	}

	fileIdx, err := indexNames(ctx, d.DB.Collection("files"))
	if err != nil {
		return cleanupOnFail(err)
	}
	if _, exists := fileIdx["file_key_1"]; exists {
		if err := d.DB.Collection("files").Indexes().DropOne(ctx, "file_key_1"); err != nil {
			return cleanupOnFail(err)
		}
	}
	if _, err := d.DB.Collection("files").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "key", Value: 1}},
		Options: options.Index().SetUnique(true).SetSparse(true).SetName("key_unique"),
	}); err != nil {
		return cleanupOnFail(err)
	}

	settingsIdx, err := indexNames(ctx, d.DB.Collection("settings"))
	if err != nil {
		return cleanupOnFail(err)
	}
	if _, err := d.DB.Collection("settings").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "key", Value: 1}, {Key: "channel", Value: 1}},
		Options: options.Index().SetUnique(true).SetName("key_channel_unique"),
	}); err != nil {
		return cleanupOnFail(err)
	}
	for idxName, info := range settingsIdx {
		if idxName == "_id_" {
			continue
		}
		isUnique, _ := info["unique"].(bool)
		if !isUnique {
			continue
		}
		if keyDoc, ok := info["key"].(bson.D); ok && len(keyDoc) == 1 && keyDoc[0].Key == "key" {
			if err := d.DB.Collection("settings").Indexes().DropOne(ctx, idxName); err != nil {
				return cleanupOnFail(err)
			}
		} else if keyMap, ok := info["key"].(bson.M); ok && len(keyMap) == 1 {
			if _, hasKey := keyMap["key"]; hasKey {
				if err := d.DB.Collection("settings").Indexes().DropOne(ctx, idxName); err != nil {
					return cleanupOnFail(err)
				}
			}
		}
	}

	if _, err := d.DB.Collection("moderators").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "user_id", Value: 1}},
		Options: options.Index().SetUnique(true),
	}); err != nil {
		return cleanupOnFail(err)
	}
	if _, err := d.DB.Collection("tasks").Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "status", Value: 1}, {Key: "deadline", Value: 1}}},
		{Keys: bson.D{{Key: "status", Value: 1}, {Key: "exhausted_at", Value: 1}}},
		{Keys: bson.D{{Key: "request_key", Value: 1}}, Options: options.Index().SetUnique(true).SetSparse(true)},
	}); err != nil {
		return cleanupOnFail(err)
	}
	if _, err := d.DB.Collection("delivery_requests").Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "request_key", Value: 1}}, Options: options.Index().SetUnique(true)},
		{Keys: bson.D{{Key: "status", Value: 1}, {Key: "updated_at", Value: 1}}},
	}); err != nil {
		return cleanupOnFail(err)
	}

	fjIdx, err := indexNames(ctx, d.DB.Collection("force_join_links"))
	if err != nil {
		return cleanupOnFail(err)
	}
	for _, obs := range []string{"user_chat_unique", "user_chat_lookup", "temporary_link_ttl"} {
		if _, exists := fjIdx[obs]; exists {
			if err := d.DB.Collection("force_join_links").Indexes().DropOne(ctx, obs); err != nil {
				return cleanupOnFail(err)
			}
		}
	}
	if _, err := d.DB.Collection("force_join_links").Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "channel", Value: 1}}, Options: options.Index().SetName("channel_lookup")},
		{Keys: bson.D{{Key: "invite_link", Value: 1}}, Options: options.Index().SetUnique(true).SetName("invite_link_unique")},
	}); err != nil {
		return cleanupOnFail(err)
	}

	if _, err := d.DB.Collection("broadcast_drafts").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "admin_id", Value: 1}},
		Options: options.Index().SetUnique(true),
	}); err != nil {
		return cleanupOnFail(err)
	}
	if _, err := d.DB.Collection("broadcast_jobs").Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "draft_id", Value: 1}}, Options: options.Index().SetUnique(true)},
		{Keys: bson.D{{Key: "status", Value: 1}, {Key: "created_at", Value: 1}}},
	}); err != nil {
		return cleanupOnFail(err)
	}
	recipientIndexes, err := indexNames(ctx, d.DB.Collection("broadcast_recipients"))
	if err != nil {
		return cleanupOnFail(err)
	}
	if _, exists := recipientIndexes["job_id_1_status_1"]; exists {
		if err := d.DB.Collection("broadcast_recipients").Indexes().DropOne(ctx, "job_id_1_status_1"); err != nil {
			return cleanupOnFail(err)
		}
	}
	if _, err := d.DB.Collection("broadcast_recipients").Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "job_id", Value: 1}, {Key: "user_id", Value: 1}}, Options: options.Index().SetUnique(true)},
		{Keys: bson.D{{Key: "job_id", Value: 1}, {Key: "status", Value: 1}, {Key: "user_id", Value: 1}}, Options: options.Index().SetName("job_status_user")},
		{Keys: bson.D{{Key: "job_id", Value: 1}, {Key: "status", Value: 1}, {Key: "retry_at", Value: 1}}, Options: options.Index().SetName("job_status_retry_at")},
	}); err != nil {
		return cleanupOnFail(err)
	}

	if d.RecoverInterruptedJobs {
		staleBefore := time.Now().UTC().Add(-10 * time.Minute)
		staleClaim := bson.M{
			"status": "processing",
			"$or": bson.A{
				bson.M{"claimed_at": bson.M{"$lte": staleBefore}},
				bson.M{"worker_claimed_at": bson.M{"$lte": staleBefore}},
				bson.M{"updated_at": bson.M{"$lte": staleBefore}},
				bson.M{"$and": bson.A{
					bson.M{"claimed_at": bson.M{"$exists": false}},
					bson.M{"worker_claimed_at": bson.M{"$exists": false}},
					bson.M{"updated_at": bson.M{"$exists": false}},
					bson.M{"created_at": bson.M{"$lte": staleBefore}},
				}},
			},
		}
		res, err := d.DB.Collection("tasks").UpdateMany(ctx, staleClaim, bson.M{
			"$set": bson.M{
				"status":       "pending",
				"recovered_at": time.Now().UTC(),
			},
		})
		if err != nil {
			return cleanupOnFail(err)
		}
		slog.Info("Stale job recovery complete", "expiry_tasks", res.ModifiedCount)
	} else {
		slog.Info("Worker-owned job recovery skipped for this process role")
	}

	return nil
}

func (d *Database) Close(ctx context.Context) error {
	if d.Client != nil {
		err := d.Client.Disconnect(ctx)
		d.Client = nil
		d.DB = nil
		return err
	}
	return nil
}
