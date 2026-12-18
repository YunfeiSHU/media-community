package biz

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/pkg/media/livekit"
	"github.com/media-project/media-project/pkg/media/srs"
)

// LiveRepo manages live schema persistence.
type LiveRepo interface {
	CreateRoom(ctx context.Context, room *livev1.LiveRoom) error
	GetRoom(ctx context.Context, roomID string) (*livev1.LiveRoom, error)
	GetRoomByStream(ctx context.Context, app, stream string) (*livev1.LiveRoom, error)
	GetRoomByLiveKitName(ctx context.Context, roomName string) (*livev1.LiveRoom, error)
	SaveRoom(ctx context.Context, room *livev1.LiveRoom) error
	RecordDVR(ctx context.Context, roomID, filePath, vodVideoID string) error
	SetActiveClientID(ctx context.Context, roomID, clientID string) error
	GetActiveClientID(ctx context.Context, roomID string) (string, error)
}

// VodTrigger converts recorded DVR files into VOD assets via media-vod.
type VodTrigger interface {
	CreateVodFromDVR(ctx context.Context, anchorUID, title, filePath string) (videoID string, err error)
}

// StreamController kicks active publishers in SRS / LiveKit.
type StreamController interface {
	KickSRSClient(ctx context.Context, clientID string) error
}

// SystemNotifier notifies the room_sys channel that a room has been banned.
type SystemNotifier interface {
	NotifyRoomBanned(ctx context.Context, roomID, reason string) error
}

// LiveUsecase encapsulates live streaming and hook orchestration.
type LiveUsecase struct {
	repo       LiveRepo
	vodTrigger VodTrigger
	streamCtrl StreamController
	rtc        livekit.RTCController
	notifier   SystemNotifier
	abr        LiveABRController
	pushDomain string
}

// NewLiveUsecase constructs LiveUsecase.
func NewLiveUsecase(repo LiveRepo, vodTrigger VodTrigger, streamCtrl StreamController, rtc livekit.RTCController) *LiveUsecase {
	return &LiveUsecase{
		repo:       repo,
		vodTrigger: vodTrigger,
		streamCtrl: streamCtrl,
		rtc:        rtc,
		pushDomain: "rtmp://localhost:1935",
	}
}

// NewLiveUsecaseWithNotifier constructs LiveUsecase with a SystemNotifier.
func NewLiveUsecaseWithNotifier(repo LiveRepo, vodTrigger VodTrigger, streamCtrl StreamController, rtc livekit.RTCController, notifier SystemNotifier) *LiveUsecase {
	return NewLiveUsecase(repo, vodTrigger, streamCtrl, rtc).WithSystemNotifier(notifier)
}

// WithSystemNotifier configures the optional room_sys ban notifier.
func (uc *LiveUsecase) WithSystemNotifier(notifier SystemNotifier) *LiveUsecase {
	uc.notifier = notifier
	return uc
}

// WithABRController attaches the optional on-demand live ABR controller.
func (uc *LiveUsecase) WithABRController(ctrl LiveABRController) *LiveUsecase {
	uc.abr = ctrl
	return uc
}

// CreateRoom provisions a live room and generates its RTMP push URL.
func (uc *LiveUsecase) CreateRoom(ctx context.Context, req *livev1.CreateRoomRequest) (*livev1.CreateRoomResponse, error) {
	if req.GetAnchorUid() == "" || req.GetTitle() == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("anchor_uid and title are required")
	}
	maxSlots := req.GetMaxMicSlots()
	if maxSlots <= 0 {
		maxSlots = 8
	}
	if maxSlots > maxAllowedMicSlots {
		maxSlots = maxAllowedMicSlots
	}
	roomID := "room_" + randHex(6)
	streamKey := "sk_" + randHex(12)
	room := &livev1.LiveRoom{
		RoomId:      roomID,
		AnchorUid:   req.GetAnchorUid(),
		Title:       req.GetTitle(),
		StreamKey:   streamKey,
		Status:      livev1.RoomStatus_ROOM_STATUS_IDLE,
		SrsApp:      "live",
		SrsStream:   roomID,
		MaxMicSlots: maxSlots,
	}
	if err := uc.repo.CreateRoom(ctx, room); err != nil {
		return nil, err
	}
	return &livev1.CreateRoomResponse{
		Room:    room,
		PushUrl: uc.buildPushURL(room),
	}, nil
}

func (uc *LiveUsecase) buildPushURL(room *livev1.LiveRoom) string {
	return fmt.Sprintf("%s/%s/%s?key=%s", uc.pushDomain, room.GetSrsApp(), room.GetSrsStream(), room.GetStreamKey())
}

// GetRoom fetches room state by ID.
func (uc *LiveUsecase) GetRoom(ctx context.Context, roomID string) (*livev1.LiveRoom, error) {
	if roomID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
	}
	return uc.repo.GetRoom(ctx, roomID)
}

