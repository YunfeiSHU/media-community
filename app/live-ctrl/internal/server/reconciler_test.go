package server_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/app/live-ctrl/internal/server"
	"github.com/media-project/media-project/pkg/media/srs"
)

type reconcileProber struct {
	streams []srs.StreamInfo
	err     error
	calls   atomic.Int32
}

func (p *reconcileProber) ListActiveStreams(_ context.Context) ([]srs.StreamInfo, error) {
	p.calls.Add(1)
	if p.err != nil {
		return nil, p.err
	}
	return p.streams, nil
}

func createReconcileRoom(t *testing.T, repo *data.MemoryLiveRepo, roomID string, status livev1.RoomStatus, startedAt time.Time) {
	t.Helper()
	room := &livev1.LiveRoom{
		RoomId:    roomID,
		AnchorUid: "anchor-1",
		Title:     "reconcile " + roomID,
		StreamKey: "sk_" + roomID,
		Status:    status,
		SrsApp:    "live",
		SrsStream: roomID,
	}
	if !startedAt.IsZero() {
		room.StartedAtUnix = startedAt.Unix()
	}
	if err := repo.CreateRoom(context.Background(), room); err != nil {
		t.Fatalf("CreateRoom(%s) failed: %v", roomID, err)
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestRoomStateReconciler_CorrectsDriftAndStopsGracefully(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	createReconcileRoom(t, repo, "room_drift", livev1.RoomStatus_ROOM_STATUS_LIVE, time.Now().Add(-time.Hour))
	createReconcileRoom(t, repo, "room_active", livev1.RoomStatus_ROOM_STATUS_LIVE, time.Now().Add(-time.Hour))
	createReconcileRoom(t, repo, "room_banned", livev1.RoomStatus_ROOM_STATUS_BANNED, time.Now().Add(-time.Hour))
	uc := biz.NewLiveUsecase(repo, webhookTestVod{}, nil, nil)
	prober := &reconcileProber{streams: []srs.StreamInfo{
		{App: "live", Name: "room_active", Active: true},
	}}

	reconciler := server.NewRoomStateReconciler(uc, prober).
		WithInterval(15 * time.Millisecond).
		WithGracePeriod(0)
	if got := reconciler.Interval(); got != 15*time.Millisecond {
		t.Fatalf("Interval() = %s, want 15ms", got)
	}
	if got := reconciler.GracePeriod(); got != 0 {
		t.Fatalf("GracePeriod() = %s, want 0", got)
	}

	startDone := make(chan error, 1)
	go func() { startDone <- reconciler.Start(ctx) }()

	waitForCondition(t, time.Second, "drifting room transitioned to IDLE", func() bool {
		room, err := repo.GetRoom(context.Background(), "room_drift")
		return err == nil && room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_IDLE
	})
	active, _ := repo.GetRoom(ctx, "room_active")
	if active.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("active room status = %v, want LIVE", active.GetStatus())
	}
	banned, _ := repo.GetRoom(ctx, "room_banned")
	if banned.GetStatus() != livev1.RoomStatus_ROOM_STATUS_BANNED {
		t.Fatalf("banned room status = %v, want BANNED", banned.GetStatus())
	}
	if prober.calls.Load() == 0 {
		t.Fatalf("reconciler did not query active streams")
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := reconciler.Stop(stopCtx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	select {
	case err := <-startDone:
		if err != nil {
			t.Fatalf("Start returned error after Stop: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("Start did not exit after Stop")
	}
}

func TestRoomStateReconciler_StartValidationAndEnvConfig(t *testing.T) {
	repo := data.NewMemoryLiveRepo()
	createReconcileRoom(t, repo, "room_env", livev1.RoomStatus_ROOM_STATUS_LIVE, time.Now().Add(-time.Hour))
	uc := biz.NewLiveUsecase(repo, webhookTestVod{}, nil, nil)
	prober := &reconcileProber{}

	t.Setenv("LIVE_RECONCILE_INTERVAL", "25ms")
	t.Setenv("LIVE_RECONCILE_GRACE_PERIOD", "3s")
	configured := server.NewRoomStateReconciler(uc, prober)
	if configured.Interval() != 25*time.Millisecond || configured.GracePeriod() != 3*time.Second {
		t.Fatalf("env config interval=%s grace=%s, want 25ms/3s", configured.Interval(), configured.GracePeriod())
	}
	t.Setenv("LIVE_RECONCILE_INTERVAL", "not-a-duration")
	t.Setenv("LIVE_RECONCILE_GRACE_PERIOD", "-1s")
	defaults := server.NewRoomStateReconciler(uc, prober)
	if defaults.Interval() != 30*time.Second || defaults.GracePeriod() != 15*time.Second {
		t.Fatalf("invalid env config must use defaults, got interval=%s grace=%s", defaults.Interval(), defaults.GracePeriod())
	}

	if err := server.NewRoomStateReconciler(nil, prober).Start(context.Background()); err == nil {
		t.Fatalf("Start with nil usecase must fail")
	}
	if err := server.NewRoomStateReconciler(uc, nil).Start(context.Background()); err == nil {
		t.Fatalf("Start with nil prober must fail")
	}
	if err := (*server.RoomStateReconciler)(nil).Stop(context.Background()); err != nil {
		t.Fatalf("nil reconciler Stop = %v, want nil", err)
	}
}

func TestRoomStateReconciler_ProberErrorKeepsRoomLive(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	createReconcileRoom(t, repo, "room_srs_down", livev1.RoomStatus_ROOM_STATUS_LIVE, time.Now().Add(-time.Hour))
	uc := biz.NewLiveUsecase(repo, webhookTestVod{}, nil, nil)
	prober := &reconcileProber{err: errors.New("srs api unavailable")}
	reconciler := server.NewRoomStateReconciler(uc, prober).WithInterval(time.Hour).WithGracePeriod(0)
	startCtx, cancel := context.WithCancel(ctx)
	startDone := make(chan error, 1)
	go func() { startDone <- reconciler.Start(startCtx) }()
	waitForCondition(t, time.Second, "prober called once", func() bool { return prober.calls.Load() >= 1 })
	cancel()
	select {
	case err := <-startDone:
		if err != nil {
			t.Fatalf("Start returned error after context cancel: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("Start did not exit after context cancel")
	}
	room, _ := repo.GetRoom(ctx, "room_srs_down")
	if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("prober error must keep room LIVE, got %v", room.GetStatus())
	}
}

type fakeABRIdleReaper struct {
	mu   sync.Mutex
	call int
}

func (f *fakeABRIdleReaper) ReapIdle(_ time.Time) int {
	f.mu.Lock()
	f.call++
	f.mu.Unlock()
	return 0
}

func (f *fakeABRIdleReaper) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.call
}

func TestLiveABRReaper_DefaultIntervalAndGracefulShutdown(t *testing.T) {
	if got := server.NewLiveABRReaper(&fakeABRIdleReaper{}).Interval(); got != 5*time.Second {
		t.Fatalf("default ABR reaper interval = %s, want 5s", got)
	}
	if err := server.NewLiveABRReaper(nil).Start(context.Background()); err == nil {
		t.Fatalf("Start with nil manager must fail")
	}
	if err := (*server.LiveABRReaper)(nil).Stop(context.Background()); err != nil {
		t.Fatalf("nil reaper Stop = %v, want nil", err)
	}

	reaper := &fakeABRIdleReaper{}
	abrReaper := server.NewLiveABRReaper(reaper, 15*time.Millisecond)
	if abrReaper.Interval() != 15*time.Millisecond {
		t.Fatalf("Interval() = %s, want 15ms", abrReaper.Interval())
	}
	startDone := make(chan error, 1)
	go func() { startDone <- abrReaper.Start(context.Background()) }()
	waitForCondition(t, time.Second, "ABR reaper first tick", func() bool { return reaper.calls() >= 1 })

	stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := abrReaper.Stop(stopCtx); err != nil {
		t.Fatalf("ABR reaper Stop failed: %v", err)
	}
	select {
	case err := <-startDone:
		if err != nil {
			t.Fatalf("ABR reaper Start returned error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("ABR reaper Start did not exit after Stop")
	}
	stoppedCalls := reaper.calls()
	time.Sleep(40 * time.Millisecond)
	if got := reaper.calls(); got != stoppedCalls {
		t.Fatalf("ABR reaper continued ticking after Stop: before=%d after=%d", stoppedCalls, got)
	}
	// Stop is idempotent.
	if err := abrReaper.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop failed: %v", err)
	}
}

func TestLiveABRReaper_ContextCancelExits(t *testing.T) {
	reaper := &fakeABRIdleReaper{}
	abrReaper := server.NewLiveABRReaper(reaper, 10*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	startDone := make(chan error, 1)
	go func() { startDone <- abrReaper.Start(ctx) }()
	waitForCondition(t, time.Second, "ABR reaper first tick", func() bool { return reaper.calls() >= 1 })
	cancel()
	select {
	case err := <-startDone:
		if err != nil {
			t.Fatalf("Start returned error after cancel: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("ABR reaper did not exit after context cancel")
	}
}

func TestRoomStateReconciler_ReentrantStartAfterStop(t *testing.T) {
	repo := data.NewMemoryLiveRepo()
	createReconcileRoom(t, repo, "room_reenter", livev1.RoomStatus_ROOM_STATUS_LIVE, time.Now().Add(-time.Hour))
	uc := biz.NewLiveUsecase(repo, webhookTestVod{}, nil, nil)
	prober := &reconcileProber{}
	reconciler := server.NewRoomStateReconciler(uc, prober).
		WithInterval(10 * time.Millisecond).
		WithGracePeriod(0)

	runOnce := func(wantCalls int32) {
		t.Helper()
		startDone := make(chan error, 1)
		go func() { startDone <- reconciler.Start(context.Background()) }()
		waitForCondition(t, time.Second, "reconciler tick", func() bool {
			return prober.calls.Load() >= wantCalls
		})
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := reconciler.Stop(stopCtx); err != nil {
			t.Fatalf("Stop failed: %v", err)
		}
		select {
		case err := <-startDone:
			if err != nil {
				t.Fatalf("Start returned error after Stop: %v", err)
			}
		case <-time.After(time.Second):
			t.Fatalf("Start did not exit after Stop")
		}
	}
	runOnce(1)
	runOnce(2)
}

func TestRoomStateReconciler_CanceledContextSkipsFirstReconcile(t *testing.T) {
	repo := data.NewMemoryLiveRepo()
	createReconcileRoom(t, repo, "room_canceled", livev1.RoomStatus_ROOM_STATUS_LIVE, time.Now().Add(-time.Hour))
	uc := biz.NewLiveUsecase(repo, webhookTestVod{}, nil, nil)
	prober := &reconcileProber{}
	reconciler := server.NewRoomStateReconciler(uc, prober).
		WithInterval(10 * time.Millisecond).
		WithGracePeriod(0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := reconciler.Start(ctx); err != nil {
		t.Fatalf("Start with canceled ctx returned error: %v", err)
	}
	time.Sleep(40 * time.Millisecond)
	if prober.calls.Load() != 0 {
		t.Fatalf("canceled ctx must not run reconcile, calls=%d", prober.calls.Load())
	}
}

func TestLiveABRReaper_ReentrantStartAfterStopAndCanceledContext(t *testing.T) {
	reaper := &fakeABRIdleReaper{}
	abrReaper := server.NewLiveABRReaper(reaper, 10*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := abrReaper.Start(ctx); err != nil {
		t.Fatalf("Start with canceled ctx returned error: %v", err)
	}
	time.Sleep(40 * time.Millisecond)
	if got := reaper.calls(); got != 0 {
		t.Fatalf("canceled ctx must not reap on first loop, calls=%d", got)
	}

	for round, want := range []int{1, 2} {
		startDone := make(chan error, 1)
		go func() { startDone <- abrReaper.Start(context.Background()) }()
		waitForCondition(t, time.Second, "ABR reaper tick", func() bool {
			return reaper.calls() >= want
		})
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		if err := abrReaper.Stop(stopCtx); err != nil {
			cancel()
			t.Fatalf("round %d Stop failed: %v", round, err)
		}
		cancel()
		select {
		case err := <-startDone:
			if err != nil {
				t.Fatalf("round %d Start returned error after Stop: %v", round, err)
			}
		case <-time.After(time.Second):
			t.Fatalf("round %d Start did not exit after Stop", round)
		}
	}
}
