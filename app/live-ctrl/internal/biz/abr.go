package biz

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/pkg/media/srs"
	"google.golang.org/protobuf/proto"
)

// LiveABRMode controls when on-demand live ABR transcoding starts.
type LiveABRMode string

const (
	LiveABRModeOff          LiveABRMode = "off"
	LiveABRModePullOnDemand LiveABRMode = "pull_on_demand"
	LiveABRModePushEager    LiveABRMode = "push_eager"
)

const (
	// DefaultLiveABRIdleTTL is the default idle grace period for pull_on_demand tasks.
	DefaultLiveABRIdleTTL = 90 * time.Second
	// DefaultLiveABRInternalToken is the fallback token used to sign derived stream publishes.
	DefaultLiveABRInternalToken = "live_abr_internal_token"

	defaultLiveABRRTMPBaseURL = "rtmp://127.0.0.1:1935"
	defaultLiveABRApp         = "live"
	fallbackOriginWidth       = 1920
	fallbackOriginHeight      = 1080
	liveABRSegmentDurationSec = 2
	liveABRTargetFPS          = 30
	liveABRTargetGOP          = 60
	liveABRIdleReapWait       = 2 * time.Second
	liveABRIdleProbeTimeout   = 1 * time.Second
	liveABRCloseWait          = 5 * time.Second
)

// LiveABRRung describes one derived ABR rendition.
type LiveABRRung struct {
	Quality     string
	Width       int32
	Height      int32
	BitrateKbps int32
}

// LiveABRTarget is a concrete derived output target for a room.
type LiveABRTarget struct {
	Quality     string
	Width       int32
	Height      int32
	BitrateKbps int32
	StreamName  string
	RTMPURL     string
}

// LiveABRConfig configures LiveABRManager.
type LiveABRConfig struct {
	Mode          LiveABRMode
	IdleTTL       time.Duration
	InternalToken string
	UseNVENC      bool
	RTMPBaseURL   string
	Now           func() time.Time
}

// LiveTranscodeJob is a single MOT transcode run for one room.
type LiveTranscodeJob struct {
	RoomID   string
	App      string
	Stream   string
	InputURL string
	Targets  []LiveABRTarget
	UseNVENC bool
}

// LiveStreamProber lists active SRS streams (decoupled for unit tests).
type LiveStreamProber interface {
	ListActiveStreams(ctx context.Context) ([]srs.StreamInfo, error)
}

// LiveTranscodeRunner starts and supervises a MOT transcode job until ctx is canceled.
type LiveTranscodeRunner interface {
	Run(ctx context.Context, job LiveTranscodeJob) error
}

// LiveCDNPrewarmer optionally pre-warms CDN edge caches for live HLS renditions.
type LiveCDNPrewarmer interface {
	PrewarmLiveStreams(ctx context.Context, app string, streams []string) error
}

// LiveABRController is the optional ABR lifecycle controller attached to LiveUsecase.
type LiveABRController interface {
	Mode() LiveABRMode
	InternalToken() string
	OnOriginPublished(ctx context.Context, room *livev1.LiveRoom) error
	EnsureRoomABR(ctx context.Context, room *livev1.LiveRoom, forceEager bool) (*livev1.EnsureLiveABRResponse, error)
	StopRoomABR(ctx context.Context, roomID string) error
	TrackDerivedClient(roomID, clientID string)
	PopDerivedClients(roomID string) []string
	ReapIdle(now time.Time) int
}

var defaultLiveABRLadder = []LiveABRRung{
	{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500},
	{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000},
	{Quality: "360p", Width: 640, Height: 360, BitrateKbps: 600},
}

// ParseLiveABRMode normalizes LIVE_ABR_MODE; unknown/empty values default to pull_on_demand.
func ParseLiveABRMode(raw string) LiveABRMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(LiveABRModeOff):
		return LiveABRModeOff
	case string(LiveABRModePushEager):
		return LiveABRModePushEager
	case string(LiveABRModePullOnDemand), "":
		return LiveABRModePullOnDemand
	default:
		return LiveABRModePullOnDemand
	}
}

func normalizeLiveABRMode(mode LiveABRMode) LiveABRMode {
	return ParseLiveABRMode(string(mode))
}

