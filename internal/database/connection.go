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

const partialDetailRetention = 30 * 24 * time.Hour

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

	// A partial send is terminal, but its unique request key still prevents
	// replay. Keep that key, status, counts and last update. Never age out an
	// unknown outcome or a resumable checkpoint based on time alone.
	compacted, err := db.Collection("delivery_requests").UpdateMany(ctx, bson.M{
		"status": "partial", "updated_at": bson.M{"$lt": time.Now().UTC().Add(-partialDetailRetention)},
		"sent": bson.M{"$gt": 0}, "failed": bson.M{"$gt": 0}, "resume": bson.M{"$exists": false},
		"request_key": bson.M{"$type": "string", "$ne": ""}, "payload": bson.M{"$exists": true},
	}, bson.M{"$unset": bson.M{"payload": "", "user_id": "", "created_at": "", "last_retry_at": ""}})
	if err != nil {
		return result, err
	}
	result["compacted_partial_requests"] = compacted.ModifiedCount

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

	if err := initializeUserStorage(ctx, d.DB); err != nil {
		return cleanupOnFail(err)
	}
	if !d.InitializeSchema {
		slog.Info("MongoDB ready; schema initialization complete")
		return nil
	}

	if _, err := d.DB.Collection("files").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "key", Value: 1}},
		Options: options.Index().SetUnique(true).SetSparse(true).SetName("key_unique"),
	}); err != nil {
		return cleanupOnFail(err)
	}

	if _, err := d.DB.Collection("settings").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "key", Value: 1}, {Key: "channel", Value: 1}},
		Options: options.Index().SetUnique(true).SetName("key_channel_unique"),
	}); err != nil {
		return cleanupOnFail(err)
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
