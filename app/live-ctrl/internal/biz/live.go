package biz

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/pkg/media/livekit"
	"github.com/media-project/media-project/pkg/media/srs"
)

// LivePublisher is a single transactional observation for reconciliation.
type LivePublisher struct {
	*livev1.LiveRoom
	ClientID string
}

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
	TryOccupyMicSlot(ctx context.Context, roomID, uid string, maxSlots int32) (livekitRoomName string, alreadyActive bool, err error)
	ReleaseMicSlot(ctx context.Context, roomID, uid string, stopEgressOnEmpty bool) (room *livev1.LiveRoom, stoppedEgressID string, err error)
	TransitionRoomLive(ctx context.Context, roomID string, startedAtUnix int64, clientID string) (*livev1.LiveRoom, error)
	TransitionRoomIdle(ctx context.Context, roomID string, expected string) (bool, error)
	SetRoomLinkMic(ctx context.Context, roomID, livekitRoomName, egressID string) (*livev1.LiveRoom, error)
	SetRoomLinkMicState(ctx context.Context, roomID, livekitRoomName, egressID, layout, mixStream string) (*livev1.LiveRoom, error)
	ReserveLinkMicStart(ctx context.Context, roomID, livekitRoomName, pendingEgressID, layout, mixStream string) (room *livev1.LiveRoom, won bool, err error)
	FinalizeLinkMicEgress(ctx context.Context, roomID, pendingEgressID, egressID string) (room *livev1.LiveRoom, committed bool, err error)
	CancelLinkMicReservation(ctx context.Context, roomID, pendingEgressID string) error
	SetRoomMixStream(ctx context.Context, roomID, mixStream string) error
	StopRoomLinkMic(ctx context.Context, roomID string) (room *livev1.LiveRoom, stoppedEgressID string, err error)
	ApplyLinkMic(ctx context.Context, roomID, applicantUID string) (*livev1.LinkMicApplication, error)
	ListLinkMicApplications(ctx context.Context, roomID string) ([]*livev1.LinkMicApplication, error)
	DecideLinkMicApplication(ctx context.Context, roomID, applicantUID string, approve bool) (*livev1.LinkMicApplication, error)
	ApproveLinkMicGuests(ctx context.Context, roomID string, guestUIDs []string) error
	ExpireGuestApplication(ctx context.Context, roomID, applicantUID string) error
	CreatePkSession(ctx context.Context, session *livev1.PkSession, nowUnix int64) (*livev1.PkSession, error)
	GetPkSession(ctx context.Context, pkID string) (*livev1.PkSession, error)
	GetActivePkSession(ctx context.Context, roomID string, nowUnix int64) (session *livev1.PkSession, autoSettled bool, err error)
	AcceptPkSession(ctx context.Context, pkID, operatorUID string, nowUnix int64) (*livev1.PkSession, error)
	EndPkSession(ctx context.Context, pkID, operatorUID string) (*livev1.PkSession, error)
	AddPkScore(ctx context.Context, roomID string, deltaCents int64, nowUnix int64) (session *livev1.PkSession, updated bool, autoSettled bool, err error)
	ClaimStop(ctx context.Context, req *livev1.StopPublishRequest, now int64) (StopTarget, error)
	BanRoom(ctx context.Context, roomID string) (*livev1.LiveRoom, error)
	SetRoomDVRVideo(ctx context.Context, roomID, vodVideoID string) error
	CompleteLinkMicStopIfEmpty(ctx context.Context, roomID, egressID string) (bool, error)
	SyncEgressEnded(ctx context.Context, roomName, egressID string) (accepted bool, err error)
	ListLiveRooms(ctx context.Context) ([]LivePublisher, error)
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

// RoomEventNotifier is an optional extension of SystemNotifier for broadcasting
// structured link-mic, stream-route, and PK lifecycle events to room_sys:<room_id>.
type RoomEventNotifier interface {
	NotifyRoomEvent(ctx context.Context, roomID, eventType string, payload any) error
}

// LiveUsecase encapsulates live streaming and hook orchestration.
type LiveUsecase struct {
	repo             LiveRepo
	vodTrigger       VodTrigger
	streamCtrl       StreamController
	rtc              livekit.RTCController
	notifier         SystemNotifier
	abr              LiveABRController
	pushDomain       string
	egressPushDomain string
	egressToken      string
	mixClientsMu     sync.Mutex
	mixClients       map[string]string
	dvrDedupMu       sync.Mutex
	dvrSeen          map[string]string
}

