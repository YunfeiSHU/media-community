package biz

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"github.com/go-kratos/kratos/v2/transport"
	common "github.com/media-project/media-project/api/common/v1"
	live "github.com/media-project/media-project/api/live/v1"
	q "github.com/media-project/media-project/api/qoe/v1"
	"github.com/media-project/media-project/pkg/media/srs"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Anonymous creators share a guest UID. Bind studio access to the browser that
// created this room. Never send the publisher credential on snapshot requests.
func studioCookie(room *live.LiveRoom) *http.Cookie {
	mac := hmac.New(sha256.New, []byte(room.StreamKey))
	mac.Write([]byte("studio-control:" + room.RoomId))
	return &http.Cookie{Name: "studio_" + room.RoomId, Value: hex.EncodeToString(mac.Sum(nil)), Path: "/api/v1/studio/rooms/" + room.RoomId + "/", HttpOnly: true, SameSite: http.SameSiteStrictMode}
}
func issueStudioCookie(ctx context.Context, room *live.LiveRoom) {
	if room.GetStreamKey() == "" {
		return
	}
	if tr, ok := transport.FromServerContext(ctx); ok && tr.Kind() == transport.KindHTTP {
		if _, _, auth := callerIdentity(ctx); !auth {
			cookie := studioCookie(room)
			cookie.Secure = strings.EqualFold(tr.RequestHeader().Get("X-Forwarded-Proto"), "https")
			tr.ReplyHeader().Set("Set-Cookie", cookie.String())
		}
		tr.ReplyHeader().Set("Cache-Control", "private, no-store")
	}
}
func ownsStudio(ctx context.Context, r *live.LiveRoom) bool {
	uid, _, auth := callerIdentity(ctx)
	if auth {
		return uid == r.GetAnchorUid()
	}
	if r.GetStreamKey() == "" {
		return false
	}
	tr, ok := transport.FromServerContext(ctx)
	if !ok {
		return false
	}
	req := http.Request{Header: http.Header{"Cookie": []string{tr.RequestHeader().Get("Cookie")}}}
	want := studioCookie(r)
	got, err := req.Cookie(want.Name)
	return err == nil && hmac.Equal([]byte(got.Value), []byte(want.Value))
}

type studioProbe struct {
	mu      sync.Mutex
	at      time.Time
	streams []srs.StreamInfo
	err     error
}

func (uc *BffUsecase) studioStreams(ctx context.Context) ([]srs.StreamInfo, time.Time, error) {
	c := &uc.studio
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.at) > 3*time.Second {
		c.streams, c.err = probeActiveStreams(ctx, uc.liveProberValue())
		c.at = time.Now()
	}
	return c.streams, c.at, c.err
}

func (uc *BffUsecase) Studio(ctx context.Context, id string, quality bool) (any, error) {
	if id == "" || uc.clients.Live == nil {
		return nil, common.ErrorErrorReasonInvalidArgument("live room required")
	}
	resp, err := uc.clients.Live.GetRoom(ctx, &live.GetRoomRequest{RoomId: id})
	if err != nil {
		return nil, err
	}
	r := resp.GetRoom()
	if r.GetRoomId() != id || !ownsStudio(ctx, r) {
		return nil, common.ErrorErrorReasonForbidden("studio owner required")
	}
	if quality {
		if uc.clients.Qoe == nil {
			return nil, common.ErrorErrorReasonUnspecified("quality unavailable")
		}
		data, err := uc.clients.Qoe.RoomQuality(ctx, &q.RoomQualityRequest{RoomId: id, SinceMs: r.StartedAtUnix * 1000})
		if err != nil {
			return nil, common.ErrorErrorReasonUnspecified("quality unavailable")
		}
		return map[string]any{"sessions": data.Sessions, "errors": data.Errors, "playMs": data.PlayMs, "stallMs": data.StallMs, "latestMs": data.LatestMs, "source": data.Source, "starts": data.Starts, "ttffSumMs": data.TtffSumMs, "windowSeconds": 180}, nil
	}
	members := []string{}
	for _, uid := range r.ActiveMicUids {
		if uid != "" && uid != r.AnchorUid {
			members = append(members, uid)
		}
	}
	streams, at, err := uc.studioStreams(ctx)
	out := map[string]any{"roomId": id, "status": r.Status.String(), "activeMicUids": members, "observedAt": at.UnixMilli(), "media": "unknown", "stream": nil}
	if r.Status == live.RoomStatus_ROOM_STATUS_LIVE || r.Status == live.RoomStatus_ROOM_STATUS_LINK_MIC {
		out["publishId"] = r.PublishId
		out["stopping"] = r.StopPendingUntil > time.Now().Unix()
	}
	if err != nil {
		return out, nil
	}
	out["media"] = "offline"
	app, name := liveRoomAppStream(r)
	if st := findLiveOriginStream(streams, app, name); st != nil && st.Active {
		out["media"] = "active"
		out["stream"] = map[string]any{"app": app, "name": name, "active": true, "clients": st.Clients, "width": st.Width, "height": st.Height, "bitrateKbps": st.BitrateKbps, "audioCodec": st.AudioCodec, "videoCodec": st.VideoCodec, "recvBytes": st.RecvBytes, "liveMs": st.LiveMs}
	}
	return out, nil
}

func (uc *BffUsecase) StopPublish(ctx context.Context, id, version string) (*live.StopPublishResponse, error) {
	if id == "" || version == "" || uc.clients.Live == nil {
		return nil, common.ErrorErrorReasonInvalidArgument("room and publication required")
	}
	resp, err := uc.clients.Live.GetRoom(ctx, &live.GetRoomRequest{RoomId: id})
	if err != nil {
		return nil, err
	}
	room := resp.GetRoom()
	if room.GetRoomId() != id || !ownsStudio(ctx, room) {
		return nil, common.ErrorErrorReasonForbidden("studio owner required")
	}
	return uc.clients.Live.StopPublish(ctx, &live.StopPublishRequest{RoomId: id, OperatorUid: room.AnchorUid, PublishId: version})
}
