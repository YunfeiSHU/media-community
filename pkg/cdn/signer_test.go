package cdn_test

import (
	"bytes"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/media-project/media-project/pkg/cdn"
)

func fixedClock(t *time.Time) func() time.Time {
	return func() time.Time { return *t }
}

func TestTypeASigner_SignVerifyAndBindings(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := now
	signer, err := cdn.NewTypeASigner(cdn.SignerConfig{
		AuthKey: "unit-test-auth-key-a",
		Salt:    "unit-test-salt-a",
		Now:     fixedClock(&clock),
		Rand:    bytes.NewReader([]byte{0, 1, 2, 3, 4, 5, 6, 7}),
	})
	if err != nil {
		t.Fatalf("NewTypeASigner failed: %v", err)
	}

	const (
		domain = "aliyun-cdn.test"
		path   = "/vod/demo/master.mpd"
		uid    = "user-1"
		ttl    = 10 * time.Minute
	)
	signedURL, expiresAt, err := signer.Sign(domain, path, uid, ttl)
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}
	wantExpires := now.Add(ttl).Unix()
	if expiresAt != wantExpires {
		t.Fatalf("expiresAt = %d, want %d", expiresAt, wantExpires)
	}
	prefix := "https://aliyun-cdn.test/vod/demo/master.mpd?auth_key="
	if !strings.HasPrefix(signedURL, prefix) {
		t.Fatalf("unexpected Type-A URL: %s", signedURL)
	}
	authKey := strings.TrimPrefix(signedURL, prefix)
	if !strings.HasPrefix(authKey, strconv.FormatInt(wantExpires, 10)+"-0001020304050607-user-1-") {
		t.Fatalf("unexpected auth_key structure: %s", authKey)
	}
	parts := strings.Split(authKey, "-")
	if len(parts) != 5 {
		t.Fatalf("expected 5 hyphen-separated parts for uid with hyphen, got %d: %s", len(parts), authKey)
	}
	if len(parts[4]) != 32 {
		t.Fatalf("expected md5 signature length 32, got %d", len(parts[4]))
	}
	if strings.Contains(signedURL, "unit-test-auth-key-a") || strings.Contains(signedURL, "unit-test-salt-a") {
		t.Fatalf("signed URL leaked secret material: %s", signedURL)
	}

	if err := signer.Verify(domain, path, uid, signedURL); err != nil {
		t.Fatalf("Verify failed for valid URL: %v", err)
	}
	// Additional HEVC query parameters must not break verification.
	if err := signer.Verify(domain, path, uid, signedURL+"&codec=h265"); err != nil {
		t.Fatalf("Verify should ignore extra query params: %v", err)
	}
	if err := signer.Verify("other-cdn.test", path, uid, signedURL); !errors.Is(err, cdn.ErrDomainMismatch) {
		t.Fatalf("expected ErrDomainMismatch, got %v", err)
	}
	if err := signer.Verify(domain, "/vod/demo/other.mpd", uid, signedURL); !errors.Is(err, cdn.ErrPathMismatch) {
		t.Fatalf("expected ErrPathMismatch, got %v", err)
	}
	if err := signer.Verify(domain, path, "user-2", signedURL); !errors.Is(err, cdn.ErrUserMismatch) {
		t.Fatalf("expected ErrUserMismatch, got %v", err)
	}
	tampered := strings.Replace(signedURL, parts[4], strings.Repeat("0", 32), 1)
	if err := signer.Verify(domain, path, uid, tampered); !errors.Is(err, cdn.ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature for tampered md5, got %v", err)
	}
	if err := signer.Verify(domain, path, uid, "https://aliyun-cdn.test/vod/demo/master.mpd"); !errors.Is(err, cdn.ErrMissingSignature) {
		t.Fatalf("expected ErrMissingSignature, got %v", err)
	}

	// Once the clock passes expiresAtUnix, verification fails.
	clock = now.Add(ttl + time.Second)
	if err := signer.Verify(domain, path, uid, signedURL); !errors.Is(err, cdn.ErrExpiredSignature) {
		t.Fatalf("expected ErrExpiredSignature, got %v", err)
	}
}

