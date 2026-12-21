// Package cdn provides multi-CDN URL anti-hotlink signing abstractions.
//
// Secrets are never hard-coded: every signer is constructed from an injected
// SignerConfig and fails fast when the auth key is missing. Signing formulas
// bind the object path, expiry timestamp, random nonce/salt and user UID so a
// signed URL cannot be replayed for another resource or user.
package cdn

import (
	"crypto/md5"
	cryptorand "crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	// ErrEmptyAuthKey is returned when a signer is constructed without a key.
	ErrEmptyAuthKey = errors.New("cdn: auth key must be injected and non-empty")
	// ErrInvalidDomain is returned for empty or malformed CDN domains.
	ErrInvalidDomain = errors.New("cdn: invalid domain")
	// ErrInvalidPath is returned for empty or malformed object paths.
	ErrInvalidPath = errors.New("cdn: invalid object path")
	// ErrInvalidTTL is returned when ttl is not positive.
	ErrInvalidTTL = errors.New("cdn: ttl must be positive")
	// ErrInvalidUserUID is returned for unsafe user UID characters.
	ErrInvalidUserUID = errors.New("cdn: invalid user uid")
	// ErrMalformedURL is returned when a signed URL cannot be parsed.
	ErrMalformedURL = errors.New("cdn: malformed signed URL")
	// ErrDomainMismatch is returned when the URL host differs from the domain.
	ErrDomainMismatch = errors.New("cdn: signed URL domain mismatch")
	// ErrPathMismatch is returned when the URL path differs from objectPath.
	ErrPathMismatch = errors.New("cdn: signed URL path mismatch")
	// ErrUserMismatch is returned when the embedded UID differs from userUID.
	ErrUserMismatch = errors.New("cdn: signed URL user mismatch")
	// ErrMissingSignature is returned when the URL carries no signature.
	ErrMissingSignature = errors.New("cdn: signed URL is missing signature")
	// ErrInvalidSignature is returned when signature verification fails.
	ErrInvalidSignature = errors.New("cdn: invalid signature")
	// ErrExpiredSignature is returned when the signed URL has expired.
	ErrExpiredSignature = errors.New("cdn: signature expired")
)

// Signer issues and verifies short-lived anti-hotlink URLs for a CDN vendor.
type Signer interface {
	Sign(domain, objectPath, userUID string, ttl time.Duration) (signedURL string, expiresAtUnix int64, err error)
	Verify(domain, objectPath, userUID, signedURL string) error
}

// SignerConfig carries injected secrets and optional deterministic hooks.
// AuthKey must be supplied by the caller (environment/secret manager); no
// production default is embedded in this package. Salt is an optional custom
// salt mixed into the signing secret.
type SignerConfig struct {
	AuthKey string
	Salt    string
	// Now overrides time.Now for deterministic tests.
	Now func() time.Time
	// Rand overrides crypto/rand.Reader for deterministic nonce generation.
	Rand io.Reader
}

// TypeASigner implements an Aliyun CDN Type-A style signature:
//
//	https://<domain>/<path>?auth_key=<expires_ts>-<nonce>-<uid>-<md5>
//
// where md5 = md5("<path>-<expires_ts>-<nonce>-<uid>-<key[:salt]>").
type TypeASigner struct {
	secret  string
	now     func() time.Time
	rand    io.Reader
	nonceMu sync.Mutex
}

// NewTypeASigner constructs a Type-A signer from injected configuration.
func NewTypeASigner(cfg SignerConfig) (*TypeASigner, error) {
	if strings.TrimSpace(cfg.AuthKey) == "" {
		return nil, ErrEmptyAuthKey
	}
	return &TypeASigner{
		secret: buildSecret(cfg.AuthKey, cfg.Salt),
		now:    resolveNow(cfg.Now),
		rand:   resolveRand(cfg.Rand),
	}, nil
}

// Sign builds a Type-A signed URL with the requested TTL.
func (s *TypeASigner) Sign(domain, objectPath, userUID string, ttl time.Duration) (string, int64, error) {
	dom, err := normalizeDomain(domain)
	if err != nil {
		return "", 0, err
	}
	pathValue, err := normalizeObjectPath(objectPath)
	if err != nil {
		return "", 0, err
	}
	uid, err := normalizeUID(userUID)
	if err != nil {
		return "", 0, err
	}
	if ttl <= 0 {
		return "", 0, ErrInvalidTTL
	}

	expiresAt := s.now().Add(ttl).Unix()
	nonce, err := s.nextNonce()
	if err != nil {
		return "", 0, err
	}
	sig := typeASignature(s.secret, pathValue, expiresAt, nonce, uid)
	authKey := fmt.Sprintf("%d-%s-%s-%s", expiresAt, nonce, uid, sig)
	return fmt.Sprintf("https://%s%s?auth_key=%s", dom, pathValue, authKey), expiresAt, nil
}