// BuildLiveABRLadder returns only-downward ABR rungs for the source resolution.
func BuildLiveABRLadder(srcWidth, srcHeight int32) []LiveABRRung {
	_ = srcWidth
	var start int
	switch {
	case srcHeight >= 1080:
		start = 0
	case srcHeight >= 720:
		start = 1
	case srcHeight >= 480:
		start = 2
	default:
		return nil
	}
	out := make([]LiveABRRung, 0, len(defaultLiveABRLadder)-start)
	out = append(out, defaultLiveABRLadder[start:]...)
	return out
}

// BuildLiveMOTArgs builds FFmpeg single-decode multi-output (MOT) arguments with
// 2s-aligned GOPs and low-latency encoder presets.
func BuildLiveMOTArgs(inputURL string, targets []LiveABRTarget, useNVENC bool) []string {
	if len(targets) == 0 {
		return nil
	}
	args := []string{
		"-hide_banner",
		"-loglevel", "warning",
		"-nostdin",
		"-fflags", "nobuffer",
		"-flags", "low_delay",
		"-i", inputURL,
	}
	n := len(targets)
	var filter string
	if n == 1 {
		filter = fmt.Sprintf("[0:v]scale=-2:%d[v0]", targets[0].Height)
	} else {
		var b strings.Builder
		_, _ = fmt.Fprintf(&b, "[0:v]split=%d", n)
		for i := 0; i < n; i++ {
			_, _ = fmt.Fprintf(&b, "[s%d]", i)
		}
		for i, target := range targets {
			_, _ = fmt.Fprintf(&b, ";[s%d]scale=-2:%d[v%d]", i, target.Height, i)
		}
		filter = b.String()
	}
	args = append(args, "-filter_complex", filter)

	forceKeyFrames := fmt.Sprintf("expr:gte(t,n_forced*%d)", liveABRSegmentDurationSec)
	frameRate := strconv.Itoa(liveABRTargetFPS)
	gop := strconv.Itoa(liveABRTargetGOP)
	x264Params := fmt.Sprintf("keyint=%d:min-keyint=%d:scenecut=0:open_gop=0:no-scenecut=1", liveABRTargetGOP, liveABRTargetGOP)
	for i, target := range targets {
		args = append(args,
			"-map", fmt.Sprintf("[v%d]", i),
			"-map", "0:a?",
		)
		if useNVENC {
			args = append(args,
				"-c:v", "h264_nvenc",
				"-preset", "p1",
				"-tune", "ull",
				"-zerolatency", "1",
				"-pix_fmt", "yuv420p",
				"-bf", "0",
				"-no-scenecut", "1",
				"-forced-idr", "1",
			)
		} else {
			args = append(args,
				"-c:v", "libx264",
				"-preset", "ultrafast",
				"-tune", "zerolatency",
				"-profile:v", "main",
				"-pix_fmt", "yuv420p",
				"-bf", "0",
				"-x264-params", x264Params,
			)
		}
		args = append(args,
			"-r", frameRate,
			"-g", gop,
			"-keyint_min", gop,
			"-sc_threshold", "0",
			"-force_key_frames", forceKeyFrames,
		)
		if target.BitrateKbps > 0 {
			rate := strconv.Itoa(int(target.BitrateKbps)) + "k"
			args = append(args,
				"-b:v", rate,
				"-maxrate", rate,
				"-bufsize", strconv.Itoa(int(target.BitrateKbps)*2)+"k",
			)
		}
		args = append(args,
			"-c:a", "aac",
			"-b:a", "128k",
			"-ar", "44100",
			"-ac", "2",
			"-f", "flv",
			target.RTMPURL,
		)
	}
	return args
}

type liveABRStartCall struct {
	ready  chan struct{}
	result *livev1.EnsureLiveABRResponse
	err    error
}

type liveABRTask struct {
	roomID       string
	app          string
	stream       string
	mode         LiveABRMode
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}
	stopping     bool
	startedAt    time.Time
	lastViewerAt time.Time
	targets      []LiveABRTarget
	rungs        []LiveABRRung
	profiles     []*commonv1.MediaProfile
}

// LiveABRManager implements per-room on-demand ABR lifecycle management.
type LiveABRManager struct {
	cfg       LiveABRConfig
	prober    LiveStreamProber
	runner    LiveTranscodeRunner
	now       func() time.Time
	prewarmer LiveCDNPrewarmer

	baseCtx    context.Context
	baseCancel context.CancelFunc

	mu           sync.Mutex
	closed       bool
	closeDone    chan struct{}
	tasks        map[string]*liveABRTask
	starting     map[string]*liveABRStartCall
	lastViewerAt map[string]time.Time
	published    map[string]bool
	derived      map[string][]string
}

