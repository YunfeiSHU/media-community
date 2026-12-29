package data_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/media-project/media-project/pkg/media/centrifugo"
)

type sharedTestLikeStore struct {
	mu     sync.Mutex
	counts map[string]int64
}

func (s *sharedTestLikeStore) IncrLike(_ context.Context, roomID string, delta int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.counts == nil {
		s.counts = make(map[string]int64)
	}
	s.counts[roomID] += delta
	return s.counts[roomID], nil
}

func (s *sharedTestLikeStore) DrainLikes(_ context.Context, roomID string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.counts[roomID]
	delete(s.counts, roomID)
	return n, nil
}

func TestLikeAggregator_MultiReplicaSharedStoreDoesNotDoubleCount(t *testing.T) {
	shared := &sharedTestLikeStore{}
	pub := centrifugo.NewMemoryPublisher()

	podA := biz.NewLikeAggregator(pub).WithDistributedStore(shared)
	podB := biz.NewLikeAggregator(pub).WithDistributedStore(shared)
	_ = podA.SetWindow(200 * time.Millisecond)
	_ = podB.SetWindow(200 * time.Millisecond)

	podA.AddLike("room_multi", 7)
	podB.AddLike("room_multi", 5)

	time.Sleep(350 * time.Millisecond)
	_ = podA.Stop(context.Background())
	_ = podB.Stop(context.Background())

	msgs := pub.Messages()
	wantCh := centrifugo.ChatChannel("room_multi")
	var total int64
	for _, msg := range msgs {
		if msg.Channel != wantCh {
			continue
		}
		var payload struct {
			Count int64 `json:"count"`
		}
		if err := json.Unmarshal([]byte(msg.Payload), &payload); err == nil {
			total += payload.Count
		}
	}
	if total != 12 {
		t.Fatalf("merged multi-replica likes = %d, want 12 (msgs=%+v)", total, msgs)
	}
}
