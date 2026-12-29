package biz

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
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
	clearKeyEnabledEnv              = "DRM_CLEARKEY_ENABLED"
)

// PlayTokenStore persists and atomically burns one-time PlayTokens.
type PlayTokenStore interface {
	SaveOneTimeToken(ctx context.Context, token string, ttl time.Duration) error
	// ConsumeOneTimeToken must return true for the first valid unexpired
	// consumption only, and false for missing, expired, or already-consumed tokens.
	ConsumeOneTimeToken(ctx context.Context, token string) (bool, error)
}

// BoundPlayTokenStore is an optional PlayTokenStore extension that binds each
// one-time token to the video_id it was issued for.
type BoundPlayTokenStore interface {
	SaveBoundPlayToken(ctx context.Context, token, videoID string, ttl time.Duration) error
	ConsumeBoundPlayToken(ctx context.Context, token, videoID string) (bool, error)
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
	// clearKeyEnabled controls the local W3C EME ClearKey license endpoint.
	clearKeyEnabled bool
}

// NewDrmUsecase constructs a DrmUsecase with a 60-second one-time token TTL.
func NewDrmUsecase(tokens PlayTokenStore, kms KMSClient) *DrmUsecase {
	return &DrmUsecase{
		tokens:          tokens,
		kms:             kms,
		logger:          slog.Default(),
		nowFn:           time.Now,
		tokenTTL:        DefaultPlayTokenTTL,
		clearKeyEnabled: clearKeyEnabledFromEnv(),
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

// WithClearKeyEnabled explicitly enables or disables the ClearKey license endpoint.
func (uc *DrmUsecase) WithClearKeyEnabled(enabled bool) *DrmUsecase {
	uc.clearKeyEnabled = enabled
	return uc
}

func isDrmNonLocalEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) {
	case "production", "prod", "staging":
		return true
	default:
		return false
	}
}

func clearKeyEnabledFromEnv() bool {
	if isDrmNonLocalEnv() {
		return false
	}
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(clearKeyEnabledEnv)))
	switch raw {
	case "", "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		if parsed, err := strconv.ParseBool(raw); err == nil {
			return parsed
		}
		return true
	}
}

// IssuePlayToken validates playback eligibility and issues a short-lived one-time token.
func (uc *DrmUsecase) IssuePlayToken(ctx context.Context, req *drmv1.IssuePlayTokenRequest) (*drmv1.IssuePlayTokenResponse, error) {
	if req == nil || req.GetVideoId() == "" || req.GetUserUid() == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id and user_uid are required")
	}

	maskedUID := middleware.MaskValue(req.GetUserUid())
	if req.GetVipRequired() && !req.GetIsVip() {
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
	var saveErr error
	if bound, ok := uc.tokens.(BoundPlayTokenStore); ok {
		saveErr = bound.SaveBoundPlayToken(ctx, token, req.GetVideoId(), ttl)
	} else {
		saveErr = uc.tokens.SaveOneTimeToken(ctx, token, ttl)
	}
	if saveErr != nil {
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
	consumed, err := uc.consumePlayToken(ctx, req.GetPlayToken(), req.GetVideoId())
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

func (uc *DrmUsecase) consumePlayToken(ctx context.Context, token, videoID string) (bool, error) {
	if bound, ok := uc.tokens.(BoundPlayTokenStore); ok {
		return bound.ConsumeBoundPlayToken(ctx, token, videoID)
	}
	return uc.tokens.ConsumeOneTimeToken(ctx, token)
}

// AcquireClearKeyLicense consumes a video-bound one-time PlayToken and returns
// a standard W3C ClearKey JWK JSON response for the video's derived content key.
func (uc *DrmUsecase) AcquireClearKeyLicense(ctx context.Context, videoID, playToken string, requestedKIDs []string) ([]byte, error) {
	videoID = strings.TrimSpace(videoID)
	playToken = strings.TrimSpace(playToken)
	if !uc.clearKeyEnabled {
		return nil, commonv1.ErrorErrorReasonDrmForbidden("clearkey license endpoint is disabled")
	}
	if videoID == "" || playToken == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id and play_token are required")
	}

	fields := map[string]string{
		"video_id":   videoID,
		"play_token": playToken,
	}
	consumed, err := uc.consumePlayToken(ctx, playToken, videoID)
	if err != nil || !consumed {
		fields["result"] = "denied"
		fields["reason"] = "invalid_or_replayed_or_mismatched_play_token"
		uc.audit("drm.acquire_clearkey_license", fields)
		return nil, commonv1.ErrorErrorReasonDrmForbidden("invalid, expired, already consumed, or mismatched play token")
	}

	keyIDHex, contentKeyHex, err := uc.kms.GetContentKey(ctx, videoID)
	if err != nil {
		fields["result"] = "denied"
		fields["reason"] = "kms_key_lookup_failed"
		uc.audit("drm.acquire_clearkey_license", fields)
		return nil, commonv1.ErrorErrorReasonUnspecified("clearkey license acquisition failed")
	}
	keyIDBytes, keyIDErr := hex.DecodeString(strings.TrimSpace(keyIDHex))
	contentKeyBytes, contentKeyErr := hex.DecodeString(strings.TrimSpace(contentKeyHex))
	if keyIDErr != nil || contentKeyErr != nil || len(keyIDBytes) != 16 || len(contentKeyBytes) != 16 {
		fields["result"] = "denied"
		fields["reason"] = "invalid_kms_key_material"
		uc.audit("drm.acquire_clearkey_license", fields)
		return nil, commonv1.ErrorErrorReasonUnspecified("clearkey license acquisition failed")
	}
	kid := base64.RawURLEncoding.EncodeToString(keyIDBytes)
	key := base64.RawURLEncoding.EncodeToString(contentKeyBytes)
	for _, requested := range requestedKIDs {
		if strings.TrimSpace(requested) != kid {
			fields["result"] = "denied"
			fields["reason"] = "requested_kid_mismatch"
			fields["key_id"] = keyIDHex
			uc.audit("drm.acquire_clearkey_license", fields)
			return nil, commonv1.ErrorErrorReasonDrmForbidden("requested key id does not match content key")
		}
	}

	license, err := json.Marshal(clearKeyLicenseResponse{
		Keys: []clearKeyJWK{{Kty: "oct", Kid: kid, K: key}},
		Type: "temporary",
	})
	if err != nil {
		fields["result"] = "denied"
		fields["reason"] = "clearkey_response_encode_failed"
		uc.audit("drm.acquire_clearkey_license", fields)
		return nil, commonv1.ErrorErrorReasonUnspecified("clearkey license acquisition failed")
	}

	fields["result"] = "issued"
	fields["key_id"] = keyIDHex
	fields["license_bytes"] = strconv.Itoa(len(license))
	uc.audit("drm.acquire_clearkey_license", fields)
	return license, nil
}

type clearKeyJWK struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	K   string `json:"k"`
}

type clearKeyLicenseResponse struct {
	Keys []clearKeyJWK `json:"keys"`
	Type string        `json:"type"`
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
