package services

import (
	"github.com/ahirwarjay15/bot-go/internal/config"
	"github.com/ahirwarjay15/bot-go/internal/database"
)

// IsOwner reports whether userID is one of the configured bot owners.
func IsOwner(userID int64, settings *config.Settings) bool {
	if userID <= 0 || settings == nil {
		return false
	}
	for _, id := range settings.OwnerIDs {
		if id == userID {
			return true
		}
	}
	return false
}

// IsBanned reads the process-local banned-ID cache without querying MongoDB.
func IsBanned(userID int64) bool {
	return database.IsBannedCached(userID)
}
