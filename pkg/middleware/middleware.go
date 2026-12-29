package middleware

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	kratoserrors "github.com/go-kratos/kratos/v2/errors"
	kratosmiddleware "github.com/go-kratos/kratos/v2/middleware"
	"github.com/go-kratos/kratos/v2/middleware/ratelimit"
	"github.com/go-kratos/kratos/v2/transport"
	commonv1 "github.com/media-project/media-project/api/common/v1"
)

type claimsContextKey struct{}
type guestIDContextKey struct{}

var linkMicGuestIDPattern = regexp.MustCompile(`^guest(_[a-zA-Z0-9-]{1,32})?$`)

// UserClaims represents verified caller identity propagated through Kratos context.
type UserClaims struct {
	UserID   string `json:"uid"`
	Role     string `json:"role"`
	DeviceID string `json:"device_id,omitempty"`
	IsVIP    bool   `json:"is_vip,omitempty"`
	ExpUnix  int64  `json:"exp"`
}

// WithUserClaims attaches UserClaims to ctx.
func WithUserClaims(ctx context.Context, claims UserClaims) context.Context {
	return context.WithValue(ctx, claimsContextKey{}, claims)
}

// UserClaimsFromContext extracts UserClaims from ctx if present.
func UserClaimsFromContext(ctx context.Context) (UserClaims, bool) {
	c, ok := ctx.Value(claimsContextKey{}).(UserClaims)
	return c, ok
}

// WithGuestID attaches a validated anonymous link-mic guest identity to ctx.
// Values that do not strictly match guest or guest_<1..32 safe chars are ignored.
func WithGuestID(ctx context.Context, guestID string) context.Context {
	if !linkMicGuestIDPattern.MatchString(guestID) {
		return ctx
	}
	return context.WithValue(ctx, guestIDContextKey{}, guestID)
}

// GuestIDFromContext extracts an anonymous link-mic guest identity from ctx.
func GuestIDFromContext(ctx context.Context) string {
	guestID, _ := ctx.Value(guestIDContextKey{}).(string)
	return guestID
}

// SignJWT creates a compact HS256 JWT token for local/service authentication.
func SignJWT(claims UserClaims, secret string) (string, error) {
	if secret == "" || claims.UserID == "" {
		return "", fmt.Errorf("secret and user_id are required")
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signingInput := header + "." + payload
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + sig, nil
}

// VerifyJWT validates an HS256 JWT token and checks expiration against now.
func VerifyJWT(token, secret string, now time.Time) (UserClaims, error) {
	var claims UserClaims
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return claims, commonv1.ErrorErrorReasonUnauthorized("invalid jwt format")
	}
	signingInput := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	expectedSig := mac.Sum(nil)
	actualSig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(expectedSig, actualSig) {
		return claims, commonv1.ErrorErrorReasonUnauthorized("invalid jwt signature")
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(payloadBytes, &claims) != nil {
		return claims, commonv1.ErrorErrorReasonUnauthorized("invalid jwt claims")
	}
	if claims.ExpUnix > 0 && now.Unix() > claims.ExpUnix {
		return claims, commonv1.ErrorErrorReasonUnauthorized("jwt expired")
	}
	return claims, nil
}

// JWTAuth validates the Authorization: Bearer <token> header on incoming requests.
// When optional is true, missing headers are allowed through without claims.
func JWTAuth(secret string, optional bool, nowFn func() time.Time) kratosmiddleware.Middleware {
	if nowFn == nil {
		nowFn = time.Now
	}
	return func(handler kratosmiddleware.Handler) kratosmiddleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			tr, ok := transport.FromServerContext(ctx)
			if !ok {
				if optional {
					return handler(ctx, req)
				}
				return nil, commonv1.ErrorErrorReasonUnauthorized("missing transport context")
			}
			authHeader := tr.RequestHeader().Get("Authorization")
			if authHeader == "" {
				if optional {
					if guestID := tr.RequestHeader().Get("X-LinkMic-Guest-ID"); linkMicGuestIDPattern.MatchString(guestID) {
						ctx = WithGuestID(ctx, guestID)
					}
					return handler(ctx, req)
				}
				return nil, commonv1.ErrorErrorReasonUnauthorized("missing authorization header")
			}
			const prefix = "Bearer "
			if !strings.HasPrefix(authHeader, prefix) {
				return nil, commonv1.ErrorErrorReasonUnauthorized("invalid authorization scheme")
			}
			claims, err := VerifyJWT(strings.TrimSpace(strings.TrimPrefix(authHeader, prefix)), secret, nowFn())
			if err != nil {
				return nil, err
			}
			return handler(WithUserClaims(ctx, claims), req)
		}
	}
}

