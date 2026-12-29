package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/app/live-ctrl/internal/server"
	"github.com/media-project/media-project/app/live-ctrl/internal/service"
	"github.com/media-project/media-project/pkg/media/livekit"
	"github.com/media-project/media-project/pkg/moderation"
)

const (
	defaultLivePushDomain  = "rtmp://localhost:1935"
	defaultSRSAPIURL       = "http://localhost:1985"
	defaultSRSHTTPURL      = "http://localhost:8080"
	minLiveKitAPISecretLen = 32
)

// initLiveServersFromEnv uses PostgreSQL/Redis-backed live persistence when
// DATABASE_URL is set, otherwise preserves the in-memory wire assembly.
func initLiveServersFromEnv(cfg server.ServerConfig) (*server.Servers, func(), error) {
	webhookAuth, err := loadWebhookAuthFromEnv()
	if err != nil {
		return nil, func() {}, err
	}
	cfg.WebhookAuth = webhookAuth

	var (
		repo        biz.LiveRepo
		cleanupRepo = func() {}
	)
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" && isNonLocalEnvironment() {
		return nil, func() {}, fmt.Errorf("live: DATABASE_URL required in non-local mode")
	}
	if dsn != "" {
		pgRepo, err := data.NewPostgresLiveRepoWithDSN(context.Background(), dsn, strings.TrimSpace(os.Getenv("REDIS_ADDR")))
		if err != nil {
			return nil, func() {}, err
		}
		repo = pgRepo
		cleanupRepo = pgRepo.Close
	} else {
		repo = data.NewMemoryLiveRepo()
	}

	vodTrigger := data.NewVodRPCTrigger()
	abrManager := data.NewLiveABRManagerFromEnv()
	uc := newLiveUsecaseFromDeps(
		repo,
		vodTrigger,
		data.NewSRSStreamController(),
		data.NewLiveKitRTCController(),
		data.NewCentrifugoSystemNotifier(),
		abrManager,
	)
	svc := service.NewLiveService(uc)
	srvs := server.NewServers(cfg, svc)
	srvs.ABRReaper = server.NewLiveABRReaper(abrManager)
	srvs.Reconciler = server.NewRoomStateReconciler(uc, data.NewSRSStreamProber(srsAPIURLFromEnv()))
	if liveModerationEnabledFromEnv() {
		var auditStore server.ModerationAuditStore = &server.MemoryModerationAuditStore{}
		if recorder, ok := repo.(moderationEventRecorder); ok {
			auditStore = &pgModerationAuditAdapter{recorder: recorder}
		}
		srvs.ModerationScanner = server.NewLiveModerationScanner(
			uc,
			server.NewFFmpegFrameSampler(srsHTTPURLFromEnv()),
			moderation.NewContentAuditorFromEnv(),
			auditStore,
		)
	}
	return srvs, func() {
		_ = abrManager.Close()
		vodTrigger.Close()
		cleanupRepo()
	}, nil
}

func newLiveUsecaseFromDeps(
	repo biz.LiveRepo,
	vodTrigger biz.VodTrigger,
	streamCtrl biz.StreamController,
	rtc livekit.RTCController,
	notifier biz.SystemNotifier,
	abrManager *biz.LiveABRManager,
) *biz.LiveUsecase {
	uc := biz.NewLiveUsecaseWithNotifier(repo, vodTrigger, streamCtrl, rtc, notifier)
	if abrManager != nil {
		uc = uc.WithABRController(abrManager)
	}
	uc = uc.WithPushDomain(livePushDomainFromEnv())
	if egressDomain := strings.TrimSpace(os.Getenv("SRS_EGRESS_RTMP_URL")); egressDomain != "" {
		uc = uc.WithEgressPushDomain(egressDomain)
	}
	if egressToken := strings.TrimSpace(os.Getenv("LIVE_EGRESS_TOKEN")); egressToken != "" {
		uc = uc.WithEgressToken(egressToken)
	}
	return uc
}

func srsAPIURLFromEnv() string {
	if raw := strings.TrimSpace(os.Getenv("SRS_API_URL")); raw != "" {
		return raw
	}
	return defaultSRSAPIURL
}

