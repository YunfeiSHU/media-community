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
	worker  worker.Worker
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
	w := worker.New(sdkClient, taskQueue, worker.Options{})
	w.RegisterWorkflowWithOptions(biz.VodTranscodeWorkflow, workflow.RegisterOptions{
		Name: biz.VodTranscodeWorkflowName,
	})
	act := NewVodTranscodeActivity()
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
					activity.RecordHeartbeat(ctx, "vod-transcode-running")
				}
			}
		}()
		activity.RecordHeartbeat(ctx, "vod-transcode-started")
		return act.Execute(ctx, input)
	}, activity.RegisterOptions{
		Name: biz.VodTranscodeActivityName,
	})
	return &TemporalWorkerServer{
		client: sdkClient,
		worker: w,
		taskQ:  taskQueue,
		stopCh: make(chan struct{}),
	}, nil
}

// Start launches the Temporal worker and blocks until the context is cancelled.
func (s *TemporalWorkerServer) Start(ctx context.Context) error {
	if s == nil || s.worker == nil {
		return fmt.Errorf("temporal worker: not initialized")
	}
	if err := s.worker.Start(); err != nil {
		return fmt.Errorf("temporal worker start: %w", err)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	<-ctx.Done()
	return nil
}

// Stop gracefully stops the worker and closes the Temporal client.
func (s *TemporalWorkerServer) Stop(ctx context.Context) error {
	if s == nil || s.worker == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.stopOne.Do(func() {
		go func() {
			s.worker.Stop()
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
