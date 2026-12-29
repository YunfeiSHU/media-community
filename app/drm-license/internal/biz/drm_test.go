package biz_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	drmv1 "github.com/media-project/media-project/api/drm/v1"
	"github.com/media-project/media-project/app/drm-license/internal/biz"
	"github.com/media-project/media-project/app/drm-license/internal/data"
	"github.com/media-project/media-project/pkg/middleware"
)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newTestUsecase(t *testing.T) (*biz.DrmUsecase, *data.MemoryPlayTokenStore, *data.LocalKMSClient, *testClock) {
	t.Helper()
	clk := &testClock{now: time.Unix(1700000000, 0)}
	store := data.NewMemoryPlayTokenStore().WithClock(clk.Now)
	kms := data.NewLocalKMSClientWithProxy("", nil)
	uc := biz.NewDrmUsecase(store, kms).
		WithClock(clk.Now).
		WithLogger(slog.New(slog.NewJSONHandler(io.Discard, nil)))
	return uc, store, kms, clk
}

func TestIssuePlayToken_VIPAuthAndWatermark(t *testing.T) {
	uc, _, _, clk := newTestUsecase(t)
	ctx := context.Background()

	if _, err := uc.IssuePlayToken(ctx, nil); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected invalid argument for nil request, got %v", err)
	}
	for _, req := range []*drmv1.IssuePlayTokenRequest{
		{UserUid: "u-1"},
		{VideoId: "vid_1"},
	} {
		_, err := uc.IssuePlayToken(ctx, req)
		if !commonv1.IsErrorReasonInvalidArgument(err) || kerrors.FromError(err).Code != 400 {
			t.Fatalf("expected 400 invalid argument for %+v, got %v", req, err)
		}
	}

	const phoneUID = "13800138000"
	_, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{
		VideoId:     "vid_movie_001",
		UserUid:     phoneUID,
		IsVip:       false,
		VipRequired: true,
	})
	if !commonv1.IsErrorReasonForbidden(err) || kerrors.FromError(err).Code != 403 {
		t.Fatalf("expected 403 forbidden for non-VIP on VIP content, got %v", err)
	}

	// Substring "vip" in video_id must NOT trigger VIP gating when VipRequired is false.
	if _, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{
		VideoId:     "vip_trailer_free",
		UserUid:     phoneUID,
		IsVip:       false,
		VipRequired: false,
	}); err != nil {
		t.Fatalf("non-VIP video with 'vip' substring should not be blocked: %v", err)
	}

	vipResp, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{
		VideoId:     "vid_movie_001",
		UserUid:     phoneUID,
		DeviceId:    "dev-1",
		IsVip:       true,
		VipRequired: true,
	})
	if err != nil {
		t.Fatalf("VIP IssuePlayToken failed: %v", err)
	}
	if vipResp.GetPlayToken() == "" {
		t.Fatalf("expected non-empty play token")
	}
	wantExpiry := clk.Now().Add(60 * time.Second).Unix()
	if vipResp.GetExpiresAtUnix() != wantExpiry {
		t.Fatalf("expires_at_unix = %d, want %d", vipResp.GetExpiresAtUnix(), wantExpiry)
	}

	wm := vipResp.GetWatermark()
	if wm == nil {
		t.Fatalf("expected watermark config")
	}
	if !strings.Contains(wm.GetDisplayText(), "13****00") || strings.Contains(wm.GetDisplayText(), phoneUID) {
		t.Fatalf("watermark display_text leaked UID or missed mask: %q", wm.GetDisplayText())
	}
	if !strings.Contains(wm.GetDisplayText(), "{timestamp}") {
		t.Fatalf("watermark display_text missing timestamp template: %q", wm.GetDisplayText())
	}
	if wm.GetOpacity() <= 0 || wm.GetOpacity() >= 1 || wm.GetFontSizePx() <= 0 || wm.GetDriftIntervalMs() <= 0 {
		t.Fatalf("invalid watermark visual params: %+v", wm)
	}
	seedBytes, err := hex.DecodeString(wm.GetForensicallyEmbeddedSeed())
	if err != nil || len(seedBytes) != 16 {
		t.Fatalf("expected 16-byte hex forensic seed, got %q err=%v", wm.GetForensicallyEmbeddedSeed(), err)
	}
	if strings.Contains(wm.GetForensicallyEmbeddedSeed(), phoneUID) {
		t.Fatalf("forensic seed leaked raw UID: %q", wm.GetForensicallyEmbeddedSeed())
	}

	// Non-VIP content remains playable for non-VIP users and device_id is optional (BFF compatibility).
	regularResp, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{
		VideoId: "vid_1",
		UserUid: "user-regular-2",
		IsVip:   false,
	})
	if err != nil {
		t.Fatalf("regular IssuePlayToken failed: %v", err)
	}
	if regularResp.GetPlayToken() == vipResp.GetPlayToken() {
		t.Fatalf("play tokens must be unique")
	}
	wantRegularText := middleware.MaskValue("user-regular-2") + " {timestamp}"
	if regularResp.GetWatermark().GetDisplayText() != wantRegularText {
		t.Fatalf("unexpected masked display text: %q", regularResp.GetWatermark().GetDisplayText())
	}

	// The same identity/content yields a deterministic forensic seed.
	again, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{
		VideoId:     "vid_movie_001",
		UserUid:     phoneUID,
		DeviceId:    "dev-1",
		IsVip:       true,
		VipRequired: true,
	})
	if err != nil {
		t.Fatalf("second VIP IssuePlayToken failed: %v", err)
	}
	if again.GetWatermark().GetForensicallyEmbeddedSeed() != wm.GetForensicallyEmbeddedSeed() {
		t.Fatalf("expected deterministic forensic seed")
	}
}

