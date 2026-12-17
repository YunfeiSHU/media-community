package data

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
)

const ScratchDiskPressureErrorType = "ScratchDiskPressure"

// ErrScratchDiskPressure is the sentinel cause wrapped by retryable
// ScratchDiskPressure Temporal application errors.
var ErrScratchDiskPressure = errors.New("scratch disk pressure")

// DiskSpaceStats captures filesystem capacity for the scratch volume.
type DiskSpaceStats struct {
	FreeBytes  uint64
	TotalBytes uint64
}

// UsageRatio returns the fraction of the volume currently in use in [0, 1].
func (s DiskSpaceStats) UsageRatio() float64 {
	if s.TotalBytes == 0 {
		return 0
	}
	free := s.FreeBytes
	if free > s.TotalBytes {
		free = s.TotalBytes
	}
	return float64(s.TotalBytes-free) / float64(s.TotalBytes)
}

// CheckDiskSpace returns available and total bytes for the volume containing path.
func CheckDiskSpace(path string) (DiskSpaceStats, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		p = "."
	}
	p = nearestExistingPath(p)
	return getDiskSpace(p)
}

func nearestExistingPath(path string) string {
	candidate := path
	for i := 0; i < 64; i++ {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		parent := filepath.Dir(candidate)
		if parent == candidate || parent == "" {
			break
		}
		candidate = parent
	}
	return path
}

// IsScratchDiskPressureError reports whether err represents scratch disk
// pressure returned by ScratchAdmissionGuard.
func IsScratchDiskPressureError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrScratchDiskPressure) {
		return true
	}
	var appErr *temporal.ApplicationError
	if errors.As(err, &appErr) {
		return appErr.Type() == ScratchDiskPressureErrorType
	}
	return false
}

// ScratchAdmissionGuard gates transcode work on scratch disk headroom and
// triggers stale scratch reaping before rejecting admission.
type ScratchAdmissionGuard struct {
	workDir       string
	minFreeBytes  uint64
	maxUsageRatio float64
	scratchTTL    time.Duration
	statFn        func(path string) (DiskSpaceStats, error)
	reapFn        func(workDir string, maxAge time.Duration, now time.Time) (int, error)
	nowFn         func() time.Time
}

// NewScratchAdmissionGuard builds a guard from pipeline configuration.
func NewScratchAdmissionGuard(cfg VODPipelineConfig) *ScratchAdmissionGuard {
	ttl := cfg.ScratchTTL
	if ttl <= 0 {
		ttl = 2 * time.Hour
	}
	return &ScratchAdmissionGuard{
		workDir:       strings.TrimSpace(cfg.WorkDir),
		minFreeBytes:  cfg.MinFreeScratchBytes,
		maxUsageRatio: cfg.MaxScratchUsageRatio,
		scratchTTL:    ttl,
		statFn:        CheckDiskSpace,
		reapFn:        ReapStaleScratchDirs,
		nowFn:         time.Now,
	}
}

// WithStatFn overrides the filesystem statistics probe (for tests).
func (g *ScratchAdmissionGuard) WithStatFn(fn func(path string) (DiskSpaceStats, error)) *ScratchAdmissionGuard {
	if g != nil && fn != nil {
		g.statFn = fn
	}
	return g
}

// WithReapFn overrides the scratch reaper (for tests).
func (g *ScratchAdmissionGuard) WithReapFn(fn func(workDir string, maxAge time.Duration, now time.Time) (int, error)) *ScratchAdmissionGuard {
	if g != nil && fn != nil {
		g.reapFn = fn
	}
	return g
}

// WithNowFn overrides the clock (for tests).
func (g *ScratchAdmissionGuard) WithNowFn(fn func() time.Time) *ScratchAdmissionGuard {
	if g != nil && fn != nil {
		g.nowFn = fn
	}
	return g
}

func (g *ScratchAdmissionGuard) effectiveWorkDir() string {
	if g == nil {
		return os.TempDir()
	}
	if wd := strings.TrimSpace(g.workDir); wd != "" {
		return wd
	}
	return os.TempDir()
}

func (g *ScratchAdmissionGuard) effectiveScratchTTL() time.Duration {
	if g != nil && g.scratchTTL > 0 {
		return g.scratchTTL
	}
	return 2 * time.Hour
}

func (g *ScratchAdmissionGuard) stat(path string) (DiskSpaceStats, error) {
	if g != nil && g.statFn != nil {
		return g.statFn(path)
	}
	return CheckDiskSpace(path)
}

func (g *ScratchAdmissionGuard) reap(maxAge time.Duration, now time.Time) (int, error) {
	workDir := g.effectiveWorkDir()
	if g != nil && g.reapFn != nil {
		return g.reapFn(workDir, maxAge, now)
	}
	return ReapStaleScratchDirs(workDir, maxAge, now)
}

func (g *ScratchAdmissionGuard) now() time.Time {
	if g != nil && g.nowFn != nil {
		return g.nowFn()
	}
	return time.Now()
}

func (g *ScratchAdmissionGuard) exceedsThresholds(stats DiskSpaceStats) bool {
	if g == nil {
		return false
	}
	if g.minFreeBytes > 0 && stats.FreeBytes < g.minFreeBytes {
		return true
	}
	if g.maxUsageRatio > 0 && stats.UsageRatio() > g.maxUsageRatio {
		return true
	}
	return false
}

func (g *ScratchAdmissionGuard) pressureError(stats DiskSpaceStats) error {
	workDir := g.effectiveWorkDir()
	message := fmt.Sprintf(
		"scratch disk pressure on %s: free=%d bytes total=%d bytes usage=%.1f%% (min_free=%d bytes max_usage=%.1f%%)",
		workDir, stats.FreeBytes, stats.TotalBytes, stats.UsageRatio()*100, g.minFreeBytes, g.maxUsageRatio*100,
	)
	return temporal.NewApplicationErrorWithCause(message, ScratchDiskPressureErrorType, ErrScratchDiskPressure)
}

// CheckAdmission verifies scratch disk headroom. When thresholds are breached it
// tries to reap stale scratch directories and re-checks once; if pressure
// persists it returns a retryable ScratchDiskPressure application error so
// Temporal can reschedule the activity on another healthy worker.
func (g *ScratchAdmissionGuard) CheckAdmission(ctx context.Context) error {
	if g == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	workDir := g.effectiveWorkDir()
	stats, err := g.stat(workDir)
	if err != nil {
		// Fail open when the probe itself fails unexpectedly; offline/local runs
		// should not be blocked by an unsupported filesystem query.
		log.Printf("vod disk guard: check %s warning: %v (allowing admission)", workDir, err)
		return nil
	}
	if !g.exceedsThresholds(stats) {
		return nil
	}
	if _, reapErr := g.reap(g.effectiveScratchTTL(), g.now()); reapErr != nil {
		log.Printf("vod disk guard: reaping stale scratch after pressure warning: %v", reapErr)
	}
	statsAfter, retryErr := g.stat(workDir)
	if retryErr == nil && !g.exceedsThresholds(statsAfter) {
		return nil
	}
	if retryErr != nil {
		statsAfter = stats
	}
	return g.pressureError(statsAfter)
}
