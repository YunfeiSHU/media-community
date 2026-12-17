package config

import (
	"encoding/json"
	"fmt"
	"sync"
)

// WatchHandler is invoked whenever a watched configuration key updates with valid payload.
type WatchHandler func(raw []byte) error

// HotConfigStore provides thread-safe dynamic configuration management with Nacos-compatible
// Watch semantics and atomic rollback on invalid payloads.
type HotConfigStore struct {
	mu       sync.RWMutex
	values   map[string][]byte
	watchers map[string][]WatchHandler
}

// NewHotConfigStore constructs an initialized HotConfigStore.
func NewHotConfigStore() *HotConfigStore {
	return &HotConfigStore{
		values:   make(map[string][]byte),
		watchers: make(map[string][]WatchHandler),
	}
}

// Watch registers a callback for key and replays the current snapshot if already present.
func (s *HotConfigStore) Watch(key string, fn WatchHandler) error {
	if key == "" || fn == nil {
		return fmt.Errorf("config key and handler must be non-empty")
	}

	s.mu.Lock()
	s.watchers[key] = append(s.watchers[key], fn)
	snapshot, ok := s.values[key]
	if ok {
		snapshot = append([]byte(nil), snapshot...)
	}
	s.mu.Unlock()

	if ok {
		return fn(snapshot)
	}
	return nil
}

// Update validates and stores raw configuration bytes, notifying watchers.
// If any watcher rejects the payload, the stored snapshot is rolled back to the previous value.
func (s *HotConfigStore) Update(key string, raw []byte) error {
	if key == "" {
		return fmt.Errorf("config key must not be empty")
	}
	copied := append([]byte(nil), raw...)

	s.mu.Lock()
	prev, hadPrev := s.values[key]
	s.values[key] = copied
	handlers := append([]WatchHandler(nil), s.watchers[key]...)
	s.mu.Unlock()

	for _, h := range handlers {
		if err := h(append([]byte(nil), copied...)); err != nil {
			s.mu.Lock()
			if hadPrev {
				s.values[key] = prev
			} else {
				delete(s.values, key)
			}
			s.mu.Unlock()
			return fmt.Errorf("watcher rejected config %s: %w", key, err)
		}
	}
	return nil
}

// UpdateJSON marshals v as JSON and publishes it via Update.
func (s *HotConfigStore) UpdateJSON(key string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal config %s: %w", key, err)
	}
	return s.Update(key, data)
}

// Get returns a defensive copy of the current configuration bytes for key.
func (s *HotConfigStore) Get(key string) ([]byte, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.values[key]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), v...), true
}
