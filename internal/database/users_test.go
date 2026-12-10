package database

import (
	"reflect"
	"regexp"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestPythonParityUserStorageConstantsAndLegacyIDFormats(t *testing.T) {
	if MaxUsersPerDocument != 100_000 {
		t.Fatalf("active user bucket limit = %d, want 100000", MaxUsersPerDocument)
	}
	if BannedDocumentID.Hex() != "000000000000000000000001" {
		t.Fatalf("banned user storage document ID changed: %s", BannedDocumentID.Hex())
	}
	cases := []struct {
		value any
		want []string
	}{
		{"12,34,56", []string{"12", "34", "56"}},
		{bson.A{int32(12), "34"}, []string{"12", "34"}},
		{[]any{int64(12), "34"}, []string{"12", "34"}},
		{[]string{"12", "34"}, []string{"12", "34"}},
		{"", nil},
		{nil, nil},
	}
	for _, tc := range cases {
		if got := splitIDs(tc.value); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("splitIDs(%#v) = %#v, want %#v", tc.value, got, tc.want)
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
