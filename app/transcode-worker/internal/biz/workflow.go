package biz

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/media-project/media-project/pkg/media/temporalcfg"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

const (
	// VodTranscodeWorkflowName is the registered Temporal workflow type.
	VodTranscodeWorkflowName = "VodTranscodeWorkflow"
	// VodTranscodeActivityName is the registered transcode activity type.
	VodTranscodeActivityName = "VodTranscodeActivity"
	// VodThumbnailActivityName is the registered thumbnail/sprite activity type.
	VodThumbnailActivityName = "VodThumbnailActivity"
	// VodTranscodeTaskQueue is the shared task queue between media-vod and transcode-worker.
	VodTranscodeTaskQueue = temporalcfg.VodTranscodeTaskQueue
	// VodFastPublishWorkflowName is the stage-1 fast-publish workflow type.
	VodFastPublishWorkflowName = "VodFastPublishWorkflow"
	// VodHeatUpgradeWorkflowName is the stage-2 heat upgrade workflow type.
	VodHeatUpgradeWorkflowName = "VodHeatUpgradeWorkflow"
	// VodHeatUpgradeActivityName is the stage-2 HQ upgrade activity type.
	VodHeatUpgradeActivityName = "VodHeatUpgradeActivity"
	// VodTranscodeHQTaskQueue is the low-priority task queue for HQ upgrades.
	VodTranscodeHQTaskQueue = temporalcfg.VodTranscodeHQTaskQueue
	// VodModerationActivityName is the post-transcode content moderation activity.
	VodModerationActivityName = "VodModerationActivity"
	// ReportTranscodeFailedActivityName reports a terminal stage-1 failure.
	ReportTranscodeFailedActivityName = "ReportTranscodeFailedActivity"
	// ReportHeatUpgradeFailedActivityName reports a terminal stage-2 failure.
	ReportHeatUpgradeFailedActivityName = "ReportHeatUpgradeFailedActivity"
	// NonRetryableTranscodeErrorType classifies permanent transcode failures.
	NonRetryableTranscodeErrorType = "NonRetryableTranscodeError"
	// RawObjectNotFoundMarker is included in errors caused by a missing raw object.
	RawObjectNotFoundMarker = "raw object not found"
)

// VodTranscodeInput is the Temporal workflow/activity payload.
type VodTranscodeInput struct {
	VideoID          string  `json:"video_id"`
	RawObjectKey     string  `json:"raw_object_key"`
	EnableDRM        bool    `json:"enable_drm"`
	Tier             string  `json:"tier,omitempty"`
	HeatScore        int64   `json:"heat_score,omitempty"`
	EnableHEVC       bool    `json:"enable_hevc,omitempty"`
	UseNVENC         bool    `json:"use_nvenc,omitempty"`
	MaxConcurrency   int     `json:"max_concurrency,omitempty"`
	ChunkTargetSec   float64 `json:"chunk_target_sec,omitempty"`
	ForceDistributed bool    `json:"force_distributed,omitempty"`
	SkipThumbnails   bool    `json:"skip_thumbnails,omitempty"`
}

// VodThumbnailOutput is returned by the parallel thumbnail/sprite activity.
type VodThumbnailOutput struct {
	CoverPath   string `json:"cover_path"`
	SpritePath  string `json:"sprite_path"`
	SpriteCount int    `json:"sprite_count"`
}

// VodTranscodeFailureInput reports a terminal stage-1 transcode failure to media-vod.
type VodTranscodeFailureInput struct {
	VideoID      string `json:"video_id"`
	ErrorMessage string `json:"error_message"`
}

// VodHeatUpgradeFailureInput reports a terminal stage-2 HQ upgrade failure and
// requests a rollback or permanent HQ-unavailable mark.
type VodHeatUpgradeFailureInput struct {
	VideoID      string `json:"video_id"`
	RawObjectKey string `json:"raw_object_key,omitempty"`
	ErrorMessage string `json:"error_message"`
	Permanent    bool   `json:"permanent"`
	Reason       string `json:"reason,omitempty"`
}

