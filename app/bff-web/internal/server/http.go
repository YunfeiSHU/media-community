package server

import (
	"strings"
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	"github.com/go-kratos/kratos/v2/transport/http"
	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	"github.com/media-project/media-project/app/bff-web/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
)

const (
	liveMasterPlaylistContentType = "application/vnd.apple.mpegurl; charset=utf-8"
	liveMasterPlaylistCacheHeader = "no-cache, no-store, must-revalidate"
)

// NewHTTPServer builds the public-facing BFF HTTP/JSON server with BBR, timeout, and JWT middleware.
func NewHTTPServer(addr, jwtSecret string, optionalAuth bool, svc *service.BffService) *http.Server {
	srv := http.NewServer(
		http.Address(addr),
		http.Timeout(1500*time.Millisecond),
		http.Middleware(
			recovery.Recovery(),
			middleware.BBRRateLimit(),
			middleware.TimeoutGuard(1500*time.Millisecond),
			middleware.JWTAuth(jwtSecret, optionalAuth, nil),
		),
	)
	bffwebv1.RegisterBffWebServiceHTTPServer(srv, svc)
	srv.Route("/").GET("/api/v1/live/rooms/{room_id}/master.m3u8", func(ctx http.Context) error {
		roomID := strings.TrimSpace(ctx.Vars().Get("room_id"))
		if roomID == "" {
			return commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
		}
		playlist, err := svc.BuildLiveMasterPlaylist(ctx, roomID)
		if err != nil {
			return err
		}
		ctx.Response().Header().Set("Cache-Control", liveMasterPlaylistCacheHeader)
		return ctx.Blob(200, liveMasterPlaylistContentType, []byte(playlist))
	})
	return srv
}
