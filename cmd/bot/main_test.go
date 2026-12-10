package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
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

func TestPythonParityCancelCommandReachesActiveWorkflowBeforeCatchAll(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read dispatcher source: %v", err)
	}
	text := string(source)
	cancelAt := strings.Index(text, "if cmd == \"cancel\"")
	catchAllAt := strings.Index(text, "return bothandlers.HandleInvalidPost(b, ctx, settings, db, false)")
	if cancelAt < 0 || catchAllAt < 0 || cancelAt > catchAllAt {
		t.Fatal("/cancel must be routed before the final invalid-post catch-all")
	}
	if strings.Contains(text, "if isCommand && msg.From != nil") {
		t.Fatal("a global non-moderator command gate would swallow /cancel and other workflow commands")
	}
}

func TestPythonParityHealthReadinessStatus(t *testing.T) {
	previous := serviceReady.Swap(false)
	defer serviceReady.Store(previous)

	handler := newHealthHandler()
	request := httptest.NewRequest(http.MethodGet, "/health", nil)
	starting := httptest.NewRecorder()
	handler.ServeHTTP(starting, request)
	if starting.Code != http.StatusServiceUnavailable {
		t.Fatalf("starting health status = %d, want 503", starting.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(starting.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode starting health response: %v", err)
	}
	if body["status"] != "starting" || body["service"] != "Telegram File Bot" {
		t.Fatalf("unexpected starting health response: %#v", body)
	}

	serviceReady.Store(true)
	ready := httptest.NewRecorder()
	handler.ServeHTTP(ready, request)
	if ready.Code != http.StatusOK {
		t.Fatalf("ready health status = %d, want 200", ready.Code)
	}
	if err := json.Unmarshal(ready.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode ready health response: %v", err)
	}
	if body["status"] != "ok" || body["service"] != "Telegram File Bot" {
		t.Fatalf("unexpected ready health response: %#v", body)
	}
}

func TestPythonParityDatabaseStartupUsesBoundedBackoff(t *testing.T) {
	attempts := 0
	err := retryDatabaseConnect(context.Background(), func(context.Context) error {
		attempts++
		if attempts < 3 {
			return errors.New("temporary database outage")
		}
		return nil
	}, time.Millisecond, 2*time.Millisecond)
	if err != nil {
		t.Fatalf("retryDatabaseConnect() error = %v", err)
	}
	if attempts != 3 {
		t.Fatalf("database connect attempts = %d, want 3", attempts)
	}
}

func TestPythonParityDatabaseStartupPropagatesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := retryDatabaseConnect(ctx, func(context.Context) error {
		cancel()
		return errors.New("temporary database outage")
	}, time.Hour, time.Hour)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("retryDatabaseConnect() error = %v, want context.Canceled", err)
	}
}

func TestPythonParityWorkerSupervisorContainsWorkerPanic(t *testing.T) {
	ctx := context.Background()
	if err := runWorkerSafely(ctx, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("normal worker return should remain nil, got %v", err)
	}
	err := runWorkerSafely(ctx, func(context.Context) error { panic("simulated worker failure") })
	if err == nil || !strings.Contains(err.Error(), "simulated worker failure") {
		t.Fatalf("worker panic should become a restartable error, got %v", err)
	}
}

func TestPythonParityInvalidPostRunsAfterActiveMessageHandlers(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read dispatcher source: %v", err)
	}
	text := string(source)
	fileAt := strings.Index(text, "bothandlers.HandleFileMessageInput")
	animeAt := strings.Index(text, "bothandlers.HandleAnimeMessageInput")
	batchAt := strings.Index(text, "bothandlers.HandleBatchInput")
	invalidAt := strings.LastIndex(text, "bothandlers.HandleInvalidPost")
	if fileAt < 0 || animeAt < 0 || batchAt < 0 || invalidAt < 0 {
		t.Fatal("dispatcher is missing a file, anime, batch, or invalid-post handler")
	}
	if !(fileAt < animeAt && animeAt < batchAt && batchAt < invalidAt) {
		t.Fatalf("message handler order must be file -> anime -> batch -> invalid-post: %d, %d, %d, %d", fileAt, animeAt, batchAt, invalidAt)
	}
}
