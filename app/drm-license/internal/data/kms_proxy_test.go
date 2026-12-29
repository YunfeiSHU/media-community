package data_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	drmv1 "github.com/media-project/media-project/api/drm/v1"
	"github.com/media-project/media-project/app/drm-license/internal/data"
)

type testMTLSMaterials struct {
	caFile     string
	clientCert string
	clientKey  string
	serverTLS  *tls.Config
}

func generateTestMTLS(t *testing.T) testMTLSMaterials {
	t.Helper()
	dir := t.TempDir()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-drm-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	caFile := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatalf("write CA pem: %v", err)
	}

	issueCert := func(cn string, serial int64, isClient bool) (tls.Certificate, string, string) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate leaf key: %v", err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
			DNSNames:     []string{"localhost"},
		}
		if isClient {
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		} else {
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
		if err != nil {
			t.Fatalf("create leaf cert %s: %v", cn, err)
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatalf("marshal leaf key %s: %v", cn, err)
		}
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
		certFile := filepath.Join(dir, cn+".crt")
		keyFile := filepath.Join(dir, cn+".key")
		if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
			t.Fatalf("write cert: %v", err)
		}
		if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
			t.Fatalf("write key: %v", err)
		}
		pair, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			t.Fatalf("load keypair: %v", err)
		}
		return pair, certFile, keyFile
	}

	serverPair, _, _ := issueCert("kms-server", 2, false)
	_, clientCertFile, clientKeyFile := issueCert("drm-license-client", 3, true)

	clientCAPool := x509.NewCertPool()
	clientCAPool.AppendCertsFromPEM(caPEM)

	return testMTLSMaterials{
		caFile:     caFile,
		clientCert: clientCertFile,
		clientKey:  clientKeyFile,
		serverTLS: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{serverPair},
			ClientCAs:    clientCAPool,
			ClientAuth:   tls.RequireAndVerifyClientCert,
		},
	}
}

