package biz_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"github.com/media-project/media-project/app/media-vod/internal/data"
)

type fakeHeatProvider struct {
	mu      sync.Mutex
	samples []biz.VideoHeatSample
	err     error
	windows []time.Duration
	mins    []int64
}

func (p *fakeHeatProvider) QueryHotVideos(_ context.Context, window time.Duration, minSessions int64) ([]biz.VideoHeatSample, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.windows = append(p.windows, window)
	p.mins = append(p.mins, minSessions)
	if p.err != nil {
		return nil, p.err
	}
	copied := make([]biz.VideoHeatSample, len(p.samples))
	copy(copied, p.samples)
	return copied, nil
}

type fakeTierStore struct {
	mu         sync.Mutex
	stages     map[string]int16
	heat       map[string]int64
	rawKeys    map[string]string
	claimErr   error
	releaseErr error
	claims     int
	releases   int
}

func newFakeTierStore() *fakeTierStore {
	return &fakeTierStore{
		stages:  make(map[string]int16),
		heat:    make(map[string]int64),
		rawKeys: make(map[string]string),
	}
}

func (s *fakeTierStore) ClaimHQUpgrade(_ context.Context, videoID string, heatScore int64) (*biz.HeatUpgradeCandidate, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.claims++
	if s.claimErr != nil {
		return nil, false, s.claimErr
	}
	if s.stages[videoID] != biz.TranscodeStageFastOnly {
		return nil, false, nil
	}
	s.stages[videoID] = biz.TranscodeStageHQQueued
	s.heat[videoID] = heatScore
	rawKey := s.rawKeys[videoID]
	if rawKey == "" {
		rawKey = "raw/owner/" + videoID + ".mp4"
	}
	return &biz.HeatUpgradeCandidate{
		VideoID:      videoID,
		RawObjectKey: rawKey,
		EnableDRM:    true,
		HeatScore:    heatScore,
	}, true, nil
}

func (s *fakeTierStore) ReleaseHQUpgradeClaim(_ context.Context, videoID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releases++
	if s.releaseErr != nil {
		return s.releaseErr
	}
	if s.stages[videoID] == biz.TranscodeStageHQQueued {
		s.stages[videoID] = biz.TranscodeStageFastOnly
	}
	return nil
}

func (s *fakeTierStore) MarkHQReady(_ context.Context, videoID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stages[videoID] = biz.TranscodeStageHQReady
	return nil
}

type fakeHQWorkflow struct {
	mu    sync.Mutex
	calls []biz.HeatUpgradeCandidate
	err   error
	delay time.Duration
}

func (w *fakeHQWorkflow) StartVodHeatUpgradeDAG(_ context.Context, videoID, rawObjectKey string, enableDRM bool, heatScore int64) (string, error) {
	if w.delay > 0 {
		time.Sleep(w.delay)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, biz.HeatUpgradeCandidate{
		VideoID:      videoID,
		RawObjectKey: rawObjectKey,
		EnableDRM:    enableDRM,
		HeatScore:    heatScore,
	})
	if w.err != nil {
		return "", w.err
	}
	return "wf-vod-hq-" + videoID, nil
}

func (w *fakeHQWorkflow) callCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.calls)
}

func TestHeatEscalationUsecase_ThresholdFilteringAndDispatch(t *testing.T) {
	provider := &fakeHeatProvider{samples: []biz.VideoHeatSample{
		{VideoID: "vid_hot", UniqueSessions: 120, SampleCount: 300},
		{VideoID: "vid_cold", UniqueSessions: 10, SampleCount: 20},
	}}
	store := newFakeTierStore()
	store.stages["vid_hot"] = biz.TranscodeStageFastOnly
	store.stages["vid_cold"] = biz.TranscodeStageFastOnly
	workflow := &fakeHQWorkflow{}
	uc := biz.NewHeatEscalationUsecase(provider, store, workflow, 50, time.Hour)

	dispatched, err := uc.EvaluateOnce(context.Background())
	if err != nil {
		t.Fatalf("EvaluateOnce failed: %v", err)
	}
	if dispatched != 1 {
		t.Fatalf("dispatched = %d, want 1", dispatched)
	}
	store.mu.Lock()
	hotStage := store.stages["vid_hot"]
	coldStage := store.stages["vid_cold"]
	hotHeat := store.heat["vid_hot"]
	claims := store.claims
	store.mu.Unlock()
	if hotStage != biz.TranscodeStageHQQueued || hotHeat != 120 {
		t.Fatalf("hot video stage/heat = %d/%d, want HQ_QUEUED/120", hotStage, hotHeat)
	}
	if coldStage != biz.TranscodeStageFastOnly {
		t.Fatalf("cold video stage = %d, want FAST_ONLY", coldStage)
	}
	if claims != 1 {
		t.Fatalf("claims = %d, want 1 (cold video must not be claimed)", claims)
	}
	if workflow.callCount() != 1 {
		t.Fatalf("workflow calls = %d, want 1", workflow.callCount())
	}
	if provider.windows[0] != time.Hour || provider.mins[0] != 50 {
		t.Fatalf("provider args = window %v min %d, want 1h/50", provider.windows[0], provider.mins[0])
	}
}

