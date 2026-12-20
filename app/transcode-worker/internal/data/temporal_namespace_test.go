package data

import (
	"testing"
)

func TestBuildTemporalWorkerClientOptionsNamespace(t *testing.T) {
	t.Run("defaults to default namespace", func(t *testing.T) {
		t.Setenv("TEMPORAL_NAMESPACE", "")
		opts := buildTemporalWorkerClientOptions("temporal-frontend:7233")
		if opts.HostPort != "temporal-frontend:7233" {
			t.Fatalf("HostPort = %q, want temporal-frontend:7233", opts.HostPort)
		}
		if opts.Namespace != "default" {
			t.Fatalf("Namespace = %q, want default", opts.Namespace)
		}
	})

	t.Run("reads custom TEMPORAL_NAMESPACE", func(t *testing.T) {
		t.Setenv("TEMPORAL_NAMESPACE", "vod-pipeline")
		opts := buildTemporalWorkerClientOptions("temporal-frontend:7233")
		if opts.Namespace != "vod-pipeline" {
			t.Fatalf("Namespace = %q, want vod-pipeline", opts.Namespace)
		}
	})

	t.Run("blank TEMPORAL_NAMESPACE falls back to default", func(t *testing.T) {
		t.Setenv("TEMPORAL_NAMESPACE", "   ")
		opts := buildTemporalWorkerClientOptions("temporal-frontend:7233")
		if opts.Namespace != "default" {
			t.Fatalf("Namespace = %q, want default", opts.Namespace)
		}
	})
}
