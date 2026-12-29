package server

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-kratos/kratos/v2/transport"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/pkg/moderation"
)

const (
	defaultLiveModerationInterval        = 10 * time.Second
	defaultLiveModerationNewRoomInterval = 5 * time.Second
	defaultLiveModerationNewRoomWindow   = 60 * time.Second
	defaultLiveModerationCutoffBudget    = 2800 * time.Millisecond
	defaultLiveModerationSampleTimeout   = 2 * time.Second
	defaultLiveModerationConcurrency     = 4
)

// LiveModerationController is the minimal usecase surface needed by the
// periodic live frame moderation scanner.
type LiveModerationController interface {
	ListLiveRooms(ctx context.Context) ([]biz.LivePublisher, error)
	ForceCutoff(ctx context.Context, req *livev1.ForceCutoffRequest) (*livev1.ForceCutoffResponse, error)
}

// LiveFrameSample represents one captured snapshot (and optional metadata) from
// an active live room stream.
type LiveFrameSample struct {
	RoomID          string
	AnchorUID       string
	StreamURL       string
	FramePaths      []string
	FrameLabels     []string
	AudioTranscript string
	Cleanup         func()
}

// LiveFrameSampler captures a video frame (or stream probe) for moderation.
type LiveFrameSampler interface {
	SampleRoom(ctx context.Context, room *livev1.LiveRoom) (LiveFrameSample, error)
}

// LiveModerationAuditRecord captures one moderation enforcement decision.
type LiveModerationAuditRecord struct {
	RoomID       string
	AnchorUID    string
	Action       string
	Reason       string
	RiskLabels   []string
	ElapsedMs    int64
	Disconnected bool
	CreatedAt    time.Time
}

// ModerationAuditStore persists live moderation decisions for compliance audits.
type ModerationAuditStore interface {
	RecordLiveModerationAudit(ctx context.Context, record LiveModerationAuditRecord) error
}

// MemoryModerationAuditStore keeps audit records in memory (for local dev & tests).
type MemoryModerationAuditStore struct {
	mu      sync.Mutex
	records []LiveModerationAuditRecord
}

// RecordLiveModerationAudit appends a record safely.
func (s *MemoryModerationAuditStore) RecordLiveModerationAudit(_ context.Context, record LiveModerationAuditRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, record)
	return nil
}

// Snapshot returns a copy of all recorded moderation audit entries.
func (s *MemoryModerationAuditStore) Snapshot() []LiveModerationAuditRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]LiveModerationAuditRecord, len(s.records))
	copy(out, s.records)
	return out
}

// FFmpegFrameSampler extracts one JPEG keyframe from an SRS HTTP-FLV stream
// using local ffmpeg, cleaning up the temporary file after auditing.
type FFmpegFrameSampler struct {
	SRSHTTPBaseURL string
	FFmpegBin      string
	Timeout        time.Duration
}

// NewFFmpegFrameSampler constructs an FFmpegFrameSampler from SRS HTTP base URL.
func NewFFmpegFrameSampler(srsHTTPBaseURL string) *FFmpegFrameSampler {
	base := strings.TrimRight(strings.TrimSpace(srsHTTPBaseURL), "/")
	if base == "" {
		base = "http://localhost:8080"
	}
	bin := strings.TrimSpace(os.Getenv("FFMPEG_BIN"))
	if bin == "" {
		bin = "ffmpeg"
	}
	return &FFmpegFrameSampler{
		SRSHTTPBaseURL: base,
		FFmpegBin:      bin,
		Timeout:        defaultLiveModerationSampleTimeout,
	}
}

// SampleRoom runs ffmpeg to capture one frame into a temp JPEG file.
func (s *FFmpegFrameSampler) SampleRoom(ctx context.Context, room *livev1.LiveRoom) (LiveFrameSample, error) {
	if room == nil || strings.TrimSpace(room.GetRoomId()) == "" {
		return LiveFrameSample{}, fmt.Errorf("live moderation sampler: empty room")
	}
	app := strings.TrimSpace(room.GetSrsApp())
	if app == "" {
		app = "live"
	}
	stream := strings.TrimSpace(room.GetSrsStream())
	if stream == "" {
		stream = room.GetRoomId()
	}
	streamURL := fmt.Sprintf("%s/%s/%s.flv", s.SRSHTTPBaseURL, app, stream)

	tmpDir, err := os.MkdirTemp("", "live-mod-frame-*")
	if err != nil {
		return LiveFrameSample{}, fmt.Errorf("live moderation sampler: mktemp: %w", err)
	}
	framePath := filepath.Join(tmpDir, room.GetRoomId()+".jpg")

	timeout := s.Timeout
	if timeout <= 0 {
		timeout = defaultLiveModerationSampleTimeout
	}
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(
		cmdCtx,
		s.FFmpegBin,
		"-nostdin",
		"-loglevel", "error",
		"-y",
		"-i", streamURL,
		"-frames:v", "1",
		"-q:v", "5",
		framePath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(tmpDir)
		return LiveFrameSample{}, fmt.Errorf("live moderation sampler: ffmpeg %s: %w (%s)", streamURL, err, strings.TrimSpace(string(out)))
	}
	return LiveFrameSample{
		RoomID:     room.GetRoomId(),
		AnchorUID:  room.GetAnchorUid(),
		StreamURL:  streamURL,
		FramePaths: []string{framePath},
		Cleanup: func() {
			_ = os.RemoveAll(tmpDir)
		},
	}, nil
}

