package database

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strconv"
	"strings"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const codeAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func randomCode(length int) (string, error) {
	b := make([]byte, length)
	max := big.NewInt(int64(len(codeAlphabet)))
	for i := range b {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b[i] = codeAlphabet[n.Int64()]
	}
	return string(b), nil
}

func IsAlphaNumASCII(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !strings.ContainsRune(codeAlphabet, rune(s[i])) {
			return false
		}
	}
	return true
}

func BuildDeeplinkToken(code string) (string, error) {
	if len(code) != 7 || !IsAlphaNumASCII(code) {
		return "", errors.New("Deepcode must be exactly 7 alphanumeric characters")
	}
	suffix, err := randomCode(15)
	if err != nil {
		return "", err
	}
	return code + suffix, nil
}

type FileRepository struct {
	DB *mongo.Database
}

func NewFileRepository(db *mongo.Database) *FileRepository {
	return &FileRepository{DB: db}
}

func (r *FileRepository) ReserveCode(ctx context.Context, length int) (string, error) {
	if length != 7 {
		return "", errors.New("Deepcodes must be exactly 7 characters")
	}
	for i := 0; i < 100; i++ {
		code, err := randomCode(length)
		if err != nil {
			return "", err
		}
		var existing bson.M
		err = r.DB.Collection("files").FindOne(
			ctx,
			bson.M{"key": code},
			options.FindOne().SetProjection(bson.M{"_id": 1}),
		).Decode(&existing)
		if err == mongo.ErrNoDocuments {
			return code, nil
		}
		if err != nil {
			return "", err
		}
	}
	return "", errors.New("Could not allocate a unique Deepcode")
}

func (r *FileRepository) insertUnique(ctx context.Context, doc bson.M) (bson.M, error) {
	for i := 0; i < 8; i++ {
		_, err := r.DB.Collection("files").InsertOne(ctx, doc)
		if err == nil {
			return doc, nil
		}
		if !mongo.IsDuplicateKeyError(err) {
			return nil, err
		}
		code, err := r.ReserveCode(ctx, 7)
		if err != nil {
			return nil, err
		}
		doc["key"] = code
	}
	return nil, errors.New("Could not allocate a unique file key")
}

func (r *FileRepository) SaveFile(
	ctx context.Context,
	sourceMessageID int64,
	replyMarkup bson.M,
	buttons [][]string,
) (bson.M, error) {
	for attempt := 0; attempt < 8; attempt++ {
		key, err := r.ReserveCode(ctx, 7)
		if err != nil {
			return nil, err
		}
		doc := bson.M{
			"key": key,
			"id":  strconv.FormatInt(sourceMessageID, 10),
		}
		if len(buttons) > 0 {
			compact := make([]string, 0, len(buttons))
			for _, entry := range buttons {
				if len(entry) >= 4 {
					parts := append([]string{strconv.FormatInt(sourceMessageID, 10)}, entry...)
					compact = append(compact, strings.Join(parts, "|"))
				}
			}
			if len(compact) > 0 {
				doc["buttons"] = compact
			}
		} else if replyMarkup != nil {
			doc["reply_markup"] = replyMarkup
		}
		_, err = r.DB.Collection("files").InsertOne(ctx, doc)
		if err == nil {
			return doc, nil
		}
		if !mongo.IsDuplicateKeyError(err) {
			slog.Error("File record insert failed", "attempt", attempt+1, "err", err)
			return nil, err
		}
		slog.Warn("Duplicate-key insert conflict", "attempt", attempt+1, "err", err)
	}
	return nil, errors.New("Could not allocate a unique file key after duplicate-key retries")
}

func (r *FileRepository) GetFile(ctx context.Context, key string) (bson.M, error) {
	var doc bson.M
	err := r.DB.Collection("files").FindOne(ctx, bson.M{"key": key}).Decode(&doc)
	if err == mongo.ErrNoDocuments {
		return nil, nil
	}
	return doc, err
}

func IsBatchRecord(record bson.M) bool {
	if record == nil {
		return false
	}
	switch record["items"].(type) {
	case bson.A, []any, []bson.M:
		return true
	}
	switch record["source_message_id"].(type) {
	case bson.A, []any, []int64, []int:
		return true
	}
	switch ids := record["id"].(type) {
	case bson.M, bson.D, map[string]any:
		return true
	case bson.A:
		return len(ids) > 1
	case []any:
		return len(ids) > 1
	case string:
		return strings.Contains(ids, ",")
	}
	return false
}