var _ LiveABRController = (*LiveABRManager)(nil)

// NewLiveABRManager constructs a LiveABRManager with local-development defaults.
func NewLiveABRManager(cfg LiveABRConfig, prober LiveStreamProber, runner LiveTranscodeRunner) *LiveABRManager {
	cfg.Mode = normalizeLiveABRMode(cfg.Mode)
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = DefaultLiveABRIdleTTL
	}
	if cfg.InternalToken == "" {
		cfg.InternalToken = DefaultLiveABRInternalToken
	}
	if strings.TrimSpace(cfg.RTMPBaseURL) == "" {
		cfg.RTMPBaseURL = defaultLiveABRRTMPBaseURL
	}
	cfg.RTMPBaseURL = strings.TrimRight(cfg.RTMPBaseURL, "/")
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &LiveABRManager{
		cfg:          cfg,
		prober:       prober,
		runner:       runner,
		now:          nowFn,
		baseCtx:      baseCtx,
		baseCancel:   baseCancel,
		tasks:        make(map[string]*liveABRTask),
		starting:     make(map[string]*liveABRStartCall),
		lastViewerAt: make(map[string]time.Time),
		published:    make(map[string]bool),
		derived:      make(map[string][]string),
	}
}

// Mode returns the configured ABR mode.
func (m *LiveABRManager) Mode() LiveABRMode {
	if m == nil {
		return LiveABRModeOff
	}
	return m.cfg.Mode
}

// InternalToken returns the shared token expected on derived stream publishes.
func (m *LiveABRManager) InternalToken() string {
	if m == nil {
		return ""
	}
	return m.cfg.InternalToken
}

// WithPrewarmer attaches an optional CDN edge prewarmer used after transcode jobs launch.
func (m *LiveABRManager) WithPrewarmer(p LiveCDNPrewarmer) *LiveABRManager {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	m.prewarmer = p
	m.mu.Unlock()
	return m
}

