package server

import (
	"encoding/json"
	"io"
	stdhttp "net/http"
	"strings"
	"time"

	"github.com/go-kratos/kratos/v2/middleware/recovery"
	"github.com/go-kratos/kratos/v2/transport/grpc"
	"github.com/go-kratos/kratos/v2/transport/http"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	drmv1 "github.com/media-project/media-project/api/drm/v1"
	"github.com/media-project/media-project/app/drm-license/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
)

const clearKeyLicensePath = "/drm/v1/clearkey"

// ServerConfig configures drm-license network bindings.
type ServerConfig struct {
	GRPCAddr string
	HTTPAddr string
}

// Servers bundles drm-license's gRPC and HTTP servers.
type Servers struct {
	GRPC *grpc.Server
	HTTP *http.Server
}

// NewServers builds the dual-protocol gRPC + HTTP (/drm/v1/license) servers.
func NewServers(cfg ServerConfig, svc *service.DrmService) *Servers {
	gsrv := grpc.NewServer(
		grpc.Address(cfg.GRPCAddr),
		grpc.Timeout(500*time.Millisecond),
		grpc.Middleware(
			recovery.Recovery(),
			middleware.BBRRateLimit(),
			middleware.TimeoutGuard(500*time.Millisecond),
		),
	)
	drmv1.RegisterDrmServiceServer(gsrv, svc)

	hsrv := http.NewServer(
		http.Address(cfg.HTTPAddr),
		http.Timeout(1500*time.Millisecond),
		http.Middleware(
			recovery.Recovery(),
			middleware.BBRRateLimit(),
			middleware.TimeoutGuard(1500*time.Millisecond),
		),
	)
	drmv1.RegisterDrmServiceHTTPServer(hsrv, svc)
	hsrv.Route("/").GET("/healthz", func(ctx http.Context) error { return ctx.String(stdhttp.StatusOK, "ok") })
	hsrv.Route("/").GET("/livez", func(ctx http.Context) error { return ctx.String(stdhttp.StatusOK, "ok") })
	registerClearKeyRoute(hsrv, svc)

	return &Servers{GRPC: gsrv, HTTP: hsrv}
}

type clearKeyLicenseRequestBody struct {
	Kids []string `json:"kids"`
	Type string   `json:"type"`
}

func registerClearKeyRoute(hsrv *http.Server, svc *service.DrmService) {
	hsrv.Route("/").OPTIONS(clearKeyLicensePath, func(ctx http.Context) error {
		setClearKeyCORSHeaders(ctx.Response().Header())
		ctx.Response().WriteHeader(stdhttp.StatusNoContent)
		return nil
	})
	hsrv.Route("/").POST(clearKeyLicensePath, func(ctx http.Context) error {
		setClearKeyCORSHeaders(ctx.Response().Header())
		videoID := strings.TrimSpace(ctx.Query().Get("video_id"))
		if videoID == "" {
			videoID = strings.TrimSpace(ctx.Header().Get("X-Video-ID"))
		}
		playToken := strings.TrimSpace(ctx.Query().Get("play_token"))
		if playToken == "" {
			playToken = strings.TrimSpace(ctx.Header().Get("X-Play-Token"))
		}
		if videoID == "" || playToken == "" {
			return commonv1.ErrorErrorReasonInvalidArgument("video_id and play_token are required")
		}

		var body clearKeyLicenseRequestBody
		if reqBody := ctx.Request().Body; reqBody != nil {
			raw, err := io.ReadAll(io.LimitReader(reqBody, 1<<20))
			if err != nil {
				return commonv1.ErrorErrorReasonInvalidArgument("failed to read clearkey request body")
			}
			if strings.TrimSpace(string(raw)) != "" {
				if err := json.Unmarshal(raw, &body); err != nil {
					return commonv1.ErrorErrorReasonInvalidArgument("invalid clearkey request body")
				}
			}
		}

		license, err := svc.AcquireClearKeyLicense(ctx, videoID, playToken, body.Kids)
		if err != nil {
			return err
		}
		ctx.Response().Header().Set("Cache-Control", "no-store")
		return ctx.Blob(stdhttp.StatusOK, "application/json", license)
	})
}

func setClearKeyCORSHeaders(header stdhttp.Header) {
	header.Set("Access-Control-Allow-Origin", "*")
	header.Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	header.Set("Access-Control-Allow-Headers", "Content-Type, X-Video-ID, X-Play-Token")
	header.Set("Access-Control-Max-Age", "600")
}