func TestClearKeyDisabledInNonLocalEnv(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("DRM_CLEARKEY_ENABLED", "true")

	uc, _, _, _ := newTestUsecase(t)
	ctx := context.Background()
	issued, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{
		VideoId: "vid_prod_ck",
		UserUid: "user-1",
	})
	if err != nil {
		t.Fatalf("IssuePlayToken failed: %v", err)
	}
	if _, err := uc.AcquireClearKeyLicense(ctx, "vid_prod_ck", issued.GetPlayToken(), nil); !commonv1.IsErrorReasonDrmForbidden(err) {
		t.Fatalf("expected DRM_FORBIDDEN for ClearKey in production, got %v", err)
	}
}

func TestAcquireLicense_ReplayAndConcurrentConsumption(t *testing.T) {
	uc, _, kms, clk := newTestUsecase(t)
	ctx := context.Background()

	issued, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{
		VideoId: "vid_basic",
		UserUid: "u-basic",
	})
	if err != nil {
		t.Fatalf("IssuePlayToken failed: %v", err)
	}
	challenge := []byte{0x01, 0x02, 0x03}
	resp, err := uc.AcquireLicense(ctx, &drmv1.AcquireLicenseRequest{
		Scheme:    drmv1.DrmScheme_DRM_SCHEME_WIDEVINE,
		VideoId:   "vid_basic",
		PlayToken: issued.GetPlayToken(),
		Challenge: challenge,
	})
	if err != nil {
		t.Fatalf("AcquireLicense failed: %v", err)
	}
	if len(resp.GetLicense()) == 0 || resp.GetKeyId() == "" {
		t.Fatalf("expected license and key_id, got %+v", resp)
	}
	wantKeyID, _, err := kms.GetContentKey(ctx, "vid_basic")
	if err != nil {
		t.Fatalf("GetContentKey failed: %v", err)
	}
	if resp.GetKeyId() != wantKeyID {
		t.Fatalf("key_id = %q, want deterministic %q", resp.GetKeyId(), wantKeyID)
	}
	if len(resp.GetKeyId()) != 32 {
		t.Fatalf("expected 16-byte hex key_id (32 chars), got %d", len(resp.GetKeyId()))
	}

	// Replaying the same token must be rejected with ERROR_REASON_DRM_FORBIDDEN (403).
	_, err = uc.AcquireLicense(ctx, &drmv1.AcquireLicenseRequest{
		Scheme:    drmv1.DrmScheme_DRM_SCHEME_WIDEVINE,
		VideoId:   "vid_basic",
		PlayToken: issued.GetPlayToken(),
		Challenge: challenge,
	})
	assertDrmForbidden(t, err)

	// Unknown token and expired token are also rejected with the same 403 reason.
	_, err = uc.AcquireLicense(ctx, &drmv1.AcquireLicenseRequest{
		Scheme:    drmv1.DrmScheme_DRM_SCHEME_FAIRPLAY,
		VideoId:   "vid_basic",
		PlayToken: "pt_does_not_exist",
		Challenge: challenge,
	})
	assertDrmForbidden(t, err)

	expiring, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{VideoId: "vid_expire", UserUid: "u-expire"})
	if err != nil {
		t.Fatalf("IssuePlayToken failed: %v", err)
	}
	clk.Advance(61 * time.Second)
	_, err = uc.AcquireLicense(ctx, &drmv1.AcquireLicenseRequest{
		Scheme:    drmv1.DrmScheme_DRM_SCHEME_FAIRPLAY,
		VideoId:   "vid_expire",
		PlayToken: expiring.GetPlayToken(),
		Challenge: challenge,
	})
	assertDrmForbidden(t, err)

	// Invalid requests return 400 without consuming the token.
	unused, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{VideoId: "vid_valid", UserUid: "u-valid"})
	if err != nil {
		t.Fatalf("IssuePlayToken failed: %v", err)
	}
	if _, err := uc.AcquireLicense(ctx, &drmv1.AcquireLicenseRequest{
		Scheme:    drmv1.DrmScheme_DRM_SCHEME_UNSPECIFIED,
		VideoId:   "vid_valid",
		PlayToken: unused.GetPlayToken(),
	}); !commonv1.IsErrorReasonInvalidArgument(err) || kerrors.FromError(err).Code != 400 {
		t.Fatalf("expected 400 invalid argument, got %v", err)
	}
	fairplayResp, err := uc.AcquireLicense(ctx, &drmv1.AcquireLicenseRequest{
		Scheme:    drmv1.DrmScheme_DRM_SCHEME_FAIRPLAY,
		VideoId:   "vid_valid",
		PlayToken: unused.GetPlayToken(),
		Challenge: challenge,
	})
	if err != nil || len(fairplayResp.GetLicense()) == 0 {
		t.Fatalf("FairPlay acquire failed after invalid request: resp=%+v err=%v", fairplayResp, err)
	}

	// Concurrent acquisition with the same token: exactly one winner.
	const goroutines = 32
	concurrent, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{
		VideoId: "vid_concurrent",
		UserUid: "u-concurrent",
	})
	if err != nil {
		t.Fatalf("IssuePlayToken failed: %v", err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, goroutines)
	resps := make([]*drmv1.AcquireLicenseResponse, goroutines)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			resps[idx], errs[idx] = uc.AcquireLicense(ctx, &drmv1.AcquireLicenseRequest{
				Scheme:    drmv1.DrmScheme_DRM_SCHEME_WIDEVINE,
				VideoId:   "vid_concurrent",
				PlayToken: concurrent.GetPlayToken(),
				Challenge: challenge,
			})
		}(i)
	}
	close(start)
	wg.Wait()

	successes := 0
	for i := 0; i < goroutines; i++ {
		if errs[i] == nil {
			successes++
			if resps[i] == nil || len(resps[i].GetLicense()) == 0 {
				t.Fatalf("goroutine %d returned empty response", i)
			}
			continue
		}
		assertDrmForbidden(t, errs[i])
	}
	if successes != 1 {
		t.Fatalf("expected exactly 1 successful token consumption, got %d", successes)
	}
}

