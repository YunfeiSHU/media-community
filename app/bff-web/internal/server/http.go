// Package server exposes the public HTTP/JSON BFF server.
//
// Route governance allowlist (REQ-12.2):
// All JSON business endpoints are registered strictly from api/bff/web/v1/bff.proto
// via bffwebv1.RegisterBffWebServiceHTTPServer. Only two non-JSON/infrastructure
// endpoints are registered manually in NewHTTPServer:
//  1. GET /healthz — plain-text liveness/readiness health probe.
//  2. GET /api/v1/live/rooms/{room_id}/master.m3u8 — raw RFC-8216 HLS playlist
//     (application/vnd.apple.mpegurl) with Link preload headers.
package server

import (
	"bytes"
	"fmt"
	"io"
	nethttp "net/http"
	"strings"
	"time"

	kratoserrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/middleware/recovery"
	"github.com/go-kratos/kratos/v2/transport/http"
	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	"github.com/media-project/media-project/app/bff-web/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
)

const (
	liveMasterPlaylistContentType = "application/vnd.apple.mpegurl; charset=utf-8"
	liveMasterPlaylistCacheHeader = "public, max-age=1, s-maxage=1, stale-while-revalidate=1"
	liveMasterPlaylistVaryHeader  = "Accept-Encoding"
	studioStopMaxBodyBytes        = 1024
)

func bffRequestDecoder(r *nethttp.Request, v any) error {
	if r == nil || r.Body == nil {
		return nil
	}
	var (
		data []byte
		err  error
	)
	if _, isStop := v.(*bffwebv1.StopStudioPublishRequest); isStop {
		data, err = io.ReadAll(io.LimitReader(r.Body, studioStopMaxBodyBytes+1))
		if err != nil {
			return kratoserrors.BadRequest("CODEC", err.Error())
		}
		if len(data) > studioStopMaxBodyBytes {
			return commonv1.ErrorErrorReasonInvalidArgument("request body too large")
		}
	} else {
		data, err = io.ReadAll(r.Body)
		if err != nil {
			return kratoserrors.BadRequest("CODEC", err.Error())
		}
	}
	r.Body = io.NopCloser(bytes.NewBuffer(data))
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	codec, ok := http.CodecForRequest(r, "Content-Type")
	if !ok && strings.TrimSpace(r.Header.Get("Content-Type")) != "" {
		return kratoserrors.BadRequest("CODEC", fmt.Sprintf("unregister Content-Type: %s", r.Header.Get("Content-Type")))
	}
	if err = codec.Unmarshal(data, v); err != nil {
		return kratoserrors.BadRequest("CODEC", fmt.Sprintf("body unmarshal %s", err.Error()))
	}
	return nil
}

func bffResponseEncoder(w nethttp.ResponseWriter, r *nethttp.Request, v any) error {
	if v == nil {
		return nil
	}
	if rd, ok := v.(http.Redirector); ok {
		url, code := rd.Redirect()
		nethttp.Redirect(w, r, url, code)
		return nil
	}
	codec, _ := http.CodecForRequest(r, "Accept")
	data, err := codec.Marshal(v)
	if err != nil {
		return err
	}
	if codec.Name() == "json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "application/"+codec.Name())
	}
	if _, isStop := v.(*bffwebv1.StopStudioPublishResponse); isStop {
		w.WriteHeader(nethttp.StatusAccepted)
	}
	_, err = w.Write(data)
	return err
}

// NewHTTPServer builds the public-facing BFF HTTP/JSON server with BBR, timeout, and JWT middleware.
func NewHTTPServer(addr, jwtSecret string, optionalAuth bool, svc *service.BffService) *http.Server {
	srv := http.NewServer(
		http.Address(addr),
		http.Timeout(1500*time.Millisecond),
		http.RequestDecoder(bffRequestDecoder),
		http.ResponseEncoder(bffResponseEncoder),
		http.Middleware(
			recovery.Recovery(),
			middleware.BBRRateLimit(),
			middleware.TimeoutGuard(1500*time.Millisecond),
			middleware.TrustedGeoMiddleware(),
			middleware.JWTAuth(jwtSecret, optionalAuth, nil),
		),
	)
	bffwebv1.RegisterBffWebServiceHTTPServer(srv, svc)

	// Allowlisted non-JSON/infra routes: plain-text readiness/liveness probes.
	srv.Route("/").GET("/healthz", func(ctx http.Context) error { return ctx.String(200, "ok") })
	srv.Route("/").GET("/livez", func(ctx http.Context) error { return ctx.String(200, "ok") })

	// Allowlisted non-JSON/infra route 2: raw RFC-8216 live master playlist.
	srv.Route("/").GET("/api/v1/live/rooms/{room_id}/master.m3u8", func(ctx http.Context) error {
		roomID := strings.TrimSpace(ctx.Vars().Get("room_id"))
		if roomID == "" {
			return commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
		}
		playlist, err := svc.BuildLiveMasterPlaylist(ctx, roomID)
		if err != nil {
			return err
		}
		headers := ctx.Response().Header()
		headers.Set("Cache-Control", liveMasterPlaylistCacheHeader)
		headers.Set("Vary", liveMasterPlaylistVaryHeader)
		if firstVariant := firstMasterPlaylistVariantURI(playlist); firstVariant != "" {
			headers.Set("Link", fmt.Sprintf("<%s>; rel=preload; as=fetch; crossorigin", firstVariant))
		}
		return ctx.Blob(200, liveMasterPlaylistContentType, []byte(playlist))
	})
	return srv
}

func firstMasterPlaylistVariantURI(playlist string) string {
	for _, rawLine := range strings.Split(playlist, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		return line
	}
	return ""
}
