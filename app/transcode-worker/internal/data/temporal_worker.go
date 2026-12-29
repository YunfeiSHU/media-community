package data

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"github.com/media-project/media-project/pkg/media/temporalcfg"
	"github.com/media-project/media-project/pkg/middleware"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

// TemporalWorkerServer runs the real Temporal worker for task queue "vod-transcode"
// and implements the Kratos transport.Server lifecycle contract.
type TemporalWorkerServer struct {
	client  client.Client
	workers []worker.Worker
	taskQ   string
	ns      string
	stopOne sync.Once
	stopCh  chan struct{}
}

// NewTemporalWorkerServer dials Temporal and registers VodTranscodeWorkflow/Activity.
func NewTemporalWorkerServer(addr, taskQueue string) (*TemporalWorkerServer, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, fmt.Errorf("temporal worker: TEMPORAL_ADDR is required")
	}
	if strings.TrimSpace(taskQueue) == "" {
		taskQueue = biz.VodTranscodeTaskQueue
	}
	dialOpts := buildTemporalWorkerClientOptions(addr)
	sdkClient, err := client.Dial(dialOpts)
	if err != nil {
		return nil, fmt.Errorf("temporal worker: dial %s (namespace %s): %w", addr, dialOpts.Namespace, err)
	}
	act := NewVodTranscodeActivity()
	distAct := NewDistributedTranscodeActivities()
	registerWorker := func(q string) worker.Worker {
		w := worker.New(sdkClient, q, worker.Options{})
		w.RegisterWorkflowWithOptions(biz.VodTranscodeWorkflow, workflow.RegisterOptions{
			Name: biz.VodTranscodeWorkflowName,
		})
		w.RegisterWorkflowWithOptions(biz.VodFastPublishWorkflow, workflow.RegisterOptions{
			Name: biz.VodFastPublishWorkflowName,
		})
		w.RegisterWorkflowWithOptions(biz.VodHeatUpgradeWorkflow, workflow.RegisterOptions{
			Name: biz.VodHeatUpgradeWorkflowName,
		})
		w.RegisterWorkflowWithOptions(biz.VodDistributedTranscodeWorkflow, workflow.RegisterOptions{
			Name: biz.VodDistributedTranscodeWorkflowName,
		})
		registerHeartbeatActivity(w, act, q, biz.VodTranscodeActivityName, "vod-transcode", act.Execute)
		registerHeartbeatActivity(w, act, q, biz.VodHeatUpgradeActivityName, "vod-heat-upgrade", act.ExecuteHeatUpgrade)
		registerHeartbeatActivity(w, act, q, biz.VodModerationActivityName, "vod-moderation", act.Moderate)
		registerThumbnailActivity(w, act)
		registerReportActivities(w, act)
		registerDistributedActivities(w, distAct)
		return w
	}
	primary := registerWorker(taskQueue)
	workers := []worker.Worker{primary}
	if taskQueue != biz.VodTranscodeHQTaskQueue {
		workers = append(workers, registerWorker(biz.VodTranscodeHQTaskQueue))
	}
	return &TemporalWorkerServer{
		client:  sdkClient,
		workers: workers,
		taskQ:   taskQueue,
		ns:      dialOpts.Namespace,
		stopCh:  make(chan struct{}),
	}, nil
}

func registerThumbnailActivity(w worker.Worker, act *VodTranscodeActivity) {
	if w == nil {
		return
	}
	w.RegisterActivityWithOptions(func(ctx context.Context, input biz.VodTranscodeInput) (biz.VodThumbnailOutput, error) {
		stop := startActivityHeartbeat(ctx, "vod-thumbnail")
		defer stop()
		if act == nil {
			return biz.VodThumbnailOutput{}, fmt.Errorf("vod thumbnail activity is nil")
		}
		return act.ExecuteThumbnails(ctx, input)
	}, activity.RegisterOptions{
		Name: biz.VodThumbnailActivityName,
	})
}

func buildTemporalWorkerClientOptions(addr string) client.Options {
	return client.Options{
		HostPort:  addr,
		Namespace: temporalcfg.ResolveTemporalNamespace(),
	}
}