func TestAcquireLicense_AuditLogSanitized(t *testing.T) {
	clk := &testClock{now: time.Unix(1700000000, 0)}
	store := data.NewMemoryPlayTokenStore().WithClock(clk.Now)
	kms := data.NewLocalKMSClientWithProxy("", nil)
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	uc := biz.NewDrmUsecase(store, kms).WithClock(clk.Now).WithLogger(logger)
	ctx := context.Background()

	const (
		videoID  = "vid_audit_1"
		phoneUID = "13800138000"
	)
	issued, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{
		VideoId:  videoID,
		UserUid:  phoneUID,
		DeviceId: "dev-audit",
	})
	if err != nil {
		t.Fatalf("IssuePlayToken failed: %v", err)
	}
	token := issued.GetPlayToken()

	resp, err := uc.AcquireLicense(ctx, &drmv1.AcquireLicenseRequest{
		Scheme:    drmv1.DrmScheme_DRM_SCHEME_WIDEVINE,
		VideoId:   videoID,
		PlayToken: token,
		Challenge: []byte("audit-challenge"),
	})
	if err != nil {
		t.Fatalf("AcquireLicense failed: %v", err)
	}
	keyID, contentKey, err := kms.GetContentKey(ctx, videoID)
	if err != nil {
		t.Fatalf("GetContentKey failed: %v", err)
	}
	if resp.GetKeyId() != keyID {
		t.Fatalf("unexpected key id: %s", resp.GetKeyId())
	}

	// Replay to also exercise denied audit logging.
	_, replayErr := uc.AcquireLicense(ctx, &drmv1.AcquireLicenseRequest{
		Scheme:    drmv1.DrmScheme_DRM_SCHEME_WIDEVINE,
		VideoId:   videoID,
		PlayToken: token,
		Challenge: []byte("audit-challenge"),
	})
	assertDrmForbidden(t, replayErr)

	logs := buf.String()
	if logs == "" {
		t.Fatalf("expected structured audit logs")
	}
	for _, forbidden := range []string{token, phoneUID, keyID, contentKey} {
		if strings.Contains(logs, forbidden) {
			t.Fatalf("audit log leaked sensitive plaintext %q: %s", forbidden, logs)
		}
	}
	if !strings.Contains(logs, middleware.MaskValue(token)) {
		t.Fatalf("expected sanitized play_token mask in audit log: %s", logs)
	}
	if !strings.Contains(logs, middleware.MaskValue(keyID)) {
		t.Fatalf("expected sanitized key_id mask in audit log: %s", logs)
	}
	if !strings.Contains(logs, "13****00") {
		t.Fatalf("expected masked phone UID in audit log: %s", logs)
	}
	if !strings.Contains(logs, "drm.acquire_license") || !strings.Contains(logs, "invalid_or_replayed_play_token") {
		t.Fatalf("expected acquire license audit events: %s", logs)
	}
}