func TestTypeASigner_CustomSaltAndKeyChangeSignature(t *testing.T) {
	now := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	clock := now
	baseRand := func() *bytes.Reader {
		return bytes.NewReader([]byte{9, 8, 7, 6, 5, 4, 3, 2})
	}
	sign := func(key, salt string) string {
		signer, err := cdn.NewTypeASigner(cdn.SignerConfig{
			AuthKey: key,
			Salt:    salt,
			Now:     fixedClock(&clock),
			Rand:    baseRand(),
		})
		if err != nil {
			t.Fatalf("NewTypeASigner failed: %v", err)
		}
		urlValue, _, err := signer.Sign("cdn.test", "/vod/a.mpd", "u1", 5*time.Minute)
		if err != nil {
			t.Fatalf("Sign failed: %v", err)
		}
		return urlValue
	}

	baseURL := sign("key-a", "")
	saltURL := sign("key-a", "custom-salt")
	otherKeyURL := sign("key-b", "")
	if baseURL == saltURL {
		t.Fatalf("custom salt must change signature: %s", baseURL)
	}
	if baseURL == otherKeyURL {
		t.Fatalf("different auth key must change signature: %s", baseURL)
	}

	// Normalization: domain scheme/trailing slash and path without leading slash.
	signer, err := cdn.NewTypeASigner(cdn.SignerConfig{
		AuthKey: "key-a",
		Now:     fixedClock(&clock),
		Rand:    baseRand(),
	})
	if err != nil {
		t.Fatalf("NewTypeASigner failed: %v", err)
	}
	normalized, _, err := signer.Sign("https://cdn.test/", "vod/a.mpd", "u1", 5*time.Minute)
	if err != nil {
		t.Fatalf("Sign normalized failed: %v", err)
	}
	if !strings.HasPrefix(normalized, "https://cdn.test/vod/a.mpd?auth_key=") {
		t.Fatalf("unexpected normalized URL: %s", normalized)
	}
}