// NewLiveUsecase constructs LiveUsecase.
func NewLiveUsecase(repo LiveRepo, vodTrigger VodTrigger, streamCtrl StreamController, rtc livekit.RTCController) *LiveUsecase {
	token := strings.TrimSpace(os.Getenv("LIVE_EGRESS_TOKEN"))
	if token == "" {
		token = "eg_" + randHex(16)
	}
	return &LiveUsecase{
		repo:        repo,
		vodTrigger:  vodTrigger,
		streamCtrl:  streamCtrl,
		rtc:         rtc,
		pushDomain:  "rtmp://localhost:1935",
		egressToken: token,
		mixClients:  make(map[string]string),
		dvrSeen:     make(map[string]string),
	}
}

// WithEgressPushDomain configures the RTMP base URL that LiveKit Egress pushes
// composite mix streams to (e.g. rtmp://srs:1935 inside Docker/K8s).
func (uc *LiveUsecase) WithEgressPushDomain(domain string) *LiveUsecase {
	trimmed := strings.TrimRight(strings.TrimSpace(domain), "/")
	if trimmed != "" {
		uc.egressPushDomain = trimmed
	}
	return uc
}

// WithEgressToken overrides the internal egress_token shared with SRS on_publish.
func (uc *LiveUsecase) WithEgressToken(token string) *LiveUsecase {
	if trimmed := strings.TrimSpace(token); trimmed != "" {
		uc.egressToken = trimmed
	}
	return uc
}

