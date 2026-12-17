package config

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
)

func TestHotConfigStore_WatchAndRollback(t *testing.T) {
	store := NewHotConfigStore()

	type cdnCfg struct {
		Weight int `json:"weight"`
	}

	var current cdnCfg
	err := store.Watch("cdn.weights", func(raw []byte) error {
		var next cdnCfg
		if err := json.Unmarshal(raw, &next); err != nil {
			return err
		}
		if next.Weight < 0 {
			return errors.New("weight cannot be negative")
		}
		current = next
		return nil
	})
	if err != nil {
		t.Fatalf("Watch failed: %v", err)
	}

	if err := store.UpdateJSON("cdn.weights", cdnCfg{Weight: 80}); err != nil {
		t.Fatalf("UpdateJSON valid config failed: %v", err)
	}
	if current.Weight != 80 {
		t.Fatalf("expected weight 80, got %d", current.Weight)
	}

	// Invalid update must fail and preserve previous snapshot.
	if err := store.UpdateJSON("cdn.weights", cdnCfg{Weight: -5}); err == nil {
		t.Fatalf("expected error on negative weight")
	}
	raw, ok := store.Get("cdn.weights")
	if !ok {
		t.Fatalf("expected snapshot to remain after rollback")
	}
	var got cdnCfg
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal stored snapshot failed: %v", err)
	}
	if got.Weight != 80 || current.Weight != 80 {
		t.Fatalf("rollback failed: stored=%d current=%d", got.Weight, current.Weight)
	}
}

func TestHotConfigStore_WatchReplaysSnapshotConcurrently(t *testing.T) {
	store := NewHotConfigStore()
	if err := store.Update("danmaku.limit", []byte(`{"max_per_sec":30}`)); err != nil {
		t.Fatalf("Update failed: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			var seen []byte
			if err := store.Watch("danmaku.limit", func(raw []byte) error {
				seen = raw
				return nil
			}); err != nil {
				t.Errorf("goroutine %d Watch failed: %v", idx, err)
			}
			if len(seen) == 0 {
				t.Errorf("goroutine %d expected snapshot replay", idx)
			}
		}(i)
	}
	wg.Wait()
}