func TestTypeCSigner_SignVerifyAndBindings(t *testing.T) {
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	clock := now
	signer, err := cdn.NewTypeCSigner(cdn.SignerConfig{
		AuthKey: "unit-test-auth-key-c",
		Salt:    "unit-test-salt-c",
		Now:     fixedClock(&clock),
	})
	if err != nil {
		t.Fatalf("NewTypeCSigner failed: %v", err)
	}

	const (
		domain = "tencent-cdn.test"
		path   = "/vod/demo/master.m3u8"
		uid    = "user-9"
		ttl    = 8 * time.Minute
	)
	signedURL, expiresAt, err := signer.Sign(domain, path, uid, ttl)
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}
	wantExpires := now.Add(ttl).Unix()
	if expiresAt != wantExpires {
		t.Fatalf("expiresAt = %d, want %d", expiresAt, wantExpires)
	}
	pattern := regexp.MustCompile(`^https://tencent-cdn\.test/[0-9a-f]+/[0-9a-f]{32}/vod/demo/master\.m3u8$`)
	if !pattern.MatchString(signedURL) {
		t.Fatalf("unexpected Type-C URL shape: %s", signedURL)
	}
	wantHexTS := strconv.FormatInt(expiresAt, 16)
	if !strings.HasPrefix(signedURL, "https://tencent-cdn.test/"+wantHexTS+"/") {
		t.Fatalf("Type-C URL must embed lowercase hex timestamp %s: %s", wantHexTS, signedURL)
	}
	if strings.Contains(signedURL, "unit-test-auth-key-c") || strings.Contains(signedURL, "unit-test-salt-c") {
		t.Fatalf("signed URL leaked secret material: %s", signedURL)
	}

	if err := signer.Verify(domain, path, uid, signedURL); err != nil {
		t.Fatalf("Verify failed for valid URL: %v", err)
	}
	// Extra query parameters (HEVC selection) must not break verification.
	if err := signer.Verify(domain, path, uid, signedURL+"?codec=h265"); err != nil {
		t.Fatalf("Verify should ignore extra query params: %v", err)
	}
	if err := signer.Verify("other-cdn.test", path, uid, signedURL); !errors.Is(err, cdn.ErrDomainMismatch) {
		t.Fatalf("expected ErrDomainMismatch, got %v", err)
	}
	if err := signer.Verify(domain, "/vod/demo/other.m3u8", uid, signedURL); !errors.Is(err, cdn.ErrPathMismatch) {
		t.Fatalf("expected ErrPathMismatch, got %v", err)
	}
	if err := signer.Verify(domain, path, "user-10", signedURL); !errors.Is(err, cdn.ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature for wrong UID, got %v", err)
	}
	tampered := strings.Replace(signedURL, "/vod/demo/master.m3u8", "/vod/demo/evil.m3u8", 1)
	if err := signer.Verify(domain, path, uid, tampered); !errors.Is(err, cdn.ErrPathMismatch) {
		t.Fatalf("expected ErrPathMismatch for tampered path, got %v", err)
	}
	parts := strings.Split(strings.TrimPrefix(signedURL, "https://tencent-cdn.test/"), "/")
	if len(parts) < 3 {
		t.Fatalf("unexpected Type-C path segments: %s", signedURL)
	}
	badSig := strings.Replace(signedURL, parts[1], strings.Repeat("f", 32), 1)
	if err := signer.Verify(domain, path, uid, badSig); !errors.Is(err, cdn.ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature for tampered md5, got %v", err)
	}

	clock = now.Add(ttl + time.Second)
	if err := signer.Verify(domain, path, uid, signedURL); !errors.Is(err, cdn.ErrExpiredSignature) {
		t.Fatalf("expected ErrExpiredSignature, got %v", err)
	}
}

func TestSigners_RejectMissingConfigAndInvalidInput(t *testing.T) {
	if _, err := cdn.NewTypeASigner(cdn.SignerConfig{}); !errors.Is(err, cdn.ErrEmptyAuthKey) {
		t.Fatalf("expected ErrEmptyAuthKey from NewTypeASigner, got %v", err)
	}
	if _, err := cdn.NewTypeCSigner(cdn.SignerConfig{AuthKey: "   "}); !errors.Is(err, cdn.ErrEmptyAuthKey) {
		t.Fatalf("expected ErrEmptyAuthKey from NewTypeCSigner, got %v", err)
	}

	now := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	clock := now
	signerA, err := cdn.NewTypeASigner(cdn.SignerConfig{
		AuthKey: "unit-test-key",
		Now:     fixedClock(&clock),
		Rand:    bytes.NewReader(make([]byte, 16)),
	})
	if err != nil {
		t.Fatalf("NewTypeASigner failed: %v", err)
	}
	signerC, err := cdn.NewTypeCSigner(cdn.SignerConfig{AuthKey: "unit-test-key", Now: fixedClock(&clock)})
	if err != nil {
		t.Fatalf("NewTypeCSigner failed: %v", err)
	}

	for name, signer := range map[string]cdn.Signer{"typeA": signerA, "typeC": signerC} {
		if _, _, err := signer.Sign("", "/a.mpd", "u1", time.Minute); !errors.Is(err, cdn.ErrInvalidDomain) {
			t.Fatalf("%s: expected ErrInvalidDomain, got %v", name, err)
		}
		if _, _, err := signer.Sign("cdn.test", "", "u1", time.Minute); !errors.Is(err, cdn.ErrInvalidPath) {
			t.Fatalf("%s: expected ErrInvalidPath, got %v", name, err)
		}
		if _, _, err := signer.Sign("cdn.test", "/a.mpd", "bad uid", time.Minute); !errors.Is(err, cdn.ErrInvalidUserUID) {
			t.Fatalf("%s: expected ErrInvalidUserUID, got %v", name, err)
		}
		if _, _, err := signer.Sign("cdn.test", "/a.mpd", "u1", 0); !errors.Is(err, cdn.ErrInvalidTTL) {
			t.Fatalf("%s: expected ErrInvalidTTL, got %v", name, err)
		}
		if err := signer.Verify("cdn.test", "/a.mpd", "u1", "://bad"); !errors.Is(err, cdn.ErrMalformedURL) {
			t.Fatalf("%s: expected ErrMalformedURL, got %v", name, err)
		}
		if err := signer.Verify("cdn.test", "/a.mpd", "u1", "http://cdn.test/a.mpd?auth_key=x"); !errors.Is(err, cdn.ErrMalformedURL) {
			t.Fatalf("%s: expected ErrMalformedURL for http, got %v", name, err)
		}
	}
}

