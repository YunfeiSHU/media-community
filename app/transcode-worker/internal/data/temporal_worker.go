package data

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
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
	sdkClient, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		return nil, fmt.Errorf("temporal worker: dial %s: %w", addr, err)
	}
	act := NewVodTranscodeActivity()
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
		registerHeartbeatActivity(w, act, biz.VodTranscodeActivityName, "vod-transcode", act.Execute)
		registerHeartbeatActivity(w, act, biz.VodHeatUpgradeActivityName, "vod-heat-upgrade", act.ExecuteHeatUpgrade)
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
		stopCh:  make(chan struct{}),
	}, nil
}

func registerHeartbeatActivity(
	w worker.Worker,
	act *VodTranscodeActivity,
	activityName, heartbeatLabel string,
	run func(ctx context.Context, input biz.VodTranscodeInput) error,
) {
	w.RegisterActivityWithOptions(func(ctx context.Context, input biz.VodTranscodeInput) error {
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
