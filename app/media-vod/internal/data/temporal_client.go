package data

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"github.com/media-project/media-project/pkg/media/temporalcfg"
	"go.temporal.io/sdk/client"
)

const (
	// VodTranscodeWorkflowName is the Temporal workflow type shared with transcode-worker.
	VodTranscodeWorkflowName = "VodTranscodeWorkflow"
	// VodTranscodeTaskQueue is the Temporal task queue consumed by transcode-worker.
	VodTranscodeTaskQueue = temporalcfg.VodTranscodeTaskQueue
	// VodFastPublishWorkflowName is the stage-1 fast-publish workflow type.
	VodFastPublishWorkflowName = "VodFastPublishWorkflow"
	// VodHeatUpgradeWorkflowName is the stage-2 heat upgrade workflow type.
	VodHeatUpgradeWorkflowName = "VodHeatUpgradeWorkflow"
	// VodTranscodeHQTaskQueue is the low-priority task queue for stage-2 HQ transcoding.
	VodTranscodeHQTaskQueue = temporalcfg.VodTranscodeHQTaskQueue
	// VodDistributedTranscodeWorkflowName is the GOP-sliced distributed transcode workflow type.
	VodDistributedTranscodeWorkflowName = "VodDistributedTranscodeWorkflow"
)

// VodTranscodeInput is the workflow input passed from media-vod to transcode-worker.
type VodTranscodeInput struct {
	VideoID      string `json:"video_id"`
	RawObjectKey string `json:"raw_object_key"`
	EnableDRM    bool   `json:"enable_drm"`
	Tier         string `json:"tier,omitempty"`
	HeatScore    int64  `json:"heat_score,omitempty"`
	EnableHEVC   bool   `json:"enable_hevc,omitempty"`
}

// MarshalJSON emits both snake_case and Go field-name keys so heterogeneous
// Temporal workers/clients can decode the payload reliably.
func (i VodTranscodeInput) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{
		"VideoID":        i.VideoID,
		"video_id":       i.VideoID,
		"RawObjectKey":   i.RawObjectKey,
		"raw_object_key": i.RawObjectKey,
		"EnableDRM":      i.EnableDRM,
		"enable_drm":     i.EnableDRM,
		"Tier":           i.Tier,
		"tier":           i.Tier,
		"HeatScore":      i.HeatScore,
		"heat_score":     i.HeatScore,
		"EnableHEVC":     i.EnableHEVC,
		"enable_hevc":    i.EnableHEVC,
	})
}

