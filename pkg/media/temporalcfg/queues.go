// Package temporalcfg centralizes Temporal task queue and namespace settings
// shared by media-vod, transcode-worker and deployment manifest tests.
package temporalcfg

import (
	"os"
	"strings"
)

const (
	// VodTranscodeTaskQueue is the shared default task queue between media-vod
	// and transcode-worker.
	VodTranscodeTaskQueue = "vod-transcode"
	// VodTranscodeHQTaskQueue is the low-priority task queue for stage-2 HQ
	// transcoding and heat upgrades.
	VodTranscodeHQTaskQueue = "vod-transcode-hq"
	// VodTranscodeCPUTaskQueue is the task queue for CPU transcode workers.
	VodTranscodeCPUTaskQueue = "vod-transcode-cpu"
	// VodTranscodeGPUTaskQueue is the task queue for NVENC GPU transcode workers.
	VodTranscodeGPUTaskQueue = "vod-transcode-gpu"
	// DefaultTemporalNamespace is used when TEMPORAL_NAMESPACE is unset or empty.
	DefaultTemporalNamespace = "default"
)

// ResolveTemporalNamespace returns the Temporal namespace configured through
// TEMPORAL_NAMESPACE, falling back to DefaultTemporalNamespace when unset or
// blank.
func ResolveTemporalNamespace() string {
	if ns := strings.TrimSpace(os.Getenv("TEMPORAL_NAMESPACE")); ns != "" {
		return ns
	}
	return DefaultTemporalNamespace
}

// ValidVodTaskQueues returns all Temporal task queues recognized by the VOD
// transcode pipeline. The returned slice is a fresh copy so callers may not
// mutate package state.
func ValidVodTaskQueues() []string {
	return []string{
		VodTranscodeTaskQueue,
		VodTranscodeHQTaskQueue,
		VodTranscodeCPUTaskQueue,
		VodTranscodeGPUTaskQueue,
	}
}