func registerReportActivities(w worker.Worker, act *VodTranscodeActivity) {
	if w == nil {
		return
	}
	w.RegisterActivityWithOptions(func(ctx context.Context, input biz.VodTranscodeFailureInput) error {
		if act == nil {
			return fmt.Errorf("vod transcode activity is nil")
		}
		return act.ReportTranscodeFailed(ctx, input)
	}, activity.RegisterOptions{
		Name: biz.ReportTranscodeFailedActivityName,
	})
	w.RegisterActivityWithOptions(func(ctx context.Context, input biz.VodHeatUpgradeFailureInput) error {
		if act == nil {
			return fmt.Errorf("vod transcode activity is nil")
		}
		return act.ReportHeatUpgradeFailed(ctx, input)
	}, activity.RegisterOptions{
		Name: biz.ReportHeatUpgradeFailedActivityName,
	})
}

func registerHeartbeatActivity(
	w worker.Worker,
	act *VodTranscodeActivity,
	taskQueue, activityName, heartbeatLabel string,
	run func(ctx context.Context, input biz.VodTranscodeInput) error,
) {
	w.RegisterActivityWithOptions(func(ctx context.Context, input biz.VodTranscodeInput) error {
		middleware.AddTranscodeGPUQueueBacklog(taskQueue, 1)
		defer middleware.AddTranscodeGPUQueueBacklog(taskQueue, -1)
		done := make(chan struct{})
		defer close(done)
		go func() {
			ticker := time.NewTicker(20 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					activity.RecordHeartbeat(ctx, heartbeatLabel+"-running")
				}
			}
		}()
		activity.RecordHeartbeat(ctx, heartbeatLabel+"-started")
		if act == nil {
			return fmt.Errorf("vod transcode activity is nil")
		}
		return run(ctx, input)
	}, activity.RegisterOptions{
		Name: activityName,
	})
}

func startActivityHeartbeat(ctx context.Context, label string) func() {
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				activity.RecordHeartbeat(ctx, label+"-running")
			}
		}
	}()
	activity.RecordHeartbeat(ctx, label+"-started")
	return func() {
		close(done)
	}
}

func registerDistributedActivities(w worker.Worker, act *DistributedTranscodeActivities) {
	if w == nil {
		return
	}
	w.RegisterActivityWithOptions(func(ctx context.Context, input biz.SplitGOPInput) (biz.SplitGOPOutput, error) {
		stop := startActivityHeartbeat(ctx, "split-gop")
		defer stop()
		if act == nil {
			return biz.SplitGOPOutput{}, fmt.Errorf("split gop activity is nil")
		}
		return act.SplitGOP(ctx, input)
	}, activity.RegisterOptions{
		Name: biz.SplitGOPActivityName,
	})
	w.RegisterActivityWithOptions(func(ctx context.Context, input biz.EncodeChunkInput) (biz.EncodeChunkOutput, error) {
		stop := startActivityHeartbeat(ctx, "encode-chunk")
		defer stop()
		if act == nil {
			return biz.EncodeChunkOutput{}, fmt.Errorf("encode chunk activity is nil")
		}
		return act.EncodeChunk(ctx, input)
	}, activity.RegisterOptions{
		Name: biz.EncodeChunkActivityName,
	})
	w.RegisterActivityWithOptions(func(ctx context.Context, input biz.AssembleCMAFInput) error {
		stop := startActivityHeartbeat(ctx, "assemble-cmaf")
		defer stop()
		if act == nil {
			return fmt.Errorf("assemble cmaf activity is nil")
		}
		return act.AssembleCMAF(ctx, input)
	}, activity.RegisterOptions{
		Name: biz.AssembleCMAFActivityName,
	})
}

// Start launches the Temporal worker and blocks until the context is cancelled.
func (s *TemporalWorkerServer) Start(ctx context.Context) error {
	if s == nil || len(s.workers) == 0 {
		return fmt.Errorf("temporal worker: not initialized")
	}
	for _, w := range s.workers {
		if err := w.Start(); err != nil {
			return fmt.Errorf("temporal worker start: %w", err)
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	<-ctx.Done()
	return nil
}

// Stop gracefully stops the worker and closes the Temporal client.
func (s *TemporalWorkerServer) Stop(ctx context.Context) error {
	if s == nil || len(s.workers) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.stopOne.Do(func() {
		go func() {
			for _, w := range s.workers {
				w.Stop()
			}
			if s.client != nil {
				s.client.Close()
			}
			close(s.stopCh)
		}()
	})
	select {
	case <-s.stopCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