func TestHeatEscalationUsecase_ClaimIdempotentAcrossRuns(t *testing.T) {
	provider := &fakeHeatProvider{samples: []biz.VideoHeatSample{{VideoID: "vid_hot", UniqueSessions: 88}}}
	store := newFakeTierStore()
	store.stages["vid_hot"] = biz.TranscodeStageFastOnly
	workflow := &fakeHQWorkflow{}
	uc := biz.NewHeatEscalationUsecase(provider, store, workflow, 50, time.Hour)

	first, err := uc.EvaluateOnce(context.Background())
	if err != nil || first != 1 {
		t.Fatalf("first EvaluateOnce = (%d, %v), want (1, nil)", first, err)
	}
	second, err := uc.EvaluateOnce(context.Background())
	if err != nil || second != 0 {
		t.Fatalf("second EvaluateOnce = (%d, %v), want (0, nil)", second, err)
	}
	if workflow.callCount() != 1 {
		t.Fatalf("workflow calls = %d, want 1", workflow.callCount())
	}
}

func TestHeatEscalationUsecase_DispatchFailureReleasesClaim(t *testing.T) {
	provider := &fakeHeatProvider{samples: []biz.VideoHeatSample{{VideoID: "vid_hot", UniqueSessions: 88}}}
	store := newFakeTierStore()
	store.stages["vid_hot"] = biz.TranscodeStageFastOnly
	workflow := &fakeHQWorkflow{err: errors.New("temporal unavailable")}
	store.rawKeys["vid_hot"] = "raw/owner/vid_hot.mp4"
	uc := biz.NewHeatEscalationUsecase(provider, store, workflow, 50, time.Hour)

	dispatched, err := uc.EvaluateOnce(context.Background())
	if err == nil {
		t.Fatalf("expected dispatch error")
	}
	if dispatched != 0 {
		t.Fatalf("dispatched = %d, want 0", dispatched)
	}
	store.mu.Lock()
	stage := store.stages["vid_hot"]
	releases := store.releases
	store.mu.Unlock()
	if stage != biz.TranscodeStageFastOnly {
		t.Fatalf("stage after failed dispatch = %d, want FAST_ONLY (released)", stage)
	}
	if releases != 1 {
		t.Fatalf("releases = %d, want 1", releases)
	}
}

func TestHeatEscalationUsecase_ConcurrentEvaluateDispatchesOnce(t *testing.T) {
	repo := data.NewMemoryVodRepo()
	ctx := context.Background()
	if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId:     "vid_concurrent",
		OwnerUid:    "owner",
		Title:       "hot",
		Status:      vodv1.VideoStatus_VIDEO_STATUS_READY,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED,
		DrmEnabled:  true,
	}); err != nil {
		t.Fatalf("CreateVideo failed: %v", err)
	}
	if err := repo.SaveUploadSession(ctx, "vid_concurrent", "owner", "raw/owner/vid_concurrent.mp4", 100, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("SaveUploadSession failed: %v", err)
	}
	provider := &fakeHeatProvider{samples: []biz.VideoHeatSample{{VideoID: "vid_concurrent", UniqueSessions: 200}}}
	workflow := &fakeHQWorkflow{delay: 5 * time.Millisecond}
	uc := biz.NewHeatEscalationUsecase(provider, repo, workflow, 50, time.Hour)

	const workers = 8
	var wg sync.WaitGroup
	var total atomic.Int64
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := uc.EvaluateOnce(ctx)
			if err != nil {
				errs <- err
				return
			}
			total.Add(int64(n))
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent EvaluateOnce failed: %v", err)
	}
	if total.Load() != 1 {
		t.Fatalf("total dispatched = %d, want 1", total.Load())
	}
	if workflow.callCount() != 1 {
		t.Fatalf("workflow calls = %d, want 1", workflow.callCount())
	}
	workflow.mu.Lock()
	call := workflow.calls[0]
	workflow.mu.Unlock()
	if call.VideoID != "vid_concurrent" || call.RawObjectKey != "raw/owner/vid_concurrent.mp4" ||
		!call.EnableDRM || call.HeatScore != 200 {
		t.Fatalf("unexpected workflow dispatch input: %+v", call)
	}
	if repo.TranscodeStage("vid_concurrent") != biz.TranscodeStageHQQueued {
		t.Fatalf("stage = %d, want HQ_QUEUED", repo.TranscodeStage("vid_concurrent"))
	}
	if repo.HeatScore("vid_concurrent") != 200 {
		t.Fatalf("heat score = %d, want 200", repo.HeatScore("vid_concurrent"))
	}
}

func TestHeatEscalationUsecase_ProviderErrorAndValidation(t *testing.T) {
	provider := &fakeHeatProvider{err: errors.New("clickhouse down")}
	store := newFakeTierStore()
	workflow := &fakeHQWorkflow{}
	uc := biz.NewHeatEscalationUsecase(provider, store, workflow, 50, time.Hour)
	if n, err := uc.EvaluateOnce(context.Background()); err == nil || n != 0 {
		t.Fatalf("provider error = (%d, %v), want (0, error)", n, err)
	}
	if uc.Threshold() != 50 || uc.Window() != time.Hour {
		t.Fatalf("unexpected normalized config: threshold=%d window=%v", uc.Threshold(), uc.Window())
	}
	empty := biz.NewHeatEscalationUsecase(nil, nil, nil, 0, 0)
	if empty.Threshold() != 50 || empty.Window() != 24*time.Hour {
		t.Fatalf("defaults = threshold %d window %v", empty.Threshold(), empty.Window())
	}
	if _, err := empty.EvaluateOnce(context.Background()); err == nil {
		t.Fatalf("expected error when dependencies are missing")
	}
}