func TestMemoryPlayTokenStore_AtomicConsumeAndTTL(t *testing.T) {
	clk := &testClock{now: time.Unix(1700000000, 0)}
	store := data.NewMemoryPlayTokenStore().WithClock(clk.Now)
	ctx := context.Background()

	if err := store.SaveOneTimeToken(ctx, "tok-a", time.Minute); err != nil {
		t.Fatalf("SaveOneTimeToken failed: %v", err)
	}
	ok, err := store.ConsumeOneTimeToken(ctx, "tok-a")
	if err != nil || !ok {
		t.Fatalf("first consume must succeed: ok=%v err=%v", ok, err)
	}
	ok, err = store.ConsumeOneTimeToken(ctx, "tok-a")
	if err != nil || ok {
		t.Fatalf("second consume must fail: ok=%v err=%v", ok, err)
	}

	if err := store.SaveOneTimeToken(ctx, "tok-expire", 5*time.Second); err != nil {
		t.Fatalf("SaveOneTimeToken failed: %v", err)
	}
	clk.Advance(6 * time.Second)
	ok, err = store.ConsumeOneTimeToken(ctx, "tok-expire")
	if err != nil || ok {
		t.Fatalf("expired token must not be consumable: ok=%v err=%v", ok, err)
	}

	if err := store.SaveOneTimeToken(ctx, "", time.Minute); err == nil {
		t.Fatalf("empty token must be rejected")
	}
	if err := store.SaveOneTimeToken(ctx, "tok-zero", 0); err == nil {
		t.Fatalf("non-positive ttl must be rejected")
	}
}

