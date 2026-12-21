package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	liveMasterPlaylistCacheHeader = "public, max-age=1, s-maxage=1, stale-while-revalidate=1"
	liveMasterPlaylistVaryHeader  = "Accept-Encoding"
	linkMicLeaveContentType       = "application/json; charset=utf-8"
)

type leaveLinkMicRequestBody struct {
	TargetUID      string `json:"targetUid"`
	TargetUIDSnake string `json:"target_uid"`
	MuteOnly       bool   `json:"muteOnly"`
	MuteOnlySnake  bool   `json:"mute_only"`
}

type leaveLinkMicResponseBody struct {
	Status        string   `json:"status"`
	ActiveMicUIDs []string `json:"activeMicUids"`
}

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
		headers := ctx.Response().Header()
		headers.Set("Cache-Control", liveMasterPlaylistCacheHeader)
		headers.Set("Vary", liveMasterPlaylistVaryHeader)
		if firstVariant := firstMasterPlaylistVariantURI(playlist); firstVariant != "" {
			headers.Set("Link", fmt.Sprintf("<%s>; rel=preload; as=fetch; crossorigin", firstVariant))
		}
		return ctx.Blob(200, liveMasterPlaylistContentType, []byte(playlist))
	})
	srv.Route("/").POST("/api/v1/live/rooms/{room_id}/link-mic/leave", func(ctx http.Context) error {
		roomID := strings.TrimSpace(ctx.Vars().Get("room_id"))
		req := ctx.Request()
		handler := ctx.Middleware(func(mctx context.Context, _ interface{}) (interface{}, error) {
			if roomID == "" {
				return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
			}
			var body leaveLinkMicRequestBody
			if req != nil && req.Body != nil {
				raw, readErr := io.ReadAll(req.Body)
				if readErr != nil {
					return nil, commonv1.ErrorErrorReasonInvalidArgument("failed to read request body")
				}
				if len(bytes.TrimSpace(raw)) > 0 {
					if err := json.Unmarshal(raw, &body); err != nil {
						return nil, commonv1.ErrorErrorReasonInvalidArgument("invalid request body")
					}
				}
			}
			targetUID := strings.TrimSpace(body.TargetUID)
			if targetUID == "" {
				targetUID = strings.TrimSpace(body.TargetUIDSnake)
			}
			muteOnly := body.MuteOnly || body.MuteOnlySnake
			resp, err := svc.LeaveLinkMic(mctx, roomID, targetUID, muteOnly)
			if err != nil {
				return nil, err
			}
			activeMicUIDs := resp.GetActiveMicUids()
			if activeMicUIDs == nil {
				activeMicUIDs = []string{}
			}
			payload, err := json.Marshal(leaveLinkMicResponseBody{
				Status:        resp.GetStatus().String(),
				ActiveMicUIDs: activeMicUIDs,
			})
			if err != nil {
				return nil, err
			}
			return payload, nil
		})
		out, err := handler(ctx, nil)
		if err != nil {
			return err
		}
		payload, _ := out.([]byte)
		return ctx.Blob(200, linkMicLeaveContentType, payload)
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
