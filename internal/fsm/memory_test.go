package fsm

import (
	"sync"
	"testing"
	"time"
)

func TestBatchTimerIsolation(t *testing.T) {
	m := NewMemoryStorage()
	for _, id := range []int64{1, 2} {
		m.SetState(id, 1, "waiting")
		m.UpdateData(id, 1, map[string]any{"session_token": "active", "last_activity_at": time.Now().Add(-time.Hour)})
	}
	m.ExpireBatch(1, 1, "old", time.Minute)
	if m.GetState(1, 1) != "waiting" {
		t.Fatal("stale timer cleared new session")
	}
	m.ExpireBatch(1, 1, "active", time.Minute)
	if m.GetState(1, 1) != "" || m.GetState(2, 1) != "waiting" {
		t.Fatal("chat isolation")
	}
}
func TestOwnerTransitions(t *testing.T) {
	m := NewMemoryStorage()
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			defer m.LockOwner(1)()
			n, _ := m.GetData(1, 1)["n"].(int)
			m.UpdateData(1, 1, map[string]any{"n": n + 1})
		})
	}
	wg.Wait()
	if m.GetData(1, 1)["n"] != 32 {
		t.Fatal("lost transition")
	}
}
