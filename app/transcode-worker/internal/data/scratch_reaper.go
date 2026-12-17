package data

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/go-kratos/kratos/v2/transport"
)

var _ transport.Server = (*ScratchReaperServer)(nil)

// ScratchReaperServer periodically removes orphaned vod-worker-* scratch
// directories and checks scratch disk headroom. It implements Kratos
// transport.Server for graceful lifecycle management.
type ScratchReaperServer struct {
	guard    *ScratchAdmissionGuard
	interval time.Duration

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	started bool
}

// NewScratchReaperServer constructs a periodic scratch reaper from pipeline config.
func NewScratchReaperServer(cfg VODPipelineConfig) *ScratchReaperServer {
	interval := cfg.ScratchReapInterval
	if interval <= 0 {
		interval = defaultScratchReapInterval
	}
	return &ScratchReaperServer{
		guard:    NewScratchAdmissionGuard(cfg),
		interval: interval,
	}
}

// NewScratchReaperServerWithGuard constructs a reaper with an explicit guard.
func NewScratchReaperServerWithGuard(guard *ScratchAdmissionGuard, interval time.Duration) *ScratchReaperServer {
	if interval <= 0 {
		interval = defaultScratchReapInterval
	}
	return &ScratchReaperServer{guard: guard, interval: interval}
}

// Start runs the reaper loop until the context is cancelled or Stop is called.
func (s *ScratchReaperServer) Start(ctx context.Context) error {
	if s == nil || s.guard == nil {
		return fmt.Errorf("scratch reaper: guard is not configured")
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

func (s *ScratchReaperServer) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	s.runOnce(ctx)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runOnce(ctx)
		}
	}
}

func (s *ScratchReaperServer) runOnce(ctx context.Context) {
	if s == nil || s.guard == nil {
		return
	}
	if ctx != nil && ctx.Err() != nil {
		return
	}
	now := s.guard.now()
	if reclaimed, err := s.guard.reap(s.guard.effectiveScratchTTL(), now); err != nil {
		log.Printf("scratch reaper warning: %v", err)
	} else if reclaimed > 0 {
		log.Printf("reclaimed %d stale vod-worker scratch dir(s)", reclaimed)
	}
	if err := s.guard.CheckAdmission(ctx); err != nil {
		if IsScratchDiskPressureError(err) {
			log.Printf("scratch reaper disk pressure warning: %v", err)
		} else {
			log.Printf("scratch reaper check warning: %v", err)
		}
	}
}

// Stop gracefully stops the reaper loop and waits for it to exit.
func (s *ScratchReaperServer) Stop(ctx context.Context) error {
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
