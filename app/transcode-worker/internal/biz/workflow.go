package biz

import (
	"encoding/json"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

const (
	// VodTranscodeWorkflowName is the registered Temporal workflow type.
	VodTranscodeWorkflowName = "VodTranscodeWorkflow"
	// VodTranscodeActivityName is the registered transcode activity type.
	VodTranscodeActivityName = "VodTranscodeActivity"
	// VodTranscodeTaskQueue is the shared task queue between media-vod and transcode-worker.
	VodTranscodeTaskQueue = "vod-transcode"
	// VodFastPublishWorkflowName is the stage-1 fast-publish workflow type.
	VodFastPublishWorkflowName = "VodFastPublishWorkflow"
	// VodHeatUpgradeWorkflowName is the stage-2 heat upgrade workflow type.
	VodHeatUpgradeWorkflowName = "VodHeatUpgradeWorkflow"
	// VodHeatUpgradeActivityName is the stage-2 HQ upgrade activity type.
	VodHeatUpgradeActivityName = "VodHeatUpgradeActivity"
	// VodTranscodeHQTaskQueue is the low-priority task queue for HQ upgrades.
	VodTranscodeHQTaskQueue = "vod-transcode-hq"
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
	return nil
}

func transcodeActivityOptions(taskQueue string) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		TaskQueue:           taskQueue,
		StartToCloseTimeout: 60 * time.Minute,
		HeartbeatTimeout:    3 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    5 * time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    2 * time.Minute,
			MaximumAttempts:    3,
		},
	}
}

// VodTranscodeWorkflow orchestrates the VOD transcode DAG on Temporal.
func VodTranscodeWorkflow(ctx workflow.Context, input VodTranscodeInput) error {
	actx := workflow.WithActivityOptions(ctx, transcodeActivityOptions(VodTranscodeTaskQueue))
	return workflow.ExecuteActivity(actx, VodTranscodeActivityName, input).Get(ctx, nil)
}

// VodFastPublishWorkflow is the stage-1 fast-publish workflow: it encodes only
// the compatible base ladder (480p/720p) and fails over to full ladder when the
// source is already <=720p.
func VodFastPublishWorkflow(ctx workflow.Context, input VodTranscodeInput) error {
	input.Tier = "fast"
	actx := workflow.WithActivityOptions(ctx, transcodeActivityOptions(VodTranscodeTaskQueue))
	return workflow.ExecuteActivity(actx, VodTranscodeActivityName, input).Get(ctx, nil)
}

// VodHeatUpgradeWorkflow is the stage-2 heat upgrade workflow executed on the
// dedicated low-priority vod-transcode-hq task queue.
func VodHeatUpgradeWorkflow(ctx workflow.Context, input VodTranscodeInput) error {
	input.Tier = "hq"
	actx := workflow.WithActivityOptions(ctx, transcodeActivityOptions(VodTranscodeHQTaskQueue))
	return workflow.ExecuteActivity(actx, VodHeatUpgradeActivityName, input).Get(ctx, nil)
}
