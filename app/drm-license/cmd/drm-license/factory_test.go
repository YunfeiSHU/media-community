package main

import (
	"strings"
	"testing"
)

func clearDrmFactoryEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"APP_ENV",
		"DRM_KMS_MODE",
		"DRM_KMS_PROXY_URL",
		"DRM_CLEARKEY_ENABLED",
		"REDIS_ADDR",
	} {
		t.Setenv(key, "")
	}
}

func TestValidateDrmConfigFromEnv(t *testing.T) {
	t.Run("local default succeeds", func(t *testing.T) {
		clearDrmFactoryEnv(t)
		if err := validateDrmConfigFromEnv(); err != nil {
			t.Fatalf("local default failed: %v", err)
		}
	})

	t.Run("production without KMS fails fast", func(t *testing.T) {
		clearDrmFactoryEnv(t)
		t.Setenv("APP_ENV", "production")
		err := validateDrmConfigFromEnv()
		if err == nil || !strings.Contains(err.Error(), "DRM_KMS_PROXY_URL") {
			t.Fatalf("err = %v, want DRM_KMS_PROXY_URL fail-fast", err)
		}
	})

	t.Run("production rejects explicit local mode", func(t *testing.T) {
		clearDrmFactoryEnv(t)
		t.Setenv("APP_ENV", "production")
		t.Setenv("DRM_KMS_MODE", "local")
		err := validateDrmConfigFromEnv()
		if err == nil || !strings.Contains(err.Error(), "DRM_KMS_MODE=local") {
			t.Fatalf("err = %v, want local mode rejection in production", err)
		}
	})

	t.Run("production with real KMS proxy URL but no REDIS_ADDR fails fast", func(t *testing.T) {
		clearDrmFactoryEnv(t)
		t.Setenv("APP_ENV", "production")
		t.Setenv("DRM_KMS_MODE", "real")
		t.Setenv("DRM_KMS_PROXY_URL", "https://kms.example.com/license")
		err := validateDrmConfigFromEnv()
		if err == nil || !strings.Contains(err.Error(), "REDIS_ADDR") {
			t.Fatalf("err = %v, want REDIS_ADDR fail-fast in production", err)
		}
	})

	t.Run("production with real KMS proxy URL and REDIS_ADDR succeeds", func(t *testing.T) {
		clearDrmFactoryEnv(t)
		t.Setenv("APP_ENV", "production")
		t.Setenv("DRM_KMS_MODE", "real")
		t.Setenv("DRM_KMS_PROXY_URL", "https://kms.example.com/license")
		t.Setenv("REDIS_ADDR", "redis:6379")
		if err := validateDrmConfigFromEnv(); err != nil {
			t.Fatalf("valid production KMS+Redis config failed: %v", err)
		}
	})

	t.Run("invalid proxy URL rejected", func(t *testing.T) {
		clearDrmFactoryEnv(t)
		t.Setenv("DRM_KMS_MODE", "real")
		t.Setenv("DRM_KMS_PROXY_URL", "not-a-url")
		if err := validateDrmConfigFromEnv(); err == nil {
			t.Fatalf("expected invalid proxy URL error")
		}
	})

	t.Run("unknown mode rejected", func(t *testing.T) {
		clearDrmFactoryEnv(t)
		t.Setenv("DRM_KMS_MODE", "mock")
		if err := validateDrmConfigFromEnv(); err == nil {
			t.Fatalf("expected invalid mode error")
		}
	})
}