func srsHTTPURLFromEnv() string {
	if raw := strings.TrimSpace(os.Getenv("SRS_HTTP_URL")); raw != "" {
		return raw
	}
	return defaultSRSHTTPURL
}

func liveModerationEnabledFromEnv() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("LIVE_MODERATION_ENABLED")))
	if raw == "0" || raw == "false" || raw == "off" {
		return false
	}
	return true
}

type moderationEventRecorder interface {
	RecordModerationEvent(ctx context.Context, targetType, targetID, userUID, action, reason string) error
}

type pgModerationAuditAdapter struct {
	recorder moderationEventRecorder
}

func (a *pgModerationAuditAdapter) RecordLiveModerationAudit(ctx context.Context, record server.LiveModerationAuditRecord) error {
	if a == nil || a.recorder == nil {
		return nil
	}
	return a.recorder.RecordModerationEvent(ctx, "live_room", record.RoomID, record.AnchorUID, record.Action, record.Reason)
}

func livePushDomainFromEnv() string {
	for _, key := range []string{"SRS_RTMP_URL", "LIVE_PUSH_DOMAIN"} {
		if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
			return raw
		}
	}
	return defaultLivePushDomain
}

func isNonLocalEnvironment() bool {
	if strings.TrimSpace(os.Getenv("DATABASE_URL")) != "" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) {
	case "production", "prod", "staging":
		return true
	default:
		return false
	}
}

func insecureWebhooksExplicitlyEnabled() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("LIVE_WEBHOOK_INSECURE")))
	if raw == "1" || raw == "true" {
		return true
	}
	parsed, err := strconv.ParseBool(raw)
	return err == nil && parsed
}

func linkMicDisabledFromEnv() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("LIVE_LINKMIC_DISABLED")))
	if raw == "1" || raw == "true" {
		return true
	}
	parsed, err := strconv.ParseBool(raw)
	return err == nil && parsed
}

func loadWebhookAuthFromEnv() (server.WebhookAuthConfig, error) {
	cfg := server.WebhookAuthConfig{
		SRSHookSecret:    strings.TrimSpace(os.Getenv("SRS_HOOK_SECRET")),
		LiveKitAPIKey:    strings.TrimSpace(os.Getenv("LIVEKIT_API_KEY")),
		LiveKitAPISecret: strings.TrimSpace(os.Getenv("LIVEKIT_API_SECRET")),
	}
	insecure := insecureWebhooksExplicitlyEnabled()
	if isNonLocalEnvironment() {
		if insecure {
			log.Printf("live-ctrl: LIVE_WEBHOOK_INSECURE is ignored in non-local mode")
		}
		if cfg.SRSHookSecret == "" {
			return cfg, fmt.Errorf("live-ctrl: SRS_HOOK_SECRET is required in non-local mode (DATABASE_URL set or APP_ENV=production/prod/staging); LIVE_WEBHOOK_INSECURE bypass is not allowed")
		}
		if !linkMicDisabledFromEnv() {
			if cfg.LiveKitAPIKey == "" || len(cfg.LiveKitAPISecret) < minLiveKitAPISecretLen {
				return cfg, fmt.Errorf("live-ctrl: LIVEKIT_API_KEY and LIVEKIT_API_SECRET (>= %d chars) are required in non-local mode unless LIVE_LINKMIC_DISABLED=true", minLiveKitAPISecretLen)
			}
		}
		cfg.AllowInsecureWebhooks = false
		return cfg, nil
	}
	if cfg.SRSHookSecret == "" && !insecure {
		return cfg, fmt.Errorf("live-ctrl: SRS_HOOK_SECRET is missing; set SRS_HOOK_SECRET or explicitly set LIVE_WEBHOOK_INSECURE=true for local development")
	}
	cfg.AllowInsecureWebhooks = insecure
	if cfg.SRSHookSecret == "" && insecure {
		log.Printf("live-ctrl WARNING: SRS_HOOK_SECRET is empty in local mode; allowing unauthenticated webhooks because LIVE_WEBHOOK_INSECURE=true")
	}
	return cfg, nil
}