func TestNormalizeCacheKey_TypeAAndTypeC(t *testing.T) {
	now := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
	clock := now
	signerA, err := cdn.NewTypeASigner(cdn.SignerConfig{
		AuthKey: "unit-test-key-a",
		Now:     fixedClock(&clock),
		Rand:    bytes.NewReader([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}),
	})
	if err != nil {
		t.Fatalf("NewTypeASigner failed: %v", err)
	}
	signerC, err := cdn.NewTypeCSigner(cdn.SignerConfig{
		AuthKey: "unit-test-key-c",
		Now:     fixedClock(&clock),
	})
	if err != nil {
		t.Fatalf("NewTypeCSigner failed: %v", err)
	}

	const objectPath = "/live/room_1_720p.m3u8"
	signedA1, _, err := signerA.Sign("aliyun-cdn.test", objectPath, "viewer-1", 5*time.Minute)
	if err != nil {
		t.Fatalf("Type-A Sign failed: %v", err)
	}
	signedA2, _, err := signerA.Sign("aliyun-cdn.test", objectPath, "viewer-2", 5*time.Minute)
	if err != nil {
		t.Fatalf("Type-A Sign for second viewer failed: %v", err)
	}
	signedC, _, err := signerC.Sign("tencent-cdn.test", objectPath, "viewer-3", 5*time.Minute)
	if err != nil {
		t.Fatalf("Type-C Sign failed: %v", err)
	}

	cases := []struct {
		name string
		raw  string
	}{
		{name: "type-a viewer 1", raw: signedA1},
		{name: "type-a viewer 2", raw: signedA2},
		{name: "type-c", raw: signedC},
		{
			name: "type-a explicit auth and random params",
			raw:  "https://cdn.example.com/live/room_1_720p.m3u8?auth_key=123-abc-0-def&sign=xyz&t=999&token=tok&uid=u1&rand=17",
		},
		{
			name: "type-a query only sign params",
			raw:  "https://cdn.example.com/live/room_1_720p.m3u8?sign=abc&t=1700000000",
		},
		{
			name: "type-c uppercase hex",
			raw:  "https://cdn.example.com/65F0A1B2/0123456789ABCDEF0123456789ABCDEF/live/room_1_720p.m3u8?token=x",
		},
		{
			name: "relative object path",
			raw:  "/live/room_1_720p.m3u8?auth_key=ignored",
		},
		{
			name: "without leading slash",
			raw:  "live/room_1_720p.m3u8?rand=ignored",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := cdn.NormalizeCacheKey(tc.raw)
			if err != nil {
				t.Fatalf("NormalizeCacheKey(%q) failed: %v", tc.raw, err)
			}
			if got != objectPath {
				t.Fatalf("NormalizeCacheKey(%q) = %q, want %q", tc.raw, got, objectPath)
			}
		})
	}

	if got, err := cdn.NormalizeCacheKey(signedA1); err != nil || got != objectPath {
		t.Fatalf("Type-A normalized key = %q err=%v", got, err)
	}
	if got, err := cdn.NormalizeCacheKey(signedC); err != nil || got != objectPath {
		t.Fatalf("Type-C normalized key = %q err=%v", got, err)
	}
}

