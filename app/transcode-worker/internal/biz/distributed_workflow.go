package biz

import (
	"fmt"
	"sort"
	"strings"

	"github.com/media-project/media-project/pkg/media/temporalcfg"
	"go.temporal.io/sdk/workflow"
)

const (
	// VodDistributedTranscodeWorkflowName is the registered distributed
	// Map-Reduce transcode workflow type.
	VodDistributedTranscodeWorkflowName = "VodDistributedTranscodeWorkflow"
	// SplitGOPActivityName probes source metadata/keyframes and produces GOP chunks.
	SplitGOPActivityName = "SplitGOPActivity"
	// EncodeChunkActivityName encodes one (rung, GOP chunk) time window.
	EncodeChunkActivityName = "EncodeChunkActivity"
	// AssembleCMAFActivityName concatenates encoded chunks into CMAF renditions.
	AssembleCMAFActivityName = "AssembleCMAFActivity"
	// VodTranscodeCPUTaskQueue is the task queue for CPU transcode workers.
	VodTranscodeCPUTaskQueue = temporalcfg.VodTranscodeCPUTaskQueue
	// VodTranscodeGPUTaskQueue is the task queue for NVENC GPU transcode workers.
	VodTranscodeGPUTaskQueue = temporalcfg.VodTranscodeGPUTaskQueue
)

// EncodeChunkTaskQueue optionally routes EncodeChunkActivity to a dedicated
// GPU task queue when the workflow input enables NVENC. When empty the current
// workflow task queue is used so a single worker can still complete the DAG.
var EncodeChunkTaskQueue string

// GOPChunkSpec describes one keyframe-aligned GOP time slice.
type GOPChunkSpec struct {
	Index       int     `json:"index"`
	StartSec    float64 `json:"start_sec"`
	DurationSec float64 `json:"duration_sec"`
	ByteOffset  int64   `json:"byte_offset,omitempty"`
}

// DistributedRungSpec describes one target ABR rendition for distributed encoding.
type DistributedRungSpec struct {
	Quality     string `json:"quality"`
	Width       int32  `json:"width"`
	Height      int32  `json:"height"`
	BitrateKbps int32  `json:"bitrate_kbps"`
	Codec       string `json:"codec"`
	CopyVideo   bool   `json:"copy_video,omitempty"`
}

// SplitGOPInput is the split activity payload.
type SplitGOPInput struct {
	VideoID        string  `json:"video_id"`
	RawObjectKey   string  `json:"raw_object_key"`
	Tier           string  `json:"tier,omitempty"`
	EnableHEVC     bool    `json:"enable_hevc,omitempty"`
	TargetChunkSec float64 `json:"target_chunk_sec,omitempty"`
}

// SplitGOPOutput is the split activity result.
type SplitGOPOutput struct {
	DurationMs       int64                 `json:"duration_ms"`
	Width            int32                 `json:"width"`
	Height           int32                 `json:"height"`
	Codec            string                `json:"codec"`
	Chunks           []GOPChunkSpec        `json:"chunks"`
	Rungs            []DistributedRungSpec `json:"rungs"`
	ShouldDistribute bool                  `json:"should_distribute"`
}

// EncodeChunkInput is the per-(rung, chunk) map activity payload.
type EncodeChunkInput struct {
	VideoID      string              `json:"video_id"`
	RawObjectKey string              `json:"raw_object_key"`
	Chunk        GOPChunkSpec        `json:"chunk"`
	Rung         DistributedRungSpec `json:"rung"`
	UseNVENC     bool                `json:"use_nvenc,omitempty"`
}

// EncodeChunkOutput is the per-(rung, chunk) map activity result.
type EncodeChunkOutput struct {
	Index          int     `json:"index"`
	Quality        string  `json:"quality"`
	ChunkObjectKey string  `json:"chunk_object_key"`
	DurationSec    float64 `json:"duration_sec"`
	UsedNVENC      bool    `json:"used_nvenc"`
}

// AssembleCMAFInput is the reduce activity payload.
type AssembleCMAFInput struct {
	VideoID      string                `json:"video_id"`
	RawObjectKey string                `json:"raw_object_key"`
	Tier         string                `json:"tier,omitempty"`
	EnableDRM    bool                  `json:"enable_drm"`
	DurationMs   int64                 `json:"duration_ms"`
	Width        int32                 `json:"width"`
	Height       int32                 `json:"height"`
	Codec        string                `json:"codec"`
	Rungs        []DistributedRungSpec `json:"rungs"`
	Chunks       []EncodeChunkOutput   `json:"chunks"`
}

func currentWorkflowTaskQueue(ctx workflow.Context, fallback string) string {
	if info := workflow.GetInfo(ctx); info != nil {
		if q := strings.TrimSpace(info.TaskQueueName); q != "" {
			return q
		}
	}
	return fallback
}