// LoadModerationIntervalFromEnv parses LIVE_MODERATION_INTERVAL (default 10s).
func LoadModerationIntervalFromEnv() time.Duration {
	return loadDurationFromEnv("LIVE_MODERATION_INTERVAL", defaultLiveModerationInterval)
}

// LoadModerationNewRoomIntervalFromEnv parses LIVE_MODERATION_NEW_ROOM_INTERVAL (default 5s).
func LoadModerationNewRoomIntervalFromEnv() time.Duration {
	return loadDurationFromEnv("LIVE_MODERATION_NEW_ROOM_INTERVAL", defaultLiveModerationNewRoomInterval)
}

var _ transport.Server = (*LiveModerationScanner)(nil)

// LiveModerationScanner periodically samples active live streams, runs
// moderation.ContentAuditor, and enforces ForceCutoff within <= 3s on high-risk hits.
type LiveModerationScanner struct {
	ctrl            LiveModerationController
	sampler         LiveFrameSampler
	auditor         moderation.ContentAuditor
	auditStore      ModerationAuditStore
	interval        time.Duration
	newRoomInterval time.Duration
	newRoomWindow   time.Duration
	cutoffBudget    time.Duration
	now             func() time.Time

	mu          sync.Mutex
	lastScanned map[string]time.Time
	cancel      context.CancelFunc
	done        chan struct{}
	started     bool
}

// NewLiveModerationScanner builds a scanner with env defaults.
func NewLiveModerationScanner(
	ctrl LiveModerationController,
	sampler LiveFrameSampler,
	auditor moderation.ContentAuditor,
	auditStore ModerationAuditStore,
) *LiveModerationScanner {
	if auditor == nil {
		auditor = moderation.NewContentAuditorFromEnv()
	}
	if auditStore == nil {
		auditStore = &MemoryModerationAuditStore{}
	}
	return &LiveModerationScanner{
		ctrl:            ctrl,
		sampler:         sampler,
		auditor:         auditor,
		auditStore:      auditStore,
		interval:        LoadModerationIntervalFromEnv(),
		newRoomInterval: LoadModerationNewRoomIntervalFromEnv(),
		newRoomWindow:   defaultLiveModerationNewRoomWindow,
		cutoffBudget:    defaultLiveModerationCutoffBudget,
		now:             time.Now,
		lastScanned:     make(map[string]time.Time),
	}
}

// WithIntervals overrides steady-state and newly-started room scan intervals.
func (s *LiveModerationScanner) WithIntervals(steady, newRoom time.Duration) *LiveModerationScanner {
	if s != nil {
		if steady > 0 {
			s.interval = steady
		}
		if newRoom > 0 {
			s.newRoomInterval = newRoom
		}
	}
	return s
}

// WithNow overrides the clock for deterministic tests.
func (s *LiveModerationScanner) WithNow(fn func() time.Time) *LiveModerationScanner {
	if s != nil && fn != nil {
		s.now = fn
	}
	return s
}

// Start runs the periodic live moderation scanner until stopped.
func (s *LiveModerationScanner) Start(ctx context.Context) error {
	if s == nil || s.ctrl == nil || s.sampler == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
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

// Stop gracefully shuts down the scanner loop.
func (s *LiveModerationScanner) Stop(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	cancel := s.cancel
	done := s.done
	s.started = false
	s.cancel = nil
	s.done = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done == nil {
		return nil
	}
	if ctx == nil {
		<-done
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *LiveModerationScanner) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	tickPeriod := s.newRoomInterval
	if tickPeriod <= 0 || (s.interval > 0 && s.interval < tickPeriod) {
		tickPeriod = s.interval
	}
	if tickPeriod <= 0 {
		tickPeriod = defaultLiveModerationNewRoomInterval
	}
	ticker := time.NewTicker(tickPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			_, _ = s.ScanOnce(ctx)
		}
	}
}

