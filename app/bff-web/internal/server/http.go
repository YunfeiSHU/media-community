package server

import (
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	"github.com/go-kratos/kratos/v2/transport/http"
	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	"github.com/media-project/media-project/app/bff-web/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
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
	return srv
}
