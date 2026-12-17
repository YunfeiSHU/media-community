package server

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-kratos/kratos/v2/transport"
)

const (
	defaultHQHeatThreshold int64 = 50
	defaultHQHeatWindow          = 24 * time.Hour
	defaultHQScanInterval        = time.Minute
)

// HeatEscalationConfig controls how often and how aggressively the scheduler
// scans ClickHouse heat metrics to trigger stage-2 HQ transcoding.
type HeatEscalationConfig struct {
	Threshold    int64
	Window       time.Duration
	ScanInterval time.Duration
}

// DefaultHeatEscalationConfig returns the production defaults.
func DefaultHeatEscalationConfig() HeatEscalationConfig {
	return HeatEscalationConfig{
		Threshold:    defaultHQHeatThreshold,
		Window:       defaultHQHeatWindow,
		ScanInterval: defaultHQScanInterval,
	}
}

// LoadHeatEscalationConfigFromEnv parses VOD_HQ_HEAT_THRESHOLD (default 50),
// VOD_HQ_HEAT_WINDOW (default 24h) and VOD_HQ_SCAN_INTERVAL (default 1m).
func LoadHeatEscalationConfigFromEnv() HeatEscalationConfig {
	cfg := DefaultHeatEscalationConfig()
	if raw := strings.TrimSpace(os.Getenv("VOD_HQ_HEAT_THRESHOLD")); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed > 0 {
			cfg.Threshold = parsed
		} else {
			log.Printf("vod heat scheduler: invalid VOD_HQ_HEAT_THRESHOLD %q, using default %d", raw, defaultHQHeatThreshold)
		}
	}
	if raw := strings.TrimSpace(os.Getenv("VOD_HQ_HEAT_WINDOW")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			cfg.Window = parsed
		} else {
			log.Printf("vod heat scheduler: invalid VOD_HQ_HEAT_WINDOW %q, using default %s", raw, defaultHQHeatWindow)
		}
	}
	if raw := strings.TrimSpace(os.Getenv("VOD_HQ_SCAN_INTERVAL")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			cfg.ScanInterval = parsed
		} else {
			log.Printf("vod heat scheduler: invalid VOD_HQ_SCAN_INTERVAL %q, using default %s", raw, defaultHQScanInterval)
		}
	}
	return cfg
}

// HeatEvaluator is the narrow usecase surface required by the scheduler.
type HeatEvaluator interface {
	EvaluateOnce(ctx context.Context) (int, error)
}

var _ transport.Server = (*HeatEscalationScheduler)(nil)

// HeatEscalationScheduler periodically scans video heat metrics and dispatches
// stage-2 HQ upgrades. It implements Kratos transport.Server.
type HeatEscalationScheduler struct {
	evaluator HeatEvaluator
	cfg       HeatEscalationConfig

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	started bool
}

// NewHeatEscalationScheduler constructs a scheduler, normalizing zero values.
func NewHeatEscalationScheduler(evaluator HeatEvaluator, cfg HeatEscalationConfig) *HeatEscalationScheduler {
	defaults := DefaultHeatEscalationConfig()
	if cfg.Threshold <= 0 {
		cfg.Threshold = defaults.Threshold
	}
	if cfg.Window <= 0 {
		cfg.Window = defaults.Window
	}
	if cfg.ScanInterval <= 0 {
		cfg.ScanInterval = defaults.ScanInterval
	}
	return &HeatEscalationScheduler{evaluator: evaluator, cfg: cfg}
}

// NewHeatEscalationSchedulerFromEnv constructs a scheduler from environment.
func NewHeatEscalationSchedulerFromEnv(evaluator HeatEvaluator) *HeatEscalationScheduler {
	return NewHeatEscalationScheduler(evaluator, LoadHeatEscalationConfigFromEnv())
}

// Config returns the effective scheduler configuration.
func (s *HeatEscalationScheduler) Config() HeatEscalationConfig {
	if s == nil {
		return HeatEscalationConfig{}
	}
	return s.cfg
}

// Start runs the periodic heat evaluation loop until the context is cancelled
// or Stop is invoked.
func (s *HeatEscalationScheduler) Start(ctx context.Context) error {
	if s == nil || s.evaluator == nil {
		return fmt.Errorf("heat scheduler: evaluator is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	if s.started && s.done != nil {
		done := s.done
		s.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.cancel = cancel
	s.done = done
	s.started = true
	s.mu.Unlock()

	go s.loop(runCtx, done)
	select {
	case <-runCtx.Done():
		return nil
	case <-done:
		return nil
	}
}

func (s *HeatEscalationScheduler) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	s.evaluateOnce(ctx)
	ticker := time.NewTicker(s.cfg.ScanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.evaluateOnce(ctx)
		}
	}
}

func (s *HeatEscalationScheduler) evaluateOnce(ctx context.Context) {
	if s == nil || s.evaluator == nil {
		return
	}
	if ctx != nil && ctx.Err() != nil {
		return
	}
	dispatched, err := s.evaluator.EvaluateOnce(ctx)
	if err != nil {
		if ctx == nil || ctx.Err() == nil {
			log.Printf("vod heat scheduler warning: %v", err)
		}
		return
	}
	if dispatched > 0 {
		log.Printf("vod heat scheduler dispatched %d HQ upgrade workflow(s)", dispatched)
	}
}

// Stop cancels the evaluation loop and waits for it to exit or ctx to expire.
func (s *HeatEscalationScheduler) Stop(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	cancel := s.cancel
	done := s.done
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
