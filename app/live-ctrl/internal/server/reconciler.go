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
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
)

const (
	defaultReconcileInterval    = 30 * time.Second
	defaultReconcileGracePeriod = 15 * time.Second
	// DefaultLiveABRReapInterval is the default idle task reap period.
	DefaultLiveABRReapInterval = 5 * time.Second
)

func loadDurationFromEnv(name string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed <= 0 {
		log.Printf("live-ctrl: invalid %s %q, using default %s", name, raw, fallback)
		return fallback
	}
	return parsed
}

// LoadReconcileIntervalFromEnv parses LIVE_RECONCILE_INTERVAL (default 30s).
func LoadReconcileIntervalFromEnv() time.Duration {
	return loadDurationFromEnv("LIVE_RECONCILE_INTERVAL", defaultReconcileInterval)
}

// LoadReconcileGracePeriodFromEnv parses LIVE_RECONCILE_GRACE_PERIOD (default 15s).
func LoadReconcileGracePeriodFromEnv() time.Duration {
	return loadDurationFromEnv("LIVE_RECONCILE_GRACE_PERIOD", defaultReconcileGracePeriod)
}

// LiveRoomReconciler reconciles persisted live rooms against active SRS streams.
type LiveRoomReconciler interface {
	ReconcileLiveRooms(ctx context.Context, prober biz.LiveStreamProber, gracePeriod time.Duration) (int, error)
}

var _ transport.Server = (*RoomStateReconciler)(nil)

// RoomStateReconciler periodically verifies that rooms persisted as LIVE or
// LINK_MIC still have an active SRS stream, correcting drift to IDLE.
type RoomStateReconciler struct {
	reconciler  LiveRoomReconciler
	prober      biz.LiveStreamProber
	interval    time.Duration
	gracePeriod time.Duration

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	started bool
}

// NewRoomStateReconciler constructs a reconciler using env-configured periods.
// Optional intervals override [interval, gracePeriod] in that order.
func NewRoomStateReconciler(reconciler LiveRoomReconciler, prober biz.LiveStreamProber, intervals ...time.Duration) *RoomStateReconciler {
	r := &RoomStateReconciler{
		reconciler:  reconciler,
		prober:      prober,
		interval:    LoadReconcileIntervalFromEnv(),
		gracePeriod: LoadReconcileGracePeriodFromEnv(),
	}
	if len(intervals) > 0 && intervals[0] > 0 {
		r.interval = intervals[0]
	}
	if len(intervals) > 1 && intervals[1] >= 0 {
		r.gracePeriod = intervals[1]
	}
	return r
}

// WithInterval overrides the reconciliation period.
func (r *RoomStateReconciler) WithInterval(interval time.Duration) *RoomStateReconciler {
	if r != nil && interval > 0 {
		r.interval = interval
	}
	return r
}

// WithGracePeriod overrides the grace period for freshly started rooms.
func (r *RoomStateReconciler) WithGracePeriod(grace time.Duration) *RoomStateReconciler {
	if r != nil && grace >= 0 {
		r.gracePeriod = grace
	}
	return r
}

// Interval returns the effective reconcile interval.
func (r *RoomStateReconciler) Interval() time.Duration {
	if r == nil {
		return 0
	}
	return r.interval
}

// GracePeriod returns the effective reconcile grace period.
func (r *RoomStateReconciler) GracePeriod() time.Duration {
	if r == nil {
		return 0
	}
	return r.gracePeriod
}