// OnOriginPublished records an origin publish and eagerly starts transcoding only in push_eager mode.
func (m *LiveABRManager) OnOriginPublished(_ context.Context, room *livev1.LiveRoom) error {
	if m == nil || room == nil {
		return nil
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.published[room.GetRoomId()] = true
	mode := m.cfg.Mode
	m.mu.Unlock()
	if mode != LiveABRModePushEager {
		return nil
	}
	roomCopy := proto.Clone(room).(*livev1.LiveRoom)
	go func() {
		ctx, cancel := context.WithTimeout(m.baseCtx, 10*time.Second)
		defer cancel()
		_, _ = m.EnsureRoomABR(ctx, roomCopy, true)
	}()
	return nil
}

// EnsureRoomABR idempotently starts (or renews) a room ABR job and returns its profiles.
func (m *LiveABRManager) EnsureRoomABR(ctx context.Context, room *livev1.LiveRoom, forceEager bool) (*livev1.EnsureLiveABRResponse, error) {
	if m == nil {
		return newOriginOnlyEnsureResponse(LiveABRModeOff, defaultLiveABRApp, ""), nil
	}
	if room == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	app, stream := liveABRAppAndStream(room)
	roomID := strings.TrimSpace(room.GetRoomId())
	if roomID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
	}

	for {
		now := m.now()
		m.mu.Lock()
		m.lastViewerAt[roomID] = now
		if m.closed {
			m.mu.Unlock()
			return newOriginOnlyEnsureResponse(m.cfg.Mode, app, stream), nil
		}
		if task := m.tasks[roomID]; task != nil {
			if task.stopping {
				done := task.done
				m.mu.Unlock()
				select {
				case <-done:
					continue
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			task.lastViewerAt = now
			resp := m.responseFromTaskLocked(task)
			m.mu.Unlock()
			return resp, nil
		}
		if call := m.starting[roomID]; call != nil {
			m.mu.Unlock()
			select {
			case <-call.ready:
				if call.err != nil {
					return nil, call.err
				}
				return cloneEnsureResponse(call.result), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		shouldStart := forceEager ||
			m.cfg.Mode == LiveABRModePullOnDemand ||
			m.cfg.Mode == LiveABRModePushEager
		if !shouldStart {
			m.mu.Unlock()
			return newOriginOnlyEnsureResponse(m.cfg.Mode, app, stream), nil
		}
		call := &liveABRStartCall{ready: make(chan struct{})}
		m.starting[roomID] = call
		m.mu.Unlock()

		origin, rungs, targets, err := m.prepareRoomABR(ctx, app, stream)
		if err != nil {
			m.mu.Lock()
			delete(m.starting, roomID)
			call.err = err
			close(call.ready)
			m.mu.Unlock()
			return nil, err
		}

		var (
			resp   *livev1.EnsureLiveABRResponse
			task   *liveABRTask
			launch bool
		)
		m.mu.Lock()
		delete(m.starting, roomID)
		if m.closed {
			resp = newOriginOnlyEnsureResponse(m.cfg.Mode, app, stream)
			call.result = cloneEnsureResponse(resp)
			close(call.ready)
			m.mu.Unlock()
			return resp, nil
		}
		profiles := buildABRProfiles(app, stream, origin, rungs)
		if len(rungs) > 0 && m.runner != nil {
			taskCtx, cancel := context.WithCancel(m.baseCtx)
			startedAt := m.now()
			viewerAt := now
			if latest, ok := m.lastViewerAt[roomID]; ok && latest.After(viewerAt) {
				viewerAt = latest
			}
			task = &liveABRTask{
				roomID:       roomID,
				app:          app,
				stream:       stream,
				mode:         m.cfg.Mode,
				ctx:          taskCtx,
				cancel:       cancel,
				done:         make(chan struct{}),
				startedAt:    startedAt,
				lastViewerAt: viewerAt,
				targets:      targets,
				rungs:        rungs,
				profiles:     profiles,
			}
			m.tasks[roomID] = task
			launch = true
			resp = m.responseFromTaskLocked(task)
		} else {
			resp = &livev1.EnsureLiveABRResponse{
				Mode:              string(m.cfg.Mode),
				TranscodingActive: false,
				SrsApp:            app,
				MasterStream:      stream,
				Profiles:          profiles,
			}
		}
		call.result = cloneEnsureResponse(resp)
		close(call.ready)
		m.mu.Unlock()

		if launch {
			job := LiveTranscodeJob{
				RoomID:   roomID,
				App:      app,
				Stream:   stream,
				InputURL: fmt.Sprintf("%s/%s/%s", m.cfg.RTMPBaseURL, app, stream),
				Targets:  targets,
				UseNVENC: m.cfg.UseNVENC,
			}
			go m.runTask(task, job)
			m.triggerPrewarm(task)
		}
		return resp, nil
	}
}

func (m *LiveABRManager) triggerPrewarm(task *liveABRTask) {
	if m == nil || task == nil {
		return
	}
	m.mu.Lock()
	prewarmer := m.prewarmer
	m.mu.Unlock()
	if prewarmer == nil {
		return
	}
	streams := make([]string, 0, 1+len(task.targets))
	if stream := strings.TrimSpace(task.stream); stream != "" {
		streams = append(streams, stream)
	}
	for _, target := range task.targets {
		if stream := strings.TrimSpace(target.StreamName); stream != "" {
			streams = append(streams, stream)
		}
	}
	if len(streams) == 0 {
		return
	}
	app := task.app
	ctx := task.ctx
	go func() {
		_ = prewarmer.PrewarmLiveStreams(ctx, app, streams)
	}()
}

func (m *LiveABRManager) runTask(task *liveABRTask, job LiveTranscodeJob) {
	defer close(task.done)
	_ = m.runner.Run(task.ctx, job)
	m.mu.Lock()
	if cur, ok := m.tasks[task.roomID]; ok && cur == task {
		delete(m.tasks, task.roomID)
		delete(m.lastViewerAt, task.roomID)
	}
	m.mu.Unlock()
}

func (m *LiveABRManager) prepareRoomABR(ctx context.Context, app, stream string) (*commonv1.MediaProfile, []LiveABRRung, []LiveABRTarget, error) {
	var (
		found *srs.StreamInfo
	)
	if m.prober != nil {
		streams, err := m.prober.ListActiveStreams(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, nil, ctx.Err()
			}
		} else {
			found = findOriginStream(streams, app, stream)
		}
	}
	width := int32(fallbackOriginWidth)
	height := int32(fallbackOriginHeight)
	bitrate := int32(0)
	codec := commonv1.VideoCodec_VIDEO_CODEC_H264
	if found != nil {
		if found.Width > 0 {
			width = found.Width
		}
		if found.Height > 0 {
			height = found.Height
		}
		bitrate = found.BitrateKbps
		codec = mediaProfileCodec(found.VideoCodec)
	}
	origin := &commonv1.MediaProfile{
		Quality:      "origin",
		Width:        width,
		Height:       height,
		BitrateKbps:  bitrate,
		Codec:        codec,
		PlaylistPath: fmt.Sprintf("/%s/%s.m3u8", app, stream),
	}
	var rungs []LiveABRRung
	if found != nil && found.Width > 0 && found.Height > 0 {
		rungs = BuildLiveABRLadder(found.Width, found.Height)
	}
	targets := make([]LiveABRTarget, 0, len(rungs))
	for _, rung := range rungs {
		streamName := stream + "_" + rung.Quality
		targets = append(targets, LiveABRTarget{
			Quality:     rung.Quality,
			Width:       rung.Width,
			Height:      rung.Height,
			BitrateKbps: rung.BitrateKbps,
			StreamName:  streamName,
			RTMPURL: fmt.Sprintf("%s/%s/%s?abr_token=%s",
				m.cfg.RTMPBaseURL, app, streamName, url.QueryEscape(m.cfg.InternalToken)),
		})
	}
	return origin, rungs, targets, nil
}

func findOriginStream(streams []srs.StreamInfo, app, stream string) *srs.StreamInfo {
	var fallback *srs.StreamInfo
	for i := range streams {
		info := &streams[i]
		if info.Name != stream {
			continue
		}
		if info.App != "" && app != "" && info.App != app {
			continue
		}
		if fallback == nil {
			fallback = info
		}
		if info.Active {
			return info
		}
	}
	return fallback
}

func buildABRProfiles(app, stream string, origin *commonv1.MediaProfile, rungs []LiveABRRung) []*commonv1.MediaProfile {
	profiles := make([]*commonv1.MediaProfile, 0, 1+len(rungs))
	if origin != nil {
		profiles = append(profiles, proto.Clone(origin).(*commonv1.MediaProfile))
	} else {
		profiles = append(profiles, &commonv1.MediaProfile{
			Quality:      "origin",
			Width:        fallbackOriginWidth,
			Height:       fallbackOriginHeight,
			Codec:        commonv1.VideoCodec_VIDEO_CODEC_H264,
			PlaylistPath: fmt.Sprintf("/%s/%s.m3u8", app, stream),
		})
	}
	for _, rung := range rungs {
		profiles = append(profiles, &commonv1.MediaProfile{
			Quality:      rung.Quality,
			Width:        rung.Width,
			Height:       rung.Height,
			BitrateKbps:  rung.BitrateKbps,
			Codec:        commonv1.VideoCodec_VIDEO_CODEC_H264,
			PlaylistPath: fmt.Sprintf("/%s/%s_%s.m3u8", app, stream, rung.Quality),
		})
	}
	return profiles
}

func (m *LiveABRManager) responseFromTaskLocked(task *liveABRTask) *livev1.EnsureLiveABRResponse {
	profiles := make([]*commonv1.MediaProfile, 0, len(task.profiles))
	for _, profile := range task.profiles {
		profiles = append(profiles, proto.Clone(profile).(*commonv1.MediaProfile))
	}
	return &livev1.EnsureLiveABRResponse{
		Mode:              string(task.mode),
		TranscodingActive: true,
		SrsApp:            task.app,
		MasterStream:      task.stream,
		Profiles:          profiles,
	}
}

// StopRoomABR cancels a room transcode task and waits for its process/goroutine to exit.
func (m *LiveABRManager) StopRoomABR(ctx context.Context, roomID string) error {
	if m == nil || strings.TrimSpace(roomID) == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	roomID = strings.TrimSpace(roomID)
	m.mu.Lock()
	task := m.tasks[roomID]
	if task == nil {
		delete(m.lastViewerAt, roomID)
		delete(m.published, roomID)
		m.mu.Unlock()
		return nil
	}
	task.stopping = true
	cancel := task.cancel
	done := task.done
	m.mu.Unlock()

	cancel()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}

	m.mu.Lock()
	if cur, ok := m.tasks[roomID]; ok && cur == task {
		delete(m.tasks, roomID)
	}
	delete(m.lastViewerAt, roomID)
	delete(m.published, roomID)
	m.mu.Unlock()
	return nil
}

// ReapIdle stops pull_on_demand room tasks idle longer than IdleTTL and returns the count reaped.
// Before reaping, it probes SRS active streams and renews only rooms whose
// derived rendition (_720p/_480p/_360p) still has an active viewer (Clients > 1).
// Origin-only viewers (for example viewers back on the original FLV stream) do
// not keep the transcode process alive.
func (m *LiveABRManager) ReapIdle(now time.Time) int {
	if m == nil {
		return 0
	}
	type reapCandidate struct {
		roomID string
		task   *liveABRTask
	}
	m.mu.Lock()
	candidates := make([]reapCandidate, 0)
	for roomID, task := range m.tasks {
		if task.mode != LiveABRModePullOnDemand || task.stopping {
			continue
		}
		lastViewerAt := task.lastViewerAt
		if latest, ok := m.lastViewerAt[roomID]; ok && latest.After(lastViewerAt) {
			lastViewerAt = latest
		}
		if now.Sub(lastViewerAt) <= m.cfg.IdleTTL {
			continue
		}
		candidates = append(candidates, reapCandidate{roomID: roomID, task: task})
	}
	m.mu.Unlock()
	if len(candidates) == 0 {
		return 0
	}

	activeRooms := make(map[string]bool)
	if m.prober != nil {
		streams := m.probeActiveStreamsForIdle()
		for _, candidate := range candidates {
			if roomHasActiveDerivedViewers(streams, candidate.task.app, candidate.task.stream) {
				activeRooms[candidate.roomID] = true
			}
		}
	}

	victims := make([]*liveABRTask, 0, len(candidates))
	m.mu.Lock()
	for _, candidate := range candidates {
		task, ok := m.tasks[candidate.roomID]
		if !ok || task != candidate.task || task.stopping {
			continue
		}
		if task.mode != LiveABRModePullOnDemand {
			continue
		}
		lastViewerAt := task.lastViewerAt
		if latest, ok := m.lastViewerAt[candidate.roomID]; ok && latest.After(lastViewerAt) {
			lastViewerAt = latest
		}
		if now.Sub(lastViewerAt) <= m.cfg.IdleTTL {
			continue
		}
		if activeRooms[candidate.roomID] {
			task.lastViewerAt = now
			continue
		}
		task.stopping = true
		delete(m.tasks, candidate.roomID)
		delete(m.lastViewerAt, candidate.roomID)
		delete(m.published, candidate.roomID)
		victims = append(victims, task)
	}
	m.mu.Unlock()
	if len(victims) == 0 {
		return 0
	}
	for _, task := range victims {
		task.cancel()
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), liveABRIdleReapWait)
	defer cancel()
	for _, task := range victims {
		select {
		case <-task.done:
		case <-waitCtx.Done():
		}
	}
	return len(victims)
}

func (m *LiveABRManager) probeActiveStreamsForIdle() []srs.StreamInfo {
	if m.prober == nil {
		return nil
	}
	probeCtx, cancel := context.WithTimeout(context.Background(), liveABRIdleProbeTimeout)
	defer cancel()
	type probeResult struct {
		streams []srs.StreamInfo
		err     error
	}
	resultCh := make(chan probeResult, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				resultCh <- probeResult{err: fmt.Errorf("live stream prober panicked: %v", r)}
			}
		}()
		streams, err := m.prober.ListActiveStreams(probeCtx)
		resultCh <- probeResult{streams: streams, err: err}
	}()
	select {
	case result := <-resultCh:
		if result.err != nil {
			return nil
		}
		return result.streams
	case <-probeCtx.Done():
		return nil
	}
}

