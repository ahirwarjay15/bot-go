package fsm

import (
	"maps"
	"sync"
	"time"
)

// Key uniquely identifies a user's FSM session inside a Telegram chat.
type Key struct {
	ChatID int64
	UserID int64
}

type entry struct {
	state string
	data  map[string]any
}

// MemoryStorage is a concurrency-safe port of aiogram's MemoryStorage.
type MemoryStorage struct {
	sessions [64]sync.Mutex
	mu       sync.RWMutex
	store    map[Key]*entry
}

func NewMemoryStorage() *MemoryStorage {
	return &MemoryStorage{store: make(map[Key]*entry)}
}

func (m *MemoryStorage) GetState(chatID, userID int64) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if e, ok := m.store[Key{ChatID: chatID, UserID: userID}]; ok {
		return e.state
	}
	return ""
}

func (m *MemoryStorage) SetState(chatID, userID int64, state string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := Key{ChatID: chatID, UserID: userID}
	e, ok := m.store[k]
	if !ok {
		e = &entry{data: make(map[string]any)}
		m.store[k] = e
	}
	e.state = state
}

func (m *MemoryStorage) GetData(chatID, userID int64) map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]any)
	if e, ok := m.store[Key{ChatID: chatID, UserID: userID}]; ok {
		maps.Copy(out, e.data)
	}
	return out
}

func (m *MemoryStorage) SetData(chatID, userID int64, data map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := Key{ChatID: chatID, UserID: userID}
	e, ok := m.store[k]
	if !ok {
		e = &entry{}
		m.store[k] = e
	}
	cp := make(map[string]any, len(data))
	maps.Copy(cp, data)
	e.data = cp
}

func (m *MemoryStorage) UpdateData(chatID, userID int64, patch map[string]any) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := Key{ChatID: chatID, UserID: userID}
	e, ok := m.store[k]
	if !ok {
		e = &entry{data: make(map[string]any)}
		m.store[k] = e
	}
	if e.data == nil {
		e.data = make(map[string]any)
	}
	maps.Copy(e.data, patch)
	out := make(map[string]any, len(e.data))
	maps.Copy(out, e.data)
	return out
}

func (m *MemoryStorage) Clear(chatID, userID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.store, Key{ChatID: chatID, UserID: userID})
}

// ExpireBatch compares and clears under one lock so a late timer cannot
// delete a new workflow started after the last activity check.
func (m *MemoryStorage) ExpireBatch(chatID, userID int64, token string, timeout time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := Key{chatID, userID}
	e := m.store[key]
	if e == nil || e.data["session_token"] != token {
		return
	}
	last, ok := e.data["last_activity_at"].(time.Time)
	if ok && time.Since(last) >= timeout {
		delete(m.store, key)
	}
}

// LockOwner serializes multi-step input and button transitions for an owner.
// A fixed set of locks avoids retaining a mutex per Telegram user.
func (m *MemoryStorage) LockOwner(userID int64) func() {
	lock := &m.sessions[uint64(userID)%uint64(len(m.sessions))]
	lock.Lock()
	return lock.Unlock
}
