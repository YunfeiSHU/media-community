// vod-edge terminates browser TLS in front of the existing portal and its
// same-origin media routes. The upstream remains responsible for authorization.
package main

import (
	"context"
	"crypto/tls"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/media-project/media-project/pkg/middleware"
	"github.com/quic-go/quic-go/http3"
)

//go:embed vod-fallback.js
var worker []byte

func main() {
	addr := flag.String("listen", "127.0.0.1:8443", "shared TCP and UDP address")
	origin := flag.String("origin", "http://127.0.0.1:5173", "portal origin including /minio-vod/ routes")
	certFile := flag.String("cert", "", "TLS certificate chain (PEM)")
	keyFile := flag.String("key", "", "TLS private key (PEM)")
	h3 := flag.Bool("http3", true, "enable QUIC and advertise HTTP/3")
	publicPort := flag.Int("public-port", 0, "external UDP port if different from the listener")
	fallback := flag.Int("fallback-port", 0, "optional HTTPS TCP-only media port (same internal and external port)")
	metricsAddr := flag.String("metrics-addr", os.Getenv("METRICS_ADDR"), "optional HTTP address exposing /metrics, /healthz, and /livez")
	flag.Parse()
	if *publicPort < 0 || *publicPort > 65535 {
		log.Fatal("invalid -public-port")
	}

	shutdownObs, obsErr := middleware.InitObservability("vod-edge")
	if obsErr != nil {
		log.Printf("vod-edge observability init warning: %v", obsErr)
	} else {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = shutdownObs(ctx)
		}()
	}
	if opsSrv := middleware.NewOpsServer("vod-edge", strings.TrimSpace(*metricsAddr)); opsSrv != nil {
		go func() {
			if err := opsSrv.Start(context.Background()); err != nil {
				log.Printf("vod-edge ops server stopped: %v", err)
			}
		}()
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = opsSrv.Stop(ctx)
		}()
	}

	target, err := url.Parse(*origin)
	if err != nil || target.Hostname() == "" || (target.Scheme != "http" && target.Scheme != "https") {
		log.Fatal("invalid -origin, expected an HTTP(S) URL")
	}
	cert, err := tls.LoadX509KeyPair(*certFile, *keyFile)
	if err != nil {
		log.Fatal(err)
	}
	tcp, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	if *fallback < 0 || *fallback > 65535 {
		log.Fatal("invalid -fallback-port")
	}
	if err := serve(tcp, target, cert, *h3, *publicPort, *fallback); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func serve(tcp net.Listener, target *url.URL, cert tls.Certificate, enableH3 bool, publicPort, fallback int) error {
	addr := tcp.Addr().(*net.TCPAddr)
	if publicPort == 0 {
		publicPort = addr.Port
	}
	altSvc := fmt.Sprintf(`h3=":%d"; ma=300`, publicPort)
	var active atomic.Bool
	proxy := &httputil.ReverseProxy{
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(target)
			req.SetXForwarded()
		},
		ModifyResponse: func(res *http.Response) error {
			// Only this endpoint knows whether its UDP listener is available.
			if active.Load() {
				res.Header.Set("Alt-Svc", altSvc)
			} else {
				res.Header.Set("Alt-Svc", "clear")
			}
			return nil
		},
	}
	config := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	var handler http.Handler = proxy
	if fallback != 0 {
		if fallback == publicPort {
			return errors.New("fallback and main public ports must differ")
		}
		backup, err := net.ListenTCP("tcp", &net.TCPAddr{IP: addr.IP, Zone: addr.Zone, Port: fallback})
		if err != nil {
			return err
		}
		defer func() { _ = backup.Close() }()
		server := &http.Server{TLSConfig: config.Clone(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second,
			Handler: instrumentEdgeHandler(mediaOnly(target, publicPort))}
		defer func() { _ = server.Close() }()
		go func() {
			if err := server.ServeTLS(backup, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("TCP fallback stopped: %v", err)
			}
		}()
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/vod-fallback.js" {
				w.Header().Set("Content-Type", "application/javascript")
				w.Header().Set("Cache-Control", "no-cache")
				_, _ = fmt.Fprintf(w, "const tcpPort = %d;\n", fallback)
				_, _ = w.Write(worker)
				return
			}
			w.Header().Add("Server-Timing", "vodFallback")
			proxy.ServeHTTP(w, r)
		})
	}
	handler = instrumentEdgeHandler(handler)
	if enableH3 {
		udp, err := net.ListenPacket("udp", addr.String())
		if err != nil {
			log.Printf("QUIC unavailable, continuing with TCP only: %v", err)
		} else {
			defer func() { _ = udp.Close() }()
			h3 := &http3.Server{TLSConfig: config.Clone(), Handler: handler}
			defer func() { _ = h3.Close() }()
			active.Store(true)
			go func() {
				err := h3.Serve(udp)
				active.Store(false)
				if err != nil && !errors.Is(err, http.ErrServerClosed) {
					log.Printf("QUIC stopped, continuing with TCP only: %v", err)
				}
			}()
		}
	}
	server := &http.Server{
		Handler: handler, TLSConfig: config,
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second,
	}
	log.Printf("HTTPS %s (HTTP/2, HTTP/1.1, QUIC enabled=%t)", addr, active.Load())
	return server.ServeTLS(tcp, "", "")
}

func mediaOnly(target *url.URL, mainPort int) http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(target)
			req.SetXForwarded()
		},
		ModifyResponse: func(res *http.Response) error {
			res.Header.Set("Alt-Svc", "clear")
			res.Header.Set("Access-Control-Allow-Origin", res.Request.Header.Get("Origin"))
			res.Header.Set("Access-Control-Allow-Credentials", "true")
			res.Header.Set("Access-Control-Expose-Headers", "Content-Range, Accept-Ranges, ETag")
			res.Header.Add("Vary", "Origin")
			return nil
		},
	}
	mux := http.NewServeMux()
	mux.Handle("/minio-vod/vod-media/", proxy)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		origin := "https://" + net.JoinHostPort(host, strconv.Itoa(mainPort))
		if mainPort == 443 {
			origin = strings.TrimSuffix(origin, ":443")
		}
		if err != nil || r.Header.Get("Origin") != origin || strings.Contains(r.URL.Path, "\\") ||
			strings.Contains(r.URL.Path, "..") || strings.Contains(strings.ToLower(r.URL.EscapedPath()), "%2f") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			w.WriteHeader(405)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

type edgeStatusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *edgeStatusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *edgeStatusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func instrumentEdgeHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &edgeStatusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		route := "proxy"
		switch {
		case strings.HasPrefix(r.URL.Path, "/minio-vod/"):
			route = "/minio-vod/*"
		case r.URL.Path == "/vod-fallback.js":
			route = "/vod-fallback.js"
		}
		middleware.RecordHTTPRequest("vod-edge", route, rec.status, time.Since(start))
	})
}
