package data_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	"github.com/media-project/media-project/app/gslb-cdn/internal/biz"
	"github.com/media-project/media-project/app/gslb-cdn/internal/data"
	"github.com/media-project/media-project/pkg/config"
)

// sharedTestGslbRedisHub simulates a shared Redis cluster + Pub/Sub fan-out
// across 3 gslb-cdn replicas.
type sharedTestGslbRedisHub struct {
	mu      sync.RWMutex
	states  map[string][]byte
	version atomic.Int64
	subs    map[int]func(int64)
	nextSub int
}

func newSharedTestGslbRedisHub() *sharedTestGslbRedisHub {
	return &sharedTestGslbRedisHub{
		states: make(map[string][]byte),
		subs:   make(map[int]func(int64)),
	}
}

func (h *sharedTestGslbRedisHub) HSetState(_ context.Context, field string, payload []byte) (int64, error) {
	h.mu.Lock()
	cp := make([]byte, len(payload))
	copy(cp, payload)
	h.states[field] = cp
	h.mu.Unlock()
	return h.version.Add(1), nil
}

func (h *sharedTestGslbRedisHub) HGetState(_ context.Context, field string) ([]byte, bool, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	val, ok := h.states[field]
	if !ok {
		return nil, false, nil
	}
	cp := make([]byte, len(val))
	copy(cp, val)
	return cp, true, nil
}

func (h *sharedTestGslbRedisHub) HGetAllStates(_ context.Context) (map[string][]byte, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string][]byte, len(h.states))
	for k, v := range h.states {
		cp := make([]byte, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out, nil
}

func (h *sharedTestGslbRedisHub) PublishInvalidate(_ context.Context, version int64) error {
	h.mu.RLock()
	callbacks := make([]func(int64), 0, len(h.subs))
	for _, fn := range h.subs {
		callbacks = append(callbacks, fn)
	}
	h.mu.RUnlock()
	for _, fn := range callbacks {
		fn(version)
	}
	return nil
}

func (h *sharedTestGslbRedisHub) SubscribeInvalidate(_ context.Context, onInvalidate func(int64)) func() {
	h.mu.Lock()
	id := h.nextSub
	h.nextSub++
	h.subs[id] = onInvalidate
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		delete(h.subs, id)
		h.mu.Unlock()
	}
}

func TestRedisGslbHealthStore_ThreeReplicaCrossPodPropagation(t *testing.T) {
	hub := newSharedTestGslbRedisHub()
	makePod := func() (*biz.GslbUsecase, *data.RedisGslbHealthStore) {
		hot := config.NewHotConfigStore()
		if err := data.SeedInitialProviders(hot); err != nil {
			t.Fatalf("seed providers: %v", err)
		}
		signers, err := data.NewSignerRegistry()
		if err != nil {
			t.Fatalf("signers: %v", err)
		}
		store := data.NewRedisGslbHealthStoreWithBackend(hub)
		uc, err := biz.NewGslbUsecase(hot, signers, store)
		if err != nil {
			t.Fatalf("NewGslbUsecase: %v", err)
		}
		return uc, store
	}

	podA, storeA := makePod()
	defer storeA.Close()
	podB, storeB := makePod()
	defer storeB.Close()
	podC, storeC := makePod()
	defer storeC.Close()

	ctx := context.Background()
	// Pod A records 3 consecutive abnormal samples for aliyun in cn-east.
	for i := 0; i < 3; i++ {
		if _, err := podA.UpdateCdnHealth(ctx, &gslbv1.UpdateCdnHealthRequest{
			Provider:  "aliyun",
			Region:    "cn-east",
			StallRate: 0.09,
		}); err != nil {
			t.Fatalf("Pod A UpdateCdnHealth[%d]: %v", i, err)
		}
	}

	// Pod B and Pod C immediately see aliyun degraded in cn-east via Redis Pub/Sub.
	for name, pod := range map[string]*biz.GslbUsecase{"Pod B": podB, "Pod C": podC} {
		resp, err := pod.DispatchStream(ctx, &gslbv1.DispatchStreamRequest{
			ResourceId: "live:room_1",
			ObjectPath: "/live/room_1.flv",
			Region:     "cn-east",
			Isp:        "telecom",
			UserUid:    "u-1",
		})
		if err != nil {
			t.Fatalf("%s DispatchStream failed: %v", name, err)
		}
		for _, line := range resp.GetLines() {
			if line.GetProvider() == "aliyun" {
				t.Fatalf("%s still dispatched degraded provider aliyun: %+v", name, resp.GetLines())
			}
		}
	}
}