func roomHasActiveDerivedViewers(streams []srs.StreamInfo, app, stream string) bool {
	stream = strings.TrimSpace(stream)
	if stream == "" {
		return false
	}
	app = strings.TrimSpace(app)
	for i := range streams {
		info := streams[i]
		// Clients counts the publisher plus viewers; >1 means at least one viewer.
		if info.Clients <= 1 {
			continue
		}
		if info.App != "" && app != "" && info.App != app {
			continue
		}
		name := strings.TrimSpace(info.Name)
		// Only derived sub-streams keep the transcoder alive; the original
		// stream (name == stream) must not prevent idle reaping after viewers
		// switch back to origin FLV.
		if name == stream {
			continue
		}
		base, _, ok := srs.ParseDerivedStreamName(name)
		if !ok || base != stream {
			continue
		}
		return true
	}
	return false
}

// Close cancels and drains all active ABR tasks and is safe to call concurrently.
func (m *LiveABRManager) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	if m.closed {
		done := m.closeDone
		m.mu.Unlock()
		if done != nil {
			<-done
		}
		return nil
	}
	m.closed = true
	closeDone := make(chan struct{})
	m.closeDone = closeDone
	tasks := make([]*liveABRTask, 0, len(m.tasks))
	for roomID, task := range m.tasks {
		task.stopping = true
		delete(m.tasks, roomID)
		tasks = append(tasks, task)
	}
	m.mu.Unlock()

	m.baseCancel()
	for _, task := range tasks {
		task.cancel()
	}
	allDone := make(chan struct{})
	go func() {
		for _, task := range tasks {
			<-task.done
		}
		close(allDone)
	}()
	select {
	case <-allDone:
	case <-time.After(liveABRCloseWait):
	}
	m.mu.Lock()
	m.lastViewerAt = make(map[string]time.Time)
	m.published = make(map[string]bool)
	m.derived = make(map[string][]string)
	close(closeDone)
	m.mu.Unlock()
	return nil
}

