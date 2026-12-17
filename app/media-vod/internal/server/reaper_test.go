package server

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeUploadSessionCleaner struct {
	mu      sync.Mutex
	calls   int
	removed int64
	err     error
	befores []time.Time
	notify  chan struct{}
}

func newFakeUploadSessionCleaner(removed int64, err error) *fakeUploadSessionCleaner {
	return &fakeUploadSessionCleaner{
		removed: removed,
		err:     err,
		notify:  make(chan struct{}, 64),
	}
}

func (f *fakeUploadSessionCleaner) CleanupExpiredUploadSessions(_ context.Context, before time.Time) (int64, error) {
	f.mu.Lock()
	f.calls++
	f.befores = append(f.befores, before)
	removed := f.removed
	err := f.err
	f.mu.Unlock()
	select {
	case f.notify <- struct{}{}:
	default:
	}
	return removed, err
}

func (f *fakeUploadSessionCleaner) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func waitForCalls(t *testing.T, cleaner *fakeUploadSessionCleaner, want int) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for cleaner.callCount() < want {
		select {
		case <-cleaner.notify:
		case <-deadline:
			t.Fatalf("timed out waiting for %d cleanup calls, got %d", want, cleaner.callCount())
		}
	}
}

func TestUploadSessionReaper_StartStopGracefulAndIdempotent(t *testing.T) {
	fixedNow := time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
	cleaner := newFakeUploadSessionCleaner(3, nil)
	reaper := NewUploadSessionReaper(cleaner, 10*time.Millisecond).WithNowFn(func() time.Time { return fixedNow })
	startErr := make(chan error, 1)
	go func() { startErr <- reaper.Start(context.Background()) }()

	waitForCalls(t, cleaner, 1)
	// Wait until the ticker has fired at least once too.
	waitForCalls(t, cleaner, 2)

	cleaner.mu.Lock()
	firstBefore := cleaner.befores[0]
	cleaner.mu.Unlock()
	if !firstBefore.Equal(fixedNow) {
		t.Fatalf("cleanup before = %v, want %v", firstBefore, fixedNow)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := reaper.Stop(stopCtx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if err := reaper.Stop(stopCtx); err != nil {
		t.Fatalf("second Stop should be idempotent: %v", err)
	}
	select {
	case err := <-startErr:
		if err != nil {
			t.Fatalf("Start returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Start did not return after Stop")
	}
	callsAfterStop := cleaner.callCount()
	time.Sleep(40 * time.Millisecond)
	if got := cleaner.callCount(); got != callsAfterStop {
		t.Fatalf("reaper kept running after Stop: calls %d -> %d", callsAfterStop, got)
	}
}

func TestUploadSessionReaper_StopsWhenParentContextCancelled(t *testing.T) {
	cleaner := newFakeUploadSessionCleaner(0, nil)
	reaper := NewUploadSessionReaper(cleaner, 10*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	startErr := make(chan error, 1)
	go func() { startErr <- reaper.Start(ctx) }()
	waitForCalls(t, cleaner, 1)
	cancel()
	select {
	case err := <-startErr:
		if err != nil {
			t.Fatalf("Start returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Start did not return after context cancellation")
	}
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer stopCancel()
	if err := reaper.Stop(stopCtx); err != nil {
		t.Fatalf("Stop after context cancellation failed: %v", err)
	}
}

func TestUploadSessionReaper_ContinuesAfterCleanupError(t *testing.T) {
	cleaner := newFakeUploadSessionCleaner(0, errors.New("db unavailable"))
	reaper := NewUploadSessionReaper(cleaner, 5*time.Millisecond)
	startErr := make(chan error, 1)
	go func() { startErr <- reaper.Start(context.Background()) }()
	waitForCalls(t, cleaner, 2)
	stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := reaper.Stop(stopCtx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	select {
	case err := <-startErr:
		if err != nil {
			t.Fatalf("Start returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Start did not return after Stop")
	}
}

func TestUploadSessionReaper_NilCleanerAndStopBeforeStart(t *testing.T) {
	reaper := NewUploadSessionReaper(nil, time.Second)
	if err := reaper.Start(context.Background()); err == nil {
		t.Fatalf("expected error when cleaner is nil")
	}
	if err := reaper.Stop(context.Background()); err != nil {
		t.Fatalf("Stop before Start should be safe: %v", err)
	}
	var nilReaper *UploadSessionReaper
	if err := nilReaper.Stop(context.Background()); err != nil {
		t.Fatalf("nil reaper Stop should be safe: %v", err)
	}
}

func TestLoadUploadSessionGCIntervalFromEnv(t *testing.T) {
	t.Setenv("VOD_UPLOAD_GC_INTERVAL", "")
	if got := LoadUploadSessionGCIntervalFromEnv(); got != 10*time.Minute {
		t.Fatalf("default interval = %v, want 10m", got)
	}
	t.Setenv("VOD_UPLOAD_GC_INTERVAL", "30s")
	if got := LoadUploadSessionGCIntervalFromEnv(); got != 30*time.Second {
		t.Fatalf("env interval = %v, want 30s", got)
	}
	if got := NewUploadSessionReaperFromEnv(newFakeUploadSessionCleaner(0, nil)).Interval(); got != 30*time.Second {
		t.Fatalf("NewUploadSessionReaperFromEnv interval = %v, want 30s", got)
	}
	for _, invalid := range []string{"not-a-duration", "-5s", "0s"} {
		t.Setenv("VOD_UPLOAD_GC_INTERVAL", invalid)
		if got := LoadUploadSessionGCIntervalFromEnv(); got != 10*time.Minute {
			t.Fatalf("invalid interval %q = %v, want 10m", invalid, got)
		}
	}
}

func TestUploadSessionReaper_ConcurrentStop(t *testing.T) {
	cleaner := newFakeUploadSessionCleaner(1, nil)
	reaper := NewUploadSessionReaper(cleaner, time.Hour)
	startErr := make(chan error, 1)
	go func() { startErr <- reaper.Start(context.Background()) }()
	waitForCalls(t, cleaner, 1)

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			errs <- reaper.Stop(ctx)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Stop failed: %v", err)
		}
	}
	select {
	case err := <-startErr:
		if err != nil {
			t.Fatalf("Start returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Start did not return after concurrent Stop")
	}
}