// OnSrsPublish authenticates publisher stream_key and marks the room LIVE.
// SRS treats code == 0 as allow and non-zero as reject.
func (uc *LiveUsecase) OnSrsPublish(ctx context.Context, req *livev1.OnSrsPublishRequest) (*livev1.OnSrsPublishResponse, error) {
	if baseStream, _, ok := srs.ParseDerivedStreamName(req.GetStream()); ok {
		if uc.abr == nil {
			return &livev1.OnSrsPublishResponse{Code: 403, Message: "abr controller unavailable"}, nil
		}
		token := srs.ExtractQueryParam(req.GetParam(), "abr_token")
		if token == "" || token != uc.abr.InternalToken() {
			return &livev1.OnSrsPublishResponse{Code: 403, Message: "invalid abr token"}, nil
		}
		room, err := uc.repo.GetRoomByStream(ctx, req.GetApp(), baseStream)
		if err != nil {
			return &livev1.OnSrsPublishResponse{Code: 404, Message: "room not found"}, nil
		}
		if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_BANNED {
			return &livev1.OnSrsPublishResponse{Code: 403, Message: "room banned"}, nil
		}
		if req.GetClientId() != "" {
			uc.abr.TrackDerivedClient(room.GetRoomId(), req.GetClientId())
		}
		return &livev1.OnSrsPublishResponse{Code: 0, Message: "ok"}, nil
	}

	room, err := uc.repo.GetRoomByStream(ctx, req.GetApp(), req.GetStream())
	if err != nil {
		return &livev1.OnSrsPublishResponse{Code: 404, Message: "room not found"}, nil
	}
	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_BANNED {
		return &livev1.OnSrsPublishResponse{Code: 403, Message: "room banned"}, nil
	}
	key := srs.ExtractStreamKey(req.GetParam())
	if key == "" || key != room.GetStreamKey() {
		return &livev1.OnSrsPublishResponse{Code: 403, Message: "invalid stream key"}, nil
	}
	room.Status = livev1.RoomStatus_ROOM_STATUS_LIVE
	room.StartedAtUnix = time.Now().Unix()
	if err := uc.repo.SaveRoom(ctx, room); err != nil {
		return &livev1.OnSrsPublishResponse{Code: 500, Message: "persist error"}, nil
	}
	if req.GetClientId() != "" {
		_ = uc.repo.SetActiveClientID(ctx, room.GetRoomId(), req.GetClientId())
	}
	if uc.abr != nil {
		ctrl := uc.abr
		go func() {
			_ = ctrl.OnOriginPublished(context.Background(), room)
		}()
	}
	return &livev1.OnSrsPublishResponse{Code: 0, Message: "ok"}, nil
}

// OnSrsUnpublish transitions a live room back to IDLE.
func (uc *LiveUsecase) OnSrsUnpublish(ctx context.Context, req *livev1.OnSrsUnpublishRequest) (*livev1.OnSrsUnpublishResponse, error) {
	if _, _, ok := srs.ParseDerivedStreamName(req.GetStream()); ok {
		return &livev1.OnSrsUnpublishResponse{Code: 0, Message: "ignored"}, nil
	}
	room, err := uc.repo.GetRoomByStream(ctx, req.GetApp(), req.GetStream())
	if err != nil {
		return &livev1.OnSrsUnpublishResponse{Code: 0, Message: "ignored"}, nil
	}
	if uc.abr != nil {
		_ = uc.abr.StopRoomABR(ctx, room.GetRoomId())
		_ = uc.abr.PopDerivedClients(room.GetRoomId())
	}
	if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_BANNED {
		room.Status = livev1.RoomStatus_ROOM_STATUS_IDLE
	}
	_ = uc.repo.SaveRoom(ctx, room)
	return &livev1.OnSrsUnpublishResponse{Code: 0, Message: "ok"}, nil
}

// OnSrsDvr converts SRS DVR recording into a VOD asset via media-vod.
func (uc *LiveUsecase) OnSrsDvr(ctx context.Context, req *livev1.OnSrsDvrRequest) (*livev1.OnSrsDvrResponse, error) {
	if _, _, ok := srs.ParseDerivedStreamName(req.GetStream()); ok {
		return &livev1.OnSrsDvrResponse{Code: 0, Message: "ignored"}, nil
	}
	room, err := uc.repo.GetRoomByStream(ctx, req.GetApp(), req.GetStream())
	if err != nil {
		return &livev1.OnSrsDvrResponse{Code: 404, Message: "room not found"}, nil
	}
	if req.GetFile() == "" {
		return &livev1.OnSrsDvrResponse{Code: 400, Message: "missing dvr file"}, nil
	}
	var vodID string
	if uc.vodTrigger != nil {
		vodID, err = uc.vodTrigger.CreateVodFromDVR(ctx, room.GetAnchorUid(), room.GetTitle()+" - 回放", req.GetFile())
		if err != nil {
			return &livev1.OnSrsDvrResponse{Code: 500, Message: "dvr trigger failed"}, nil
		}
		room.DvrVideoId = vodID
		_ = uc.repo.SaveRoom(ctx, room)
	}
	_ = uc.repo.RecordDVR(ctx, room.GetRoomId(), req.GetFile(), vodID)
	return &livev1.OnSrsDvrResponse{Code: 0, Message: "ok"}, nil
}

// EnsureLiveABR triggers or renews room ABR transcoding and returns current/target profiles.
func (uc *LiveUsecase) EnsureLiveABR(ctx context.Context, req *livev1.EnsureLiveABRRequest) (*livev1.EnsureLiveABRResponse, error) {
	if req == nil || strings.TrimSpace(req.GetRoomId()) == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
	}
	roomID := strings.TrimSpace(req.GetRoomId())
	room, err := uc.repo.GetRoom(ctx, roomID)
	if err != nil {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_BANNED {
		return nil, commonv1.ErrorErrorReasonContentModerationBlocked("room is banned")
	}
	if uc.abr == nil {
		app, stream := liveABRAppAndStream(room)
		return newOriginOnlyEnsureResponse(LiveABRModeOff, app, stream), nil
	}
	return uc.abr.EnsureRoomABR(ctx, room, req.GetForceEager())
}

func randHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