func (r *FileRepository) SaveBatch(
	ctx context.Context,
	ids []int64,
	batchID string,
	chatID *int64,
	buttons map[string][][]string,
) (bson.M, error) {
	if len(ids) < 2 {
		return nil, errors.New("A batch must contain at least 2 messages")
	}
	key := batchID
	if key == "" {
		var err error
		key, err = r.ReserveCode(ctx, 7)
		if err != nil {
			return nil, err
		}
	}
	strIDs := make([]string, len(ids))
	for i, mid := range ids {
		strIDs[i] = strconv.FormatInt(mid, 10)
	}
	doc := bson.M{
		"key": key,
		"id":  strings.Join(strIDs, ","),
	}
	if chatID != nil {
		doc["chat"] = *chatID
	}
	if len(buttons) > 0 {
		seen := make(map[int64]struct{}, len(ids))
		var compact []string
		for _, mid := range ids {
			if _, ok := seen[mid]; ok {
				continue
			}
			seen[mid] = struct{}{}
			midStr := strconv.FormatInt(mid, 10)
			for _, entry := range buttons[midStr] {
				if len(entry) >= 4 {
					parts := append([]string{midStr}, entry...)
					compact = append(compact, strings.Join(parts, "|"))
				}
			}
		}
		if len(compact) > 0 {
			doc["buttons"] = compact
		}
	}

	if batchID != "" {
		unsetFields := bson.M{}
		if _, ok := doc["buttons"]; !ok {
			unsetFields["buttons"] = ""
		}
		if chatID == nil {
			unsetFields["chat"] = ""
		}
		update := bson.M{"$set": doc}
		if len(unsetFields) > 0 {
			update["$unset"] = unsetFields
		}
		if _, err := r.DB.Collection("files").UpdateOne(
			ctx,
			bson.M{"key": batchID},
			update,
			options.UpdateOne().SetUpsert(true),
		); err != nil {
			return nil, err
		}
		return r.GetFile(ctx, batchID)
	}
	return r.insertUnique(ctx, doc)
}

func (r *FileRepository) GetBatch(ctx context.Context, batchID string) (bson.M, error) {
	var doc bson.M
	err := r.DB.Collection("files").FindOne(ctx, bson.M{
		"key": batchID,
		"$or": bson.A{
			bson.M{"id": bson.M{"$type": "object"}},
			bson.M{"id.1": bson.M{"$exists": true}},
			bson.M{"id": bson.M{"$regex": ","}},
			bson.M{"source_message_id": bson.M{"$type": "array"}},
			bson.M{"items": bson.M{"$exists": true}},
		},
	}).Decode(&doc)
	if err == mongo.ErrNoDocuments {
		return nil, nil
	}
	return doc, err
}

func (r *FileRepository) SaveUser(ctx context.Context, user *gotgbot.User) (bool, error) {
	if user == nil {
		return false, nil
	}
	return RegisterActiveUser(ctx, r.DB, user.Id)
}

func (r *FileRepository) IsBanned(userID int64) bool {
	return IsBannedCached(userID)
}

func (r *FileRepository) GetSetting(ctx context.Context, key string, defaultVal any) (any, error) {
	var item bson.M
	err := r.DB.Collection("settings").FindOne(
		ctx,
		bson.M{"key": key, "channel": bson.M{"$exists": false}},
		options.FindOne().SetProjection(bson.M{"value": 1}),
	).Decode(&item)
	if err == mongo.ErrNoDocuments {
		return defaultVal, nil
	}
	if err != nil {
		return defaultVal, err
	}
	if val, ok := item["value"]; ok {
		return val, nil
	}
	return defaultVal, nil
}

func (r *FileRepository) SetSetting(ctx context.Context, key string, value any) error {
	_, err := r.DB.Collection("settings").UpdateOne(
		ctx,
		bson.M{"key": key, "channel": bson.M{"$exists": false}},
		bson.M{"$set": bson.M{"key": key, "value": value}},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func ToInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case int:
		return int64(n), true
	case float64:
		return int64(n), true
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return parsed, err == nil
	default:
		if v == nil {
			return 0, false
		}
		parsed, err := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(v)), 10, 64)
		return parsed, err == nil
	}
}

// AsMap converts bson.M, bson.D, or map[string]any into bson.M safely across mongo-driver v2 results.
func AsMap(v any) (bson.M, bool) {
	switch m := v.(type) {
	case bson.M:
		return m, true
	case map[string]any:
		return bson.M(m), true
	case bson.D:
		out := make(bson.M, len(m))
		for _, elem := range m {
			out[elem.Key] = normalizeBSONValue(elem.Value)
		}
		return out, true
	default:
		return nil, false
	}
}

// AsSlice converts bson.A or []any into []any safely.
func AsSlice(v any) ([]any, bool) {
	switch s := v.(type) {
	case bson.A:
		return []any(s), true
	case []any:
		return s, true
	case []bson.M:
		out := make([]any, len(s))
		for i, v := range s {
			out[i] = v
		}
		return out, true
	default:
		return nil, false
	}
}

func normalizeBSONValue(v any) any {
	switch x := v.(type) {
	case bson.D:
		out := make(bson.M, len(x))
		for _, elem := range x {
			out[elem.Key] = normalizeBSONValue(elem.Value)
		}
		return out
	case bson.M:
		out := make(bson.M, len(x))
		for k, val := range x {
			out[k] = normalizeBSONValue(val)
		}
		return out
	case bson.A:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = normalizeBSONValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = normalizeBSONValue(val)
		}
		return out
	default:
		return v
	}
}

// BSONToJSON safely converts any BSON value (including nested bson.D) to standard JSON bytes.
func BSONToJSON(v any) ([]byte, error) {
	return json.Marshal(normalizeBSONValue(v))
}
