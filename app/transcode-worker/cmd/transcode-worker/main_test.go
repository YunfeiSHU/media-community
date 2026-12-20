package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"github.com/media-project/media-project/app/transcode-worker/internal/data"
)

func TestValidateTranscodeWorkerConfig_RequiresTemporalAddr(t *testing.T) {
	for _, addr := range []string{"", "   "} {
		err := validateTranscodeWorkerConfig(addr)
		if err == nil {
			t.Fatalf("validateTranscodeWorkerConfig(%q) expected error", addr)
		}
		message := err.Error()
		for _, needle := range []string{"TEMPORAL_ADDR", "TEMPORAL_TASK_QUEUE", "Temporal"} {
			if !strings.Contains(message, needle) {
				t.Fatalf("config error %q missing guidance %q", message, needle)
			}
		}
	}
	if err := validateTranscodeWorkerConfig("127.0.0.1:7233"); err != nil {
		t.Fatalf("valid TEMPORAL_ADDR rejected: %v", err)
	}
}

func TestBuildWorkerServers_NoTemporalAddrFailsFast(t *testing.T) {
	called := false
	original := newTemporalWorkerServer
	newTemporalWorkerServer = func(string, string) (*data.TemporalWorkerServer, error) {
		called = true
		return nil, errors.New("must not be called")
	}
	t.Cleanup(func() { newTemporalWorkerServer = original })

	servers, err := buildWorkerServers(data.VODPipelineConfig{}, " ", "")
	if err == nil {
		t.Fatalf("expected error without TEMPORAL_ADDR")
	}
	if servers != nil {
		t.Fatalf("servers should be nil on config failure: %v", servers)
	}
	if called {
		t.Fatalf("temporal factory must not be called when config is invalid")
	}
}

func TestBuildWorkerServers_NormalConfigWiresTemporalAndReaper(t *testing.T) {
	var gotAddr, gotQueue string
	original := newTemporalWorkerServer
	newTemporalWorkerServer = func(addr, taskQueue string) (*data.TemporalWorkerServer, error) {
		gotAddr = addr
		gotQueue = taskQueue
		return &data.TemporalWorkerServer{}, nil
	}
	t.Cleanup(func() { newTemporalWorkerServer = original })

	servers, err := buildWorkerServers(data.VODPipelineConfig{}, " 127.0.0.1:7233 ", " ")
	if err != nil {
		t.Fatalf("buildWorkerServers failed: %v", err)
	}
	if len(servers) != 2 {
		t.Fatalf("server count = %d, want reaper + temporal worker", len(servers))
	}
	if gotAddr != "127.0.0.1:7233" {
		t.Fatalf("temporal addr = %q", gotAddr)
	}
	if gotQueue != biz.VodTranscodeTaskQueue {
		t.Fatalf("temporal task queue = %q, want default %q", gotQueue, biz.VodTranscodeTaskQueue)
	}

	servers, err = buildWorkerServers(data.VODPipelineConfig{}, "127.0.0.1:7233", "custom-queue")
	if err != nil || len(servers) != 2 || gotQueue != "custom-queue" {
		t.Fatalf("custom queue wiring mismatch: servers=%d queue=%q err=%v", len(servers), gotQueue, err)
	}
}

func TestBuildWorkerServers_PropagatesTemporalInitError(t *testing.T) {
	original := newTemporalWorkerServer
	newTemporalWorkerServer = func(string, string) (*data.TemporalWorkerServer, error) {
		return nil, errors.New("dial failed")
	}
	t.Cleanup(func() { newTemporalWorkerServer = original })

	servers, err := buildWorkerServers(data.VODPipelineConfig{}, "127.0.0.1:7233", "")
	if err == nil || !strings.Contains(err.Error(), "dial failed") {
		t.Fatalf("expected wrapped temporal init error, got %v", err)
	}
	if servers != nil {
		t.Fatalf("servers should be nil on temporal init failure")
	}
}