// MarshalJSON emits both snake_case and Go field-name keys for compatibility.
func (i VodTranscodeInput) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{
		"VideoID":           i.VideoID,
		"video_id":          i.VideoID,
		"RawObjectKey":      i.RawObjectKey,
		"raw_object_key":    i.RawObjectKey,
		"EnableDRM":         i.EnableDRM,
		"enable_drm":        i.EnableDRM,
		"Tier":              i.Tier,
		"tier":              i.Tier,
		"HeatScore":         i.HeatScore,
		"heat_score":        i.HeatScore,
		"EnableHEVC":        i.EnableHEVC,
		"enable_hevc":       i.EnableHEVC,
		"UseNVENC":          i.UseNVENC,
		"use_nvenc":         i.UseNVENC,
		"MaxConcurrency":    i.MaxConcurrency,
		"max_concurrency":   i.MaxConcurrency,
		"ChunkTargetSec":    i.ChunkTargetSec,
		"chunk_target_sec":  i.ChunkTargetSec,
		"ForceDistributed":  i.ForceDistributed,
		"force_distributed": i.ForceDistributed,
		"SkipThumbnails":    i.SkipThumbnails,
		"skip_thumbnails":   i.SkipThumbnails,
	})
}

// UnmarshalJSON accepts both snake_case and Go field-name keys.
func (i *VodTranscodeInput) UnmarshalJSON(data []byte) error {
	var raw struct {
		VideoID             string  `json:"VideoID"`
		VideoIDLow          string  `json:"video_id"`
		RawObjectKey        string  `json:"RawObjectKey"`
		RawObjectLow        string  `json:"raw_object_key"`
		EnableDRM           bool    `json:"EnableDRM"`
		EnableDRMLow        bool    `json:"enable_drm"`
		Tier                string  `json:"Tier"`
		TierLow             string  `json:"tier"`
		HeatScore           int64   `json:"HeatScore"`
		HeatScoreLow        int64   `json:"heat_score"`
		EnableHEVC          bool    `json:"EnableHEVC"`
		EnableHEVCLow       bool    `json:"enable_hevc"`
		UseNVENC            bool    `json:"UseNVENC"`
		UseNVENCLow         bool    `json:"use_nvenc"`
		MaxConcurrency      int     `json:"MaxConcurrency"`
		MaxConcurrencyLow   int     `json:"max_concurrency"`
		ChunkTargetSec      float64 `json:"ChunkTargetSec"`
		ChunkTargetSecLow   float64 `json:"chunk_target_sec"`
		ForceDistributed    bool    `json:"ForceDistributed"`
		ForceDistributedLow bool    `json:"force_distributed"`
		SkipThumbnails      bool    `json:"SkipThumbnails"`
		SkipThumbnailsLow   bool    `json:"skip_thumbnails"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	i.VideoID = raw.VideoID
	if i.VideoID == "" {
		i.VideoID = raw.VideoIDLow
	}
	i.RawObjectKey = raw.RawObjectKey
	if i.RawObjectKey == "" {
		i.RawObjectKey = raw.RawObjectLow
	}
	i.EnableDRM = raw.EnableDRM || raw.EnableDRMLow
	i.Tier = raw.Tier
	if i.Tier == "" {
		i.Tier = raw.TierLow
	}
	i.HeatScore = raw.HeatScore
	if i.HeatScore == 0 {
		i.HeatScore = raw.HeatScoreLow
	}
	i.EnableHEVC = raw.EnableHEVC || raw.EnableHEVCLow
	i.UseNVENC = raw.UseNVENC || raw.UseNVENCLow
	i.MaxConcurrency = raw.MaxConcurrency
	if i.MaxConcurrency == 0 {
		i.MaxConcurrency = raw.MaxConcurrencyLow
	}
	i.ChunkTargetSec = raw.ChunkTargetSec
	if i.ChunkTargetSec == 0 {
		i.ChunkTargetSec = raw.ChunkTargetSecLow
	}
	i.ForceDistributed = raw.ForceDistributed || raw.ForceDistributedLow
	i.SkipThumbnails = raw.SkipThumbnails || raw.SkipThumbnailsLow
	return nil
}

func transcodeActivityOptions(taskQueue string) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		TaskQueue:           taskQueue,
		StartToCloseTimeout: 60 * time.Minute,
		HeartbeatTimeout:    3 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        5 * time.Second,
			BackoffCoefficient:     2.0,
			MaximumInterval:        2 * time.Minute,
			MaximumAttempts:        3,
			NonRetryableErrorTypes: []string{NonRetryableTranscodeErrorType},
		},
	}
}

func moderationActivityOptions(taskQueue string) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		TaskQueue:           taskQueue,
		StartToCloseTimeout: 5 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    5 * time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    time.Minute,
			MaximumAttempts:    3,
		},
	}
}

func reportActivityOptions(taskQueue string) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		TaskQueue:           taskQueue,
		StartToCloseTimeout: 2 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    30 * time.Second,
			MaximumAttempts:    3,
		},
	}
}

func reportTranscodeFailure(ctx workflow.Context, taskQueue string, input VodTranscodeInput, cause error) {
	errMsg := ""
	if cause != nil {
		errMsg = cause.Error()
	}
	rctx := workflow.WithActivityOptions(ctx, reportActivityOptions(taskQueue))
	if err := workflow.ExecuteActivity(rctx, ReportTranscodeFailedActivityName, VodTranscodeFailureInput{
		VideoID:      input.VideoID,
		ErrorMessage: errMsg,
	}).Get(ctx, nil); err != nil {
		workflow.GetLogger(ctx).Warn("report transcode failure activity failed",
			"video_id", input.VideoID, "error", err)
	}
}

func runModerationActivity(ctx workflow.Context, taskQueue string, input VodTranscodeInput) error {
	mctx := workflow.WithActivityOptions(ctx, moderationActivityOptions(taskQueue))
	return workflow.ExecuteActivity(mctx, VodModerationActivityName, input).Get(ctx, nil)
}

func isRawObjectMissingError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), RawObjectNotFoundMarker)
}

// runTranscodeFanOut executes the thumbnail/sprite branch and the transcode
// branch concurrently. The transcode branch skips local thumbnail extraction
// because the thumbnail branch owns cover.jpg, sprite_*.jpg and sprites.vtt.
func runTranscodeFanOut(ctx workflow.Context, taskQueue string, input VodTranscodeInput) error {
	opts := transcodeActivityOptions(taskQueue)
	thumbCtx := workflow.WithActivityOptions(ctx, opts)
	transcodeCtx := workflow.WithActivityOptions(ctx, opts)

	thumbFuture := workflow.ExecuteActivity(thumbCtx, VodThumbnailActivityName, input)
	transcodeInput := input
	transcodeInput.SkipThumbnails = true
	transcodeFuture := workflow.ExecuteActivity(transcodeCtx, VodTranscodeActivityName, transcodeInput)

	thumbErr := thumbFuture.Get(ctx, nil)
	transcodeErr := transcodeFuture.Get(ctx, nil)
	if thumbErr != nil {
		reportTranscodeFailure(ctx, taskQueue, input, thumbErr)
		return thumbErr
	}
	if transcodeErr != nil {
		reportTranscodeFailure(ctx, taskQueue, input, transcodeErr)
		return transcodeErr
	}
	return nil
}

// VodTranscodeWorkflow orchestrates the VOD transcode DAG on Temporal.
func VodTranscodeWorkflow(ctx workflow.Context, input VodTranscodeInput) error {
	if err := runTranscodeFanOut(ctx, VodTranscodeTaskQueue, input); err != nil {
		return err
	}
	return runModerationActivity(ctx, VodTranscodeTaskQueue, input)
}

// VodFastPublishWorkflow is the stage-1 fast-publish workflow: it encodes only
// the compatible base ladder (480p/720p) and fails over to full ladder when the
// source is already <=720p.
func VodFastPublishWorkflow(ctx workflow.Context, input VodTranscodeInput) error {
	input.Tier = "fast"
	if err := runTranscodeFanOut(ctx, VodTranscodeTaskQueue, input); err != nil {
		return err
	}
	return runModerationActivity(ctx, VodTranscodeTaskQueue, input)
}

// VodHeatUpgradeWorkflow is the stage-2 heat upgrade workflow executed on the
// dedicated low-priority vod-transcode-hq task queue.
func VodHeatUpgradeWorkflow(ctx workflow.Context, input VodTranscodeInput) error {
	input.Tier = "hq"
	actx := workflow.WithActivityOptions(ctx, transcodeActivityOptions(VodTranscodeHQTaskQueue))
	if err := workflow.ExecuteActivity(actx, VodHeatUpgradeActivityName, input).Get(ctx, nil); err != nil {
		permanent := isRawObjectMissingError(err)
		rctx := workflow.WithActivityOptions(ctx, reportActivityOptions(VodTranscodeHQTaskQueue))
		if reportErr := workflow.ExecuteActivity(rctx, ReportHeatUpgradeFailedActivityName, VodHeatUpgradeFailureInput{
			VideoID:      input.VideoID,
			RawObjectKey: input.RawObjectKey,
			ErrorMessage: err.Error(),
			Permanent:    permanent,
			Reason:       err.Error(),
		}).Get(ctx, nil); reportErr != nil {
			workflow.GetLogger(ctx).Warn("report heat upgrade failure activity failed",
				"video_id", input.VideoID, "error", reportErr)
		}
		return err
	}
	return nil
}
