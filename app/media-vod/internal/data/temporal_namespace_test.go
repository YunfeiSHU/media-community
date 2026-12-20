package data

import (
	"testing"
)

func TestBuildTemporalClientOptionsNamespace(t *testing.T) {
	t.Run("defaults to default namespace", func(t *testing.T) {
		t.Setenv("TEMPORAL_NAMESPACE", "")
		opts := buildTemporalClientOptions("temporal-frontend:7233")
		if opts.HostPort != "temporal-frontend:7233" {
			t.Fatalf("HostPort = %q, want temporal-frontend:7233", opts.HostPort)
		}
		if opts.Namespace != "default" {
			t.Fatalf("Namespace = %q, want default", opts.Namespace)
		}
	})

	t.Run("reads custom TEMPORAL_NAMESPACE", func(t *testing.T) {
		t.Setenv("TEMPORAL_NAMESPACE", " vod-pipeline ")
		opts := buildTemporalClientOptions("temporal-frontend:7233")
		if opts.Namespace != "vod-pipeline" {
			t.Fatalf("Namespace = %q, want vod-pipeline", opts.Namespace)
		}
	})
}

func TestNewTemporalWorkflowClientConsumesTemporalNamespace(t *testing.T) {
	t.Run("default fallback client records default namespace", func(t *testing.T) {
		t.Setenv("TEMPORAL_ADDR", "")
		t.Setenv("TEMPORAL_NAMESPACE", "")
		c, err := NewTemporalWorkflowClient()
		if err != nil {
			t.Fatalf("NewTemporalWorkflowClient failed: %v", err)
		}
		if c.namespace != "default" {
			t.Fatalf("client namespace = %q, want default", c.namespace)
		}
		if c.sdk != nil || c.fallback == nil {
			t.Fatalf("expected local fallback client, sdk=%v fallback=%v", c.sdk, c.fallback)
		}
	})

	t.Run("custom TEMPORAL_NAMESPACE is consumed", func(t *testing.T) {
		t.Setenv("TEMPORAL_ADDR", "")
		t.Setenv("TEMPORAL_NAMESPACE", "vod-pipeline")
		c, err := NewTemporalWorkflowClient()
		if err != nil {
			t.Fatalf("NewTemporalWorkflowClient failed: %v", err)
		}
		if c.namespace != "vod-pipeline" {
			t.Fatalf("client namespace = %q, want vod-pipeline", c.namespace)
		}
	})
}
