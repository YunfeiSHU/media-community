package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/go-kratos/kratos/v2/errors"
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
	liveABREnsureContentType      = "application/json; charset=utf-8"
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

type liveABRProfileResponseBody struct {
	Quality      string `json:"quality"`
	Width        int32  `json:"width"`
	Height       int32  `json:"height"`
	BitrateKbps  int32  `json:"bitrateKbps"`
	Codec        string `json:"codec"`
	PlaylistPath string `json:"playlistPath"`
}

type liveABREnsureResponseBody struct {
	Mode              string                       `json:"mode"`
	TranscodingActive bool                         `json:"transcodingActive"`
	SrsApp            string                       `json:"srsApp"`
	MasterStream      string                       `json:"masterStream"`
	ReadyQualities    []string                     `json:"readyQualities"`
	Profiles          []liveABRProfileResponseBody `json:"profiles"`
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
	srv.Route("/").GET("/healthz", func(ctx http.Context) error { return ctx.String(200, "ok") })
	srv.Route("/").POST("/api/v1/studio/rooms/{room_id}/stop", func(ctx http.Context) error {
		ctx.Response().Header().Set("Cache-Control", "private, no-store")
		id := ctx.Vars().Get("room_id")
		handler := ctx.Middleware(func(mctx context.Context, _ any) (any, error) {
			var body struct{ PublishID string }
			raw, err := io.ReadAll(io.LimitReader(ctx.Request().Body, 1025))
			if err != nil || len(raw) > 1024 || json.Unmarshal(raw, &body) != nil || body.PublishID == "" {
				return nil, commonv1.ErrorErrorReasonInvalidArgument("publishId required")
			}
			resp, err := svc.StopPublish(mctx, id, body.PublishID)
			if err != nil {
				return nil, err
			}
			if resp.Stale {
				return nil, errors.Conflict("STALE_PUBLICATION", "publication changed")
			}
			return map[string]any{"status": "pending", "pendingUntil": resp.PendingUntil}, nil
		})
		out, err := handler(ctx, nil)
		if err != nil {
			return err
		}
		return ctx.JSON(202, out)
	})
	for _, action := range []string{"snapshot", "quality"} {
		srv.Route("/").GET("/api/v1/studio/rooms/{room_id}/"+action, func(ctx http.Context) error {
			ctx.Response().Header().Set("Cache-Control", "private, no-store")
			id := ctx.Vars().Get("room_id")
			handler := ctx.Middleware(func(mctx context.Context, _ any) (any, error) { return svc.Studio(mctx, id, action == "quality") })
			out, err := handler(ctx, nil)
			if err != nil {
				return err
			}
			return ctx.JSON(200, out)
		})
	}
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
	srv.Route("/").POST("/api/v1/live/rooms/{room_id}/abr/ensure", func(ctx http.Context) error {
		roomID := strings.TrimSpace(ctx.Vars().Get("room_id"))
		handler := ctx.Middleware(func(mctx context.Context, _ interface{}) (interface{}, error) {
			if roomID == "" {
				return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
			}
			result, err := svc.EnsureLiveABR(mctx, roomID)
			if err != nil {
				return nil, err
			}
			readyQualities := result.ReadyQualities
			if readyQualities == nil {
				readyQualities = []string{}
			}
			profiles := make([]liveABRProfileResponseBody, 0, len(result.Profiles))
			for _, profile := range result.Profiles {
				if profile == nil {
					continue
				}
				codec := "H264"
				if profile.GetCodec() == commonv1.VideoCodec_VIDEO_CODEC_H265 {
					codec = "H265"
				}
				profiles = append(profiles, liveABRProfileResponseBody{
					Quality:      profile.GetQuality(),
					Width:        profile.GetWidth(),
					Height:       profile.GetHeight(),
					BitrateKbps:  profile.GetBitrateKbps(),
					Codec:        codec,
					PlaylistPath: profile.GetPlaylistPath(),
				})
			}
			payload, err := json.Marshal(liveABREnsureResponseBody{
				Mode:              result.Mode,
				TranscodingActive: result.TranscodingActive,
				SrsApp:            result.SrsApp,
				MasterStream:      result.MasterStream,
				ReadyQualities:    readyQualities,
				Profiles:          profiles,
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
		return ctx.Blob(200, liveABREnsureContentType, payload)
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