// Start runs the reconciliation loop until the context is cancelled or Stop is called.
func (r *RoomStateReconciler) Start(ctx context.Context) error {
	if r == nil || r.reconciler == nil {
		return fmt.Errorf("live room reconciler: usecase is not configured")
	}
	if r.prober == nil {
		return fmt.Errorf("live room reconciler: stream prober is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	for r.started && r.done != nil {
		done := r.done
		select {
		case <-done:
			r.started = false
			r.cancel = nil
			r.done = nil
		default:
			r.mu.Unlock()
			select {
			case <-done:
			case <-ctx.Done():
				return nil
			}
			r.mu.Lock()
			if r.done == done && r.started {
				select {
				case <-done:
					r.started = false
					r.cancel = nil
					r.done = nil
				default:
					r.mu.Unlock()
					return nil
				}
			}
		}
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

func (r *RoomStateReconciler) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	if ctx.Err() == nil {
		r.reconcileOnce(ctx)
	}
	interval := r.interval
	if interval <= 0 {
		interval = defaultReconcileInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			r.reconcileOnce(ctx)
		}
	}
}

func (r *RoomStateReconciler) reconcileOnce(ctx context.Context) {
	if r == nil || r.reconciler == nil || r.prober == nil {
		return
	}
	if ctx != nil && ctx.Err() != nil {
		return
	}
	count, err := r.reconciler.ReconcileLiveRooms(ctx, r.prober, r.gracePeriod)
	if err != nil {
		if ctx == nil || ctx.Err() == nil {
			log.Printf("live room reconciler warning: %v", err)
		}
		return
	}
	if count > 0 {
		log.Printf("live room reconciler corrected %d drifted room(s) to IDLE", count)
	}
}

// Stop cancels the reconciliation loop and waits for it to exit or ctx to expire.
func (r *RoomStateReconciler) Stop(ctx context.Context) error {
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
		r.mu.Lock()
		if r.done == done {
			r.started = false
			r.cancel = nil
			r.done = nil
		}
		r.mu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ABRIdleReaper reaps idle ABR transcode tasks.
type ABRIdleReaper interface {
	ReapIdle(now time.Time) int
}

var _ transport.Server = (*LiveABRReaper)(nil)

// LiveABRReaper periodically reaps idle on-demand live ABR tasks and conforms
// to the Kratos transport.Server graceful-shutdown contract.
type LiveABRReaper struct {
	reaper   ABRIdleReaper
	interval time.Duration

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	started bool
}

// NewLiveABRReaper constructs an ABR reaper with a default 5s interval.
func NewLiveABRReaper(reaper ABRIdleReaper, intervals ...time.Duration) *LiveABRReaper {
	interval := DefaultLiveABRReapInterval
	if len(intervals) > 0 && intervals[0] > 0 {
		interval = intervals[0]
	}
	return &LiveABRReaper{reaper: reaper, interval: interval}
}

// Interval returns the effective reap interval.
func (r *LiveABRReaper) Interval() time.Duration {
	if r == nil {
		return 0
	}
	return r.interval
}

// Start runs the reaper loop until the context is cancelled or Stop is called.
func (r *LiveABRReaper) Start(ctx context.Context) error {
	if r == nil || r.reaper == nil {
		return fmt.Errorf("live ABR reaper: manager is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	for r.started && r.done != nil {
		done := r.done
		select {
		case <-done:
			r.started = false
			r.cancel = nil
			r.done = nil
		default:
			r.mu.Unlock()
			select {
			case <-done:
			case <-ctx.Done():
				return nil
			}
			r.mu.Lock()
			if r.done == done && r.started {
				select {
				case <-done:
					r.started = false
					r.cancel = nil
					r.done = nil
				default:
					r.mu.Unlock()
					return nil
				}
			}
		}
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

func (r *LiveABRReaper) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	if ctx.Err() == nil {
		r.reapOnce()
	}
	interval := r.interval
	if interval <= 0 {
		interval = DefaultLiveABRReapInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			if r.reaper != nil {
				r.reaper.ReapIdle(now)
			}
		}
	}
}

func (r *LiveABRReaper) reapOnce() {
	if r == nil || r.reaper == nil {
		return
	}
	r.reaper.ReapIdle(time.Now())
}

// Stop cancels the reaper loop and waits for it to exit or ctx to expire.
func (r *LiveABRReaper) Stop(ctx context.Context) error {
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
		r.mu.Lock()
		if r.done == done {
			r.started = false
			r.cancel = nil
			r.done = nil
		}
		r.mu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