func TestNormalizeCacheKey_Errors(t *testing.T) {
	if _, err := cdn.NormalizeCacheKey(""); !errors.Is(err, cdn.ErrMalformedURL) {
		t.Fatalf("expected ErrMalformedURL for empty input, got %v", err)
	}
	if _, err := cdn.NormalizeCacheKey("   "); !errors.Is(err, cdn.ErrMalformedURL) {
		t.Fatalf("expected ErrMalformedURL for blank input, got %v", err)
	}
	if _, err := cdn.NormalizeCacheKey("https://cdn.test"); !errors.Is(err, cdn.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for missing path, got %v", err)
	}
	if _, err := cdn.NormalizeCacheKey("ftp://cdn.test/live/a.m3u8"); !errors.Is(err, cdn.ErrMalformedURL) {
		t.Fatalf("expected ErrMalformedURL for unsupported scheme, got %v", err)
	}
	if _, err := cdn.NormalizeCacheKey("https://cdn.test/"); !errors.Is(err, cdn.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for root path, got %v", err)
	}
	if _, err := cdn.NormalizeCacheKey("https://cdn.test/0123456789abcdef/0123456789abcdef0123456789abcdef/"); !errors.Is(err, cdn.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for Type-C signature with empty object path, got %v", err)
	}
}

func TestTypeASigner_NonceRandomizationAndAnonymousUID(t *testing.T) {
	now := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	clock := now
	signer, err := cdn.NewTypeASigner(cdn.SignerConfig{
		AuthKey: "unit-test-key-a",
		Now:     fixedClock(&clock),
	})
	if err != nil {
		t.Fatalf("NewTypeASigner failed: %v", err)
	}
	first, _, err := signer.Sign("cdn-a.test", "/a.mpd", "", 5*time.Minute)
	if err != nil {
		t.Fatalf("first Sign failed: %v", err)
	}
	second, _, err := signer.Sign("cdn-a.test", "/a.mpd", "", 5*time.Minute)
	if err != nil {
		t.Fatalf("second Sign failed: %v", err)
	}
	if first == second {
		t.Fatalf("expected random nonce to produce different signed URLs: %s", first)
	}
	if !strings.Contains(first, "-0-") {
		t.Fatalf("expected anonymous UID normalized to 0 in %s", first)
	}
	if err := signer.Verify("cdn-a.test", "/a.mpd", "", first); err != nil {
		t.Fatalf("Verify anonymous UID failed: %v", err)
	}
	if err := signer.Verify("cdn-a.test", "/a.mpd", "", second); err != nil {
		t.Fatalf("Verify second anonymous UID failed: %v", err)
	}
}

func TestRegistry_RegisterAndGet(t *testing.T) {
	registry := cdn.NewRegistry()
	signer, err := cdn.NewTypeASigner(cdn.SignerConfig{AuthKey: "unit-test-key"})
	if err != nil {
		t.Fatalf("NewTypeASigner failed: %v", err)
	}
	if err := registry.Register("aliyun", signer); err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	if got, ok := registry.Get("aliyun"); !ok || got != signer {
		t.Fatalf("Get returned (%v, %v), want registered signer", got, ok)
	}
	if _, ok := registry.Get("missing"); ok {
		t.Fatalf("expected missing provider to return false")
	}
	if err := registry.Register("aliyun", signer); err == nil {
		t.Fatalf("expected duplicate registration to fail")
	}
	if err := registry.Register("", signer); err == nil {
		t.Fatalf("expected empty provider registration to fail")
	}
	if err := registry.Register("tencent", nil); err == nil {
		t.Fatalf("expected nil signer registration to fail")
	}
	var nilRegistry *cdn.Registry
	if _, ok := nilRegistry.Get("aliyun"); ok {
		t.Fatalf("expected nil registry Get to return false")
	}
}
