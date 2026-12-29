package main

import (
	"context"
	"strings"
	"testing"

	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/app/live-ctrl/internal/server"
)

func clearLiveFactoryEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"DATABASE_URL",
		"REDIS_ADDR",
		"APP_ENV",
		"SRS_HOOK_SECRET",
		"LIVEKIT_API_KEY",
		"LIVEKIT_API_SECRET",
		"LIVE_WEBHOOK_INSECURE",
		"LIVE_LINKMIC_DISABLED",
		"SRS_RTMP_URL",
		"LIVE_PUSH_DOMAIN",
		"VOD_GRPC_ADDR",
	} {
		t.Setenv(key, "")
	}
}

func TestInitLiveServersFromEnv_NonLocalRequiresSRSHookSecret(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{
			name: "production ignores LIVE_WEBHOOK_INSECURE",
			env: map[string]string{
				"APP_ENV":               "production",
				"LIVE_WEBHOOK_INSECURE": "true",
			},
			wantErr: "SRS_HOOK_SECRET",
		},
		{
			name: "staging fails closed",
			env: map[string]string{
				"APP_ENV":               "staging",
				"LIVE_WEBHOOK_INSECURE": "1",
			},
			wantErr: "SRS_HOOK_SECRET",
		},
		{
			name: "database url marks non-local before dialing",
			env: map[string]string{
				"DATABASE_URL":          "postgres://app:app@127.0.0.1:1/video_platform?sslmode=disable",
				"LIVE_WEBHOOK_INSECURE": "true",
			},
			wantErr: "SRS_HOOK_SECRET",
		},
		{
			name: "production requires strong LIVEKIT_API_SECRET when linkmic enabled",
			env: map[string]string{
				"APP_ENV":            "production",
				"SRS_HOOK_SECRET":    "prod-srs-hook-secret",
				"LIVEKIT_API_KEY":    "prod-lk-key",
				"LIVEKIT_API_SECRET": "too-short",
			},
			wantErr: "LIVEKIT_API_SECRET",
		},
		{
			name: "production allows missing LiveKit secret only when LIVE_LINKMIC_DISABLED=true",
			env: map[string]string{
				"APP_ENV":               "production",
				"SRS_HOOK_SECRET":       "prod-srs-hook-secret",
				"LIVE_LINKMIC_DISABLED": "true",
			},
			wantErr: "DATABASE_URL",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearLiveFactoryEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			srvs, cleanup, err := initLiveServersFromEnv(server.ServerConfig{})
			if err == nil {
				if cleanup != nil {
					cleanup()
				}
				t.Fatalf("expected startup failure, got servers=%v", srvs)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want mention of %s", err, tc.wantErr)
			}
		})
	}
}

func TestInitLiveServersFromEnv_LocalModeRequiresExplicitInsecureOrSecret(t *testing.T) {
	clearLiveFactoryEnv(t)
	t.Setenv("APP_ENV", "development")
	srvs, cleanup, err := initLiveServersFromEnv(server.ServerConfig{})
	if err == nil {
		if cleanup != nil {
			cleanup()
		}
		t.Fatalf("expected local startup failure without secret/insecure flag, got servers=%v", srvs)
	}
	if !strings.Contains(err.Error(), "SRS_HOOK_SECRET") || !strings.Contains(err.Error(), "LIVE_WEBHOOK_INSECURE") {
		t.Fatalf("error = %v, want guidance mentioning SRS_HOOK_SECRET and LIVE_WEBHOOK_INSECURE", err)
	}
}

func TestInitLiveServersFromEnv_LocalExplicitInsecureStarts(t *testing.T) {
	for _, flag := range []string{"true", "1"} {
		t.Run("LIVE_WEBHOOK_INSECURE="+flag, func(t *testing.T) {
			clearLiveFactoryEnv(t)
			t.Setenv("LIVE_WEBHOOK_INSECURE", flag)
			srvs, cleanup, err := initLiveServersFromEnv(server.ServerConfig{})
			if err != nil {
				t.Fatalf("local insecure startup failed: %v", err)
			}
			defer cleanup()
			if len(srvs.AllServers()) != 5 {
				t.Fatalf("registered servers = %d, want 5 (grpc, webhook, ABR reaper, reconciler, moderation scanner)", len(srvs.AllServers()))
			}
			if srvs.ABRReaper == nil || srvs.Reconciler == nil || srvs.ModerationScanner == nil {
				t.Fatalf("factory must mount ABRReaper, Reconciler, and ModerationScanner: %+v", srvs)
			}
		})
	}
}

func TestInitLiveServersFromEnv_LocalWithSecretStartsWithoutInsecure(t *testing.T) {
	clearLiveFactoryEnv(t)
	t.Setenv("SRS_HOOK_SECRET", "local-hook-secret")
	t.Setenv("LIVEKIT_API_KEY", "devkey")
	t.Setenv("LIVEKIT_API_SECRET", "devsecret")
	srvs, cleanup, err := initLiveServersFromEnv(server.ServerConfig{})
	if err != nil {
		t.Fatalf("local startup with secret failed: %v", err)
	}
	defer cleanup()
	if len(srvs.AllServers()) != 5 {
		t.Fatalf("registered servers = %d, want 5", len(srvs.AllServers()))
	}
}

func TestSRSRTMPURLConfiguresPushDomain(t *testing.T) {
	ctx := context.Background()
	createURL := func(t *testing.T) string {
		t.Helper()
		repo := data.NewMemoryLiveRepo()
		uc := newLiveUsecaseFromDeps(repo, nil, nil, nil, nil, nil)
		created, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
			AnchorUid: "anchor-push", Title: "factory push domain", MaxMicSlots: 2,
		})
		if err != nil {
			t.Fatalf("CreateRoom failed: %v", err)
		}
		return created.GetPushUrl()
	}

	clearLiveFactoryEnv(t)
	t.Setenv("SRS_RTMP_URL", "rtmp://push.example.com:1935/")
	t.Setenv("LIVE_PUSH_DOMAIN", "rtmp://fallback.example.com:1935")
	pushURL := createURL(t)
	if !strings.HasPrefix(pushURL, "rtmp://push.example.com:1935/live/") {
		t.Fatalf("SRS_RTMP_URL not applied (or trailing slash not trimmed): %q", pushURL)
	}

	t.Setenv("SRS_RTMP_URL", "")
	t.Setenv("LIVE_PUSH_DOMAIN", "rtmp://livepush.example.com:1935")
	pushURL = createURL(t)
	if !strings.HasPrefix(pushURL, "rtmp://livepush.example.com:1935/live/") {
		t.Fatalf("LIVE_PUSH_DOMAIN fallback not applied: %q", pushURL)
	}

	t.Setenv("LIVE_PUSH_DOMAIN", "")
	pushURL = createURL(t)
	if !strings.HasPrefix(pushURL, "rtmp://localhost:1935/live/") {
		t.Fatalf("default push domain not applied: %q", pushURL)
	}
}
