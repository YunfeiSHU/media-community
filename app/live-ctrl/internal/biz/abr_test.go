package biz_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/pkg/media/srs"
)

type fakeABRProber struct {
	mu      sync.Mutex
	streams []srs.StreamInfo
	err     error
	delay   time.Duration
	calls   int
}

func (p *fakeABRProber) ListActiveStreams(ctx context.Context) ([]srs.StreamInfo, error) {
	p.mu.Lock()
	p.calls++
	delay := p.delay
	streams := append([]srs.StreamInfo(nil), p.streams...)
	err := p.err
	p.mu.Unlock()
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err != nil {
		return nil, err
	}
	return streams, nil
}

func (p *fakeABRProber) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *fakeABRProber) setResult(streams []srs.StreamInfo, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.streams = append([]srs.StreamInfo(nil), streams...)
	p.err = err
}

func (p *fakeABRProber) setDelay(delay time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.delay = delay
}

type fakeABRRunner struct {
	mu        sync.Mutex
	started   chan biz.LiveTranscodeJob
	stopped   chan biz.LiveTranscodeJob
	jobs      []biz.LiveTranscodeJob
	stops     int
	active    int
	maxActive int
	stopDelay time.Duration
	runHook   func(ctx context.Context, job biz.LiveTranscodeJob) error
}

func newFakeABRRunner() *fakeABRRunner {
	return &fakeABRRunner{
		started: make(chan biz.LiveTranscodeJob, 64),
		stopped: make(chan biz.LiveTranscodeJob, 64),
	}
}

func (r *fakeABRRunner) Run(ctx context.Context, job biz.LiveTranscodeJob) error {
	r.mu.Lock()
	r.jobs = append(r.jobs, job)
	r.active++
	if r.active > r.maxActive {
		r.maxActive = r.active
	}
	hook := r.runHook
	delay := r.stopDelay
	r.mu.Unlock()
	select {
	case r.started <- job:
	default:
	}

	var err error
	if hook != nil {
		err = hook(ctx, job)
	} else {
		<-ctx.Done()
		if delay > 0 {
			time.Sleep(delay)
		}
		err = ctx.Err()
	}

	r.mu.Lock()
	r.active--
	r.stops++
	r.mu.Unlock()
	select {
	case r.stopped <- job:
	default:
	}
	return err
}

func (r *fakeABRRunner) waitStarted(t *testing.T) biz.LiveTranscodeJob {
	t.Helper()
	select {
	case job := <-r.started:
		return job
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for transcode job start")
		return biz.LiveTranscodeJob{}
	}
}

func (r *fakeABRRunner) waitStopped(t *testing.T) biz.LiveTranscodeJob {
	t.Helper()
	select {
	case job := <-r.stopped:
		return job
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for transcode job stop")
		return biz.LiveTranscodeJob{}
	}
}

func (r *fakeABRRunner) jobCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.jobs)
}

func (r *fakeABRRunner) stopCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stops
}

func (r *fakeABRRunner) activeCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active
}

func abrTestRoom(roomID string) *livev1.LiveRoom {
	return &livev1.LiveRoom{
		RoomId:    roomID,
		AnchorUid: "anchor-1",
		Title:     "ABR test",
		StreamKey: "sk_abr",
		Status:    livev1.RoomStatus_ROOM_STATUS_LIVE,
		SrsApp:    "live",
		SrsStream: roomID,
	}
}

func fullHDStream(roomID string) srs.StreamInfo {
	return srs.StreamInfo{
		App:         "live",
		Name:        roomID,
		ClientID:    "origin-client",
		Active:      true,
		Width:       1920,
		Height:      1080,
		BitrateKbps: 6000,
		VideoCodec:  "H264",
		AudioCodec:  "AAC",
	}
}

func TestBuildLiveABRLadder(t *testing.T) {
	cases := []struct {
		width  int32
		height int32
		want   []string
	}{
		{1920, 1080, []string{"720p", "480p", "360p"}},
		{3840, 2160, []string{"720p", "480p", "360p"}},
		{1280, 720, []string{"480p", "360p"}},
		{1920, 1079, []string{"480p", "360p"}},
		{854, 480, []string{"360p"}},
		{1280, 479, nil},
		{640, 360, nil},
		{0, 0, nil},
	}
	for _, tc := range cases {
		got := biz.BuildLiveABRLadder(tc.width, tc.height)
		if len(got) != len(tc.want) {
			t.Fatalf("ladder(%dx%d) len = %d, want %v", tc.width, tc.height, len(got), tc.want)
		}
		for i, quality := range tc.want {
			if got[i].Quality != quality {
				t.Fatalf("ladder(%dx%d)[%d] = %q, want %q", tc.width, tc.height, i, got[i].Quality, quality)
			}
			if got[i].Width <= 0 || got[i].Height <= 0 || got[i].BitrateKbps <= 0 {
				t.Fatalf("invalid rung: %+v", got[i])
			}
		}
	}
	three := biz.BuildLiveABRLadder(1920, 1080)
	if three[0] != (biz.LiveABRRung{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500}) ||
		three[1] != (biz.LiveABRRung{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000}) ||
		three[2] != (biz.LiveABRRung{Quality: "360p", Width: 640, Height: 360, BitrateKbps: 600}) {
		t.Fatalf("unexpected 1080p ladder: %+v", three)
	}
}

func countArg(args []string, flag string) int {
	count := 0
	for _, arg := range args {
		if arg == flag {
			count++
		}
	}
	return count
}

