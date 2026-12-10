package config

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/joho/godotenv"
)

var (
	numberedOwnerRe = regexp.MustCompile(`^OWNER_ID_(\d+)$`)
	once            sync.Once
	cachedSettings  *Settings
	cachedErr       error
)

// Settings mirrors app/config.py with identical env aliases and validation.
type Settings struct {
	BotToken          string
	OwnerIDs          []int64
	MongoDBURI        string
	MongoDBDBName     string
	SourceChannelID   *int64
	ForceJoinChannels []string
	LogLevel          string
}

// OwnerID returns the primary owner ID (backward-compatible legacy accessor).
func (s *Settings) OwnerID() int64 {
	if len(s.OwnerIDs) == 0 {
		return 0
	}
	return s.OwnerIDs[0]
}

// ParseOwnerIDs parses comma-separated positive integer Telegram user IDs.
func ParseOwnerIDs(raw string) ([]int64, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[int64]struct{}, len(parts))
	out := make([]int64, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		id, err := strconv.ParseInt(p, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid owner id %q: %w", p, err)
		}
		if id <= 0 {
			return nil, errors.New("Owner IDs must be positive integers")
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out, nil
}

func lookupEnvInsensitive(key string) (string, bool) {
	if value, ok := os.LookupEnv(key); ok {
		return value, true
	}
	for _, entry := range os.Environ() {
		name, value, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(name, key) {
			return value, true
		}
	}
	return "", false
}

// Load reads and validates configuration from .env and process environment.
func Load() (*Settings, error) {
	_ = godotenv.Load()

	botTokenRaw, _ := lookupEnvInsensitive("BOT_TOKEN")
	botToken := strings.TrimSpace(botTokenRaw)
	if botToken == "" {
		return nil, errors.New("BOT_TOKEN is required")
	}
	mongoURIRaw, _ := lookupEnvInsensitive("MONGODB_URI")
	mongoURI := strings.TrimSpace(mongoURIRaw)
	if mongoURI == "" {
		return nil, errors.New("MONGODB_URI is required")
	}
	dbNameRaw, _ := lookupEnvInsensitive("MONGODB_DB_NAME")
	dbName := strings.TrimSpace(dbNameRaw)
	if dbName == "" {
		return nil, errors.New("MONGODB_DB_NAME is required")
	}

	var rawOwners []int64
	for _, key := range []string{"OWNER_IDS", "OWNER_ID"} {
		if v, ok := lookupEnvInsensitive(key); ok && v != "" {
			parsed, err := ParseOwnerIDs(v)
			if err != nil {
				return nil, err
			}
			rawOwners = append(rawOwners, parsed...)
		}
	}

	type numberedEnv struct {
		idx int
		val string
	}
	var numbered []numberedEnv
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if m := numberedOwnerRe.FindStringSubmatch(strings.ToUpper(k)); m != nil {
			idx, _ := strconv.Atoi(m[1])
			numbered = append(numbered, numberedEnv{idx: idx, val: v})
		}
	}
	sort.Slice(numbered, func(i, j int) bool { return numbered[i].idx < numbered[j].idx })
	for _, item := range numbered {
		parsed, err := ParseOwnerIDs(item.val)
		if err != nil {
			return nil, err
		}
		rawOwners = append(rawOwners, parsed...)
	}

	seen := make(map[int64]struct{}, len(rawOwners))
	ownerIDs := make([]int64, 0, len(rawOwners))
	for _, id := range rawOwners {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			ownerIDs = append(ownerIDs, id)
		}
	}
	if len(ownerIDs) == 0 {
		return nil, errors.New("Configure at least one owner using OWNER_ID or OWNER_IDS")
	}

	var sourceChannelID *int64
	rawSource, sourceAliasPresent := lookupEnvInsensitive("SOURCE_CHANNEL_ID")
	if !sourceAliasPresent {
		rawSource, _ = lookupEnvInsensitive("DB_CHANNEL_ID")
	}
	rawSource = strings.TrimSpace(rawSource)
	if rawSource != "" {
		val, err := strconv.ParseInt(rawSource, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid SOURCE_CHANNEL_ID/DB_CHANNEL_ID: %w", err)
		}
		sourceChannelID = &val
	}

	var forceJoin []string
	rawFJValue, _ := lookupEnvInsensitive("FORCE_JOIN_CHANNELS")
	if rawFJ := strings.TrimSpace(rawFJValue); rawFJ != "" {
		for _, item := range strings.Split(rawFJ, ",") {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				forceJoin = append(forceJoin, trimmed)
			}
		}
	}

	logLevelRaw, _ := lookupEnvInsensitive("LOG_LEVEL")
	logLevel := strings.TrimSpace(logLevelRaw)
	if logLevel == "" {
		logLevel = "INFO"
	}

	return &Settings{
		BotToken:          botToken,
		OwnerIDs:          ownerIDs,
		MongoDBURI:        mongoURI,
		MongoDBDBName:     dbName,
		SourceChannelID:   sourceChannelID,
		ForceJoinChannels: forceJoin,
		LogLevel:          strings.ToUpper(logLevel),
	}, nil
}

// GetSettings returns the process-wide cached Settings singleton.
func GetSettings() (*Settings, error) {
	once.Do(func() {
		cachedSettings, cachedErr = Load()
	})
	return cachedSettings, cachedErr
}
