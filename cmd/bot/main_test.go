package main

import (
	"os"
	"strings"
	"testing"
)

func TestPythonParityServiceRole(t *testing.T) {
	cases := []struct {
		name string
		value string
		want string
	}{
		{"all", "all", "all"},
		{"polling", "polling", "polling"},
		{"worker", "worker", "worker"},
		{"uppercase_worker", "WORKER", "worker"},
		{"trimmed_polling", " Polling ", "polling"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SERVICE_ROLE", tc.value)
			got, err := getServiceRole()
			if err != nil || got != tc.want {
				t.Fatalf("getServiceRole() = %q, err=%v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestPythonParityServiceRoleDefaultAndInvalidValues(t *testing.T) {
	t.Setenv("SERVICE_ROLE", "temporary")
	if err := unsetServiceRoleForTest(); err != nil {
		t.Fatal(err)
	}
	if got, err := getServiceRole(); err != nil || got != "all" {
		t.Fatalf("unset SERVICE_ROLE should default to all, got %q err=%v", got, err)
	}

	t.Setenv("SERVICE_ROLE", "")
	if _, err := getServiceRole(); err == nil || !strings.Contains(err.Error(), "Invalid SERVICE_ROLE") {
		t.Fatalf("explicit empty SERVICE_ROLE must be rejected, got %v", err)
	}
}

func unsetServiceRoleForTest() error {
	return os.Unsetenv("SERVICE_ROLE")
}