// VodDistributedTranscodeWorkflow orchestrates the split -> map fan-out -> reduce
// fan-in Distributed GOP transcode DAG using deterministic Temporal primitives.
func VodDistributedTranscodeWorkflow(ctx workflow.Context, input VodTranscodeInput) error {
	currentQueue := currentWorkflowTaskQueue(ctx, VodTranscodeTaskQueue)
	splitCtx := workflow.WithActivityOptions(ctx, transcodeActivityOptions(currentQueue))
	splitInput := SplitGOPInput{
		VideoID:        input.VideoID,
		RawObjectKey:   input.RawObjectKey,
		Tier:           input.Tier,
		EnableHEVC:     input.EnableHEVC,
		TargetChunkSec: input.ChunkTargetSec,
	}
	var splitOut SplitGOPOutput
	if err := workflow.ExecuteActivity(splitCtx, SplitGOPActivityName, splitInput).Get(ctx, &splitOut); err != nil {
		return fmt.Errorf("distributed transcode: split gop: %w", err)
	}

	if !splitOut.ShouldDistribute && !input.ForceDistributed {
		fallbackName := VodTranscodeActivityName
		if strings.EqualFold(strings.TrimSpace(input.Tier), "hq") {
			fallbackName = VodHeatUpgradeActivityName
		}
		fallbackCtx := workflow.WithActivityOptions(ctx, transcodeActivityOptions(currentQueue))
		return workflow.ExecuteActivity(fallbackCtx, fallbackName, input).Get(ctx, nil)
	}
	if len(splitOut.Rungs) == 0 {
		return fmt.Errorf("distributed transcode: split produced no rungs")
	}
	if len(splitOut.Chunks) == 0 {
		return fmt.Errorf("distributed transcode: split produced no chunks")
	}

	maxConcurrent := input.MaxConcurrency
	if maxConcurrent <= 0 {
		maxConcurrent = 8
	}
	encodeQueue := currentQueue
	if input.UseNVENC && strings.TrimSpace(EncodeChunkTaskQueue) != "" {
		encodeQueue = strings.TrimSpace(EncodeChunkTaskQueue)
	}
	encodeCtx := workflow.WithActivityOptions(ctx, transcodeActivityOptions(encodeQueue))

	type encodeTask struct {
		rung  DistributedRungSpec
		chunk GOPChunkSpec
	}
	tasks := make([]encodeTask, 0, len(splitOut.Rungs)*len(splitOut.Chunks))
	for _, rung := range splitOut.Rungs {
		for _, chunk := range splitOut.Chunks {
			tasks = append(tasks, encodeTask{rung: rung, chunk: chunk})
		}
	}

	sem := workflow.NewBufferedChannel(ctx, maxConcurrent)
	outputs := make([]EncodeChunkOutput, len(tasks))
	errs := make([]error, len(tasks))
	wg := workflow.NewWaitGroup(ctx)
	for i := range tasks {
		i := i
		wg.Add(1)
		workflow.Go(ctx, func(gctx workflow.Context) {
			defer wg.Done()
			sem.Send(gctx, true)
			defer func() {
				var token bool
				sem.Receive(gctx, &token)
			}()
			actInput := EncodeChunkInput{
				VideoID:      input.VideoID,
				RawObjectKey: input.RawObjectKey,
				Chunk:        tasks[i].chunk,
				Rung:         tasks[i].rung,
				UseNVENC:     input.UseNVENC,
			}
			fut := workflow.ExecuteActivity(encodeCtx, EncodeChunkActivityName, actInput)
			var out EncodeChunkOutput
			if err := fut.Get(gctx, &out); err != nil {
				errs[i] = err
				return
			}
			outputs[i] = out
		})
	}
	wg.Wait(ctx)
	for _, err := range errs {
		if err != nil {
			return fmt.Errorf("distributed transcode: encode chunk: %w", err)
		}
	}

	sort.SliceStable(outputs, func(i, j int) bool {
		if outputs[i].Quality != outputs[j].Quality {
			return outputs[i].Quality < outputs[j].Quality
		}
		return outputs[i].Index < outputs[j].Index
	})

	assembleInput := AssembleCMAFInput{
		VideoID:      input.VideoID,
		RawObjectKey: input.RawObjectKey,
		Tier:         input.Tier,
		EnableDRM:    input.EnableDRM,
		DurationMs:   splitOut.DurationMs,
		Width:        splitOut.Width,
		Height:       splitOut.Height,
		Codec:        splitOut.Codec,
		Rungs:        splitOut.Rungs,
		Chunks:       outputs,
	}
	assembleCtx := workflow.WithActivityOptions(ctx, transcodeActivityOptions(currentQueue))
	if err := workflow.ExecuteActivity(assembleCtx, AssembleCMAFActivityName, assembleInput).Get(ctx, nil); err != nil {
		return fmt.Errorf("distributed transcode: assemble cmaf: %w", err)
	}
	return nil
}