// TimeoutGuard enforces a bounded deadline on context if none is set, preventing unbounded blocking.
func TimeoutGuard(defaultTimeout time.Duration) kratosmiddleware.Middleware {
	if defaultTimeout <= 0 {
		defaultTimeout = 500 * time.Millisecond
	}
	return func(handler kratosmiddleware.Handler) kratosmiddleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			if _, hasDeadline := ctx.Deadline(); hasDeadline {
				return handler(ctx, req)
			}
			cctx, cancel := context.WithTimeout(ctx, defaultTimeout)
			defer cancel()
			return handler(cctx, req)
		}
	}
}

// NonceStore tracks seen request nonces within a replay window.
type NonceStore interface {
	CheckAndStore(ctx context.Context, nonce string, ttl time.Duration) (alreadySeen bool, err error)
}

// MemoryNonceStore is an in-memory NonceStore suitable for single-node and test usage.
type MemoryNonceStore struct {
	mu      sync.Mutex
	entries map[string]time.Time
	nowFn   func() time.Time
}

// NewMemoryNonceStore creates a MemoryNonceStore.
func NewMemoryNonceStore(nowFn func() time.Time) *MemoryNonceStore {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &MemoryNonceStore{
		entries: make(map[string]time.Time),
		nowFn:   nowFn,
	}
}

// CheckAndStore records nonce until now+ttl and returns true if already active.
func (m *MemoryNonceStore) CheckAndStore(_ context.Context, nonce string, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.nowFn()
	for k, exp := range m.entries {
		if !now.Before(exp) {
			delete(m.entries, k)
		}
	}
	if exp, exists := m.entries[nonce]; exists && now.Before(exp) {
		return true, nil
	}
	m.entries[nonce] = now.Add(ttl)
	return false, nil
}

// ReplayGuard validates X-Timestamp and X-Nonce headers to block replay attacks.
func ReplayGuard(store NonceStore, window time.Duration, nowFn func() time.Time) kratosmiddleware.Middleware {
	if window <= 0 {
		window = 5 * time.Minute
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return func(handler kratosmiddleware.Handler) kratosmiddleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			tr, ok := transport.FromServerContext(ctx)
			if !ok {
				return handler(ctx, req)
			}
			nonce := tr.RequestHeader().Get("X-Nonce")
			tsStr := tr.RequestHeader().Get("X-Timestamp")
			if nonce == "" || tsStr == "" {
				return nil, commonv1.ErrorErrorReasonReplayDetected("missing replay headers")
			}
			tsSec, err := strconv.ParseInt(tsStr, 10, 64)
			if err != nil {
				return nil, commonv1.ErrorErrorReasonReplayDetected("invalid X-Timestamp")
			}
			now := nowFn()
			diff := now.Sub(time.Unix(tsSec, 0))
			if diff < 0 {
				diff = -diff
			}
			if diff > window {
				return nil, commonv1.ErrorErrorReasonReplayDetected("request timestamp outside window")
			}
			seen, err := store.CheckAndStore(ctx, nonce, window)
			if err != nil {
				return nil, err
			}
			if seen {
				return nil, commonv1.ErrorErrorReasonReplayDetected("duplicate nonce")
			}
			return handler(ctx, req)
		}
	}
}

// BBRRateLimit returns Kratos' adaptive BBR overload protection middleware
// wrapped with unified Prometheus RED + BBR counters and OpenTelemetry tracing
// spans (REQ-13.2 / DT-006).
func BBRRateLimit() kratosmiddleware.Middleware {
	inner := ratelimit.Server()
	return func(handler kratosmiddleware.Handler) kratosmiddleware.Handler {
		limited := inner(handler)
		return func(ctx context.Context, req any) (any, error) {
			start := time.Now()
			spanCtx, span := startRequestSpan(ctx)
			resp, err := limited(spanCtx, req)
			bbrRejected := false
			if err != nil {
				if se := kratoserrors.FromError(err); se != nil && se.Code == 429 {
					bbrRejected = true
				}
			}
			recordRequestObservability(spanCtx, start, err, bbrRejected)
			finishRequestSpan(span, err)
			return resp, err
		}
	}
}

var sensitiveFieldNames = map[string]struct{}{
	"token":       {},
	"play_token":  {},
	"secret":      {},
	"password":    {},
	"auth_key":    {},
	"private_key": {},
	"phone":       {},
}

// SanitizeAuditFields masks sensitive fields and phone numbers before logging.
func SanitizeAuditFields(fields map[string]string) map[string]string {
	out := make(map[string]string, len(fields))
	for k, v := range fields {
		lower := strings.ToLower(k)
		if _, sensitive := sensitiveFieldNames[lower]; sensitive || strings.Contains(lower, "secret") || strings.Contains(lower, "key") {
			out[k] = MaskValue(v)
			continue
		}
		out[k] = v
	}
	return out
}

// MaskValue masks a string keeping at most 2 prefix and 2 suffix characters.
func MaskValue(v string) string {
	if len(v) <= 4 {
		return "****"
	}
	return v[:2] + "****" + v[len(v)-2:]
}
