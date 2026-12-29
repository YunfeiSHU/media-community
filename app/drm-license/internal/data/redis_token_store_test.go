package data_test

import (
	"context"
	"sync"
	"testing"
	"time"

	drmv1 "github.com/media-project/media-project/api/drm/v1"
	"github.com/media-project/media-project/app/drm-license/internal/biz"
	"github.com/media-project/media-project/app/drm-license/internal/data"
)

// sharedTestRedisTokenBackend simulates a single Redis cluster shared by 3
// drm-license pods to verify atomic cross-pod single-use PlayToken burn.
type sharedTestRedisTokenBackend struct {
	mu    sync.Mutex
	now   func() time.Time
	items map[string]struct {
		val string
		exp time.Time
	}
}

func newSharedTestRedisTokenBackend(nowFn func() time.Time) *sharedTestRedisTokenBackend {
	return &sharedTestRedisTokenBackend{
		now: nowFn,
		items: make(map[string]struct {
			val string
			exp time.Time
		}),
	}
}

func (b *sharedTestRedisTokenBackend) SetToken(_ context.Context, key, value string, ttl time.Duration) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.items[key] = struct {
		val string
		exp time.Time
	}{val: value, exp: b.now().Add(ttl)}
	return nil
}

func (b *sharedTestRedisTokenBackend) ConsumeUnbound(_ context.Context, key string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	item, ok := b.items[key]
	if !ok || !b.now().Before(item.exp) {
		delete(b.items, key)
		return false, nil
	}
	delete(b.items, key)
	return true, nil
}

func (b *sharedTestRedisTokenBackend) ConsumeBound(_ context.Context, key, expectedValue string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	item, ok := b.items[key]
	if !ok || !b.now().Before(item.exp) {
		delete(b.items, key)
		return false, nil
	}
	if item.val != expectedValue {
		return false, nil
	}
	delete(b.items, key)
	return true, nil
}

func TestRedisPlayTokenStore_MultiReplicaCrossPodConsumeAndReplayBlock(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }
	sharedRedis := newSharedTestRedisTokenBackend(clock)

	// Three independent drm-license replicas sharing the same Redis backend.
	podA := biz.NewDrmUsecase(data.NewRedisPlayTokenStoreWithBackend(sharedRedis, ""), data.NewLocalKMSClient()).WithClock(clock)
	podB := biz.NewDrmUsecase(data.NewRedisPlayTokenStoreWithBackend(sharedRedis, ""), data.NewLocalKMSClient()).WithClock(clock)
	podC := biz.NewDrmUsecase(data.NewRedisPlayTokenStoreWithBackend(sharedRedis, ""), data.NewLocalKMSClient()).WithClock(clock)

	ctx := context.Background()
	issued, err := podA.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{
		VideoId:  "vid_multi_pod_1",
		UserUid:  "u_1001",
		DeviceId: "dev_a",
	})
	if err != nil {
		t.Fatalf("Pod A IssuePlayToken failed: %v", err)
	}

	// Wrong video_id on Pod C must be denied without burning the token.
	if _, err := podC.AcquireLicense(ctx, &drmv1.AcquireLicenseRequest{
		Scheme:    drmv1.DrmScheme_DRM_SCHEME_WIDEVINE,
		VideoId:   "vid_other",
		PlayToken: issued.GetPlayToken(),
		Challenge: []byte("ch"),
	}); err == nil {
		t.Fatalf("expected mismatched video_id on Pod C to fail")
	}

	// Pod B consumes the token issued by Pod A once.
	lic, err := podB.AcquireLicense(ctx, &drmv1.AcquireLicenseRequest{
		Scheme:    drmv1.DrmScheme_DRM_SCHEME_WIDEVINE,
		VideoId:   "vid_multi_pod_1",
		PlayToken: issued.GetPlayToken(),
		Challenge: []byte("ch"),
	})
	if err != nil || len(lic.GetLicense()) == 0 {
		t.Fatalf("Pod B AcquireLicense failed: resp=%+v err=%v", lic, err)
	}

	// Replay on Pod C and Pod A must be rejected atomically.
	for name, pod := range map[string]*biz.DrmUsecase{"Pod A": podA, "Pod C": podC} {
		if _, err := pod.AcquireLicense(ctx, &drmv1.AcquireLicenseRequest{
			Scheme:    drmv1.DrmScheme_DRM_SCHEME_WIDEVINE,
			VideoId:   "vid_multi_pod_1",
			PlayToken: issued.GetPlayToken(),
			Challenge: []byte("ch"),
		}); err == nil {
			t.Fatalf("expected replayed PlayToken to fail on %s", name)
		}
	}
}