func hasArgSequence(args []string, seq ...string) bool {
	if len(seq) == 0 {
		return true
	}
	for i := 0; i+len(seq) <= len(args); i++ {
		match := true
		for j := range seq {
			if args[i+j] != seq[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func argValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func encoderOutputChunks(args []string, codec string) [][]string {
	var chunks [][]string
	for i := 0; i+1 < len(args); i++ {
		if args[i] != "-c:v" || args[i+1] != codec {
			continue
		}
		end := len(args)
		for j := i + 1; j < len(args); j++ {
			if args[j] == "-c:v" {
				end = j
				break
			}
		}
		chunks = append(chunks, args[i:end])
	}
	return chunks
}

func TestBuildLiveMOTArgs(t *testing.T) {
	if got := biz.BuildLiveMOTArgs("rtmp://in", nil, false); got != nil {
		t.Fatalf("empty targets args = %v, want nil", got)
	}

	targets3 := []biz.LiveABRTarget{
		{Quality: "720p", Width: 1280, Height: 720, BitrateKbps: 2500, RTMPURL: "rtmp://out/live/room_720p?abr_token=tok"},
		{Quality: "480p", Width: 854, Height: 480, BitrateKbps: 1000, RTMPURL: "rtmp://out/live/room_480p?abr_token=tok"},
		{Quality: "360p", Width: 640, Height: 360, BitrateKbps: 600, RTMPURL: "rtmp://out/live/room_360p?abr_token=tok"},
	}
	cpu3 := biz.BuildLiveMOTArgs("rtmp://in/live/room", targets3, false)
	if !hasArgSequence(cpu3, "-fflags", "nobuffer", "-flags", "low_delay", "-i", "rtmp://in/live/room") {
		t.Fatalf("missing low-delay input flags: %v", cpu3)
	}
	if !hasArgSequence(cpu3, "-i", "rtmp://in/live/room", "-filter_complex") {
		t.Fatalf("filter_complex must follow input: %v", cpu3)
	}
	filter3 := argValue(cpu3, "-filter_complex")
	if !strings.Contains(filter3, "[0:v]split=3") ||
		!strings.Contains(filter3, "[s0]scale=-2:720[v0]") ||
		!strings.Contains(filter3, "[s1]scale=-2:480[v1]") ||
		!strings.Contains(filter3, "[s2]scale=-2:360[v2]") {
		t.Fatalf("unexpected 3-target filter_complex: %q", filter3)
	}
	if countArg(cpu3, "-c:v") != 3 || countArg(cpu3, "libx264") != 3 ||
		countArg(cpu3, "h264_nvenc") != 0 {
		t.Fatalf("unexpected cpu encoder args: %v", cpu3)
	}
	if !hasArgSequence(cpu3, "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-profile:v", "main", "-pix_fmt", "yuv420p") {
		t.Fatalf("missing cpu low-latency encoder preset: %v", cpu3)
	}
	if countArg(cpu3, "-bf") != 3 || argValue(cpu3, "-bf") != "0" ||
		countArg(cpu3, "-x264-params") != 3 ||
		argValue(cpu3, "-x264-params") != "keyint=60:min-keyint=60:scenecut=0:open_gop=0:no-scenecut=1" {
		t.Fatalf("missing libx264 fixed-GOP/scenecut-off/B-frame-off args: %v", cpu3)
	}
	if countArg(cpu3, "-r") != 3 || countArg(cpu3, "-g") != 3 || countArg(cpu3, "-keyint_min") != 3 ||
		countArg(cpu3, "-sc_threshold") != 3 || countArg(cpu3, "-force_key_frames") != 3 {
		t.Fatalf("unexpected GOP flag counts: %v", cpu3)
	}
	if !hasArgSequence(cpu3, "-r", "30", "-g", "60", "-keyint_min", "60", "-sc_threshold", "0",
		"-force_key_frames", "expr:gte(t,n_forced*2)") {
		t.Fatalf("missing 2s aligned GOP args: %v", cpu3)
	}
	if countArg(cpu3, "-f") != 3 || countArg(cpu3, "flv") != 3 {
		t.Fatalf("expected 3 flv outputs: %v", cpu3)
	}
	for _, target := range targets3 {
		if !hasArgSequence(cpu3, "-f", "flv", target.RTMPURL) {
			t.Fatalf("missing flv output %s", target.RTMPURL)
		}
	}

	cpu1 := biz.BuildLiveMOTArgs("rtmp://in/live/room", targets3[2:], false)
	filter1 := argValue(cpu1, "-filter_complex")
	if strings.Contains(filter1, "split=") || !strings.Contains(filter1, "scale=-2:360") {
		t.Fatalf("single target must use scale without split, got %q", filter1)
	}
	if countArg(cpu1, "-f") != 1 || countArg(cpu1, "-c:v") != 1 {
		t.Fatalf("unexpected single target args: %v", cpu1)
	}

	nvenc := biz.BuildLiveMOTArgs("rtmp://in/live/room", targets3, true)
	if !hasArgSequence(nvenc, "-c:v", "h264_nvenc", "-preset", "p1", "-tune", "ull", "-zerolatency", "1") {
		t.Fatalf("missing nvenc low-latency args: %v", nvenc)
	}
	if !hasArgSequence(nvenc, "-c:v", "h264_nvenc", "-preset", "p1", "-tune", "ull", "-zerolatency", "1",
		"-pix_fmt", "yuv420p", "-bf", "0", "-no-scenecut", "1", "-forced-idr", "1") {
		t.Fatalf("missing nvenc fixed-GOP/scenecut-off/B-frame-off args: %v", nvenc)
	}
	if countArg(nvenc, "-pix_fmt") != 3 || countArg(nvenc, "-bf") != 3 ||
		countArg(nvenc, "-no-scenecut") != 3 || countArg(nvenc, "-forced-idr") != 3 {
		t.Fatalf("unexpected nvenc GOP alignment flag counts: %v", nvenc)
	}
	if countArg(nvenc, "libx264") != 0 || countArg(nvenc, "-c:v") != 3 {
		t.Fatalf("nvenc should not include libx264: %v", nvenc)
	}

	encoderCases := []struct {
		name  string
		codec string
		args  []string
	}{
		{name: "libx264", codec: "libx264", args: cpu3},
		{name: "h264_nvenc", codec: "h264_nvenc", args: nvenc},
	}
	for _, tc := range encoderCases {
		t.Run(tc.name+"_every_output_has_fixed_2s_gop", func(t *testing.T) {
			chunks := encoderOutputChunks(tc.args, tc.codec)
			if len(chunks) != len(targets3) {
				t.Fatalf("encoder output chunks = %d, want %d", len(chunks), len(targets3))
			}
			for i, chunk := range chunks {
				if !hasArgSequence(chunk, "-r", "30", "-g", "60", "-keyint_min", "60", "-sc_threshold", "0",
					"-force_key_frames", "expr:gte(t,n_forced*2)") {
					t.Fatalf("%s output %d missing fixed 2s GOP args: %v", tc.name, i, chunk)
				}
				if !hasArgSequence(chunk, "-bf", "0") {
					t.Fatalf("%s output %d must disable B frames: %v", tc.name, i, chunk)
				}
				if tc.codec == "libx264" {
					if !hasArgSequence(chunk, "-x264-params",
						"keyint=60:min-keyint=60:scenecut=0:open_gop=0:no-scenecut=1") {
						t.Fatalf("libx264 output %d missing scenecut-off x264 params: %v", i, chunk)
					}
				} else {
					if !hasArgSequence(chunk, "-pix_fmt", "yuv420p") ||
						!hasArgSequence(chunk, "-no-scenecut", "1") ||
						!hasArgSequence(chunk, "-forced-idr", "1") {
						t.Fatalf("h264_nvenc output %d missing fixed GOP/scenecut-off args: %v", i, chunk)
					}
				}
			}
		})
	}
}

func newABRTestManager(t *testing.T, mode biz.LiveABRMode, ttl time.Duration, streams []srs.StreamInfo, runner *fakeABRRunner) (*biz.LiveABRManager, *fakeABRProber) {
	t.Helper()
	prober := &fakeABRProber{streams: streams}
	if runner == nil {
		runner = newFakeABRRunner()
	}
	mgr := biz.NewLiveABRManager(biz.LiveABRConfig{
		Mode:          mode,
		IdleTTL:       ttl,
		InternalToken: "test-abr-token",
		RTMPBaseURL:   "rtmp://127.0.0.1:1935",
	}, prober, runner)
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr, prober
}

func TestLiveABRManager_DualModeLifecycle(t *testing.T) {
	t.Run("pull_on_demand", func(t *testing.T) {
		ctx := context.Background()
		room := abrTestRoom("room_pull")
		runner := newFakeABRRunner()
		mgr, prober := newABRTestManager(t, biz.LiveABRModePullOnDemand, 90*time.Second,
			[]srs.StreamInfo{fullHDStream("room_pull")}, runner)

		if err := mgr.OnOriginPublished(ctx, room); err != nil {
			t.Fatalf("OnOriginPublished failed: %v", err)
		}
		time.Sleep(60 * time.Millisecond)
		if runner.jobCount() != 0 {
			t.Fatalf("pull_on_demand must not start transcode on publish")
		}

		resp, err := mgr.EnsureRoomABR(ctx, room, false)
		if err != nil {
			t.Fatalf("EnsureRoomABR failed: %v", err)
		}
		if resp.GetMode() != string(biz.LiveABRModePullOnDemand) || !resp.GetTranscodingActive() ||
			resp.GetSrsApp() != "live" || resp.GetMasterStream() != "room_pull" {
			t.Fatalf("unexpected ensure response: %+v", resp)
		}
		if len(resp.GetProfiles()) != 4 {
			t.Fatalf("profiles len = %d, want 4", len(resp.GetProfiles()))
		}
		if resp.GetProfiles()[0].GetQuality() != "origin" ||
			resp.GetProfiles()[0].GetPlaylistPath() != "/live/room_pull.m3u8" ||
			resp.GetProfiles()[0].GetWidth() != 1920 ||
			resp.GetProfiles()[0].GetHeight() != 1080 {
			t.Fatalf("unexpected origin profile: %+v", resp.GetProfiles()[0])
		}
		if resp.GetProfiles()[1].GetQuality() != "720p" ||
			resp.GetProfiles()[1].GetPlaylistPath() != "/live/room_pull_720p.m3u8" ||
			resp.GetProfiles()[1].GetBitrateKbps() != 2500 {
			t.Fatalf("unexpected 720p profile: %+v", resp.GetProfiles()[1])
		}
		job := runner.waitStarted(t)
		if job.RoomID != "room_pull" || job.InputURL != "rtmp://127.0.0.1:1935/live/room_pull" ||
			len(job.Targets) != 3 {
			t.Fatalf("unexpected transcode job: %+v", job)
		}
		if job.Targets[0].RTMPURL != "rtmp://127.0.0.1:1935/live/room_pull_720p?abr_token=test-abr-token" {
			t.Fatalf("unexpected target url: %s", job.Targets[0].RTMPURL)
		}

		// Calling Ensure again is idempotent and does not start a second job.
		resp2, err := mgr.EnsureRoomABR(ctx, room, false)
		if err != nil || !resp2.GetTranscodingActive() {
			t.Fatalf("second EnsureRoomABR failed: resp=%+v err=%v", resp2, err)
		}
		if runner.jobCount() != 1 || prober.callCount() != 1 {
			t.Fatalf("expected single job and single probe, jobs=%d probes=%d", runner.jobCount(), prober.callCount())
		}

		if err := mgr.StopRoomABR(ctx, room.GetRoomId()); err != nil {
			t.Fatalf("StopRoomABR failed: %v", err)
		}
		runner.waitStopped(t)
		if runner.activeCount() != 0 {
			t.Fatalf("runner still active after stop")
		}
	})

	t.Run("push_eager", func(t *testing.T) {
		ctx := context.Background()
		room := abrTestRoom("room_eager")
		runner := newFakeABRRunner()
		mgr, _ := newABRTestManager(t, biz.LiveABRModePushEager, 90*time.Second,
			[]srs.StreamInfo{fullHDStream("room_eager")}, runner)

		start := time.Now()
		if err := mgr.OnOriginPublished(ctx, room); err != nil {
			t.Fatalf("OnOriginPublished failed: %v", err)
		}
		if time.Since(start) > 200*time.Millisecond {
			t.Fatalf("OnOriginPublished must return asynchronously")
		}
		runner.waitStarted(t)
		if runner.jobCount() != 1 {
			t.Fatalf("push_eager jobs = %d, want 1", runner.jobCount())
		}
		resp, err := mgr.EnsureRoomABR(ctx, room, false)
		if err != nil || !resp.GetTranscodingActive() || runner.jobCount() != 1 {
			t.Fatalf("push_eager Ensure must reuse job: resp=%+v jobs=%d err=%v", resp, runner.jobCount(), err)
		}
		if reaped := mgr.ReapIdle(time.Now().Add(24 * time.Hour)); reaped != 0 {
			t.Fatalf("push_eager tasks must not be reaped, reaped=%d", reaped)
		}
		if err := mgr.StopRoomABR(ctx, room.GetRoomId()); err != nil {
			t.Fatalf("StopRoomABR failed: %v", err)
		}
		runner.waitStopped(t)
	})

	t.Run("off_and_force_eager", func(t *testing.T) {
		ctx := context.Background()
		room := abrTestRoom("room_off")
		runner := newFakeABRRunner()
		mgr, _ := newABRTestManager(t, biz.LiveABRModeOff, 90*time.Second,
			[]srs.StreamInfo{fullHDStream("room_off")}, runner)

		if err := mgr.OnOriginPublished(ctx, room); err != nil {
			t.Fatalf("OnOriginPublished failed: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
		resp, err := mgr.EnsureRoomABR(ctx, room, false)
		if err != nil {
			t.Fatalf("EnsureRoomABR failed: %v", err)
		}
		if resp.GetMode() != string(biz.LiveABRModeOff) || resp.GetTranscodingActive() ||
			len(resp.GetProfiles()) != 1 || resp.GetProfiles()[0].GetQuality() != "origin" {
			t.Fatalf("unexpected off response: %+v", resp)
		}
		if runner.jobCount() != 0 {
			t.Fatalf("off mode must not start transcode")
		}

		forced, err := mgr.EnsureRoomABR(ctx, room, true)
		if err != nil {
			t.Fatalf("force eager Ensure failed: %v", err)
		}
		if !forced.GetTranscodingActive() || len(forced.GetProfiles()) != 4 {
			t.Fatalf("unexpected force eager response: %+v", forced)
		}
		runner.waitStarted(t)
		if runner.jobCount() != 1 {
			t.Fatalf("force eager jobs = %d, want 1", runner.jobCount())
		}
	})
}

func TestLiveABRManager_EnsureSingleflightIdempotent(t *testing.T) {
	ctx := context.Background()
	room := abrTestRoom("room_sf")
	runner := newFakeABRRunner()
	prober := &fakeABRProber{
		streams: []srs.StreamInfo{fullHDStream("room_sf")},
		delay:   30 * time.Millisecond,
	}
	mgr := biz.NewLiveABRManager(biz.LiveABRConfig{
		Mode:          biz.LiveABRModePullOnDemand,
		IdleTTL:       90 * time.Second,
		InternalToken: "test-abr-token",
	}, prober, runner)
	t.Cleanup(func() { _ = mgr.Close() })

	const callers = 24
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	responses := make(chan *livev1.EnsureLiveABRResponse, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			resp, err := mgr.EnsureRoomABR(ctx, room, false)
			if err != nil {
				errs <- err
				return
			}
			responses <- resp
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	close(responses)
	for err := range errs {
		t.Fatalf("concurrent EnsureRoomABR failed: %v", err)
	}
	count := 0
	for resp := range responses {
		count++
		if !resp.GetTranscodingActive() || len(resp.GetProfiles()) != 4 {
			t.Fatalf("unexpected concurrent response: %+v", resp)
		}
	}
	if count != callers {
		t.Fatalf("responses = %d, want %d", count, callers)
	}
	runner.waitStarted(t)
	if runner.jobCount() != 1 {
		t.Fatalf("singleflight jobs = %d, want 1", runner.jobCount())
	}
	if runner.maxActive > 1 {
		t.Fatalf("max concurrent jobs = %d, want 1", runner.maxActive)
	}
	if prober.callCount() != 1 {
		t.Fatalf("singleflight probes = %d, want 1", prober.callCount())
	}
}

type abrFakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *abrFakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *abrFakeClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

func TestLiveABRManager_IdleTTLReapAndRenewal(t *testing.T) {
	ctx := context.Background()
	room := abrTestRoom("room_ttl")
	runner := newFakeABRRunner()
	prober := &fakeABRProber{streams: []srs.StreamInfo{fullHDStream("room_ttl")}}
	clock := &abrFakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	mgr := biz.NewLiveABRManager(biz.LiveABRConfig{
		Mode:          biz.LiveABRModePullOnDemand,
		IdleTTL:       90 * time.Second,
		InternalToken: "test-abr-token",
		Now:           clock.Now,
	}, prober, runner)
	t.Cleanup(func() { _ = mgr.Close() })

	if _, err := mgr.EnsureRoomABR(ctx, room, false); err != nil {
		t.Fatalf("EnsureRoomABR failed: %v", err)
	}
	runner.waitStarted(t)
	t0 := clock.Now()
	if reaped := mgr.ReapIdle(t0.Add(90 * time.Second)); reaped != 0 {
		t.Fatalf("exact TTL boundary must not reap, got %d", reaped)
	}

	// Viewer renewal at t0+60s keeps the task alive past t0+120s.
	clock.Set(t0.Add(60 * time.Second))
	if _, err := mgr.EnsureRoomABR(ctx, room, false); err != nil {
		t.Fatalf("renew EnsureRoomABR failed: %v", err)
	}
	if reaped := mgr.ReapIdle(t0.Add(120 * time.Second)); reaped != 0 {
		t.Fatalf("renewed task must not be reaped at t0+120s, got %d", reaped)
	}
	if reaped := mgr.ReapIdle(t0.Add(150*time.Second + time.Second)); reaped != 1 {
		t.Fatalf("idle task should be reaped after TTL, got %d", reaped)
	}
	runner.waitStopped(t)
	if runner.activeCount() != 0 || runner.stopCount() != 1 {
		t.Fatalf("task not stopped after reap: active=%d stops=%d", runner.activeCount(), runner.stopCount())
	}

	// A fresh Ensure starts a new job with a fresh idle window.
	clock.Set(t0.Add(200 * time.Second))
	if _, err := mgr.EnsureRoomABR(ctx, room, false); err != nil {
		t.Fatalf("Ensure after reap failed: %v", err)
	}
	runner.waitStarted(t)
	if runner.jobCount() != 2 {
		t.Fatalf("jobs after re-ensure = %d, want 2", runner.jobCount())
	}
}

func TestLiveABRManager_ReapIdleOnlyRenewsForDerivedViewers(t *testing.T) {
	t.Run("origin_only_viewer_is_reaped_after_idle_ttl", func(t *testing.T) {
		ctx := context.Background()
		room := abrTestRoom("room_viewers")
		runner := newFakeABRRunner()
		prober := &fakeABRProber{streams: []srs.StreamInfo{
			{
				App: "live", Name: "room_viewers", Active: true, Clients: 2,
				Width: 1920, Height: 1080, BitrateKbps: 6000,
			},
		}}
		clock := &abrFakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
		mgr := biz.NewLiveABRManager(biz.LiveABRConfig{
			Mode:          biz.LiveABRModePullOnDemand,
			IdleTTL:       90 * time.Second,
			InternalToken: "test-abr-token",
			Now:           clock.Now,
		}, prober, runner)
		t.Cleanup(func() { _ = mgr.Close() })

		if _, err := mgr.EnsureRoomABR(ctx, room, false); err != nil {
			t.Fatalf("EnsureRoomABR failed: %v", err)
		}
		runner.waitStarted(t)
		t0 := clock.Now()
		probeCallsBefore := prober.callCount()

		// Only the origin FLV stream has viewers (Clients > 1): no derived
		// viewer is consuming transcoded output, so the idle task must be reaped.
		if reaped := mgr.ReapIdle(t0.Add(91 * time.Second)); reaped != 1 {
			t.Fatalf("origin-only viewer must not prevent reap, got %d", reaped)
		}
		if prober.callCount() <= probeCallsBefore {
			t.Fatalf("ReapIdle must probe SRS before reaping")
		}
		runner.waitStopped(t)
		if runner.activeCount() != 0 || runner.stopCount() != 1 {
			t.Fatalf("task not stopped after reap: active=%d stops=%d",
				runner.activeCount(), runner.stopCount())
		}
	})

	derivedCases := []struct {
		name        string
		derivedName string
	}{
		{name: "derived_720p_viewer_renews", derivedName: "room_viewers_720p"},
		{name: "derived_480p_viewer_renews", derivedName: "room_viewers_480p"},
	}
	for _, tc := range derivedCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			room := abrTestRoom("room_viewers")
			runner := newFakeABRRunner()
			prober := &fakeABRProber{streams: []srs.StreamInfo{
				{
					App: "live", Name: "room_viewers", Active: true, Clients: 1,
					Width: 1920, Height: 1080, BitrateKbps: 6000,
				},
				{
					App: "live", Name: tc.derivedName, Active: true, Clients: 2,
					Width: 1280, Height: 720, BitrateKbps: 2500,
				},
			}}
			clock := &abrFakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
			mgr := biz.NewLiveABRManager(biz.LiveABRConfig{
				Mode:          biz.LiveABRModePullOnDemand,
				IdleTTL:       90 * time.Second,
				InternalToken: "test-abr-token",
				Now:           clock.Now,
			}, prober, runner)
			t.Cleanup(func() { _ = mgr.Close() })

			if _, err := mgr.EnsureRoomABR(ctx, room, false); err != nil {
				t.Fatalf("EnsureRoomABR failed: %v", err)
			}
			runner.waitStarted(t)
			t0 := clock.Now()
			probeCallsBefore := prober.callCount()

			if reaped := mgr.ReapIdle(t0.Add(91 * time.Second)); reaped != 0 {
				t.Fatalf("active derived viewer must renew transcode, got %d", reaped)
			}
			if prober.callCount() <= probeCallsBefore {
				t.Fatalf("ReapIdle must probe SRS before reaping")
			}
			if runner.stopCount() != 0 || runner.activeCount() != 1 {
				t.Fatalf("active transcode was stopped: active=%d stops=%d",
					runner.activeCount(), runner.stopCount())
			}

			// The viewer check refreshed lastViewerAt to t0+91s, so at t0+120s it is
			// still within the 90s idle TTL even after the derived viewer leaves.
			prober.setResult([]srs.StreamInfo{
				{
					App: "live", Name: "room_viewers", Active: true, Clients: 1,
					Width: 1920, Height: 1080, BitrateKbps: 6000,
				},
			}, nil)
			if reaped := mgr.ReapIdle(t0.Add(120 * time.Second)); reaped != 0 {
				t.Fatalf("renewed task must stay alive inside TTL, got %d", reaped)
			}
			if reaped := mgr.ReapIdle(t0.Add(182 * time.Second)); reaped != 1 {
				t.Fatalf("task with no derived viewers should be reaped after renewed TTL, got %d", reaped)
			}
			runner.waitStopped(t)
			if runner.activeCount() != 0 || runner.stopCount() != 1 {
				t.Fatalf("task not stopped after reap: active=%d stops=%d",
					runner.activeCount(), runner.stopCount())
			}
		})
	}
}

func TestLiveABRManager_ReapIdleFallsBackWhenProbeFailsOrTimesOut(t *testing.T) {
	t.Run("probe_error_reaps", func(t *testing.T) {
		ctx := context.Background()
		room := abrTestRoom("room_probe_err")
		runner := newFakeABRRunner()
		prober := &fakeABRProber{streams: []srs.StreamInfo{fullHDStream("room_probe_err")}}
		clock := &abrFakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
		mgr := biz.NewLiveABRManager(biz.LiveABRConfig{
			Mode:          biz.LiveABRModePullOnDemand,
			IdleTTL:       90 * time.Second,
			InternalToken: "test-abr-token",
			Now:           clock.Now,
		}, prober, runner)
		t.Cleanup(func() { _ = mgr.Close() })
		if _, err := mgr.EnsureRoomABR(ctx, room, false); err != nil {
			t.Fatalf("EnsureRoomABR failed: %v", err)
		}
		runner.waitStarted(t)
		prober.setResult(nil, errors.New("srs probe failed"))
		if reaped := mgr.ReapIdle(clock.Now().Add(91 * time.Second)); reaped != 1 {
			t.Fatalf("probe failure should fall back to reaping, got %d", reaped)
		}
		runner.waitStopped(t)
	})

	t.Run("probe_empty_reaps", func(t *testing.T) {
		ctx := context.Background()
		room := abrTestRoom("room_probe_empty")
		runner := newFakeABRRunner()
		prober := &fakeABRProber{streams: []srs.StreamInfo{fullHDStream("room_probe_empty")}}
		clock := &abrFakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
		mgr := biz.NewLiveABRManager(biz.LiveABRConfig{
			Mode:          biz.LiveABRModePullOnDemand,
			IdleTTL:       90 * time.Second,
			InternalToken: "test-abr-token",
			Now:           clock.Now,
		}, prober, runner)
		t.Cleanup(func() { _ = mgr.Close() })
		if _, err := mgr.EnsureRoomABR(ctx, room, false); err != nil {
			t.Fatalf("EnsureRoomABR failed: %v", err)
		}
		runner.waitStarted(t)
		prober.setResult(nil, nil)
		if reaped := mgr.ReapIdle(clock.Now().Add(91 * time.Second)); reaped != 1 {
			t.Fatalf("empty probe should fall back to reaping, got %d", reaped)
		}
		runner.waitStopped(t)
	})

	t.Run("probe_timeout_is_bounded_and_reaps", func(t *testing.T) {
		ctx := context.Background()
		room := abrTestRoom("room_probe_timeout")
		runner := newFakeABRRunner()
		prober := &fakeABRProber{streams: []srs.StreamInfo{fullHDStream("room_probe_timeout")}}
		clock := &abrFakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
		mgr := biz.NewLiveABRManager(biz.LiveABRConfig{
			Mode:          biz.LiveABRModePullOnDemand,
			IdleTTL:       90 * time.Second,
			InternalToken: "test-abr-token",
			Now:           clock.Now,
		}, prober, runner)
		t.Cleanup(func() { _ = mgr.Close() })
		if _, err := mgr.EnsureRoomABR(ctx, room, false); err != nil {
			t.Fatalf("EnsureRoomABR failed: %v", err)
		}
		runner.waitStarted(t)
		prober.setDelay(2 * time.Second)
		start := time.Now()
		reaped := mgr.ReapIdle(clock.Now().Add(91 * time.Second))
		elapsed := time.Since(start)
		if reaped != 1 {
			t.Fatalf("probe timeout should fall back to reaping, got %d", reaped)
		}
		if elapsed > 1500*time.Millisecond {
			t.Fatalf("idle probe timeout took too long: %s", elapsed)
		}
		runner.waitStopped(t)
	})
}

func TestLiveABRManager_StopWaitsAndCloseConcurrentSafe(t *testing.T) {
	ctx := context.Background()

	t.Run("stop_waits_for_runner_exit", func(t *testing.T) {
		room := abrTestRoom("room_stop_wait")
		runner := newFakeABRRunner()
		runner.stopDelay = 80 * time.Millisecond
		mgr, _ := newABRTestManager(t, biz.LiveABRModePullOnDemand, time.Minute,
			[]srs.StreamInfo{fullHDStream("room_stop_wait")}, runner)
		if _, err := mgr.EnsureRoomABR(ctx, room, false); err != nil {
			t.Fatalf("EnsureRoomABR failed: %v", err)
		}
		runner.waitStarted(t)
		start := time.Now()
		if err := mgr.StopRoomABR(ctx, room.GetRoomId()); err != nil {
			t.Fatalf("StopRoomABR failed: %v", err)
		}
		if elapsed := time.Since(start); elapsed < 60*time.Millisecond {
			t.Fatalf("StopRoomABR returned before process exit: %s", elapsed)
		}
		if runner.activeCount() != 0 {
			t.Fatalf("runner still active after StopRoomABR")
		}
	})

	t.Run("stop_and_close_concurrent", func(t *testing.T) {
		rooms := []*livev1.LiveRoom{
			abrTestRoom("room_c1"),
			abrTestRoom("room_c2"),
			abrTestRoom("room_c3"),
		}
		streams := []srs.StreamInfo{
			fullHDStream("room_c1"),
			fullHDStream("room_c2"),
			fullHDStream("room_c3"),
		}
		runner := newFakeABRRunner()
		runner.stopDelay = 20 * time.Millisecond
		mgr, _ := newABRTestManager(t, biz.LiveABRModePullOnDemand, time.Minute, streams, runner)
		for _, room := range rooms {
			if _, err := mgr.EnsureRoomABR(ctx, room, false); err != nil {
				t.Fatalf("EnsureRoomABR(%s) failed: %v", room.GetRoomId(), err)
			}
			runner.waitStarted(t)
		}

		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = mgr.Close()
			}()
		}
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = mgr.StopRoomABR(ctx, "room_c1")
		}()
		go func() {
			defer wg.Done()
			_ = mgr.StopRoomABR(ctx, "room_c2")
		}()
		wg.Wait()
		if runner.activeCount() != 0 || runner.stopCount() != 3 || runner.jobCount() != 3 {
			t.Fatalf("unexpected runner state after concurrent stop/close: active=%d stops=%d jobs=%d",
				runner.activeCount(), runner.stopCount(), runner.jobCount())
		}
		resp, err := mgr.EnsureRoomABR(ctx, rooms[0], false)
		if err != nil {
			t.Fatalf("Ensure after Close failed: %v", err)
		}
		if resp.GetTranscodingActive() {
			t.Fatalf("closed manager must not start new task: %+v", resp)
		}
	})
}

func TestLiveABRManager_TrackDerivedClientsAndDegrade(t *testing.T) {
	ctx := context.Background()
	mgr, _ := newABRTestManager(t, biz.LiveABRModePullOnDemand, time.Minute, nil, nil)
	mgr.TrackDerivedClient("room_d", "cid-1")
	mgr.TrackDerivedClient("room_d", "cid-2")
	mgr.TrackDerivedClient("room_d", "cid-1")
	mgr.TrackDerivedClient("room_d", "")
	got := mgr.PopDerivedClients("room_d")
	if len(got) != 2 || got[0] != "cid-1" || got[1] != "cid-2" {
		t.Fatalf("PopDerivedClients = %v, want [cid-1 cid-2]", got)
	}
	if again := mgr.PopDerivedClients("room_d"); len(again) != 0 {
		t.Fatalf("second PopDerivedClients = %v, want empty", again)
	}

	t.Run("probe_error_degrades_to_origin", func(t *testing.T) {
		room := abrTestRoom("room_degrade")
		runner := newFakeABRRunner()
		prober := &fakeABRProber{err: errors.New("srs unavailable")}
		m := biz.NewLiveABRManager(biz.LiveABRConfig{
			Mode:          biz.LiveABRModePullOnDemand,
			InternalToken: "tok",
		}, prober, runner)
		t.Cleanup(func() { _ = m.Close() })
		resp, err := m.EnsureRoomABR(ctx, room, false)
		if err != nil {
			t.Fatalf("EnsureRoomABR degrade failed: %v", err)
		}
		if resp.GetTranscodingActive() || len(resp.GetProfiles()) != 1 ||
			resp.GetProfiles()[0].GetQuality() != "origin" ||
			resp.GetProfiles()[0].GetPlaylistPath() != "/live/room_degrade.m3u8" {
			t.Fatalf("unexpected degraded response: %+v", resp)
		}
		if runner.jobCount() != 0 {
			t.Fatalf("degraded mode must not launch transcoder")
		}
	})

	t.Run("low_resolution_origin_only", func(t *testing.T) {
		room := abrTestRoom("room_low")
		runner := newFakeABRRunner()
		m, _ := newABRTestManager(t, biz.LiveABRModePullOnDemand, time.Minute,
			[]srs.StreamInfo{{
				App: "live", Name: "room_low", Active: true, Width: 640, Height: 360, BitrateKbps: 500,
			}}, runner)
		resp, err := m.EnsureRoomABR(ctx, room, false)
		if err != nil {
			t.Fatalf("EnsureRoomABR failed: %v", err)
		}
		if resp.GetTranscodingActive() || len(resp.GetProfiles()) != 1 ||
			resp.GetProfiles()[0].GetWidth() != 640 || resp.GetProfiles()[0].GetHeight() != 360 {
			t.Fatalf("unexpected low-resolution response: %+v", resp)
		}
		if runner.jobCount() != 0 {
			t.Fatalf("resolution below 480p must remain origin-only")
		}
	})
}

type prewarmCall struct {
	app     string
	streams []string
}

type fakeABRPrewarmer struct {
	mu      sync.Mutex
	calls   []prewarmCall
	block   bool
	started chan prewarmCall
	done    chan struct{}
}

func newFakeABRPrewarmer(block bool) *fakeABRPrewarmer {
	return &fakeABRPrewarmer{
		block:   block,
		started: make(chan prewarmCall, 8),
		done:    make(chan struct{}, 8),
	}
}

func (p *fakeABRPrewarmer) PrewarmLiveStreams(ctx context.Context, app string, streams []string) error {
	call := prewarmCall{app: app, streams: append([]string(nil), streams...)}
	p.mu.Lock()
	p.calls = append(p.calls, call)
	p.mu.Unlock()
	select {
	case p.started <- call:
	default:
	}
	defer func() {
		select {
		case p.done <- struct{}{}:
		default:
		}
	}()
	if p.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (p *fakeABRPrewarmer) waitStarted(t *testing.T) prewarmCall {
	t.Helper()
	select {
	case call := <-p.started:
		return call
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for CDN prewarm call")
		return prewarmCall{}
	}
}

func (p *fakeABRPrewarmer) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func TestLiveABRManager_EnsureRoomABRTriggersCDNPrewarmAsync(t *testing.T) {
	ctx := context.Background()
	room := abrTestRoom("room_prewarm")
	runner := newFakeABRRunner()
	prewarmer := newFakeABRPrewarmer(true)
	mgr, _ := newABRTestManager(t, biz.LiveABRModePullOnDemand, time.Minute,
		[]srs.StreamInfo{fullHDStream("room_prewarm")}, runner)
	if got := mgr.WithPrewarmer(prewarmer); got != mgr {
		t.Fatalf("WithPrewarmer must return the manager")
	}

	start := time.Now()
	resp, err := mgr.EnsureRoomABR(ctx, room, false)
	if err != nil {
		t.Fatalf("EnsureRoomABR failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
		t.Fatalf("EnsureRoomABR blocked on prewarm for %s", elapsed)
	}
	if !resp.GetTranscodingActive() {
		t.Fatalf("expected active transcode: %+v", resp)
	}
	runner.waitStarted(t)

	call := prewarmer.waitStarted(t)
	if call.app != "live" {
		t.Fatalf("prewarm app = %q, want live", call.app)
	}
	wantStreams := map[string]bool{
		"room_prewarm":      false,
		"room_prewarm_720p": false,
		"room_prewarm_480p": false,
		"room_prewarm_360p": false,
	}
	if len(call.streams) != len(wantStreams) {
		t.Fatalf("prewarm streams = %v, want source + 720p/480p/360p", call.streams)
	}
	for _, stream := range call.streams {
		if _, ok := wantStreams[stream]; !ok {
			t.Fatalf("unexpected prewarm stream %q in %v", stream, call.streams)
		}
		wantStreams[stream] = true
	}
	for stream, seen := range wantStreams {
		if !seen {
			t.Fatalf("missing prewarm stream %q in %v", stream, call.streams)
		}
	}

	if err := mgr.StopRoomABR(ctx, room.GetRoomId()); err != nil {
		t.Fatalf("StopRoomABR failed: %v", err)
	}
	runner.waitStopped(t)
	select {
	case <-prewarmer.done:
	case <-time.After(2 * time.Second):
		t.Fatalf("prewarm goroutine did not stop after task context cancellation")
	}
}

func TestLiveABRManager_NoPrewarmWhenTranscodeDoesNotLaunch(t *testing.T) {
	ctx := context.Background()
	room := abrTestRoom("room_no_prewarm")
	prewarmer := newFakeABRPrewarmer(false)
	mgr, _ := newABRTestManager(t, biz.LiveABRModeOff, time.Minute,
		[]srs.StreamInfo{fullHDStream("room_no_prewarm")}, newFakeABRRunner())
	mgr.WithPrewarmer(prewarmer)

	resp, err := mgr.EnsureRoomABR(ctx, room, false)
	if err != nil {
		t.Fatalf("EnsureRoomABR failed: %v", err)
	}
	if resp.GetTranscodingActive() {
		t.Fatalf("off mode must not launch transcode: %+v", resp)
	}
	time.Sleep(50 * time.Millisecond)
	if prewarmer.callCount() != 0 {
		t.Fatalf("prewarm must not be triggered when transcode does not launch, calls=%d", prewarmer.callCount())
	}
}