func TestMemoryPlayTokenStore_BoundTokenVideoIDMismatch(t *testing.T) {
	clk := &testClock{now: time.Unix(1700000000, 0)}
	store := data.NewMemoryPlayTokenStore().WithClock(clk.Now)
	ctx := context.Background()

	if err := store.SaveBoundPlayToken(ctx, "tok-bound", "vid_a", time.Minute); err != nil {
		t.Fatalf("SaveBoundPlayToken failed: %v", err)
	}
	ok, err := store.ConsumeBoundPlayToken(ctx, "tok-bound", "vid_b")
	if err != nil || ok {
		t.Fatalf("cross-video bound consume must fail: ok=%v err=%v", ok, err)
	}
	ok, err = store.ConsumeBoundPlayToken(ctx, "tok-bound", "vid_a")
	if err != nil || !ok {
		t.Fatalf("matching video bound consume must succeed: ok=%v err=%v", ok, err)
	}
	ok, err = store.ConsumeBoundPlayToken(ctx, "tok-bound", "vid_a")
	if err != nil || ok {
		t.Fatalf("replayed bound token must fail: ok=%v err=%v", ok, err)
	}
	if err := store.SaveBoundPlayToken(ctx, "tok-novid", "", time.Minute); err == nil {
		t.Fatalf("empty video_id must be rejected for bound tokens")
	}
	if err := store.SaveBoundPlayToken(ctx, "tok-exp", "vid_a", 5*time.Second); err != nil {
		t.Fatalf("SaveBoundPlayToken failed: %v", err)
	}
	clk.Advance(6 * time.Second)
	ok, err = store.ConsumeBoundPlayToken(ctx, "tok-exp", "vid_a")
	if err != nil || ok {
		t.Fatalf("expired bound token must not be consumable: ok=%v err=%v", ok, err)
	}
}

