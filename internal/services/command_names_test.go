package services

import "testing"

func TestCanonicalOwnerCommands(t *testing.T) {
	for _, cmd := range OwnerCommands {
		if cmd.Command == "export" || cmd.Command == "export_files" || cmd.Command == "link_channel" {
			t.Fatal("hidden command appeared in menu", cmd.Command)
		}
		if CanonicalCommand(cmd.Command) != cmd.Command {
			t.Fatal("old spelling appeared in menu", cmd.Command)
		}
	}
	for old, want := range map[string]string{"setafterdelete":"set_after_delete", "setafterdeletetime":"set_auto_delete_time", "exportfiles":"export_files", "pbroadcast":"pin_broadcast"} {
		if CanonicalCommand(old) != want { t.Fatal(old) }
	}
}
