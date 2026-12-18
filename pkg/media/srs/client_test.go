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

func TestSRSClient_ListActiveStreams(t *testing.T) {
	var methodPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methodPath = r.Method + " " + r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"code": 0,
			"streams": [
				{
					"app": "live",
					"name": "room_flat",
					"client_id": "cid-flat",
					"active": true,
					"width": 1920,
					"height": 1080,
					"bitrate_kbps": 4200,
					"video_codec": "H264",
					"audio_codec": "AAC"
				},
				{
					"app": "live",
					"name": "room_srs5",
					"publish": {"active": true, "cid": "cid-srs5"},
					"kbps": {"recv_30s": 2650.4},
					"video": {"width": 1280, "height": 720, "codec": "H264"},
					"audio": {"codec": "AAC"}
				},
				{
					"app": "live",
					"name": "room_inactive",
					"publish": {"active": false, "cid": "cid-off"}
				}
			]
		}`))
	}))
	defer ts.Close()

	c := srs.NewClient(ts.URL)
	streams, err := c.ListActiveStreams(context.Background())
	if err != nil {
		t.Fatalf("ListActiveStreams failed: %v", err)
	}
	if methodPath != "GET /api/v1/streams/" {
		t.Fatalf("unexpected request: %s", methodPath)
	}
	if len(streams) != 3 {
		t.Fatalf("streams count = %d, want 3", len(streams))
	}
	flat := streams[0]
	if flat.App != "live" || flat.Name != "room_flat" || flat.ClientID != "cid-flat" ||
		!flat.Active || flat.Width != 1920 || flat.Height != 1080 ||
		flat.BitrateKbps != 4200 || flat.VideoCodec != "H264" || flat.AudioCodec != "AAC" {
		t.Fatalf("unexpected flat stream: %+v", flat)
	}
	srs5 := streams[1]
	if srs5.ClientID != "cid-srs5" || !srs5.Active || srs5.Width != 1280 ||
		srs5.Height != 720 || srs5.BitrateKbps != 2650 ||
		srs5.VideoCodec != "H264" || srs5.AudioCodec != "AAC" {
		t.Fatalf("unexpected SRS5 stream: %+v", srs5)
	}
	if streams[2].Active || streams[2].ClientID != "cid-off" {
		t.Fatalf("unexpected inactive stream: %+v", streams[2])
	}
}

func TestSRSClient_ListActiveStreamsErrors(t *testing.T) {
	tsErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer tsErr.Close()
	if _, err := srs.NewClient(tsErr.URL).ListActiveStreams(context.Background()); err == nil {
		t.Fatalf("expected error for HTTP 500")
	}

	tsCode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"code": 1001, "streams": []}`))
	}))
	defer tsCode.Close()
	if _, err := srs.NewClient(tsCode.URL).ListActiveStreams(context.Background()); err == nil {
		t.Fatalf("expected error for non-zero SRS code")
	}
}

func TestExtractQueryParamAndParseDerivedStreamName(t *testing.T) {
	if got := srs.ExtractQueryParam("?abr_token=tok_123&key=sk_1", "abr_token"); got != "tok_123" {
		t.Fatalf("ExtractQueryParam abr_token = %q", got)
	}
	if got := srs.ExtractQueryParam("key=sk_1&abr_token=tok_456", "abr_token"); got != "tok_456" {
		t.Fatalf("ExtractQueryParam without ? = %q", got)
	}
	if got := srs.ExtractQueryParam("?key=sk_1", "abr_token"); got != "" {
		t.Fatalf("ExtractQueryParam missing key = %q, want empty", got)
	}
	if got := srs.ExtractQueryParam("", "abr_token"); got != "" {
		t.Fatalf("ExtractQueryParam empty param = %q, want empty", got)
	}

	cases := []struct {
		stream  string
		base    string
		quality string
		ok      bool
	}{
		{"room_abc_720p", "room_abc", "720p", true},
		{"room_abc_480p", "room_abc", "480p", true},
		{"room_abc_360p", "room_abc", "360p", true},
		{"room_abc", "", "", false},
		{"room_abc_1080p", "", "", false},
		{"room_abc_720", "", "", false},
		{"_720p", "", "", false},
		{"_480p", "", "", false},
		{"_360p", "", "", false},
		{"room_abc_720p_extra", "", "", false},
		{"room_abc_720p2", "", "", false},
	}
	for _, tc := range cases {
		base, quality, ok := srs.ParseDerivedStreamName(tc.stream)
		if base != tc.base || quality != tc.quality || ok != tc.ok {
			t.Fatalf("ParseDerivedStreamName(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.stream, base, quality, ok, tc.base, tc.quality, tc.ok)
		}
	}
}