// Verify checks domain, path, UID, expiry and the Type-A signature.
func (s *TypeASigner) Verify(domain, objectPath, userUID, signedURL string) error {
	dom, err := normalizeDomain(domain)
	if err != nil {
		return err
	}
	pathValue, err := normalizeObjectPath(objectPath)
	if err != nil {
		return err
	}
	uid, err := normalizeUID(userUID)
	if err != nil {
		return err
	}
	parsed, err := url.Parse(signedURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return ErrMalformedURL
	}
	if !strings.EqualFold(parsed.Host, dom) {
		return ErrDomainMismatch
	}
	if parsed.Path != pathValue {
		return ErrPathMismatch
	}
	authKey := parsed.Query().Get("auth_key")
	if authKey == "" {
		return ErrMissingSignature
	}
	parts := strings.Split(authKey, "-")
	if len(parts) < 4 || parts[0] == "" || parts[1] == "" || parts[len(parts)-1] == "" {
		return ErrInvalidSignature
	}
	tsRaw := parts[0]
	nonce := parts[1]
	sig := parts[len(parts)-1]
	embeddedUID := strings.Join(parts[2:len(parts)-1], "-")
	if embeddedUID != uid {
		return ErrUserMismatch
	}
	ts, err := strconv.ParseInt(tsRaw, 10, 64)
	if err != nil || ts <= 0 {
		return ErrInvalidSignature
	}
	if s.now().Unix() > ts {
		return ErrExpiredSignature
	}
	expected := typeASignature(s.secret, pathValue, ts, nonce, embeddedUID)
	if subtle.ConstantTimeCompare([]byte(expected), []byte(sig)) != 1 {
		return ErrInvalidSignature
	}
	return nil
}

func (s *TypeASigner) nextNonce() (string, error) {
	s.nonceMu.Lock()
	defer s.nonceMu.Unlock()
	return generateNonce(s.rand)
}