func TestAcquireClearKeyLicense_JWKMatchesDerivedKeysAndSecurityChecks(t *testing.T) {
	uc, store, kms, clk := newTestUsecase(t)
	uc.WithClearKeyEnabled(true)
	ctx := context.Background()
	const videoID = "vid_clearkey_jwk"

	issued, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{
		VideoId: videoID,
		UserUid: "u-clear-1",
	})
	if err != nil {
		t.Fatalf("IssuePlayToken failed: %v", err)
	}

	keyIDHex, contentKeyHex, err := kms.GetContentKey(ctx, videoID)
	if err != nil {
		t.Fatalf("GetContentKey failed: %v", err)
	}
	expectedKeyID := sha256.Sum256([]byte("drm-key-id:" + videoID))
	expectedContentKey := sha256.Sum256([]byte("drm-content-key:" + videoID))
	if keyIDHex != hex.EncodeToString(expectedKeyID[:16]) ||
		contentKeyHex != hex.EncodeToString(expectedContentKey[:16]) {
		t.Fatalf("KMS derivation drifted from agreed formula: key_id=%s content_key=%s", keyIDHex, contentKeyHex)
	}
	expectedKidB64 := base64.RawURLEncoding.EncodeToString(expectedKeyID[:16])
	expectedKeyB64 := base64.RawURLEncoding.EncodeToString(expectedContentKey[:16])

	license, err := uc.AcquireClearKeyLicense(ctx, videoID, issued.GetPlayToken(), []string{expectedKidB64})
	if err != nil {
		t.Fatalf("AcquireClearKeyLicense failed: %v", err)
	}
	var parsed struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			K   string `json:"k"`
		} `json:"keys"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(license, &parsed); err != nil {
		t.Fatalf("ClearKey JWK JSON invalid: %v body=%s", err, string(license))
	}
	if parsed.Type != "temporary" || len(parsed.Keys) != 1 {
		t.Fatalf("unexpected ClearKey license shape: %+v body=%s", parsed, string(license))
	}
	jwk := parsed.Keys[0]
	if jwk.Kty != "oct" || jwk.Kid != expectedKidB64 || jwk.K != expectedKeyB64 {
		t.Fatalf("unexpected ClearKey JWK: %+v want kid=%s k=%s", jwk, expectedKidB64, expectedKeyB64)
	}
	decodedKid, err := base64.RawURLEncoding.DecodeString(jwk.Kid)
	if err != nil || len(decodedKid) != 16 || hex.EncodeToString(decodedKid) != keyIDHex {
		t.Fatalf("decoded JWK kid mismatch: %x err=%v want %s", decodedKid, err, keyIDHex)
	}
	decodedKey, err := base64.RawURLEncoding.DecodeString(jwk.K)
	if err != nil || len(decodedKey) != 16 || hex.EncodeToString(decodedKey) != contentKeyHex {
		t.Fatalf("decoded JWK k mismatch: %x err=%v want %s", decodedKey, err, contentKeyHex)
	}

	// Replaying the consumed token must be rejected with DRM_FORBIDDEN (403).
	_, err = uc.AcquireClearKeyLicense(ctx, videoID, issued.GetPlayToken(), nil)
	assertDrmForbidden(t, err)

	// A mismatched requested KID is rejected even for a valid token.
	mismatch, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{VideoId: videoID, UserUid: "u-clear-2"})
	if err != nil {
		t.Fatalf("IssuePlayToken failed: %v", err)
	}
	_, err = uc.AcquireClearKeyLicense(ctx, videoID, mismatch.GetPlayToken(), []string{"wrong-kid"})
	assertDrmForbidden(t, err)

	// A token bound to another video_id must be rejected (DT-016 hardening).
	crossToken, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{VideoId: videoID, UserUid: "u-clear-3"})
	if err != nil {
		t.Fatalf("IssuePlayToken failed: %v", err)
	}
	_, err = uc.AcquireClearKeyLicense(ctx, "vid_someone_else", crossToken.GetPlayToken(), nil)
	assertDrmForbidden(t, err)

	// The legacy AcquireLicense path is also bound to video_id.
	crossLegacyToken, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{VideoId: videoID, UserUid: "u-clear-4"})
	if err != nil {
		t.Fatalf("IssuePlayToken failed: %v", err)
	}
	_, err = uc.AcquireLicense(ctx, &drmv1.AcquireLicenseRequest{
		Scheme:    drmv1.DrmScheme_DRM_SCHEME_WIDEVINE,
		VideoId:   "vid_someone_else",
		PlayToken: crossLegacyToken.GetPlayToken(),
		Challenge: []byte("challenge"),
	})
	assertDrmForbidden(t, err)

	// Explicitly disabled ClearKey endpoint must return DRM_FORBIDDEN.
	disabledUC := biz.NewDrmUsecase(store, kms).WithClock(clk.Now).WithClearKeyEnabled(false)
	disabledToken, err := disabledUC.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{VideoId: videoID, UserUid: "u-clear-5"})
	if err != nil {
		t.Fatalf("IssuePlayToken failed: %v", err)
	}
	_, err = disabledUC.AcquireClearKeyLicense(ctx, videoID, disabledToken.GetPlayToken(), nil)
	assertDrmForbidden(t, err)
	if !strings.Contains(strings.ToLower(err.Error()), "disabled") {
		t.Fatalf("expected disabled error message, got %v", err)
	}
}

func TestDrmUsecase_ClearKeyEnabledEnvDefaultAndOverride(t *testing.T) {
	store := data.NewMemoryPlayTokenStore()
	kms := data.NewLocalKMSClientWithProxy("", nil)
	ctx := context.Background()

	issueAndAcquire := func(t *testing.T, uc *biz.DrmUsecase) ([]byte, error) {
		t.Helper()
		issued, err := uc.IssuePlayToken(ctx, &drmv1.IssuePlayTokenRequest{VideoId: "vid_clearkey_env", UserUid: "u-env"})
		if err != nil {
			t.Fatalf("IssuePlayToken failed: %v", err)
		}
		return uc.AcquireClearKeyLicense(ctx, "vid_clearkey_env", issued.GetPlayToken(), nil)
	}

	t.Setenv("DRM_CLEARKEY_ENABLED", "")
	if _, err := issueAndAcquire(t, biz.NewDrmUsecase(store, kms)); err != nil {
		t.Fatalf("ClearKey must be enabled by default: %v", err)
	}
	t.Setenv("DRM_CLEARKEY_ENABLED", "0")
	if _, err := issueAndAcquire(t, biz.NewDrmUsecase(store, kms)); !commonv1.IsErrorReasonDrmForbidden(err) {
		t.Fatalf("DRM_CLEARKEY_ENABLED=0 must disable ClearKey, got %v", err)
	}
	t.Setenv("DRM_CLEARKEY_ENABLED", "false")
	if _, err := issueAndAcquire(t, biz.NewDrmUsecase(store, kms)); !commonv1.IsErrorReasonDrmForbidden(err) {
		t.Fatalf("DRM_CLEARKEY_ENABLED=false must disable ClearKey, got %v", err)
	}
}

func TestLocalKMSClient_RemoteProxyAndDeterministicKeys(t *testing.T) {
	ctx := context.Background()
	local := data.NewLocalKMSClientWithProxy("", nil)
	keyID1, contentKey1, err := local.GetContentKey(ctx, "vid-remote")
	if err != nil {
		t.Fatalf("GetContentKey failed: %v", err)
	}
	keyID2, contentKey2, err := local.GetContentKey(ctx, "vid-remote")
	if err != nil {
		t.Fatalf("GetContentKey failed: %v", err)
	}
	if keyID1 != keyID2 || contentKey1 != contentKey2 {
		t.Fatalf("content keys must be deterministic")
	}
	for _, k := range []string{keyID1, contentKey1} {
		raw, err := hex.DecodeString(k)
		if err != nil || len(raw) != 16 {
			t.Fatalf("expected 16-byte hex key, got %q err=%v", k, err)
		}
	}

	var gotScheme, gotVideoID, gotChallenge string
	proxy := newTestHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotScheme = r.Header.Get("X-DRM-Scheme")
		gotVideoID = r.Header.Get("X-Video-ID")
		gotChallenge = string(body)
		w.Header().Set("X-Key-ID", "aabbccddeeff00112233445566778899")
		_, _ = w.Write([]byte("REMOTE-LICENSE"))
	})
	remote := data.NewLocalKMSClientWithProxy(proxy, nil)
	license, keyID, err := remote.RequestLicense(ctx, drmv1.DrmScheme_DRM_SCHEME_FAIRPLAY, "vid-remote", []byte("challenge"))
	if err != nil {
		t.Fatalf("remote RequestLicense failed: %v", err)
	}
	if string(license) != "REMOTE-LICENSE" || keyID != "aabbccddeeff00112233445566778899" {
		t.Fatalf("unexpected remote response license=%q keyID=%q", string(license), keyID)
	}
	if gotScheme != "fairplay" || gotVideoID != "vid-remote" || gotChallenge != "challenge" {
		t.Fatalf("unexpected proxy request: scheme=%q video=%q challenge=%q", gotScheme, gotVideoID, gotChallenge)
	}
}

func assertDrmForbidden(t *testing.T, err error) {
	t.Helper()
	if !commonv1.IsErrorReasonDrmForbidden(err) {
		t.Fatalf("expected ERROR_REASON_DRM_FORBIDDEN, got %v", err)
	}
	if code := kerrors.FromError(err).Code; code != 403 {
		t.Fatalf("expected HTTP/gRPC code 403, got %d", code)
	}
}

func newTestHTTPServer(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv.URL
}
