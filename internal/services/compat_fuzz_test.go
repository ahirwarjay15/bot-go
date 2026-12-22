package services

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func FuzzStoredMessageIDs(f *testing.F) {
	for _, s := range []string{"1, 22, 1", "7", "9,0,-1", "", "a,b,3,9223372036854775807"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		ids := StoredMessageIDs(raw)
		formatted := make([]string, len(ids))
		for i, id := range ids {
			if id < 0 {
				t.Fatal("negative ID")
			}
			formatted[i] = strconv.FormatInt(id, 10)
		}
		if !slices.Equal(ids, StoredMessageIDs(strings.Join(formatted, ","))) {
			t.Fatal("lost ID or changed order")
		}
	})
}
