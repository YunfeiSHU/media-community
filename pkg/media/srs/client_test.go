package srs_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/media-project/media-project/pkg/media/srs"
)

func TestSRSClient_ExtractKeyWebhookHMACAndKick(t *testing.T) {
	if got := srs.ExtractStreamKey("?key=sk_123&vhost=__defaultVhost__"); got != "sk_123" {
		t.Fatalf("unexpected extracted key: %q", got)
	}

	body := []byte(`{"action":"on_publish"}`)
	mac := hmac.New(sha256.New, []byte("hook-sec"))
	mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))
	if !srs.VerifyWebhookHMAC("hook-sec", body, sig) {
		t.Fatalf("valid HMAC failed")
	}
	if srs.VerifyWebhookHMAC("hook-sec", body, "bad") {
		t.Fatalf("invalid HMAC passed")
	}

	var kickedPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kickedPath = r.Method + " " + r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	c := srs.NewClient(ts.URL)
	if err := c.KickClient(context.Background(), "cid-99"); err != nil {
		t.Fatalf("KickClient failed: %v", err)
	}
	if kickedPath != "DELETE /api/v1/clients/cid-99" {
		t.Fatalf("unexpected kick path: %s", kickedPath)
	}
}
