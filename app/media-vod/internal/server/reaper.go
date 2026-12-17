package server

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-kratos/kratos/v2/transport"
)

const defaultUploadSessionGCInterval = 10 * time.Minute

// UploadSessionCleaner is the narrow usecase surface required by the reaper.
type UploadSessionCleaner interface {
	CleanupExpiredUploadSessions(ctx context.Context, before time.Time) (int64, error)
}

var _ transport.Server = (*UploadSessionReaper)(nil)

// UploadSessionReaper periodically purges expired incomplete upload sessions.
// It implements Kratos transport.Server and supports graceful shutdown.
type UploadSessionReaper struct {
	cleaner  UploadSessionCleaner
	interval time.Duration
	nowFn    func() time.Time

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	started bool
}

// LoadUploadSessionGCIntervalFromEnv parses VOD_UPLOAD_GC_INTERVAL (default 10m).
func LoadUploadSessionGCIntervalFromEnv() time.Duration {
	raw := strings.TrimSpace(os.Getenv("VOD_UPLOAD_GC_INTERVAL"))
	if raw == "" {
		return defaultUploadSessionGCInterval
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed <= 0 {
		log.Printf("vod upload session GC: invalid VOD_UPLOAD_GC_INTERVAL %q, using default %s", raw, defaultUploadSessionGCInterval)
		return defaultUploadSessionGCInterval
	}
	return parsed
}

// NewUploadSessionReaper constructs a reaper. When interval is omitted the
// VOD_UPLOAD_GC_INTERVAL setting (default 10m) is used.
func NewUploadSessionReaper(cleaner UploadSessionCleaner, intervals ...time.Duration) *UploadSessionReaper {
	interval := LoadUploadSessionGCIntervalFromEnv()
	if len(intervals) > 0 {
		interval = intervals[0]
	}
	if interval <= 0 {
		interval = defaultUploadSessionGCInterval
	}
	return &UploadSessionReaper{
		cleaner:  cleaner,
		interval: interval,
		nowFn:    time.Now,
	}
}

// NewUploadSessionReaperFromEnv constructs a reaper using VOD_UPLOAD_GC_INTERVAL.
func NewUploadSessionReaperFromEnv(cleaner UploadSessionCleaner) *UploadSessionReaper {
	return NewUploadSessionReaper(cleaner, LoadUploadSessionGCIntervalFromEnv())
}

// Interval returns the effective GC interval.
func (r *UploadSessionReaper) Interval() time.Duration {
	if r == nil {
		return 0
	}
	return r.interval
}

// WithNowFn overrides the clock (for tests).
func (r *UploadSessionReaper) WithNowFn(fn func() time.Time) *UploadSessionReaper {
	if r != nil && fn != nil {
		r.nowFn = fn
	}
	return r
}

func (r *UploadSessionReaper) now() time.Time {
	if r != nil && r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

// Start runs the periodic cleanup loop until the context is cancelled or Stop
// is invoked.
func (r *UploadSessionReaper) Start(ctx context.Context) error {
	if r == nil || r.cleaner == nil {
		return fmt.Errorf("upload session reaper: cleaner is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	if r.started && r.done != nil {
		done := r.done
		r.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	r.cancel = cancel
	r.done = done
	r.started = true
	r.mu.Unlock()

	go r.loop(runCtx, done)
	select {
	case <-runCtx.Done():
		return nil
	case <-done:
		return nil
	}
}

func (r *UploadSessionReaper) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	r.cleanupOnce(ctx)
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.cleanupOnce(ctx)
		}
	}
}

func (r *UploadSessionReaper) cleanupOnce(ctx context.Context) {
	if r == nil || r.cleaner == nil {
		return
	}
	if ctx != nil && ctx.Err() != nil {
		return
	}
	before := r.now()
	removed, err := r.cleaner.CleanupExpiredUploadSessions(ctx, before)
	if err != nil {
		if ctx == nil || ctx.Err() == nil {
			log.Printf("vod upload session GC warning: %v", err)
		}
		return
	}
	if removed > 0 {
		log.Printf("vod upload session GC removed %d expired incomplete session(s)", removed)
	}
}

// Stop cancels the cleanup loop and waits for it to exit or ctx to expire.
func (r *UploadSessionReaper) Stop(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	cancel := r.cancel
	done := r.done
	r.mu.Unlock()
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
