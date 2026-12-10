package services

import (
	"context"

	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// IsOwner reports whether userID is one of the configured bot owners.
func IsOwner(userID int64, settings *config.Settings) bool {
	if settings == nil {
		return false
	}
	for _, id := range settings.OwnerIDs {
		if id == userID {
			return true
		}
	}
	return false
}

// IsOwnerOrModerator checks configured owners first, then MongoDB moderators.
func IsOwnerOrModerator(ctx context.Context, db *mongo.Database, userID int64, settings *config.Settings) (bool, error) {
	if IsOwner(userID, settings) {
		return true, nil
	}
	var doc bson.M
	err := db.Collection("moderators").FindOne(
		ctx,
		bson.M{"user_id": userID},
		options.FindOne().SetProjection(bson.M{"_id": 1}),
	).Decode(&doc)
	if err == mongo.ErrNoDocuments {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// IsBanned reads the process-local banned-ID cache without querying MongoDB.
func IsBanned(userID int64) bool {
	return database.IsBannedCached(userID)
}
