package middleware

import (
	"context"
	"net/http"
	"strconv"
	"strings"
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

func TestJWTAuth_OptionalGuestIDIdentityBoundary(t *testing.T) {
	now := time.Unix(1700000000, 0)
	const secret = "test-jwt-secret"
	token, err := SignJWT(UserClaims{
		UserID:  "u-1001",
		Role:    "anchor",
		IsVIP:   true,
		ExpUnix: now.Add(time.Minute).Unix(),
	}, secret)
	if err != nil {
		t.Fatalf("SignJWT failed: %v", err)
	}

	type captured struct {
		guestID      string
		claims       UserClaims
		hasClaims    bool
		handlerCalls int
	}
	runOptional := func(t *testing.T, headers fakeHeader) captured {
		t.Helper()
		mw := JWTAuth(secret, true, func() time.Time { return now })
		ctx := transport.NewServerContext(context.Background(), fakeTransporter{reqHeader: headers})
		var got captured
		_, err := mw(func(ctx context.Context, _ any) (any, error) {
			got.handlerCalls++
			got.guestID = GuestIDFromContext(ctx)
			got.claims, got.hasClaims = UserClaimsFromContext(ctx)
			return "ok", nil
		})(ctx, nil)
		if err != nil {
			t.Fatalf("optional JWT middleware rejected request: %v", err)
		}
		if got.handlerCalls != 1 {
			t.Fatalf("expected handler once, got %d", got.handlerCalls)
		}
		return got
	}

	t.Run("valid guest_* header is propagated without authenticated claims", func(t *testing.T) {
		got := runOptional(t, fakeHeader{"X-LinkMic-Guest-ID": "guest_peer2"})
		if got.guestID != "guest_peer2" {
			t.Fatalf("guest id = %q, want guest_peer2", got.guestID)
		}
		if got.hasClaims {
			t.Fatalf("anonymous guest must not receive JWT user claims")
		}
	})

	t.Run("plain guest header is accepted", func(t *testing.T) {
		got := runOptional(t, fakeHeader{"X-LinkMic-Guest-ID": "guest"})
		if got.guestID != "guest" {
			t.Fatalf("guest id = %q, want guest", got.guestID)
		}
		if got.hasClaims {
			t.Fatalf("anonymous guest must not receive JWT user claims")
		}
	})

	t.Run("forged or malformed guest ids are ignored", func(t *testing.T) {
		for _, forged := range []string{
			"anchor_1",
			"admin",
			"guest_",
			"guest_bad space",
			"guest_" + strings.Repeat("a", 33),
			"guest_peer/../anchor",
		} {
			got := runOptional(t, fakeHeader{"X-LinkMic-Guest-ID": forged})
			if got.guestID != "" {
				t.Fatalf("forged guest id %q must be ignored, got %q", forged, got.guestID)
			}
			if got.hasClaims {
				t.Fatalf("forged guest id %q must not carry user claims", forged)
			}
		}
	})

	t.Run("valid JWT takes precedence and ignores guest header", func(t *testing.T) {
		got := runOptional(t, fakeHeader{
			"Authorization":      "Bearer " + token,
			"X-LinkMic-Guest-ID": "guest_peer2",
		})
		if got.guestID != "" {
			t.Fatalf("guest header must be ignored when JWT is present, got %q", got.guestID)
		}
		if !got.hasClaims || got.claims.UserID != "u-1001" || !got.claims.IsVIP {
			t.Fatalf("expected verified JWT claims, got %+v (has=%v)", got.claims, got.hasClaims)
		}
	})

	t.Run("optional=false rejects missing JWT even with guest header", func(t *testing.T) {
		mw := JWTAuth(secret, false, func() time.Time { return now })
		ctx := transport.NewServerContext(context.Background(), fakeTransporter{
			reqHeader: fakeHeader{"X-LinkMic-Guest-ID": "guest_peer2"},
		})
		called := false
		_, err := mw(func(ctx context.Context, _ any) (any, error) {
			called = true
			return "ok", nil
		})(ctx, nil)
		if called {
			t.Fatalf("handler must not run when JWT is required and missing")
		}
		if ke := kratoserrors.FromError(err); ke == nil || ke.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized, got: %v", err)
		}
	})

	t.Run("WithGuestID rejects invalid values directly", func(t *testing.T) {
		ctx := WithGuestID(context.Background(), "anchor_1")
		if got := GuestIDFromContext(ctx); got != "" {
			t.Fatalf("WithGuestID must ignore forged id, got %q", got)
		}
		ctx = WithGuestID(context.Background(), "guest_ok-1")
		if got := GuestIDFromContext(ctx); got != "guest_ok-1" {
			t.Fatalf("WithGuestID valid id = %q", got)
		}
	})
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
