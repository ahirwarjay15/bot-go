package database

import (
	"regexp"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestIndexedUserStorage(t *testing.T) {
	if BannedDocumentID.Hex() != "000000000000000000000001" {
		t.Fatalf("banned user storage document ID changed: %s", BannedDocumentID.Hex())
	}
	if userSchema == "users_comma_string_storage_v2" || userSchema == "" {
		t.Fatal("indexed storage requires a distinct schema version")
	}
	for _, id := range []int64{1, 6000000000, (1 << 52) - 1} {
		raw, err := bson.Marshal(indexedUser(id))
		if err != nil {
			t.Fatal(err)
		}
		fields, err := bson.Raw(raw).Elements()
		if err != nil || len(fields) != 1 || fields[0].Key() != "_id" {
			t.Fatal("expected a single indexed ID", err)
		}
		if got, ok := fields[0].Value().Int64OK(); !ok || got != id {
			t.Fatal("incorrect telegram ID", got, id)
		}
	}
	for _, id := range []int64{0, -1} {
		if err := addActiveUser(t.Context(), nil, id); err == nil {
			t.Fatal("accepted invalid user ID", id)
		}
	}
}

func TestPythonParityUserIDPatternMatchesWholeCommaDelimitedID(t *testing.T) {
	re := regexp.MustCompile(idPattern(123))
	for _, value := range []string{"123", "1,123", "123,456", "1,123,456"} {
		if !re.MatchString(value) {
			t.Errorf("ID pattern did not match %q", value)
		}
	}
	for _, value := range []string{"12", "1234", "1,1234", "9123,4"} {
		if re.MatchString(value) {
			t.Errorf("ID pattern incorrectly matched %q", value)
		}
	}
}

func TestPythonParityBannedUserCache(t *testing.T) {
	bannedMu.Lock()
	old := bannedUserIDs
	bannedUserIDs = map[int64]struct{}{123456: {}}
	bannedMu.Unlock()
	defer func() {
		bannedMu.Lock()
		bannedUserIDs = old
		bannedMu.Unlock()
	}()
	if !IsBannedCached(123456) {
		t.Fatal("banned user should be found in the in-memory cache")
	}
	if IsBannedCached(654321) {
		t.Fatal("unbanned user should not be found in the in-memory cache")
	}
}
