// Package auth 提供无状态 JWT（HS256 / RS256 + JWKS）本地验签与 jti 黑名单增量订阅能力，
// 供 danmaku-edge 等边缘长连接网关直接校验证书与撤销态，避免高频握手回源中心网关。
package auth

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Config 控制 JWT 本地验签与 JWKS 缓存行为。
type Config struct {
	Secret          string
	Issuer          string
	Audience        string
	RoleClaim       string
	JWKSURI         string
	JWKSRefresh     time.Duration
	PublicKeyPEM    string
	CheckRedisJTI   bool
}

// Claims 是验签通过后解析出的核心用户身份信息。
type Claims struct {
	UID       string
	Role      string
	JTI       string
	ExpiresAt time.Time
}

type Verifier struct {
	cfg        Config
	httpClient *http.Client
	staticRSA  *rsa.PublicKey

	mu          sync.RWMutex
	jwksKeys    map[string]*rsa.PublicKey
	lastFetched time.Time

	revokeMu    sync.RWMutex
	revokedJTIs map[string]time.Time
}

// NewVerifier 构造本地 JWT 验签器。
func NewVerifier(cfg Config) *Verifier {
	if cfg.Issuer == "" {
		cfg.Issuer = "auth-service"
	}
	if cfg.Audience == "" {
		cfg.Audience = "api"
	}
	if cfg.RoleClaim == "" {
		cfg.RoleClaim = "role"
	}
	if cfg.JWKSRefresh <= 0 {
		cfg.JWKSRefresh = 5 * time.Minute
	}

	v := &Verifier{
		cfg:         cfg,
		httpClient:  &http.Client{Timeout: 3 * time.Second},
		jwksKeys:    make(map[string]*rsa.PublicKey),
		revokedJTIs: make(map[string]time.Time),
	}
	if strings.TrimSpace(cfg.PublicKeyPEM) != "" {
		if pub, err := parseRSAPublicPEM(cfg.PublicKeyPEM); err == nil {
			v.staticRSA = pub
		}
	}
	return v
}

// StartRevocationWatcher 订阅 auth-service 发布的 jti 与用户强退撤销消息，
// 并将撤销条目写入本地内存黑名单，降低高频握手时的 Redis 查询压力。
func (v *Verifier) StartRevocationWatcher(ctx context.Context, rdb *redis.Client, onUserRevoke func(uid string)) {
	if rdb == nil {
		return
	}
	sub := rdb.Subscribe(ctx, "auth:blacklist:revoke", "auth:user:revoke")
	go func() {
		defer func() { _ = sub.Close() }()
		ch := sub.Channel()
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				switch msg.Channel {
				case "auth:blacklist:revoke":
					v.recordRevokedJTI(msg.Payload)
				case "auth:user:revoke":
					if onUserRevoke != nil && strings.TrimSpace(msg.Payload) != "" {
						onUserRevoke(strings.TrimSpace(msg.Payload))
					}
				}
			case <-ticker.C:
				v.pruneExpiredRevocations()
			}
		}
	}()
}

func (v *Verifier) recordRevokedJTI(payload string) {
	jti := strings.TrimSpace(payload)
	ttl := 30 * time.Minute
	if idx := strings.IndexByte(payload, ':'); idx > 0 {
		jti = strings.TrimSpace(payload[:idx])
		if sec, err := strconv.Atoi(strings.TrimSpace(payload[idx+1:])); err == nil && sec > 0 {
			ttl = time.Duration(sec) * time.Second
		}
	}
	if jti == "" {
		return
	}
	v.revokeMu.Lock()
	v.revokedJTIs[jti] = time.Now().Add(ttl)
	v.revokeMu.Unlock()
}

func (v *Verifier) pruneExpiredRevocations() {
	now := time.Now()
	v.revokeMu.Lock()
	for jti, exp := range v.revokedJTIs {
		if now.After(exp) {
			delete(v.revokedJTIs, jti)
		}
	}
	v.revokeMu.Unlock()
}

