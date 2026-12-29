package middleware

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	kratosmiddleware "github.com/go-kratos/kratos/v2/middleware"
	"github.com/go-kratos/kratos/v2/transport"
)

const (
	// HeaderGeoRegion is overwritten by edge APISIX GeoIP rewrite rules (DT-003).
	HeaderGeoRegion = "X-Geo-Region"
	// HeaderGeoISP is overwritten by edge APISIX GeoIP rewrite rules (DT-003).
	HeaderGeoISP = "X-Geo-Isp"
)

type trustedGeoContextKey struct{}

// TrustedGeo captures gateway-authoritative client region & ISP attributes.
type TrustedGeo struct {
	Region string
	ISP    string
}

// WithTrustedGeo attaches gateway-injected Geo metadata to ctx.
func WithTrustedGeo(ctx context.Context, geo TrustedGeo) context.Context {
	return context.WithValue(ctx, trustedGeoContextKey{}, TrustedGeo{
		Region: strings.TrimSpace(geo.Region),
		ISP:    strings.TrimSpace(geo.ISP),
	})
}

// TrustedGeoFromContext retrieves gateway-injected Geo metadata from ctx.
func TrustedGeoFromContext(ctx context.Context) (TrustedGeo, bool) {
	geo, ok := ctx.Value(trustedGeoContextKey{}).(TrustedGeo)
	if !ok || (geo.Region == "" && geo.ISP == "") {
		return TrustedGeo{}, false
	}
	return geo, true
}

// TrustedGeoMiddleware reads gateway-injected X-Geo-Region and X-Geo-Isp headers
// into request context so BFF prefers authoritative gateway Geo over untrusted
// client query parameters (DT-003).
func TrustedGeoMiddleware() kratosmiddleware.Middleware {
	return func(handler kratosmiddleware.Handler) kratosmiddleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			if tr, ok := transport.FromServerContext(ctx); ok {
				region := strings.TrimSpace(tr.RequestHeader().Get(HeaderGeoRegion))
				isp := strings.TrimSpace(tr.RequestHeader().Get(HeaderGeoISP))
				if region != "" || isp != "" {
					ctx = WithTrustedGeo(ctx, TrustedGeo{Region: region, ISP: isp})
				}
			}
			return handler(ctx, req)
		}
	}
}

// QoeReportClaims binds a short-lived QoE report ticket issued by BFF to the
// authoritative dispatch context (session_id, resource_id, cdn_provider, region).
type QoeReportClaims struct {
	SessionID   string `json:"sid"`
	ResourceID  string `json:"rid"`
	CdnProvider string `json:"cdn"`
	Region      string `json:"reg"`
	ExpUnix     int64  `json:"exp"`
}

// SignQoeReportToken produces an HMAC-SHA256 signed token binding QoE reports
// to the BFF-dispatched (session_id, resource_id, cdn_provider, region).
func SignQoeReportToken(secret string, claims QoeReportClaims) (string, error) {
	if strings.TrimSpace(secret) == "" {
		return "", fmt.Errorf("qoe report signing secret is required")
	}
	if strings.TrimSpace(claims.SessionID) == "" || strings.TrimSpace(claims.ResourceID) == "" ||
		strings.TrimSpace(claims.CdnProvider) == "" || strings.TrimSpace(claims.Region) == "" {
		return "", fmt.Errorf("session_id, resource_id, cdn_provider and region are required")
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + "." + sig, nil
}

// VerifyQoeReportToken validates the signature and expiration of a QoE ticket.
func VerifyQoeReportToken(token, secret string, now time.Time) (QoeReportClaims, error) {
	var claims QoeReportClaims
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 2 {
		return claims, fmt.Errorf("invalid qoe report token format")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0]))
	expected := mac.Sum(nil)
	actual, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || !hmac.Equal(expected, actual) {
		return claims, fmt.Errorf("invalid qoe report token signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || json.Unmarshal(raw, &claims) != nil {
		return claims, fmt.Errorf("invalid qoe report token payload")
	}
	if claims.ExpUnix > 0 && now.Unix() > claims.ExpUnix {
		return claims, fmt.Errorf("qoe report token expired")
	}
	return claims, nil
}
