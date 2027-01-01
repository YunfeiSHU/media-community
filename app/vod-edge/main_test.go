package main

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"
)

func TestMediaOnly(t *testing.T) {
	const path = "/minio-vod/vod-media/demo/file.m4s?sig=a%2Bb"
	const allowed = "https://vod.test:8443"
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != path {
			t.Errorf("unexpected path %s", r.RequestURI)
		}
		w.Header().Set("Alt-Svc", `h3=":443"`)
		http.ServeContent(w, r, "file.m4s", time.Time{}, strings.NewReader("0123456789"))
	}))
	defer origin.Close()
	target, _ := url.Parse(origin.URL)
	handler := mediaOnly(target, 8443)
	for _, tc := range []struct {
		method, path, origin string
		status               int
	}{
		{"GET", path, allowed, 206},
		{"GET", path, "https://other.test:8443", 403},
		{"GET", path, "", 403},
		{"POST", path, allowed, 405},
		{"GET", "/api/login", allowed, 404},
		{"GET", "/minio-vod/vod-media/%2e%2e/private", allowed, 403},
	} {
		req := httptest.NewRequest(tc.method, "https://vod.test:8449"+tc.path, nil)
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Range", "bytes=1-3")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Errorf("%+v: got %d", tc, w.Code)
		}
		if tc.status == 206 && (w.Header().Get("Alt-Svc") != "clear" || w.Header().Get("Access-Control-Allow-Origin") != allowed || w.Body.String() != "123") {
			t.Errorf("unexpected backup response %v %q", w.Header(), w.Body.String())
		}
	}
}

func TestPlayback(t *testing.T) {
	const path = "/minio-vod/vod-media/demo/video.m4s?sig=a%2Bb"
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != path || r.Header.Get("X-Forwarded-Proto") != "https" {
			t.Errorf("unexpected upstream request %s %v", r.RequestURI, r.Header)
		}
		w.Header().Set("Alt-Svc", `h3=":9999"`)
		http.ServeContent(w, r, "video.m4s", time.Time{}, strings.NewReader("0123456789"))
	}))
	defer origin.Close()
	target, _ := url.Parse(origin.URL)
	fixture := httptest.NewTLSServer(nil)
	defer fixture.Close()
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	config := &tls.Config{RootCAs: roots}

	for _, mode := range []string{"quic", "udp-busy", "disabled", "mapped"} {
		t.Run(mode, func(t *testing.T) {
			tcp, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tcp.Close() }()
			if mode == "udp-busy" {
				blocker, err := net.ListenPacket("udp", tcp.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = blocker.Close() }()
			}
			done := make(chan error, 1)
			publicPort := 0
			if mode == "mapped" {
				publicPort = 443
			}
			go func() { done <- serve(tcp, target, fixture.TLS.Certificates[0], mode != "disabled", publicPort, 0) }()
			defer func() {
				_ = tcp.Close()
				err := <-done
				_ = err
			}()
			wantAlt := "clear"
			if mode == "mapped" {
				wantAlt = `h3=":443"; ma=300`
			}
			if mode == "quic" {
				wantAlt = fmt.Sprintf(`h3=":%d"; ma=300`, tcp.Addr().(*net.TCPAddr).Port)
			}
			check := func(rt http.RoundTripper, major int) {
				t.Helper()
				client := &http.Client{Transport: rt, Timeout: 5 * time.Second}
				defer client.CloseIdleConnections()
				req, _ := http.NewRequest("GET", "https://"+tcp.Addr().String()+path, nil)
				req.Header.Set("Range", "bytes=2-5")
				res, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = res.Body.Close() }()
				body, err := io.ReadAll(res.Body)
				if err != nil || res.ProtoMajor != major || res.StatusCode != 206 ||
					res.Header.Get("Alt-Svc") != wantAlt || res.Header.Get("Content-Range") != "bytes 2-5/10" || string(body) != "2345" {
					t.Fatalf("expected HTTP/%d, got %s %s %v %q %v", major, res.Proto, res.Status, res.Header, body, err)
				}
				t.Log(res.Proto, res.Status, res.Header.Get("Alt-Svc"))
			}
			check(&http.Transport{TLSClientConfig: config.Clone(), ForceAttemptHTTP2: true}, 2)
			if mode == "quic" {
				rt := &http3.Transport{TLSClientConfig: config.Clone()}
				defer func() { _ = rt.Close() }()
				check(rt, 3)
			}
			var onlyH1 http.Protocols
			onlyH1.SetHTTP1(true)
			check(&http.Transport{TLSClientConfig: config.Clone(), Protocols: &onlyH1}, 1)
		})
	}
}