// Verify 校验 JWT 签名、签发方、受众、有效期与 jti 撤销状态。
func (v *Verifier) Verify(ctx context.Context, rawToken string, rdb *redis.Client) (*Claims, error) {
	parts := strings.Split(strings.TrimSpace(rawToken), ".")
	if len(parts) != 3 {
		return nil, errors.New("invalid jwt format")
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("decode header: %w", err)
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, fmt.Errorf("parse header: %w", err)
	}

	signingInput := parts[0] + "." + parts[1]
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("decode signature: %w", err)
	}

	switch strings.ToUpper(header.Alg) {
	case "HS256":
		if strings.TrimSpace(v.cfg.Secret) == "" {
			return nil, errors.New("hmac secret not configured")
		}
		mac := hmac.New(sha256.New, []byte(v.cfg.Secret))
		mac.Write([]byte(signingInput))
		if !hmac.Equal(sig, mac.Sum(nil)) {
			return nil, errors.New("invalid hmac signature")
		}
	case "RS256":
		pub := v.resolveRSAPublicKey(ctx, header.Kid)
		if pub == nil {
			return nil, errors.New("rsa public key not available")
		}
		sum := sha256.Sum256([]byte(signingInput))
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
			return nil, errors.New("invalid rsa signature")
		}
	default:
		return nil, fmt.Errorf("unsupported jwt alg: %s", header.Alg)
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("decode payload: %w", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return nil, fmt.Errorf("parse payload: %w", err)
	}

	if v.cfg.Issuer != "" && stringClaim(payload, "iss") != v.cfg.Issuer {
		return nil, errors.New("invalid jwt issuer")
	}
	if v.cfg.Audience != "" && !hasAudience(payload["aud"], v.cfg.Audience) {
		return nil, errors.New("invalid jwt audience")
	}

	expUnix, ok := numericClaim(payload, "exp")
	if !ok || time.Now().Unix() >= expUnix {
		return nil, errors.New("jwt expired")
	}

	uid := strings.TrimSpace(stringClaim(payload, "sub"))
	if uid == "" {
		return nil, errors.New("missing subject uid")
	}
	role := strings.TrimSpace(stringClaim(payload, v.cfg.RoleClaim))
	if role == "" {
		role = "user"
	}
	jti := strings.TrimSpace(stringClaim(payload, "jti"))

	if jti != "" {
		if v.isLocallyRevoked(jti) {
			return nil, errors.New("token revoked")
		}
		if v.cfg.CheckRedisJTI && rdb != nil {
			if cnt, err := rdb.Exists(ctx, "auth:blacklist:"+jti).Result(); err == nil && cnt > 0 {
				v.recordRevokedJTI(jti + ":1800")
				return nil, errors.New("token blacklisted")
			}
		}
	}

	return &Claims{
		UID:       uid,
		Role:      role,
		JTI:       jti,
		ExpiresAt: time.Unix(expUnix, 0),
	}, nil
}

func (v *Verifier) isLocallyRevoked(jti string) bool {
	v.revokeMu.RLock()
	exp, ok := v.revokedJTIs[jti]
	v.revokeMu.RUnlock()
	return ok && time.Now().Before(exp)
}

func (v *Verifier) resolveRSAPublicKey(ctx context.Context, kid string) *rsa.PublicKey {
	if v.staticRSA != nil {
		return v.staticRSA
	}
	if strings.TrimSpace(v.cfg.JWKSURI) == "" {
		return nil
	}

	v.mu.RLock()
	keys := v.jwksKeys
	last := v.lastFetched
	v.mu.RUnlock()

	now := time.Now()
	needRefresh := len(keys) == 0 || now.Sub(last) >= v.cfg.JWKSRefresh
	if !needRefresh && kid != "" && keys[kid] == nil && now.Sub(last) >= 10*time.Second {
		needRefresh = true
	}

	if needRefresh {
		v.mu.Lock()
		now = time.Now()
		if len(v.jwksKeys) == 0 || now.Sub(v.lastFetched) >= v.cfg.JWKSRefresh ||
			(kid != "" && v.jwksKeys[kid] == nil && now.Sub(v.lastFetched) >= 10*time.Second) {
			v.lastFetched = now
			if fetched, err := v.fetchJWKS(ctx); err == nil && len(fetched) > 0 {
				v.jwksKeys = fetched
			}
		}
		keys = v.jwksKeys
		v.mu.Unlock()
	}

	if kid != "" {
		return keys[kid]
	}
	for _, pub := range keys {
		return pub
	}
	return nil
}

func (v *Verifier) fetchJWKS(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.cfg.JWKSURI, nil)
	if err != nil {
		return nil, err
	}
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("jwks status %d", resp.StatusCode)
	}

	var doc struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return nil, err
	}

	out := make(map[string]*rsa.PublicKey, len(doc.Keys))
	for _, k := range doc.Keys {
		if !strings.EqualFold(k.Kty, "RSA") || k.N == "" || k.E == "" {
			continue
		}
		nb, err1 := base64.RawURLEncoding.DecodeString(k.N)
		eb, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil {
			continue
		}
		n := new(big.Int).SetBytes(nb)
		e := int(new(big.Int).SetBytes(eb).Int64())
		if e <= 0 {
			continue
		}
		kid := k.Kid
		if kid == "" {
			kid = "default"
		}
		out[kid] = &rsa.PublicKey{N: n, E: e}
	}
	return out, nil
}

func parseRSAPublicPEM(raw string) (*rsa.PublicKey, error) {
	normalized := strings.ReplaceAll(raw, `\n`, "\n")
	block, _ := pem.Decode([]byte(normalized))
	if block == nil {
		return nil, errors.New("invalid pem block")
	}
	pubAny, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	pub, ok := pubAny.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("not an rsa public key")
	}
	return pub, nil
}

func stringClaim(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func numericClaim(m map[string]any, key string) (int64, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	default:
		return 0, false
	}
}

func hasAudience(raw any, target string) bool {
	switch aud := raw.(type) {
	case string:
		return aud == target
	case []any:
		for _, item := range aud {
			if s, ok := item.(string); ok && s == target {
				return true
			}
		}
	}
	return false
}
