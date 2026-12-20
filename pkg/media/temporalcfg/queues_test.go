package temporalcfg

import (
	"testing"
)

func TestVodTaskQueueConstants(t *testing.T) {
	if VodTranscodeTaskQueue != "vod-transcode" {
		t.Fatalf("VodTranscodeTaskQueue = %q", VodTranscodeTaskQueue)
	}
	if VodTranscodeHQTaskQueue != "vod-transcode-hq" {
		t.Fatalf("VodTranscodeHQTaskQueue = %q", VodTranscodeHQTaskQueue)
	}
	if VodTranscodeCPUTaskQueue != "vod-transcode-cpu" {
		t.Fatalf("VodTranscodeCPUTaskQueue = %q", VodTranscodeCPUTaskQueue)
	}
	if VodTranscodeGPUTaskQueue != "vod-transcode-gpu" {
		t.Fatalf("VodTranscodeGPUTaskQueue = %q", VodTranscodeGPUTaskQueue)
	}
	if DefaultTemporalNamespace != "default" {
		t.Fatalf("DefaultTemporalNamespace = %q", DefaultTemporalNamespace)
	}
}

func TestResolveTemporalNamespace(t *testing.T) {
	t.Run("default when unset", func(t *testing.T) {
		t.Setenv("TEMPORAL_NAMESPACE", "")
		if got := ResolveTemporalNamespace(); got != DefaultTemporalNamespace {
			t.Fatalf("ResolveTemporalNamespace() = %q, want %q", got, DefaultTemporalNamespace)
		}
	})

	t.Run("default when blank", func(t *testing.T) {
		t.Setenv("TEMPORAL_NAMESPACE", "   ")
		if got := ResolveTemporalNamespace(); got != DefaultTemporalNamespace {
			t.Fatalf("ResolveTemporalNamespace() = %q, want %q", got, DefaultTemporalNamespace)
		}
	})

	t.Run("custom namespace is trimmed", func(t *testing.T) {
		t.Setenv("TEMPORAL_NAMESPACE", "  vod-pipeline ")
		if got := ResolveTemporalNamespace(); got != "vod-pipeline" {
			t.Fatalf("ResolveTemporalNamespace() = %q, want vod-pipeline", got)
		}
	})
}

func TestValidVodTaskQueues(t *testing.T) {
	queues := ValidVodTaskQueues()
	want := []string{
		VodTranscodeTaskQueue,
		VodTranscodeHQTaskQueue,
		VodTranscodeCPUTaskQueue,
		VodTranscodeGPUTaskQueue,
	}
	if len(queues) != len(want) {
		t.Fatalf("ValidVodTaskQueues() length = %d, want %d", len(queues), len(want))
	}
	seen := make(map[string]bool, len(queues))
	for i, q := range queues {
		if q != want[i] {
			t.Fatalf("ValidVodTaskQueues()[%d] = %q, want %q", i, q, want[i])
		}
		if seen[q] {
			t.Fatalf("duplicate valid task queue %q", q)
		}
		seen[q] = true
	}
	// Callers must not be able to mutate package-level state through the slice.
	queues[0] = "mutated"
	if ValidVodTaskQueues()[0] != VodTranscodeTaskQueue {
		t.Fatal("ValidVodTaskQueues returned an aliasing slice")
	}
}
