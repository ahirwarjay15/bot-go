package database

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestIsBatchRecordAllPythonLegacyFormats(t *testing.T) {
	cases := []struct {
		name   string
		record bson.M
		want   bool
	}{
		{"single_string_id", bson.M{"key": "AbC1234", "id": "42"}, false},
		{"single_int_id", bson.M{"key": "AbC1234", "id": int32(42)}, false},
		{"single_array_1", bson.M{"key": "AbC1234", "id": bson.A{int32(42)}}, false},
		{"batch_comma_string", bson.M{"key": "AbC1234", "id": "10,11,12"}, true},
		{"batch_array_2", bson.M{"key": "AbC1234", "id": bson.A{int32(10), int32(11)}}, true},
		{"batch_dict_bsonM", bson.M{"key": "AbC1234", "id": bson.M{"1": int32(10), "2": int32(11)}}, true},
		{"batch_dict_bsonD", bson.M{"key": "AbC1234", "id": bson.D{{Key: "1", Value: int32(10)}}}, true},
		{"batch_legacy_items", bson.M{"key": "AbC1234", "items": bson.A{bson.M{"source_message_id": int32(10)}}}, true},
		{"batch_legacy_source_msg_array", bson.M{"key": "AbC1234", "source_message_id": bson.A{int32(10), int32(11)}}, true},
	}
	for _, tc := range cases {
		if got := IsBatchRecord(tc.record); got != tc.want {
			t.Fatalf("%s: IsBatchRecord() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAsMapAndAsSliceNormalizePythonBSON(t *testing.T) {
	nested := bson.D{
		{Key: "text", Value: "Join"},
		{Key: "url", Value: "https://t.me/lexianime"},
	}
	m, ok := AsMap(nested)
	if !ok || m["text"] != "Join" || m["url"] != "https://t.me/lexianime" {
		t.Fatalf("AsMap failed on bson.D: %+v", m)
	}
	sl, ok := AsSlice(bson.A{"a", "b"})
	if !ok || len(sl) != 2 || sl[0] != "a" {
		t.Fatalf("AsSlice failed on bson.A: %+v", sl)
	}
	if id, ok := ToInt64(int32(123456)); !ok || id != 123456 {
		t.Fatalf("ToInt64 failed on int32: %v %v", id, ok)
	}
}
