package config

import "testing"

func TestParseOwnerIDs(t *testing.T) {
	ids, err := ParseOwnerIDs("111, 222, 111, 333")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ids) != 3 || ids[0] != 111 || ids[1] != 222 || ids[2] != 333 {
		t.Fatalf("unexpected ids: %v", ids)
	}
	if _, err := ParseOwnerIDs("-5"); err == nil {
		t.Fatal("expected error for negative owner id")
	}
}

func TestLoadMergesNumberedOwners(t *testing.T) {
	t.Setenv("BOT_TOKEN", "123:abc")
	t.Setenv("MONGODB_URI", "mongodb://localhost:27017")
	t.Setenv("MONGODB_DB_NAME", "test_db")
	t.Setenv("OWNER_ID", "100,200")
	t.Setenv("OWNER_ID_2", "300")
	t.Setenv("OWNER_ID_10", "400")
	t.Setenv("DB_CHANNEL_ID", "-1001234567890")
	t.Setenv("FORCE_JOIN_CHANNELS", "@chan1, @chan2")

	s, err := Load()
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}
	if s.OwnerID() != 100 {
		t.Fatalf("expected primary owner 100, got %d", s.OwnerID())
	}
	if len(s.OwnerIDs) != 4 || s.OwnerIDs[2] != 300 || s.OwnerIDs[3] != 400 {
		t.Fatalf("unexpected owner order: %v", s.OwnerIDs)
	}
	if s.SourceChannelID == nil || *s.SourceChannelID != -1001234567890 {
		t.Fatalf("expected DB_CHANNEL_ID alias to resolve")
	}
	if len(s.ForceJoinChannels) != 2 || s.ForceJoinChannels[0] != "@chan1" {
		t.Fatalf("unexpected force join channels: %v", s.ForceJoinChannels)
	}
}

func TestSourceChannelAliasUsesPythonAliasPrecedence(t *testing.T) {
	t.Setenv("BOT_TOKEN", "123:abc")
	t.Setenv("MONGODB_URI", "mongodb://localhost:27017")
	t.Setenv("MONGODB_DB_NAME", "test_db")
	t.Setenv("OWNER_ID", "100")
	t.Setenv("SOURCE_CHANNEL_ID", "")
	t.Setenv("DB_CHANNEL_ID", "-1001234567890")

	got, err := Load()
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}
	if got.SourceChannelID != nil {
		t.Fatalf("explicit blank SOURCE_CHANNEL_ID must take precedence over DB_CHANNEL_ID, got %v", *got.SourceChannelID)
	}
}
