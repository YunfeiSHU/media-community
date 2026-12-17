package server

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeHeatEvaluator struct {
	mu         sync.Mutex
	calls      int
	dispatched int
	err        error
	notify     chan struct{}
}

func newFakeHeatEvaluator(dispatched int, err error) *fakeHeatEvaluator {
	return &fakeHeatEvaluator{
		dispatched: dispatched,
		err:        err,
		notify:     make(chan struct{}, 64),
	}
}

func (f *fakeHeatEvaluator) EvaluateOnce(_ context.Context) (int, error) {
	f.mu.Lock()
	f.calls++
	dispatched := f.dispatched
	err := f.err
	f.mu.Unlock()
	select {
	case f.notify <- struct{}{}:
	default:
	}
	return dispatched, err
}

func (f *fakeHeatEvaluator) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func waitForHeatCalls(t *testing.T, evaluator *fakeHeatEvaluator, want int) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for evaluator.callCount() < want {
		select {
		case <-evaluator.notify:
		case <-deadline:
			t.Fatalf("timed out waiting for %d evaluations, got %d", want, evaluator.callCount())
		}
	}
}

func TestHeatEscalationScheduler_StartStopGracefulAndIdempotent(t *testing.T) {
	evaluator := newFakeHeatEvaluator(2, nil)
	cfg := HeatEscalationConfig{Threshold: 50, Window: 24 * time.Hour, ScanInterval: 10 * time.Millisecond}
	scheduler := NewHeatEscalationScheduler(evaluator, cfg)
	startErr := make(chan error, 1)
	go func() { startErr <- scheduler.Start(context.Background()) }()

	waitForHeatCalls(t, evaluator, 2)
	if scheduler.Config() != cfg {
		t.Fatalf("Config = %+v, want %+v", scheduler.Config(), cfg)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := scheduler.Stop(stopCtx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if err := scheduler.Stop(stopCtx); err != nil {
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
	callsAfterStop := evaluator.callCount()
	time.Sleep(40 * time.Millisecond)
	if got := evaluator.callCount(); got != callsAfterStop {
		t.Fatalf("scheduler kept running after Stop: calls %d -> %d", callsAfterStop, got)
	}
}

func TestHeatEscalationScheduler_StopsWhenParentContextCancelled(t *testing.T) {
	evaluator := newFakeHeatEvaluator(0, nil)
	scheduler := NewHeatEscalationScheduler(evaluator, HeatEscalationConfig{ScanInterval: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	startErr := make(chan error, 1)
	go func() { startErr <- scheduler.Start(ctx) }()
	waitForHeatCalls(t, evaluator, 1)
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
	if err := scheduler.Stop(stopCtx); err != nil {
		t.Fatalf("Stop after context cancellation failed: %v", err)
	}
}

func TestHeatEscalationScheduler_ContinuesAfterEvaluatorError(t *testing.T) {
	evaluator := newFakeHeatEvaluator(0, errors.New("clickhouse unavailable"))
	scheduler := NewHeatEscalationScheduler(evaluator, HeatEscalationConfig{ScanInterval: 5 * time.Millisecond})
	startErr := make(chan error, 1)
	go func() { startErr <- scheduler.Start(context.Background()) }()
	waitForHeatCalls(t, evaluator, 2)
	stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := scheduler.Stop(stopCtx); err != nil {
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

func TestHeatEscalationScheduler_NilEvaluatorAndStopBeforeStart(t *testing.T) {
	scheduler := NewHeatEscalationScheduler(nil, HeatEscalationConfig{})
	if err := scheduler.Start(context.Background()); err == nil {
		t.Fatalf("expected error when evaluator is nil")
	}
	if err := scheduler.Stop(context.Background()); err != nil {
		t.Fatalf("Stop before Start should be safe: %v", err)
	}
	var nilScheduler *HeatEscalationScheduler
	if err := nilScheduler.Stop(context.Background()); err != nil {
		t.Fatalf("nil scheduler Stop should be safe: %v", err)
	}
}

func TestLoadHeatEscalationConfigFromEnv(t *testing.T) {
	t.Setenv("VOD_HQ_HEAT_THRESHOLD", "")
	t.Setenv("VOD_HQ_HEAT_WINDOW", "")
	t.Setenv("VOD_HQ_SCAN_INTERVAL", "")
	cfg := LoadHeatEscalationConfigFromEnv()
	if cfg.Threshold != 50 || cfg.Window != 24*time.Hour || cfg.ScanInterval != time.Minute {
		t.Fatalf("defaults = %+v, want 50/24h/1m", cfg)
	}

	t.Setenv("VOD_HQ_HEAT_THRESHOLD", "120")
	t.Setenv("VOD_HQ_HEAT_WINDOW", "6h")
	t.Setenv("VOD_HQ_SCAN_INTERVAL", "30s")
	cfg = LoadHeatEscalationConfigFromEnv()
	if cfg.Threshold != 120 || cfg.Window != 6*time.Hour || cfg.ScanInterval != 30*time.Second {
		t.Fatalf("overrides = %+v, want 120/6h/30s", cfg)
	}
	if got := NewHeatEscalationSchedulerFromEnv(newFakeHeatEvaluator(0, nil)).Config(); got != cfg {
		t.Fatalf("scheduler from env config = %+v, want %+v", got, cfg)
	}

	for _, invalid := range []struct{ threshold, window, interval string }{
		{"not-a-number", "bad-duration", "-5s"},
		{"0", "0s", "0s"},
		{"-3", "-1h", "invalid"},
	} {
		t.Setenv("VOD_HQ_HEAT_THRESHOLD", invalid.threshold)
		t.Setenv("VOD_HQ_HEAT_WINDOW", invalid.window)
		t.Setenv("VOD_HQ_SCAN_INTERVAL", invalid.interval)
		cfg = LoadHeatEscalationConfigFromEnv()
		if cfg.Threshold != 50 || cfg.Window != 24*time.Hour || cfg.ScanInterval != time.Minute {
			t.Fatalf("invalid env %+v = %+v, want defaults", invalid, cfg)
		}
	}
}

func TestHeatEscalationScheduler_ConcurrentStop(t *testing.T) {
	evaluator := newFakeHeatEvaluator(1, nil)
	scheduler := NewHeatEscalationScheduler(evaluator, HeatEscalationConfig{ScanInterval: time.Hour})
	startErr := make(chan error, 1)
	go func() { startErr <- scheduler.Start(context.Background()) }()
	waitForHeatCalls(t, evaluator, 1)

	var wg sync.WaitGroup
	var failures atomic.Int64
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := scheduler.Stop(ctx); err != nil {
				failures.Add(1)
			}
		}()
	}
	wg.Wait()
	if failures.Load() != 0 {
		t.Fatalf("concurrent Stop failures = %d", failures.Load())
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
