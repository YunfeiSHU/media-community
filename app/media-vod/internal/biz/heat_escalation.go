package biz

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Transcode stage values stored in vod.videos.transcode_stage.
const (
	TranscodeStageFastOnly      int16 = 1
	TranscodeStageHQQueued      int16 = 2
	TranscodeStageHQReady       int16 = 3
	TranscodeStageHQUnavailable int16 = 4
)

const (
	defaultHeatWindow    = 24 * time.Hour
	defaultHeatThreshold = int64(50)
)

// VideoHeatSample is one aggregated playback heat observation per video.
type VideoHeatSample struct {
	VideoID        string
	UniqueSessions int64
	SampleCount    int64
}

// HeatUpgradeCandidate is returned by an atomic CAS claim for a hot video.
type HeatUpgradeCandidate struct {
	VideoID      string
	RawObjectKey string
	EnableDRM    bool
	HeatScore    int64
}

// HeatMetricProvider queries aggregated playback heat from the metrics store.
type HeatMetricProvider interface {
	QueryHotVideos(ctx context.Context, window time.Duration, minSessions int64) ([]VideoHeatSample, error)
}

// TieredTranscodeStore persists the heat-driven transcode stage state machine.
type TieredTranscodeStore interface {
	// ClaimHQUpgrade atomically transitions a READY, FAST_ONLY video into
	// HQ_QUEUED. It returns (candidate, true, nil) only for the winning caller.
	ClaimHQUpgrade(ctx context.Context, videoID string, heatScore int64) (*HeatUpgradeCandidate, bool, error)
	// ReleaseHQUpgradeClaim rolls back HQ_QUEUED to FAST_ONLY when dispatch fails.
	ReleaseHQUpgradeClaim(ctx context.Context, videoID string) error
	// MarkHQReady marks a video as HQ_READY after stage-2 completion.
	MarkHQReady(ctx context.Context, videoID string) error
}

// HQWorkflowClient dispatches the stage-2 heat upgrade workflow.
type HQWorkflowClient interface {
	StartVodHeatUpgradeDAG(ctx context.Context, videoID, rawObjectKey string, enableDRM bool, heatScore int64) (string, error)
}

// HeatEscalationUsecase evaluates video heat and triggers idempotent HQ
// transcoding upgrades for hot videos that are still on the fast-only stage.
type HeatEscalationUsecase struct {
	provider  HeatMetricProvider
	store     TieredTranscodeStore
	workflow  HQWorkflowClient
	threshold int64
	window    time.Duration
}

// NewHeatEscalationUsecase constructs a heat escalation usecase.
func NewHeatEscalationUsecase(
	provider HeatMetricProvider,
	store TieredTranscodeStore,
	workflow HQWorkflowClient,
	threshold int64,
	window time.Duration,
) *HeatEscalationUsecase {
	if threshold <= 0 {
		threshold = defaultHeatThreshold
	}
	if window <= 0 {
		window = defaultHeatWindow
	}
	return &HeatEscalationUsecase{
		provider:  provider,
		store:     store,
		workflow:  workflow,
		threshold: threshold,
		window:    window,
	}
}

// Threshold returns the effective heat threshold.
func (uc *HeatEscalationUsecase) Threshold() int64 {
	if uc == nil {
		return 0
	}
	return uc.threshold
}

// Window returns the effective heat aggregation window.
func (uc *HeatEscalationUsecase) Window() time.Duration {
	if uc == nil {
		return 0
	}
	return uc.window
}

// EvaluateOnce scans hot videos and dispatches at most one HQ upgrade per video.
// It returns the number of workflows successfully dispatched. Per-video claim or
// dispatch errors are aggregated and do not stop the remaining candidates.
func (uc *HeatEscalationUsecase) EvaluateOnce(ctx context.Context) (int, error) {
	if uc == nil || uc.provider == nil || uc.store == nil || uc.workflow == nil {
		return 0, errors.New("heat escalation: provider, store and workflow are required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	samples, err := uc.provider.QueryHotVideos(ctx, uc.window, uc.threshold)
	if err != nil {
		return 0, fmt.Errorf("heat escalation: query hot videos: %w", err)
	}

	dispatched := 0
	var errs []error
	for _, sample := range samples {
		videoID := strings.TrimSpace(sample.VideoID)
		if videoID == "" {
			continue
		}
		heatScore := sample.UniqueSessions
		if heatScore <= 0 {
			heatScore = sample.SampleCount
		}
		if heatScore < uc.threshold {
			continue
		}
		candidate, claimed, claimErr := uc.store.ClaimHQUpgrade(ctx, videoID, heatScore)
		if claimErr != nil {
			errs = append(errs, fmt.Errorf("heat escalation: claim %s: %w", videoID, claimErr))
			continue
		}
		if !claimed || candidate == nil {
			continue
		}
		if strings.TrimSpace(candidate.VideoID) == "" {
			candidate.VideoID = videoID
		}
		if candidate.HeatScore <= 0 {
			candidate.HeatScore = heatScore
		}
		if _, dispatchErr := uc.workflow.StartVodHeatUpgradeDAG(
			ctx,
			candidate.VideoID,
			candidate.RawObjectKey,
			candidate.EnableDRM,
			candidate.HeatScore,
		); dispatchErr != nil {
			errs = append(errs, fmt.Errorf("heat escalation: dispatch %s: %w", videoID, dispatchErr))
			if releaseErr := uc.store.ReleaseHQUpgradeClaim(ctx, videoID); releaseErr != nil {
				errs = append(errs, fmt.Errorf("heat escalation: release claim %s: %w", videoID, releaseErr))
			}
			continue
		}
		dispatched++
	}
	return dispatched, errors.Join(errs...)
}
