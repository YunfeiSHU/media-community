package main

import (
	"context"
	"strings"
	"testing"

	"github.com/media-project/media-project/app/media-vod/internal/data"
	"github.com/media-project/media-project/pkg/moderation"
)

func clearVodFactoryEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"DATABASE_URL",
		"TEMPORAL_ADDR",
		"MINIO_ENDPOINT",
		"MINIO_REAL_PIPELINE",
		"MINIO_ACCESS_KEY",
		"MINIO_SECRET_KEY",
		"MINIO_INSECURE_DEV_DEFAULTS",
		"CLICKHOUSE_HTTP_URL",
	} {
		t.Setenv(key, "")
	}
}

func TestInitVodServerFromEnv_MemoryMode(t *testing.T) {
	clearVodFactoryEnv(t)
	app, cleanup, err := initVodServerFromEnv("127.0.0.1:0")
	if err != nil {
		t.Fatalf("in-memory mode should succeed without DATABASE_URL/TEMPORAL_ADDR: %v", err)
	}
	if app == nil {
		t.Fatalf("expected non-nil app in memory mode")
	}
	cleanup()
}

func TestInitVodServerFromEnv_HalfConfigFailsFast(t *testing.T) {
	clearVodFactoryEnv(t)
	t.Setenv("DATABASE_URL", "postgres://app:app_dev_password@127.0.0.1:5432/video_platform?sslmode=disable")
	_, cleanup, err := initVodServerFromEnv("127.0.0.1:0")
	if err == nil {
		t.Fatalf("expected half-config fail-fast error")
	}
	if cleanup != nil {
		cleanup()
	}
	for _, name := range []string{"DATABASE_URL", "TEMPORAL_ADDR"} {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("error must mention %s, got %v", name, err)
		}
	}
}

func TestInitVodServerFromEnv_ProductionMode(t *testing.T) {
	clearVodFactoryEnv(t)
	t.Setenv("DATABASE_URL", "postgres://app:app_dev_password@127.0.0.1:5432/video_platform?sslmode=disable")
	t.Setenv("TEMPORAL_ADDR", "127.0.0.1:7233")

	origPG := newPostgresVodRepo
	origTemporal := newTemporalWorkflowClient
	t.Cleanup(func() {
		newPostgresVodRepo = origPG
		newTemporalWorkflowClient = origTemporal
	})
	var pgCalled, temporalCalled bool
	newPostgresVodRepo = func(_ context.Context, _ string) (*data.PostgresVodRepo, error) {
		pgCalled = true
		return &data.PostgresVodRepo{}, nil
	}
	newTemporalWorkflowClient = func() (*data.TemporalWorkflowClient, error) {
		temporalCalled = true
		return &data.TemporalWorkflowClient{}, nil
	}

	app, cleanup, err := initVodServerFromEnv("127.0.0.1:0")
	if err != nil {
		t.Fatalf("full production config should assemble: %v", err)
	}
	if app == nil {
		t.Fatalf("expected non-nil app in production mode")
	}
	if !pgCalled || !temporalCalled {
		t.Fatalf("expected real repo and temporal constructors to be used: pg=%v temporal=%v", pgCalled, temporalCalled)
	}
	cleanup()
}

func TestInitVodServerFromEnv_MinioCredentialsFailFast(t *testing.T) {
	clearVodFactoryEnv(t)
	t.Setenv("MINIO_ENDPOINT", "http://minio:9000")
	_, cleanup, err := initVodServerFromEnv("127.0.0.1:0")
	if err == nil {
		t.Fatalf("expected fail-fast when MINIO_ENDPOINT is set without credentials")
	}
	if cleanup != nil {
		cleanup()
	}
	for _, name := range []string{"MINIO_ACCESS_KEY", "MINIO_SECRET_KEY"} {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("error must mention %s, got %v", name, err)
		}
	}

	t.Setenv("MINIO_INSECURE_DEV_DEFAULTS", "true")
	app, cleanup, err := initVodServerFromEnv("127.0.0.1:0")
	if err != nil {
		t.Fatalf("dev defaults flag should allow local memory assembly: %v", err)
	}
	if app == nil {
		t.Fatalf("expected non-nil app")
	}
	cleanup()
}

func TestInitVodServerFromEnv_MinioDisabledSkipsCredentialValidation(t *testing.T) {
	clearVodFactoryEnv(t)
	app, cleanup, err := initVodServerFromEnv("127.0.0.1:0")
	if err != nil {
		t.Fatalf("MINIO_ENDPOINT unset should not fail pure memory assembly: %v", err)
	}
	if app == nil {
		t.Fatalf("expected non-nil app")
	}
	cleanup()
}

func TestInitVodServerFromEnv_DefaultContentAuditorWired(t *testing.T) {
	clearVodFactoryEnv(t)
	orig := newContentAuditor
	t.Cleanup(func() { newContentAuditor = orig })
	calls := 0
	newContentAuditor = func() moderation.ContentAuditor {
		calls++
		return moderation.NewRuleContentAuditor(moderation.NewTrieFilter(nil))
	}

	app, cleanup, err := initVodServerFromEnv("127.0.0.1:0")
	if err != nil {
		t.Fatalf("memory mode assembly with auditor failed: %v", err)
	}
	if app == nil {
		t.Fatalf("expected non-nil app")
	}
	if calls != 1 {
		t.Fatalf("content auditor factory calls = %d, want 1", calls)
	}
	cleanup()
	if orig == nil || orig() == nil {
		t.Fatalf("default content auditor factory must return a non-nil RuleContentAuditor")
	}
}

func TestInitVodServerFromEnv_NilAuditorStillAssemblesForFailClosed(t *testing.T) {
	clearVodFactoryEnv(t)
	orig := newContentAuditor
	t.Cleanup(func() { newContentAuditor = orig })
	newContentAuditor = func() moderation.ContentAuditor { return nil }

	app, cleanup, err := initVodServerFromEnv("127.0.0.1:0")
	if err != nil {
		t.Fatalf("nil auditor should not break assembly (fail-closed is enforced at runtime): %v", err)
	}
	if app == nil {
		t.Fatalf("expected non-nil app")
	}
	cleanup()
}
