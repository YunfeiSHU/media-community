package auth

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func buildHS256Token(t *testing.T, secret string, payload map[string]any) string {
	t.Helper()
	return signToken(t, "HS256", "", payload, func(input string) []byte {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(input))
		return mac.Sum(nil)
	})
}

func buildRS256Token(t *testing.T, priv *rsa.PrivateKey, kid string, payload map[string]any) string {
	t.Helper()
	return signToken(t, "RS256", kid, payload, func(input string) []byte {
		sum := sha256.Sum256([]byte(input))
		sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, sum[:])
		if err != nil {
			t.Fatalf("sign rs256: %v", err)
		}
		return sig
	})
}

func signToken(t *testing.T, alg, kid string, payload map[string]any, signer func(string) []byte) string {
	t.Helper()
	header := map[string]string{"alg": alg, "typ": "JWT"}
	if kid != "" {
		header["kid"] = kid
	}
	hb, _ := json.Marshal(header)
	pb, _ := json.Marshal(payload)
	input := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(pb)
	sig := signer(input)
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestVerifier_HS256AndRevocation(t *testing.T) {
	const secret = "01234567890123456789012345678901"
	v := NewVerifier(Config{Secret: secret})

	token := buildHS256Token(t, secret, map[string]any{
		"iss":  "auth-service",
		"aud":  []string{"api"},
		"sub":  "uid-10",
		"role": "ADMIN",
		"jti":  "jti-10",
		"exp":  time.Now().Add(10 * time.Minute).Unix(),
	})

	claims, err := v.Verify(context.Background(), token, nil)
	if err != nil {
		t.Fatalf("Verify HS256 failed: %v", err)
	}
	if claims.UID != "uid-10" || claims.Role != "ADMIN" || claims.JTI != "jti-10" {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	// Simulate Pub/Sub jti revocation
	v.recordRevokedJTI("jti-10:300")
	if _, err := v.Verify(context.Background(), token, nil); err == nil {
		t.Fatal("expected revoked token to fail")
	}
}

func TestVerifier_RS256ViaJWKS(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nBytes := priv.PublicKey.N.Bytes()
		eBytes := big.NewInt(int64(priv.PublicKey.E)).Bytes()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"alg": "RS256",
				"kid": "edge-kid-1",
				"n":   base64.RawURLEncoding.EncodeToString(nBytes),
				"e":   base64.RawURLEncoding.EncodeToString(eBytes),
			}},
		})
	}))
	defer srv.Close()

	v := NewVerifier(Config{JWKSURI: srv.URL})
	token := buildRS256Token(t, priv, "edge-kid-1", map[string]any{
		"iss": "auth-service",
		"aud": "api",
		"sub": "uid-rs-22",
		"jti": "jti-rs-22",
		"exp": time.Now().Add(5 * time.Minute).Unix(),
	})

	claims, err := v.Verify(context.Background(), token, nil)
	if err != nil {
		t.Fatalf("Verify RS256 failed: %v", err)
	}
	if claims.UID != "uid-rs-22" || claims.Role != "user" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
}