// TrackDerivedClient records a derived stream SRS client_id for synchronous cutoff.
func (m *LiveABRManager) TrackDerivedClient(roomID, clientID string) {
	if m == nil {
		return
	}
	roomID = strings.TrimSpace(roomID)
	clientID = strings.TrimSpace(clientID)
	if roomID == "" || clientID == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	clients := m.derived[roomID]
	for _, existing := range clients {
		if existing == clientID {
			return
		}
	}
	m.derived[roomID] = append(clients, clientID)
}

// PopDerivedClients removes and returns all tracked derived stream client_ids for a room.
func (m *LiveABRManager) PopDerivedClients(roomID string) []string {
	if m == nil {
		return nil
	}
	roomID = strings.TrimSpace(roomID)
	if roomID == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	clients := m.derived[roomID]
	if len(clients) == 0 {
		return nil
	}
	delete(m.derived, roomID)
	return append([]string(nil), clients...)
}

func liveABRAppAndStream(room *livev1.LiveRoom) (string, string) {
	app := defaultLiveABRApp
	stream := ""
	if room != nil {
		if v := strings.TrimSpace(room.GetSrsApp()); v != "" {
			app = v
		}
		stream = strings.TrimSpace(room.GetSrsStream())
		if stream == "" {
			stream = strings.TrimSpace(room.GetRoomId())
		}
	}
	return app, stream
}

