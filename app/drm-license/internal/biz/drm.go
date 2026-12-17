package biz

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	drmv1 "github.com/media-project/media-project/api/drm/v1"
	"github.com/media-project/media-project/pkg/middleware"
)

const (
	// DefaultPlayTokenTTL is the short one-time PlayToken lifetime.
	DefaultPlayTokenTTL = 60 * time.Second

	defaultWatermarkOpacity         = 0.2
	defaultWatermarkFontSizePx      = 24
	defaultWatermarkDriftIntervalMs = 5000
)

// PlayTokenStore persists and atomically burns one-time PlayTokens.
type PlayTokenStore interface {
	SaveOneTimeToken(ctx context.Context, token string, ttl time.Duration) error
	// ConsumeOneTimeToken must return true for the first valid unexpired
	// consumption only, and false for missing, expired, or already-consumed tokens.
	ConsumeOneTimeToken(ctx context.Context, token string) (bool, error)
}

// KMSClient abstracts Multi-DRM license issuance and content key lookup.
type KMSClient interface {
	RequestLicense(ctx context.Context, scheme drmv1.DrmScheme, videoID string, challenge []byte) (license []byte, keyID string, err error)
	GetContentKey(ctx context.Context, videoID string) (keyIDHex string, contentKeyHex string, err error)
}

// DrmUsecase implements one-time PlayToken issuance and license acquisition.
type DrmUsecase struct {
	tokens   PlayTokenStore
	kms      KMSClient
	logger   *slog.Logger
	nowFn    func() time.Time
	tokenTTL time.Duration
}

// NewDrmUsecase constructs a DrmUsecase with a 60-second one-time token TTL.
func NewDrmUsecase(tokens PlayTokenStore, kms KMSClient) *DrmUsecase {
	return &DrmUsecase{
		tokens:   tokens,
		kms:      kms,
		logger:   slog.Default(),
		nowFn:    time.Now,
		tokenTTL: DefaultPlayTokenTTL,
	}
}

// WithLogger overrides the structured audit logger.
func (uc *DrmUsecase) WithLogger(logger *slog.Logger) *DrmUsecase {
	if logger != nil {
		uc.logger = logger
	}
	return uc
}

// WithClock overrides the clock used for token expiry calculations.
func (uc *DrmUsecase) WithClock(nowFn func() time.Time) *DrmUsecase {
	if nowFn != nil {
		uc.nowFn = nowFn
	}
	return uc
}

// IssuePlayToken validates playback eligibility and issues a short-lived one-time token.
func (uc *DrmUsecase) IssuePlayToken(ctx context.Context, req *drmv1.IssuePlayTokenRequest) (*drmv1.IssuePlayTokenResponse, error) {
	if req == nil || req.GetVideoId() == "" || req.GetUserUid() == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id and user_uid are required")
	}

	maskedUID := middleware.MaskValue(req.GetUserUid())
	if requiresVIP(req.GetVideoId()) && !req.GetIsVip() {
		uc.audit("drm.issue_play_token", map[string]string{
			"video_id":  req.GetVideoId(),
			"user_uid":  maskedUID,
			"device_id": req.GetDeviceId(),
			"result":    "denied",
			"reason":    "vip_required",
		})
		return nil, commonv1.ErrorErrorReasonForbidden("vip subscription required for this content")
	}

	token, err := generatePlayToken()
	if err != nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("failed to generate play token")
	}
	ttl := uc.tokenTTL
	if ttl <= 0 {
		ttl = DefaultPlayTokenTTL
	}
	nowFn := uc.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	if err := uc.tokens.SaveOneTimeToken(ctx, token, ttl); err != nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("failed to persist play token")
	}

	watermark := buildWatermarkConfig(req.GetUserUid(), req.GetVideoId(), req.GetDeviceId())
	expiresAt := now.Add(ttl)
	uc.audit("drm.issue_play_token", map[string]string{
		"video_id":        req.GetVideoId(),
		"user_uid":        maskedUID,
		"device_id":       req.GetDeviceId(),
		"play_token":      token,
		"result":          "issued",
		"expires_at_unix": strconv.FormatInt(expiresAt.Unix(), 10),
	})

	return &drmv1.IssuePlayTokenResponse{
		PlayToken:     token,
		ExpiresAtUnix: expiresAt.Unix(),
		Watermark:     watermark,
	}, nil
}

// AcquireLicense atomically consumes the PlayToken and proxies the license request to KMS.
func (uc *DrmUsecase) AcquireLicense(ctx context.Context, req *drmv1.AcquireLicenseRequest) (*drmv1.AcquireLicenseResponse, error) {
	if req == nil || req.GetScheme() == drmv1.DrmScheme_DRM_SCHEME_UNSPECIFIED || req.GetVideoId() == "" || req.GetPlayToken() == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("scheme, video_id and play_token are required")
	}

	fields := map[string]string{
		"video_id":   req.GetVideoId(),
		"scheme":     req.GetScheme().String(),
		"play_token": req.GetPlayToken(),
	}
	consumed, err := uc.tokens.ConsumeOneTimeToken(ctx, req.GetPlayToken())
	if err != nil || !consumed {
		fields["result"] = "denied"
		fields["reason"] = "invalid_or_replayed_play_token"
		uc.audit("drm.acquire_license", fields)
		return nil, commonv1.ErrorErrorReasonDrmForbidden("invalid, expired, or already consumed play token")
	}

	license, keyID, err := uc.kms.RequestLicense(ctx, req.GetScheme(), req.GetVideoId(), req.GetChallenge())
	if err != nil || len(license) == 0 {
		fields["result"] = "denied"
		fields["reason"] = "kms_request_failed"
		uc.audit("drm.acquire_license", fields)
		return nil, commonv1.ErrorErrorReasonUnspecified("license acquisition failed")
	}

	fields["result"] = "issued"
	fields["key_id"] = keyID
	fields["license_bytes"] = strconv.Itoa(len(license))
	uc.audit("drm.acquire_license", fields)

	return &drmv1.AcquireLicenseResponse{
		License: license,
		KeyId:   keyID,
	}, nil
}

func (uc *DrmUsecase) audit(event string, fields map[string]string) {
	sanitized := middleware.SanitizeAuditFields(fields)
	attrs := make([]any, 0, len(sanitized)*2)
	for k, v := range sanitized {
		attrs = append(attrs, k, v)
	}
	logger := uc.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info(event, attrs...)
}

// requiresVIP treats content IDs carrying a VIP marker as VIP-only content.
func requiresVIP(videoID string) bool {
	return strings.Contains(strings.ToLower(videoID), "vip")
}

func buildWatermarkConfig(userUID, videoID, deviceID string) *drmv1.WatermarkConfig {
	maskedUID := middleware.MaskValue(userUID)
	return &drmv1.WatermarkConfig{
		DisplayText:              fmt.Sprintf("%s {timestamp}", maskedUID),
		Opacity:                  defaultWatermarkOpacity,
		FontSizePx:               defaultWatermarkFontSizePx,
		DriftIntervalMs:          defaultWatermarkDriftIntervalMs,
		ForensicallyEmbeddedSeed: forensicSeed(userUID, videoID, deviceID),
	}
}

func forensicSeed(userUID, videoID, deviceID string) string {
	h := sha256.New()
	_, _ = h.Write([]byte("drm-forensic:"))
	_, _ = h.Write([]byte(userUID))
	_, _ = h.Write([]byte(":"))
	_, _ = h.Write([]byte(videoID))
	_, _ = h.Write([]byte(":"))
	_, _ = h.Write([]byte(deviceID))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func generatePlayToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "pt_" + hex.EncodeToString(b), nil
}