func TestCommercialKMSClient_MTLSWidevineFairPlayAndContentKey(t *testing.T) {
	mtls := generateTestMTLS(t)
	const (
		apiSecret  = "super-secret-kms-api-key-998877"
		tenantID   = "tenant-media-prod"
		wantKeyID  = "00112233445566778899aabbccddeeff"
		wantRawKey = "ffeeddccbbaa99887766554433221100"
	)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "missing mTLS client certificate", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+apiSecret ||
			r.Header.Get("X-API-Key") != apiSecret ||
			r.Header.Get("X-Tenant-ID") != tenantID {
			http.Error(w, "unauthorized api credentials", http.StatusForbidden)
			return
		}

		switch r.URL.Path {
		case "/widevine/license":
			if r.Header.Get("X-DRM-Scheme") != "widevine" || r.Header.Get("X-Video-ID") != "vid-prod-1" {
				http.Error(w, "bad widevine headers", http.StatusBadRequest)
				return
			}
			body, _ := io.ReadAll(r.Body)
			if string(body) != "wv-challenge-bytes" {
				http.Error(w, "unexpected challenge", http.StatusBadRequest)
				return
			}
			w.Header().Set("X-Key-ID", wantKeyID)
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("WIDEVINE_RAW_LICENSE_BLOB"))

		case "/fairplay/license":
			if r.Header.Get("X-DRM-Scheme") != "fairplay" || r.Header.Get("X-Video-ID") != "vid-prod-1" {
				http.Error(w, "bad fairplay headers", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"ckc":    base64.StdEncoding.EncodeToString([]byte("FAIRPLAY_CKC_PAYLOAD")),
				"key_id": wantKeyID,
			})

		case "/keys/vid-prod-1":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"key_id":      wantKeyID,
				"content_key": wantRawKey,
			})

		case "/keys/vid-bad-key":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"key_id":      "short",
				"content_key": "secret-plaintext-must-not-leak",
			})

		default:
			http.Error(w, "not found: "+apiSecret, http.StatusNotFound)
		}
	}))
	srv.TLS = mtls.serverTLS
	srv.StartTLS()
	defer srv.Close()

	client, err := data.NewCommercialKMSClient(data.CommercialKMSConfig{
		ProxyURL:     srv.URL,
		APIKey:       apiSecret,
		TenantID:     tenantID,
		MTLSCertFile: mtls.clientCert,
		MTLSKeyFile:  mtls.clientKey,
		CAFile:       mtls.caFile,
		Timeout:      3 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewCommercialKMSClient: %v", err)
	}

	ctx := context.Background()

	// 1. Widevine binary license over mTLS.
	wvLic, wvKID, err := client.RequestLicense(ctx, drmv1.DrmScheme_DRM_SCHEME_WIDEVINE, "vid-prod-1", []byte("wv-challenge-bytes"))
	if err != nil {
		t.Fatalf("Widevine RequestLicense failed: %v", err)
	}
	if string(wvLic) != "WIDEVINE_RAW_LICENSE_BLOB" || wvKID != wantKeyID {
		t.Fatalf("Widevine license = %q kid=%q, want WIDEVINE_RAW_LICENSE_BLOB / %s", string(wvLic), wvKID, wantKeyID)
	}

	// 2. FairPlay JSON CKC envelope over mTLS.
	fpLic, fpKID, err := client.RequestLicense(ctx, drmv1.DrmScheme_DRM_SCHEME_FAIRPLAY, "vid-prod-1", []byte("fp-spc-bytes"))
	if err != nil {
		t.Fatalf("FairPlay RequestLicense failed: %v", err)
	}
	if string(fpLic) != "FAIRPLAY_CKC_PAYLOAD" || fpKID != wantKeyID {
		t.Fatalf("FairPlay license = %q kid=%q, want FAIRPLAY_CKC_PAYLOAD / %s", string(fpLic), fpKID, wantKeyID)
	}

	// 3. Remote content key lookup (never local deterministic hash).
	kid, ckey, err := client.GetContentKey(ctx, "vid-prod-1")
	if err != nil {
		t.Fatalf("GetContentKey failed: %v", err)
	}
	if kid != wantKeyID || ckey != wantRawKey {
		t.Fatalf("GetContentKey = (%q, %q), want (%q, %q)", kid, ckey, wantKeyID, wantRawKey)
	}

	// 4. Error responses must never leak raw secrets or malformed key material.
	_, _, err = client.GetContentKey(ctx, "vid-bad-key")
	if err == nil {
		t.Fatal("expected error for malformed content key")
	}
	if strings.Contains(err.Error(), "secret-plaintext-must-not-leak") {
		t.Fatalf("error leaked raw content key: %v", err)
	}

	_, _, err = client.GetContentKey(ctx, "vid-missing")
	if err == nil {
		t.Fatal("expected error for 404 key lookup")
	}
	if strings.Contains(err.Error(), apiSecret) {
		t.Fatalf("error leaked API secret: %v", err)
	}

	// 5. Missing client cert against mTLS server must fail handshake.
	noCertClient, err := data.NewCommercialKMSClient(data.CommercialKMSConfig{
		ProxyURL: srv.URL,
		APIKey:   apiSecret,
		CAFile:   mtls.caFile,
		Timeout:  2 * time.Second,
	})
	if err != nil {
		t.Fatalf("construct non-mTLS client: %v", err)
	}
	if _, _, err := noCertClient.RequestLicense(ctx, drmv1.DrmScheme_DRM_SCHEME_WIDEVINE, "vid-prod-1", []byte("ch")); err == nil {
		t.Fatal("expected mTLS handshake failure when client cert is omitted")
	}
}

func TestValidateCommercialKMSConfig(t *testing.T) {
	if err := data.ValidateCommercialKMSConfig(data.CommercialKMSConfig{}); err == nil {
		t.Fatal("expected error when no proxy or scheme URLs configured")
	}
	if err := data.ValidateCommercialKMSConfig(data.CommercialKMSConfig{
		ProxyURL:     "https://kms.example.com",
		MTLSCertFile: "/etc/certs/client.crt",
	}); err == nil {
		t.Fatal("expected error for partial mTLS config")
	}
	if err := data.ValidateCommercialKMSConfig(data.CommercialKMSConfig{
		WidevineURL: "https://wv.example.com/license",
		FairPlayURL: "https://fp.example.com/ksm",
	}); err != nil {
		t.Fatalf("separate Widevine + FairPlay URLs should be valid: %v", err)
	}
}
