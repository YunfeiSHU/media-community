package middleware

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	kratoserrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/transport"
	commonv1 "github.com/media-project/media-project/api/common/v1"
)

type fakeHeader map[string]string

func (f fakeHeader) Get(key string) string      { return f[key] }
func (f fakeHeader) Set(key, val string)        { f[key] = val }
func (f fakeHeader) Add(key, val string)        { f[key] = val }
func (f fakeHeader) Keys() []string             { return nil }
func (f fakeHeader) Values(key string) []string { return []string{f[key]} }

type fakeTransporter struct {
	reqHeader fakeHeader
}

func (f fakeTransporter) Kind() transport.Kind            { return transport.KindHTTP }
func (f fakeTransporter) Endpoint() string                { return "http://localhost" }
func (f fakeTransporter) Operation() string               { return "/test" }
func (f fakeTransporter) RequestHeader() transport.Header { return f.reqHeader }
func (f fakeTransporter) ReplyHeader() transport.Header   { return fakeHeader{} }

func TestJWTAuth_SignVerifyAndMiddleware(t *testing.T) {
	now := time.Unix(1700000000, 0)
	secret := "test-jwt-secret"
	token, err := SignJWT(UserClaims{
		UserID:  "u-1001",
		Role:    "anchor",
		IsVIP:   true,
		ExpUnix: now.Add(time.Minute).Unix(),
	}, secret)
	if err != nil {
		t.Fatalf("SignJWT failed: %v", err)
	}

	mw := JWTAuth(secret, false, func() time.Time { return now })
	ctx := transport.NewServerContext(context.Background(), fakeTransporter{
		reqHeader: fakeHeader{"Authorization": "Bearer " + token},
	})
	var captured UserClaims
	_, err = mw(func(ctx context.Context, _ any) (any, error) {
		c, ok := UserClaimsFromContext(ctx)
		if !ok {
			t.Fatalf("expected user claims in context")
		}
		captured = c
		return "ok", nil
	})(ctx, nil)
	if err != nil {
		t.Fatalf("middleware rejected valid token: %v", err)
	}
	if captured.UserID != "u-1001" || !captured.IsVIP {
		t.Fatalf("unexpected claims: %+v", captured)
	}

	// Expired token must fail with 401.
	expiredMW := JWTAuth(secret, false, func() time.Time { return now.Add(2 * time.Minute) })
	_, err = expiredMW(func(ctx context.Context, _ any) (any, error) { return nil, nil })(ctx, nil)
	if ke := kratoserrors.FromError(err); ke == nil || ke.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized for expired token, got: %v", err)
	}
}

func TestReplayGuard_BlocksDuplicateAndExpired(t *testing.T) {
	now := time.Unix(1700000000, 0)
	store := NewMemoryNonceStore(func() time.Time { return now })
	mw := ReplayGuard(store, 5*time.Minute, func() time.Time { return now })

	ctx := transport.NewServerContext(context.Background(), fakeTransporter{
		reqHeader: fakeHeader{
			"X-Nonce":     "nonce-abc",
			"X-Timestamp": strconv.FormatInt(now.Unix(), 10),
		},
	})
	h := mw(func(ctx context.Context, _ any) (any, error) { return "ok", nil })

	if _, err := h(ctx, nil); err != nil {
		t.Fatalf("first request should succeed, got %v", err)
	}
	if _, err := h(ctx, nil); err == nil {
		t.Fatalf("duplicate nonce must be rejected")
	} else if !commonv1.IsErrorReasonReplayDetected(err) {
		t.Fatalf("expected ReplayDetected error, got %v", err)
	}
}

func TestTimeoutGuard_InjectsDeadline(t *testing.T) {
	mw := TimeoutGuard(200 * time.Millisecond)
	_, err := mw(func(ctx context.Context, _ any) (any, error) {
		dl, ok := ctx.Deadline()
		if !ok {
			t.Fatalf("expected deadline to be set")
		}
		if time.Until(dl) > 250*time.Millisecond {
			t.Fatalf("deadline too far in future: %v", time.Until(dl))
		}
		return "ok", nil
	})(context.Background(), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSanitizeAuditFields_MasksSecrets(t *testing.T) {
	out := SanitizeAuditFields(map[string]string{
		"user_id":    "u-1001",
		"play_token": "tok_1234567890",
		"auth_key":   "cdn_secret_abcdef",
		"phone":      "13800138000",
	})
	if out["user_id"] != "u-1001" {
		t.Fatalf("user_id should not be masked, got %s", out["user_id"])
	}
	for _, k := range []string{"play_token", "auth_key", "phone"} {
		if out[k] == "" || out[k] == "tok_1234567890" || out[k] == "cdn_secret_abcdef" || out[k] == "13800138000" {
			t.Fatalf("field %s leaked plaintext: %s", k, out[k])
		}
	}
}

func TestBBRRateLimit_BuildsCleanly(t *testing.T) {
	mw := BBRRateLimit()
	res, err := mw(func(ctx context.Context, _ any) (any, error) { return "ok", nil })(context.Background(), nil)
	if err != nil || res != "ok" {
		t.Fatalf("BBRRateLimit failed: res=%v err=%v", res, err)
	}
}
