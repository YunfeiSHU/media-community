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
)

// VodTranscodeInput is the Temporal workflow/activity payload.
type VodTranscodeInput struct {
	VideoID      string `json:"video_id"`
	RawObjectKey string `json:"raw_object_key"`
	EnableDRM    bool   `json:"enable_drm"`
}

// MarshalJSON emits both snake_case and Go field-name keys for compatibility.
func (i VodTranscodeInput) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{
		"VideoID":        i.VideoID,
		"video_id":       i.VideoID,
		"RawObjectKey":   i.RawObjectKey,
		"raw_object_key": i.RawObjectKey,
		"EnableDRM":      i.EnableDRM,
		"enable_drm":     i.EnableDRM,
	})
}

// UnmarshalJSON accepts both snake_case and Go field-name keys.
func (i *VodTranscodeInput) UnmarshalJSON(data []byte) error {
	var raw struct {
		VideoID      string `json:"VideoID"`
		VideoIDLow   string `json:"video_id"`
		RawObjectKey string `json:"RawObjectKey"`
		RawObjectLow string `json:"raw_object_key"`
		EnableDRM    bool   `json:"EnableDRM"`
		EnableDRMLow bool   `json:"enable_drm"`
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
	return nil
}

// VodTranscodeWorkflow orchestrates the VOD transcode DAG on Temporal.
func VodTranscodeWorkflow(ctx workflow.Context, input VodTranscodeInput) error {
	opts := workflow.ActivityOptions{
		TaskQueue:           VodTranscodeTaskQueue,
		StartToCloseTimeout: 30 * time.Minute,
		HeartbeatTimeout:    3 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    5 * time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    2 * time.Minute,
			MaximumAttempts:    3,
		},
	}
	actx := workflow.WithActivityOptions(ctx, opts)
	return workflow.ExecuteActivity(actx, VodTranscodeActivityName, input).Get(ctx, nil)
}