func typeASignature(secret, pathValue string, expiresAt int64, nonce, uid string) string {
	raw := fmt.Sprintf("%s-%d-%s-%s-%s", pathValue, expiresAt, nonce, uid, secret)
	sum := md5.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// TypeCSigner implements a Tencent/Wangsu CDN Type-C style signature:
//
//	https://<domain>/<hex_ts>/<md5>/<path>
//
// where md5 = md5("<path>:<hex_ts>:<uid>:<key[:salt]>").
type TypeCSigner struct {
	secret string
	now    func() time.Time
}

// NewTypeCSigner constructs a Type-C signer from injected configuration.
func NewTypeCSigner(cfg SignerConfig) (*TypeCSigner, error) {
	if strings.TrimSpace(cfg.AuthKey) == "" {
		return nil, ErrEmptyAuthKey
	}
	return &TypeCSigner{
		secret: buildSecret(cfg.AuthKey, cfg.Salt),
		now:    resolveNow(cfg.Now),
	}, nil
}

// Sign builds a Type-C signed URL with the requested TTL.
func (s *TypeCSigner) Sign(domain, objectPath, userUID string, ttl time.Duration) (string, int64, error) {
	dom, err := normalizeDomain(domain)
	if err != nil {
		return "", 0, err
	}
	pathValue, err := normalizeObjectPath(objectPath)
	if err != nil {
		return "", 0, err
	}
	uid, err := normalizeUID(userUID)
	if err != nil {
		return "", 0, err
	}
	if ttl <= 0 {
		return "", 0, ErrInvalidTTL
	}

	expiresAt := s.now().Add(ttl).Unix()
	hexTS := strconv.FormatInt(expiresAt, 16)
	sig := typeCSignature(s.secret, pathValue, hexTS, uid)
	trimmedPath := strings.TrimPrefix(pathValue, "/")
	return fmt.Sprintf("https://%s/%s/%s/%s", dom, hexTS, sig, trimmedPath), expiresAt, nil
}

// Verify checks domain, path, UID, expiry and the Type-C signature.
func (s *TypeCSigner) Verify(domain, objectPath, userUID, signedURL string) error {
	dom, err := normalizeDomain(domain)
	if err != nil {
		return err
	}
	pathValue, err := normalizeObjectPath(objectPath)
	if err != nil {
		return err
	}
	uid, err := normalizeUID(userUID)
	if err != nil {
		return err
	}
	parsed, err := url.Parse(signedURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return ErrMalformedURL
	}
	if !strings.EqualFold(parsed.Host, dom) {
		return ErrDomainMismatch
	}
	segments := strings.SplitN(strings.TrimPrefix(parsed.Path, "/"), "/", 3)
	if len(segments) != 3 || segments[0] == "" || segments[1] == "" {
		return ErrInvalidSignature
	}
	hexTS := segments[0]
	sig := segments[1]
	embeddedPath := "/" + segments[2]
	if embeddedPath != pathValue {
		return ErrPathMismatch
	}
	ts, err := strconv.ParseInt(hexTS, 16, 64)
	if err != nil || ts <= 0 {
		return ErrInvalidSignature
	}
	if s.now().Unix() > ts {
		return ErrExpiredSignature
	}
	expected := typeCSignature(s.secret, pathValue, hexTS, uid)
	if subtle.ConstantTimeCompare([]byte(expected), []byte(sig)) != 1 {
		return ErrInvalidSignature
	}
	return nil
}

func typeCSignature(secret, pathValue, hexTS, uid string) string {
	raw := fmt.Sprintf("%s:%s:%s:%s", pathValue, hexTS, uid, secret)
	sum := md5.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// Registry maps provider names to injected signer implementations.
type Registry struct {
	mu      sync.RWMutex
	signers map[string]Signer
}

// NewRegistry constructs an empty signer registry.
func NewRegistry() *Registry {
	return &Registry{signers: make(map[string]Signer)}
}

// Register adds a signer for provider. Duplicate names or invalid inputs error.
func (r *Registry) Register(provider string, signer Signer) error {
	name := strings.TrimSpace(provider)
	if name == "" {
		return errors.New("cdn: provider name must not be empty")
	}
	if signer == nil {
		return errors.New("cdn: signer must not be nil")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.signers == nil {
		r.signers = make(map[string]Signer)
	}
	if _, exists := r.signers[name]; exists {
		return fmt.Errorf("cdn: signer for provider %q already registered", name)
	}
	r.signers[name] = signer
	return nil
}

// Get returns the signer registered for provider.
func (r *Registry) Get(provider string) (Signer, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	signer, ok := r.signers[strings.TrimSpace(provider)]
	return signer, ok
}

// NormalizeCacheKey converts a signed or unsigned CDN URL into a canonical
// object path suitable for a shared edge cache key. It strips query strings
// carrying Type-A auth/nonce parameters (auth_key, sign, t, token, uid, rand,
// etc.) and removes the Type-C /<hex_ts>/<md5>/ signature path prefix while
// preserving the underlying object path.
func NormalizeCacheKey(rawURL string) (string, error) {
	value := strings.TrimSpace(rawURL)
	if value == "" {
		return "", ErrMalformedURL
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrMalformedURL, err)
	}
	if parsed.Scheme != "" {
		if !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https") {
			return "", ErrMalformedURL
		}
		if parsed.Host == "" {
			return "", ErrMalformedURL
		}
	}
	objectPath := parsed.Path
	if objectPath == "" {
		return "", ErrInvalidPath
	}
	if strings.ContainsAny(objectPath, " \t\r\n") {
		return "", ErrInvalidPath
	}

	trimmed := strings.TrimPrefix(objectPath, "/")
	segments := strings.Split(trimmed, "/")
	if len(segments) >= 3 && isHexSegment(segments[0], 1, 16) && isHexSegment(segments[1], 32, 32) {
		objectPath = "/" + strings.Join(segments[2:], "/")
	}

	cleaned := path.Clean(objectPath)
	if cleaned == "." || cleaned == "/" || cleaned == "" {
		return "", ErrInvalidPath
	}
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	return cleaned, nil
}

func isHexSegment(value string, minLen, maxLen int) bool {
	if len(value) < minLen || len(value) > maxLen {
		return false
	}
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		case r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return true
}

func buildSecret(authKey, salt string) string {
	if salt == "" {
		return authKey
	}
	return authKey + ":" + salt
}

func resolveNow(now func() time.Time) func() time.Time {
	if now == nil {
		return time.Now
	}
	return now
}

func resolveRand(reader io.Reader) io.Reader {
	if reader == nil {
		return cryptorand.Reader
	}
	return reader
}

func generateNonce(reader io.Reader) (string, error) {
	buf := make([]byte, 8)
	if _, err := io.ReadFull(reader, buf); err != nil {
		return "", fmt.Errorf("cdn: generate nonce: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func normalizeDomain(domain string) (string, error) {
	value := strings.TrimSpace(domain)
	if value == "" {
		return "", ErrInvalidDomain
	}
	if strings.Contains(value, "://") {
		parsed, err := url.Parse(value)
		if err != nil || parsed.Host == "" {
			return "", ErrInvalidDomain
		}
		if parsed.Path != "" && parsed.Path != "/" {
			return "", ErrInvalidDomain
		}
		value = parsed.Host
	}
	value = strings.TrimSuffix(value, "/")
	if value == "" || strings.ContainsAny(value, "/?# \t\r\n") {
		return "", ErrInvalidDomain
	}
	return value, nil
}

func normalizeObjectPath(objectPath string) (string, error) {
	value := strings.TrimSpace(objectPath)
	if value == "" || strings.ContainsAny(value, "?# \t\r\n") {
		return "", ErrInvalidPath
	}
	if !strings.HasPrefix(value, "/") {
		value = "/" + value
	}
	return value, nil
}

func normalizeUID(userUID string) (string, error) {
	value := strings.TrimSpace(userUID)
	if value == "" {
		return "0", nil
	}
	if len(value) > 128 {
		return "", ErrInvalidUserUID
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '-' || r == '_' || r == '.' || r == '@' || r == ':':
		default:
			return "", ErrInvalidUserUID
		}
	}
	return value, nil
}