// ScanOnce runs one moderation sweep over all due LIVE/LINK_MIC rooms and
// returns the number of high-risk rooms cut off.
func (s *LiveModerationScanner) ScanOnce(ctx context.Context) (cutoffs int, err error) {
	if s == nil || s.ctrl == nil || s.sampler == nil || s.auditor == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rooms, err := s.ctrl.ListLiveRooms(ctx)
	if err != nil {
		return 0, fmt.Errorf("live moderation: list live rooms: %w", err)
	}
	now := s.now()
	due := make([]*livev1.LiveRoom, 0, len(rooms))
	activeIDs := make(map[string]struct{}, len(rooms))
	for _, pub := range rooms {
		room := pub.LiveRoom
		if room == nil {
			continue
		}
		if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE &&
			room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
			continue
		}
		activeIDs[room.GetRoomId()] = struct{}{}
		if s.isRoomDue(room, now) {
			due = append(due, room)
		}
	}
	s.pruneInactive(activeIDs)
	if len(due) == 0 {
		return 0, nil
	}

	sem := make(chan struct{}, defaultLiveModerationConcurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, room := range due {
		room := room
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if s.scanRoom(ctx, room) {
				mu.Lock()
				cutoffs++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return cutoffs, nil
}

func (s *LiveModerationScanner) isRoomDue(room *livev1.LiveRoom, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	last, seen := s.lastScanned[room.GetRoomId()]
	if !seen {
		s.lastScanned[room.GetRoomId()] = now
		return true
	}
	period := s.interval
	if room.GetStartedAtUnix() > 0 && now.Sub(time.Unix(room.GetStartedAtUnix(), 0)) < s.newRoomWindow {
		if s.newRoomInterval > 0 && s.newRoomInterval < period {
			period = s.newRoomInterval
		}
	}
	if now.Sub(last) < period {
		return false
	}
	s.lastScanned[room.GetRoomId()] = now
	return true
}

func (s *LiveModerationScanner) pruneInactive(activeIDs map[string]struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.lastScanned {
		if _, ok := activeIDs[id]; !ok {
			delete(s.lastScanned, id)
		}
	}
}

func (s *LiveModerationScanner) scanRoom(ctx context.Context, room *livev1.LiveRoom) bool {
	sample, err := s.sampler.SampleRoom(ctx, room)
	if err != nil {
		// Unreachable SRS or transiently offline stream: log quietly, never ban on transport error.
		return false
	}
	if sample.Cleanup != nil {
		defer sample.Cleanup()
	}

	auditRes, err := s.auditor.AuditMedia(ctx, moderation.MediaAuditInput{
		VideoID:         room.GetRoomId(),
		FramePaths:      sample.FramePaths,
		FrameLabels:     sample.FrameLabels,
		AudioTranscript: sample.AudioTranscript,
	})
	if err != nil {
		log.Printf("live moderation: audit error room_id=%s: %v", room.GetRoomId(), err)
		return false
	}
	if auditRes.Status != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED {
		return false
	}

	cutoffBudget := s.cutoffBudget
	if cutoffBudget <= 0 || cutoffBudget > 3*time.Second {
		cutoffBudget = defaultLiveModerationCutoffBudget
	}
	cutoffCtx, cancel := context.WithTimeout(ctx, cutoffBudget)
	defer cancel()

	reason := strings.TrimSpace(auditRes.Reason)
	if reason == "" {
		reason = "live frame moderation rejected"
	}
	resp, err := s.ctrl.ForceCutoff(cutoffCtx, &livev1.ForceCutoffRequest{
		RoomId:      room.GetRoomId(),
		Reason:      reason,
		OperatorUid: "live-moderation-scanner",
	})
	elapsedMs := int64(0)
	disconnected := false
	if err != nil {
		log.Printf("live moderation: ForceCutoff failed room_id=%s reason=%q: %v", room.GetRoomId(), reason, err)
	} else if resp != nil {
		elapsedMs = resp.GetElapsedMs()
		disconnected = resp.GetDisconnected()
	}
	if s.auditStore != nil {
		_ = s.auditStore.RecordLiveModerationAudit(context.Background(), LiveModerationAuditRecord{
			RoomID:       room.GetRoomId(),
			AnchorUID:    room.GetAnchorUid(),
			Action:       "force_cutoff",
			Reason:       reason,
			RiskLabels:   append([]string(nil), auditRes.RiskLabels...),
			ElapsedMs:    elapsedMs,
			Disconnected: disconnected,
			CreatedAt:    s.now(),
		})
	}
	return err == nil
}