func newOriginOnlyEnsureResponse(mode LiveABRMode, app, stream string) *livev1.EnsureLiveABRResponse {
	if app == "" {
		app = defaultLiveABRApp
	}
	origin := &commonv1.MediaProfile{
		Quality:      "origin",
		Width:        fallbackOriginWidth,
		Height:       fallbackOriginHeight,
		Codec:        commonv1.VideoCodec_VIDEO_CODEC_H264,
		PlaylistPath: fmt.Sprintf("/%s/%s.m3u8", app, stream),
	}
	return &livev1.EnsureLiveABRResponse{
		Mode:              string(mode),
		TranscodingActive: false,
		SrsApp:            app,
		MasterStream:      stream,
		Profiles:          []*commonv1.MediaProfile{origin},
	}
}

func cloneEnsureResponse(resp *livev1.EnsureLiveABRResponse) *livev1.EnsureLiveABRResponse {
	if resp == nil {
		return nil
	}
	return proto.Clone(resp).(*livev1.EnsureLiveABRResponse)
}

func mediaProfileCodec(raw string) commonv1.VideoCodec {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "H265", "HEVC":
		return commonv1.VideoCodec_VIDEO_CODEC_H265
	default:
		return commonv1.VideoCodec_VIDEO_CODEC_H264
	}
}
