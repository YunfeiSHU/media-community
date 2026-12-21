package data

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/pkg/media/srs"
)

const (
	defaultSRSAPIURL  = "http://127.0.0.1:1985"
	defaultSRSRTMPURL = "rtmp://127.0.0.1:1935"
	defaultFFmpegBin  = "ffmpeg"
)

// SRSStreamProber adapts srs.Client to biz.LiveStreamProber.
type SRSStreamProber struct {
	Client *srs.Client
}

// NewSRSStreamProber creates an SRS stream prober targeting baseURL.
func NewSRSStreamProber(baseURL string) *SRSStreamProber {
	return &SRSStreamProber{Client: srs.NewClient(baseURL)}
}

func (p *SRSStreamProber) ListActiveStreams(ctx context.Context) ([]srs.StreamInfo, error) {
	if p == nil || p.Client == nil {
		return nil, fmt.Errorf("live abr: srs stream prober is not configured")
	}
	return p.Client.ListActiveStreams(ctx)
}

// FFmpegLiveRunner executes MOT FFmpeg jobs with NVENC-to-libx264 fallback.
type FFmpegLiveRunner struct {
	FFmpegBin string
}

// NewFFmpegLiveRunner constructs an FFmpegLiveRunner.
func NewFFmpegLiveRunner(bin string) *FFmpegLiveRunner {
	if strings.TrimSpace(bin) == "" {
		bin = defaultFFmpegBin
	}
	return &FFmpegLiveRunner{FFmpegBin: bin}
}

func (r *FFmpegLiveRunner) Run(ctx context.Context, job biz.LiveTranscodeJob) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(job.Targets) == 0 {
		return fmt.Errorf("live abr: no transcode targets for room %s", job.RoomID)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	bin := defaultFFmpegBin
	if r != nil && strings.TrimSpace(r.FFmpegBin) != "" {
		bin = r.FFmpegBin
	}
	if job.UseNVENC {
		err := runFFmpegProcess(ctx, bin, biz.BuildLiveMOTArgs(job.InputURL, job.Targets, true))
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return runFFmpegProcess(ctx, bin, biz.BuildLiveMOTArgs(job.InputURL, job.Targets, false))
}

func runFFmpegProcess(ctx context.Context, bin string, args []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("live abr: start ffmpeg: %w", err)
	}
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()
	select {
	case err := <-waitCh:
		if err != nil {
			return fmt.Errorf("live abr: ffmpeg exited: %w", err)
		}
		return nil
	case <-ctx.Done():
		terminateFFmpegProcess(cmd, waitCh)
		return ctx.Err()
	}
}

// terminateFFmpegProcess tries a graceful interrupt, then force-kills and reaps
// the child so no zombie process is leaked.
func terminateFFmpegProcess(cmd *exec.Cmd, waitCh <-chan error) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if err := cmd.Process.Signal(os.Interrupt); err == nil {
		timer := time.NewTimer(300 * time.Millisecond)
		defer timer.Stop()
		select {
		case err := <-waitCh:
			_ = err
			return
		case <-timer.C:
		}
	}
	_ = cmd.Process.Kill()
	err := <-waitCh
	_ = err
}

// NewLiveABRManagerFromEnv constructs a LiveABRManager from environment variables.
func NewLiveABRManagerFromEnv() *biz.LiveABRManager {
	mode := biz.ParseLiveABRMode(os.Getenv("LIVE_ABR_MODE"))
	idleTTL := biz.DefaultLiveABRIdleTTL
	if raw := strings.TrimSpace(os.Getenv("LIVE_ABR_IDLE_TTL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			idleTTL = d
		}
	}
	useNVENC, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("LIVE_ABR_USE_NVENC")))
	srsAPIURL := strings.TrimSpace(os.Getenv("SRS_API_URL"))
	if srsAPIURL == "" {
		srsAPIURL = defaultSRSAPIURL
	}
	rtmpURL := strings.TrimSpace(os.Getenv("SRS_RTMP_URL"))
	if rtmpURL == "" {
		rtmpURL = defaultSRSRTMPURL
	}
	ffmpegBin := strings.TrimSpace(os.Getenv("LIVE_FFMPEG_BIN"))
	if ffmpegBin == "" {
		ffmpegBin = defaultFFmpegBin
	}
	token := strings.TrimSpace(os.Getenv("LIVE_ABR_INTERNAL_TOKEN"))
	cfg := biz.LiveABRConfig{
		Mode:          mode,
		IdleTTL:       idleTTL,
		InternalToken: token,
		UseNVENC:      useNVENC,
		RTMPBaseURL:   rtmpURL,
	}
	return biz.NewLiveABRManager(cfg, NewSRSStreamProber(srsAPIURL), NewFFmpegLiveRunner(ffmpegBin)).
		WithPrewarmer(NewHTTPCDNPrewarmerFromEnv())
}