// EgressToken returns the internal egress_token required to publish `<room>_mix`.
func (uc *LiveUsecase) EgressToken() string {
	return uc.egressToken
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

// WithPushDomain configures the RTMP push domain (trailing slashes are trimmed).
func (uc *LiveUsecase) WithPushDomain(domain string) *LiveUsecase {
	trimmed := strings.TrimRight(strings.TrimSpace(domain), "/")
	if trimmed != "" {
		uc.pushDomain = trimmed
	}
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

func (uc *LiveUsecase) buildEgressMixPushURL(room *livev1.LiveRoom) (string, string) {
	baseDomain := uc.egressPushDomain
	if baseDomain == "" {
		baseDomain = uc.pushDomain
	}
	mixStream := srs.BuildMixStreamName(room.GetSrsStream())
	rtmpURL := fmt.Sprintf("%s/%s/%s?egress_token=%s",
		baseDomain, room.GetSrsApp(), mixStream, url.QueryEscape(uc.egressToken))
	return mixStream, rtmpURL
}

func (uc *LiveUsecase) trackMixClient(roomID, clientID string) {
	if strings.TrimSpace(roomID) == "" || strings.TrimSpace(clientID) == "" {
		return
	}
	uc.mixClientsMu.Lock()
	if uc.mixClients == nil {
		uc.mixClients = make(map[string]string)
	}
	uc.mixClients[roomID] = strings.TrimSpace(clientID)
	uc.mixClientsMu.Unlock()
}

func (uc *LiveUsecase) popMixClient(roomID string) string {
	uc.mixClientsMu.Lock()
	defer uc.mixClientsMu.Unlock()
	if uc.mixClients == nil {
		return ""
	}
	cid := uc.mixClients[roomID]
	delete(uc.mixClients, roomID)
	return cid
}

func (uc *LiveUsecase) notifyStreamRouteChanged(ctx context.Context, room *livev1.LiveRoom, mode, activeStream string) {
	if room == nil || strings.TrimSpace(activeStream) == "" {
		return
	}
	app := strings.TrimSpace(room.GetSrsApp())
	if app == "" {
		app = "live"
	}
	uc.notifyRoomEvent(ctx, room.GetRoomId(), "stream_route_changed", map[string]any{
		"room_id":    room.GetRoomId(),
		"mode":       mode,
		"srs_app":    app,
		"srs_stream": activeStream,
		"flv_path":   fmt.Sprintf("/%s/%s.flv", app, activeStream),
		"hls_path":   fmt.Sprintf("/%s/%s.m3u8", app, activeStream),
	})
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
	if baseStream, ok := srs.ParseMixStreamName(req.GetStream()); ok {
		token := srs.ExtractQueryParam(req.GetParam(), "egress_token")
		if !constantTimeEqualString(token, uc.egressToken) {
			return &livev1.OnSrsPublishResponse{Code: 403, Message: "invalid egress token"}, nil
		}
		room, err := uc.repo.GetRoomByStream(ctx, req.GetApp(), baseStream)
		if err != nil {
			return &livev1.OnSrsPublishResponse{Code: 404, Message: "room not found"}, nil
		}
		if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_BANNED {
			return &livev1.OnSrsPublishResponse{Code: 403, Message: "room banned"}, nil
		}
		if req.GetClientId() != "" {
			uc.trackMixClient(room.GetRoomId(), req.GetClientId())
		}
		if err := uc.repo.SetRoomMixStream(ctx, room.GetRoomId(), req.GetStream()); err != nil {
			log.Printf("live mix publish: persist mix_srs_stream failed room_id=%s: %v", room.GetRoomId(), err)
		}
		uc.notifyStreamRouteChanged(ctx, room, "mix", req.GetStream())
		return &livev1.OnSrsPublishResponse{Code: 0, Message: "ok"}, nil
	}

	if baseStream, _, ok := srs.ParseDerivedStreamName(req.GetStream()); ok {
		if uc.abr == nil {
			return &livev1.OnSrsPublishResponse{Code: 403, Message: "abr controller unavailable"}, nil
		}
		token := srs.ExtractQueryParam(req.GetParam(), "abr_token")
		if !constantTimeEqualString(token, uc.abr.InternalToken()) {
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
	if !constantTimeEqualString(key, room.GetStreamKey()) {
		return &livev1.OnSrsPublishResponse{Code: 403, Message: "invalid stream key"}, nil
	}
	updatedRoom, err := uc.repo.TransitionRoomLive(ctx, room.GetRoomId(), time.Now().Unix(), req.GetClientId())
	if err != nil {
		if commonv1.IsErrorReasonRoomNotFound(err) {
			return &livev1.OnSrsPublishResponse{Code: 404, Message: "room not found"}, nil
		}
		if commonv1.IsErrorReasonForbidden(err) || commonv1.IsErrorReasonContentModerationBlocked(err) {
			return &livev1.OnSrsPublishResponse{Code: 403, Message: "room banned"}, nil
		}
		return &livev1.OnSrsPublishResponse{Code: 500, Message: "persist error"}, nil
	}
	room = updatedRoom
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
	if baseStream, ok := srs.ParseMixStreamName(req.GetStream()); ok {
		if room, err := uc.repo.GetRoomByStream(ctx, req.GetApp(), baseStream); err == nil {
			_ = uc.popMixClient(room.GetRoomId())
			_ = uc.repo.SetRoomMixStream(ctx, room.GetRoomId(), "")
			uc.notifyStreamRouteChanged(ctx, room, "origin", room.GetSrsStream())
		}
		return &livev1.OnSrsUnpublishResponse{Code: 0, Message: "ok"}, nil
	}
	if _, _, ok := srs.ParseDerivedStreamName(req.GetStream()); ok {
		return &livev1.OnSrsUnpublishResponse{Code: 0, Message: "ignored"}, nil
	}
	room, err := uc.repo.GetRoomByStream(ctx, req.GetApp(), req.GetStream())
	if err != nil {
		return &livev1.OnSrsUnpublishResponse{Code: 0, Message: "ignored"}, nil
	}
	if req.GetClientId() == "" {
		// A callback without identity cannot disprove a newer publish.
		return &livev1.OnSrsUnpublishResponse{Message: "awaiting reconciliation"}, nil
	}
	updated, err := uc.repo.TransitionRoomIdle(ctx, room.GetRoomId(), req.GetClientId())
	if err != nil {
		log.Printf("live unpublish: persist room failed room_id=%s: %v", room.GetRoomId(), err)
	}
	if updated {
		uc.stopIdleABR(ctx, room.GetRoomId())
	}
	return &livev1.OnSrsUnpublishResponse{Code: 0, Message: "ok"}, nil
}

func (uc *LiveUsecase) stopIdleABR(ctx context.Context, id string) {
	if uc.abr == nil {
		return
	}
	current, err := uc.repo.GetRoom(ctx, id)
	if err != nil || current.GetStatus() != livev1.RoomStatus_ROOM_STATUS_IDLE {
		return
	}
	if err := uc.abr.StopRoomABR(ctx, id); err != nil {
		log.Printf("stop ABR %s: %v", id, err)
	}
	_ = uc.abr.PopDerivedClients(id)
}

// ReconcileLiveRooms compares persisted LIVE/LINK_MIC rooms against the active
// SRS stream list and transitions drifted rooms back to IDLE. Prober errors are
// returned immediately so transient SRS failures never mark live rooms offline.
func (uc *LiveUsecase) ReconcileLiveRooms(ctx context.Context, prober LiveStreamProber, gracePeriod time.Duration) (int, error) {
	if prober == nil {
		return 0, fmt.Errorf("live reconcile: stream prober is not configured")
	}
	rooms, err := uc.repo.ListLiveRooms(ctx)
	if err != nil {
		return 0, fmt.Errorf("live reconcile: list live rooms: %w", err)
	}
	streams, err := prober.ListActiveStreams(ctx)
	if err != nil {
		return 0, fmt.Errorf("live reconcile: list active SRS streams: %w", err)
	}
	active := make(map[string]struct{}, len(streams))
	for _, stream := range streams {
		if !stream.Active {
			continue
		}
		app := strings.TrimSpace(stream.App)
		if app == "" {
			app = defaultLiveABRApp
		}
		if strings.TrimSpace(stream.Name) == "" {
			continue
		}
		active[streamKeyIdx(app, stream.Name)] = struct{}{}
	}
	now := time.Now()
	reconciled := 0
	var lastErr error
	for _, room := range rooms {
		if room.LiveRoom == nil {
			continue
		}
		status := room.GetStatus()
		if status == livev1.RoomStatus_ROOM_STATUS_BANNED {
			continue
		}
		if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
			continue
		}
		app := strings.TrimSpace(room.GetSrsApp())
		if app == "" {
			app = defaultLiveABRApp
		}
		stream := strings.TrimSpace(room.GetSrsStream())
		if stream == "" {
			stream = strings.TrimSpace(room.GetRoomId())
		}
		if _, ok := active[streamKeyIdx(app, stream)]; ok {
			continue
		}
		if gracePeriod > 0 && room.GetStartedAtUnix() > 0 {
			if now.Sub(time.Unix(room.GetStartedAtUnix(), 0)) < gracePeriod {
				continue
			}
		}
		updated, err := uc.repo.TransitionRoomIdle(ctx, room.GetRoomId(), room.ClientID)
		if err != nil {
			lastErr = fmt.Errorf("live reconcile: persist room %s: %w", room.GetRoomId(), err)
			log.Printf("live reconcile audit: event=room_reconcile_failed room_id=%s previous_status=%s reason=srs_stream_missing error=%v",
				room.GetRoomId(), status.String(), err)
			continue
		}
		if !updated {
			continue
		}
		uc.stopIdleABR(ctx, room.GetRoomId())
		reconciled++
		log.Printf("live reconcile audit: event=room_reconciled room_id=%s previous_status=%s new_status=IDLE reason=srs_stream_missing app=%s stream=%s",
			room.GetRoomId(), status.String(), app, stream)
	}
	return reconciled, lastErr
}

func constantTimeEqualString(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func streamKeyIdx(app, stream string) string {
	return app + "/" + stream
}

// ListLiveRooms returns all currently LIVE or LINK_MIC rooms for background
// moderation and reconciliation scanners.
func (uc *LiveUsecase) ListLiveRooms(ctx context.Context) ([]LivePublisher, error) {
	if uc == nil || uc.repo == nil {
		return nil, nil
	}
	return uc.repo.ListLiveRooms(ctx)
}

// OnSrsDvr converts SRS DVR recording into a VOD asset via media-vod with
// per-(room, file) idempotent deduplication.
func (uc *LiveUsecase) OnSrsDvr(ctx context.Context, req *livev1.OnSrsDvrRequest) (*livev1.OnSrsDvrResponse, error) {
	if _, ok := srs.ParseMixStreamName(req.GetStream()); ok {
		return &livev1.OnSrsDvrResponse{Code: 0, Message: "ignored"}, nil
	}
	if _, _, ok := srs.ParseDerivedStreamName(req.GetStream()); ok {
		return &livev1.OnSrsDvrResponse{Code: 0, Message: "ignored"}, nil
	}
	room, err := uc.repo.GetRoomByStream(ctx, req.GetApp(), req.GetStream())
	if err != nil {
		return &livev1.OnSrsDvrResponse{Code: 404, Message: "room not found"}, nil
	}
	filePath := strings.TrimSpace(req.GetFile())
	if filePath == "" {
		return &livev1.OnSrsDvrResponse{Code: 400, Message: "missing dvr file"}, nil
	}
	dedupKey := room.GetRoomId() + "::" + filePath
	uc.dvrDedupMu.Lock()
	if uc.dvrSeen == nil {
		uc.dvrSeen = make(map[string]string)
	}
	if _, exists := uc.dvrSeen[dedupKey]; exists {
		uc.dvrDedupMu.Unlock()
		return &livev1.OnSrsDvrResponse{Code: 0, Message: "duplicate"}, nil
	}
	uc.dvrSeen[dedupKey] = "pending"
	uc.dvrDedupMu.Unlock()

	var vodID string
	if uc.vodTrigger != nil {
		vodID, err = uc.vodTrigger.CreateVodFromDVR(ctx, room.GetAnchorUid(), room.GetTitle()+" - 回放", filePath)
		if err != nil {
			uc.dvrDedupMu.Lock()
			delete(uc.dvrSeen, dedupKey)
			uc.dvrDedupMu.Unlock()
			return &livev1.OnSrsDvrResponse{Code: 500, Message: "dvr trigger failed"}, nil
		}
		room.DvrVideoId = vodID
		if err := uc.repo.SetRoomDVRVideo(ctx, room.GetRoomId(), vodID); err != nil {
			log.Printf("live dvr: persist dvr video failed room_id=%s: %v", room.GetRoomId(), err)
		}
	}
	uc.dvrDedupMu.Lock()
	uc.dvrSeen[dedupKey] = vodID
	uc.dvrDedupMu.Unlock()
	_ = uc.repo.RecordDVR(ctx, room.GetRoomId(), filePath, vodID)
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