// UnmarshalJSON accepts both snake_case and Go field-name keys.
func (i *VodTranscodeInput) UnmarshalJSON(data []byte) error {
	var raw struct {
		VideoID       string `json:"VideoID"`
		VideoIDLower  string `json:"video_id"`
		RawObjectKey  string `json:"RawObjectKey"`
		RawObjectLow  string `json:"raw_object_key"`
		EnableDRM     bool   `json:"EnableDRM"`
		EnableDRMLow  bool   `json:"enable_drm"`
		Tier          string `json:"Tier"`
		TierLow       string `json:"tier"`
		HeatScore     int64  `json:"HeatScore"`
		HeatScoreLow  int64  `json:"heat_score"`
		EnableHEVC    bool   `json:"EnableHEVC"`
		EnableHEVCLow bool   `json:"enable_hevc"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	i.VideoID = raw.VideoID
	if i.VideoID == "" {
		i.VideoID = raw.VideoIDLower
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
	return nil
}

// TemporalWorkflowClient implements biz.WorkflowClient using the real Temporal
// Go SDK when TEMPORAL_ADDR is configured, falling back to LocalTemporalClient
// for local development and tests.
type TemporalWorkflowClient struct {
	sdk                  client.Client
	taskQueue            string
	namespace            string
	tieredTranscode      bool
	distributedTranscode bool
	fallback             *LocalTemporalClient
}

var _ biz.WorkflowClient = (*TemporalWorkflowClient)(nil)
var _ biz.HQWorkflowClient = (*TemporalWorkflowClient)(nil)

// NewTemporalWorkflowClient reads TEMPORAL_ADDR and dials Temporal when set.
// When TEMPORAL_ADDR is empty it behaves like LocalTemporalClient.
func NewTemporalWorkflowClient() (*TemporalWorkflowClient, error) {
	addr := strings.TrimSpace(os.Getenv("TEMPORAL_ADDR"))
	taskQueue := strings.TrimSpace(os.Getenv("TEMPORAL_TASK_QUEUE"))
	if taskQueue == "" {
		taskQueue = VodTranscodeTaskQueue
	}
	dialOpts := buildTemporalClientOptions(addr)
	c := &TemporalWorkflowClient{
		taskQueue:            taskQueue,
		namespace:            dialOpts.Namespace,
		tieredTranscode:      tieredTranscodeEnabled(),
		distributedTranscode: distributedTranscodeEnabled(),
	}
	if addr == "" {
		c.fallback = NewLocalTemporalClient()
		return c, nil
	}
	sdkClient, err := client.Dial(dialOpts)
	if err != nil {
		return nil, fmt.Errorf("temporal: dial %s (namespace %s): %w", addr, dialOpts.Namespace, err)
	}
	c.sdk = sdkClient
	return c, nil
}

func buildTemporalClientOptions(addr string) client.Options {
	return client.Options{
		HostPort:  addr,
		Namespace: temporalcfg.ResolveTemporalNamespace(),
	}
}

// NewTemporalWorkflowClientWithClient wraps an injected Temporal SDK client.
func NewTemporalWorkflowClientWithClient(sdkClient client.Client, taskQueue string) *TemporalWorkflowClient {
	if strings.TrimSpace(taskQueue) == "" {
		taskQueue = VodTranscodeTaskQueue
	}
	return &TemporalWorkflowClient{
		sdk:                  sdkClient,
		taskQueue:            taskQueue,
		namespace:            temporalcfg.ResolveTemporalNamespace(),
		tieredTranscode:      tieredTranscodeEnabled(),
		distributedTranscode: distributedTranscodeEnabled(),
	}
}

func tieredTranscodeEnabled() bool {
	raw := strings.TrimSpace(os.Getenv("VOD_TIERED_TRANSCODE"))
	return strings.EqualFold(raw, "true") || raw == "1"
}

func distributedTranscodeEnabled() bool {
	raw := strings.TrimSpace(os.Getenv("VOD_DISTRIBUTED_TRANSCODE"))
	return strings.EqualFold(raw, "true") || raw == "1"
}

// AttachRepo wires a MemoryVodRepo into the local fallback pipeline.
func (c *TemporalWorkflowClient) AttachRepo(repo *MemoryVodRepo) {
	if c == nil || repo == nil {
		return
	}
	if c.fallback == nil {
		c.fallback = NewLocalTemporalClient()
	}
	c.fallback.AttachRepo(repo)
}

// StartVodTranscodeDAG starts the real "VodTranscodeWorkflow" on task queue
// "vod-transcode" when Temporal is configured, otherwise delegates locally.
func (c *TemporalWorkflowClient) StartVodTranscodeDAG(ctx context.Context, videoID, rawObjectKey string, enableDRM bool) (string, error) {
	if c == nil {
		return "", fmt.Errorf("temporal: workflow client is nil")
	}
	if c.sdk == nil {
		if c.fallback != nil {
			return c.fallback.StartVodTranscodeDAG(ctx, videoID, rawObjectKey, enableDRM)
		}
		return "", fmt.Errorf("temporal: TEMPORAL_ADDR is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	opts := client.StartWorkflowOptions{
		ID:        "wf-vod-" + videoID,
		TaskQueue: c.taskQueue,
	}
	input := VodTranscodeInput{
		VideoID:      videoID,
		RawObjectKey: rawObjectKey,
		EnableDRM:    enableDRM,
	}
	workflowName := VodTranscodeWorkflowName
	if c.tieredTranscode {
		workflowName = VodFastPublishWorkflowName
		input.Tier = "fast"
	}
	if c.distributedTranscode {
		workflowName = VodDistributedTranscodeWorkflowName
	}
	run, err := c.sdk.ExecuteWorkflow(ctx, opts, workflowName, input)
	if err != nil {
		return "", fmt.Errorf("temporal: start %s: %w", workflowName, err)
	}
	return run.GetID(), nil
}

// StartVodHeatUpgradeDAG dispatches the stage-2 VodHeatUpgradeWorkflow on the
// dedicated low-priority vod-transcode-hq task queue.
func (c *TemporalWorkflowClient) StartVodHeatUpgradeDAG(ctx context.Context, videoID, rawObjectKey string, enableDRM bool, heatScore int64) (string, error) {
	if c == nil {
		return "", fmt.Errorf("temporal: workflow client is nil")
	}
	if c.sdk == nil {
		if c.fallback != nil {
			return c.fallback.StartVodHeatUpgradeDAG(ctx, videoID, rawObjectKey, enableDRM, heatScore)
		}
		return "", fmt.Errorf("temporal: TEMPORAL_ADDR is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	opts := client.StartWorkflowOptions{
		ID:        "wf-vod-hq-" + videoID,
		TaskQueue: VodTranscodeHQTaskQueue,
	}
	input := VodTranscodeInput{
		VideoID:      videoID,
		RawObjectKey: rawObjectKey,
		EnableDRM:    enableDRM,
		Tier:         "hq",
		HeatScore:    heatScore,
	}
	run, err := c.sdk.ExecuteWorkflow(ctx, opts, VodHeatUpgradeWorkflowName, input)
	if err != nil {
		return "", fmt.Errorf("temporal: start %s: %w", VodHeatUpgradeWorkflowName, err)
	}
	return run.GetID(), nil
}

// Close releases the underlying Temporal client.
func (c *TemporalWorkflowClient) Close() {
	if c != nil && c.sdk != nil {
		c.sdk.Close()
	}
}
