package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/app/bff-web/internal/server"
	"github.com/media-project/media-project/app/bff-web/internal/service"
)

func clearBffAuthEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"APP_ENV",
		"JWT_SECRET",
		"BFF_REQUIRE_AUTH",
		"BFF_ALLOW_OPTIONAL_AUTH",
	} {
		t.Setenv(key, "")
	}
}

func TestLoadBffAuthConfigFromEnv_NonLocalFailFast(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "production missing JWT_SECRET",
			env:  map[string]string{"APP_ENV": "production"},
		},
		{
			name: "production default weak secret",
			env: map[string]string{
				"APP_ENV":    "production",
				"JWT_SECRET": defaultDevJWTSecret,
			},
		},
		{
			name: "staging short secret ignores BFF_ALLOW_OPTIONAL_AUTH",
			env: map[string]string{
				"APP_ENV":                 "staging",
				"JWT_SECRET":              "too-short-secret",
				"BFF_ALLOW_OPTIONAL_AUTH": "true",
			},
		},
		{
			name: "explicit BFF_REQUIRE_AUTH rejects missing secret",
			env:  map[string]string{"BFF_REQUIRE_AUTH": "true"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearBffAuthEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := loadBffAuthConfigFromEnv()
			if err == nil {
				t.Fatalf("expected fail-fast error, got cfg=%+v", cfg)
			}
			if !strings.Contains(err.Error(), "JWT_SECRET") {
				t.Fatalf("error = %v, want mention of JWT_SECRET", err)
			}
		})
	}
}

func TestLoadBffAuthConfigFromEnv_NonLocalValidAndEnforcesHTTP401(t *testing.T) {
	clearBffAuthEnv(t)
	strongSecret := "prod_jwt_secret_must_be_at_least_32_characters_long"
	t.Setenv("APP_ENV", "production")
	t.Setenv("JWT_SECRET", strongSecret)
	t.Setenv("BFF_ALLOW_OPTIONAL_AUTH", "true")

	cfg, err := loadBffAuthConfigFromEnv()
	if err != nil {
		t.Fatalf("expected valid production auth config, got error: %v", err)
	}
	if cfg.JWTSecret != strongSecret || cfg.OptionalAuth {
		t.Fatalf("unexpected prod config: %+v (optionalAuth must be false)", cfg)
	}

	// Verify the HTTP server wired with OptionalAuth=false rejects unauthenticated writes with 401.
	svc := service.NewBffService(biz.NewBffUsecase(biz.DownstreamClients{}))
	httpSrv := server.NewHTTPServer("127.0.0.1:0", cfg.JWTSecret, cfg.OptionalAuth, svc)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/live/rooms", strings.NewReader(`{"title":"unauth"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-LinkMic-Guest-ID", "guest_forged")
	rec := httptest.NewRecorder()
	httpSrv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated POST /api/v1/live/rooms status = %d body=%s, want 401", rec.Code, rec.Body.String())
	}
	_ = httpSrv.Stop(context.Background())
}

func TestLoadBffAuthConfigFromEnv_LocalDefaultsOptional(t *testing.T) {
	clearBffAuthEnv(t)
	cfg, err := loadBffAuthConfigFromEnv()
	if err != nil {
		t.Fatalf("local default auth config failed: %v", err)
	}
	if cfg.JWTSecret != defaultDevJWTSecret || !cfg.OptionalAuth {
		t.Fatalf("unexpected local config: %+v", cfg)
	}
}
