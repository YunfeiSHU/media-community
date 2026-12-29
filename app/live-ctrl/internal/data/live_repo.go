package data

import (
	"context"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/pkg/media/livekit"
	"github.com/media-project/media-project/pkg/media/srs"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
)

// MemoryLiveRepo stores room state and DVR records in memory for local dev & tests.
type MemoryLiveRepo struct {
	mu          sync.RWMutex
	rooms       map[string]*livev1.LiveRoom
	streamIndex map[string]string
	livekitIdx  map[string]string
	clientIDs   map[string]string
	dvrFiles    map[string][]string
}

// NewMemoryLiveRepo constructs MemoryLiveRepo.
func NewMemoryLiveRepo() *MemoryLiveRepo {
	return &MemoryLiveRepo{
		rooms:       make(map[string]*livev1.LiveRoom),
		streamIndex: make(map[string]string),
		livekitIdx:  make(map[string]string),
		clientIDs:   make(map[string]string),
		dvrFiles:    make(map[string][]string),
	}
}

func streamKeyIdx(app, stream string) string {
	return app + "/" + stream
}

func (r *MemoryLiveRepo) CreateRoom(_ context.Context, room *livev1.LiveRoom) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setRoomLocked(room)
	r.streamIndex[streamKeyIdx(room.GetSrsApp(), room.GetSrsStream())] = room.GetRoomId()
	return nil
}

func (r *MemoryLiveRepo) setRoomLocked(room *livev1.LiveRoom) {
	roomID := room.GetRoomId()
	lkRoomName := room.GetLivekitRoomName()
	for name, id := range r.livekitIdx {
		if id == roomID && name != lkRoomName {
			delete(r.livekitIdx, name)
		}
	}
	r.rooms[roomID] = proto.Clone(room).(*livev1.LiveRoom)
	if lkRoomName != "" {
		r.livekitIdx[lkRoomName] = roomID
	}
}

func (r *MemoryLiveRepo) GetRoom(_ context.Context, roomID string) (*livev1.LiveRoom, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rm, ok := r.rooms[roomID]
	if !ok {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	return proto.Clone(rm).(*livev1.LiveRoom), nil
}

func (r *MemoryLiveRepo) GetRoomByStream(_ context.Context, app, stream string) (*livev1.LiveRoom, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rid, ok := r.streamIndex[streamKeyIdx(app, stream)]
	if !ok {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("stream %s/%s not found", app, stream)
	}
	return proto.Clone(r.rooms[rid]).(*livev1.LiveRoom), nil
}

func (r *MemoryLiveRepo) GetRoomByLiveKitName(_ context.Context, roomName string) (*livev1.LiveRoom, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rid, ok := r.livekitIdx[roomName]
	if !ok {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("livekit room %s not found", roomName)
	}
	rm, ok := r.rooms[rid]
	if !ok {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("livekit room %s not found", roomName)
	}
	return proto.Clone(rm).(*livev1.LiveRoom), nil
}

func (r *MemoryLiveRepo) SaveRoom(_ context.Context, room *livev1.LiveRoom) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setRoomLocked(room)
	return nil
}

// TransitionRoomLive atomically transitions a room to LIVE while preserving
// LINK_MIC status, egress and active mic slots.
func (r *MemoryLiveRepo) TransitionRoomLive(_ context.Context, roomID string, startedAtUnix int64, clientID string) (*livev1.LiveRoom, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.rooms[roomID]
	if !ok {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	if stored.GetStatus() == livev1.RoomStatus_ROOM_STATUS_BANNED {
		return nil, commonv1.ErrorErrorReasonForbidden("room banned")
	}
	if clientID != "" && r.clientIDs[roomID] == clientID {
		return proto.Clone(stored).(*livev1.LiveRoom), nil
	}
	r.clientIDs[roomID] = clientID
	room := proto.Clone(stored).(*livev1.LiveRoom)
	room.PublishId = biz.NewPublishID(clientID)
	room.StopPendingUntil = 0
	if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		room.Status = livev1.RoomStatus_ROOM_STATUS_LIVE
	}
	if startedAtUnix > 0 {
		room.StartedAtUnix = startedAtUnix
	} else {
		room.StartedAtUnix = time.Now().Unix()
	}
	r.setRoomLocked(room)
	return proto.Clone(room).(*livev1.LiveRoom), nil
}

// TransitionRoomIdle atomically transitions a non-BANNED room to IDLE, clears
// its egress id and deactivates any lingering active mic sessions.
func (r *MemoryLiveRepo) TransitionRoomIdle(_ context.Context, roomID string, expected string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.rooms[roomID]
	if !ok {
		return false, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	if stored.GetStatus() == livev1.RoomStatus_ROOM_STATUS_BANNED {
		return false, nil
	}
	if stored.GetStatus() == livev1.RoomStatus_ROOM_STATUS_IDLE &&
		stored.GetEgressId() == "" && len(stored.GetActiveMicUids()) == 0 {
		return false, nil
	}
	if r.clientIDs[roomID] != expected {
		return false, nil
	}
	delete(r.clientIDs, roomID)
	room := proto.Clone(stored).(*livev1.LiveRoom)
	room.Status = livev1.RoomStatus_ROOM_STATUS_IDLE
	room.PublishId = ""
	room.StopPendingUntil = 0
	room.EgressId = ""
	room.ActiveMicUids = nil
	r.setRoomLocked(room)
	return true, nil
}

// SetRoomLinkMic atomically records link-mic room metadata without overwriting
// concurrent active mic slot updates.
func (r *MemoryLiveRepo) SetRoomLinkMic(_ context.Context, roomID, livekitRoomName, egressID string) (*livev1.LiveRoom, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.rooms[roomID]
	if !ok {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	status := stored.GetStatus()
	if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return nil, commonv1.ErrorErrorReasonRoomNotLive("room is not live")
	}
	if status == livev1.RoomStatus_ROOM_STATUS_LINK_MIC && stored.GetEgressId() != "" && stored.GetEgressId() != egressID {
		return proto.Clone(stored).(*livev1.LiveRoom), nil
	}
	room := proto.Clone(stored).(*livev1.LiveRoom)
	room.LivekitRoomName = livekitRoomName
	room.EgressId = egressID
	room.Status = livev1.RoomStatus_ROOM_STATUS_LINK_MIC
	r.setRoomLocked(room)
	return proto.Clone(room).(*livev1.LiveRoom), nil
}

// BanRoom atomically marks a room BANNED and returns its latest active mic and
// egress state for concurrent cutoff operations.
func (r *MemoryLiveRepo) BanRoom(_ context.Context, roomID string) (*livev1.LiveRoom, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.rooms[roomID]
	if !ok {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	room := proto.Clone(stored).(*livev1.LiveRoom)
	room.Status = livev1.RoomStatus_ROOM_STATUS_BANNED
	r.setRoomLocked(room)
	return proto.Clone(room).(*livev1.LiveRoom), nil
}

// SetRoomDVRVideo atomically updates only the room's dvr_video_id.
func (r *MemoryLiveRepo) SetRoomDVRVideo(_ context.Context, roomID, vodVideoID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.rooms[roomID]
	if !ok {
		return commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	room := proto.Clone(stored).(*livev1.LiveRoom)
	room.DvrVideoId = vodVideoID
	r.setRoomLocked(room)
	return nil
}

// CompleteLinkMicStopIfEmpty atomically restores a LINK_MIC room to LIVE only
// when no active guest mic remains and the current egress matches egressID.
func (r *MemoryLiveRepo) CompleteLinkMicStopIfEmpty(_ context.Context, roomID, egressID string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.rooms[roomID]
	if !ok {
		return false, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC ||
		len(stored.GetActiveMicUids()) != 0 ||
		stored.GetEgressId() != egressID {
		return false, nil
	}
	room := proto.Clone(stored).(*livev1.LiveRoom)
	room.Status = livev1.RoomStatus_ROOM_STATUS_LIVE
	room.EgressId = ""
	r.setRoomLocked(room)
	return true, nil
}

func (r *MemoryLiveRepo) RecordDVR(_ context.Context, roomID, filePath, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dvrFiles[roomID] = append(r.dvrFiles[roomID], filePath)
	return nil
}

func (r *MemoryLiveRepo) SetActiveClientID(_ context.Context, roomID, clientID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clientIDs[roomID] = clientID
	return nil
}

func (r *MemoryLiveRepo) GetActiveClientID(_ context.Context, roomID string) (string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.clientIDs[roomID], nil
}

// TryOccupyMicSlot atomically checks capacity and occupies a mic slot under
// the repository write lock.
func (r *MemoryLiveRepo) TryOccupyMicSlot(_ context.Context, roomID, uid string, maxSlots int32) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.rooms[roomID]
	if !ok {
		return "", false, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	room := proto.Clone(stored).(*livev1.LiveRoom)
	status := room.GetStatus()
	if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return "", false, commonv1.ErrorErrorReasonRoomNotLive("room is not live")
	}
	lkRoomName := room.GetLivekitRoomName()
	if lkRoomName == "" {
		lkRoomName = "lk_" + roomID
		room.LivekitRoomName = lkRoomName
	}
	alreadyActive := false
	for _, existing := range room.GetActiveMicUids() {
		if existing == uid {
			alreadyActive = true
			break
		}
	}
	if !alreadyActive {
		effectiveMax := effectiveMicSlotLimit(maxSlots, room.GetMaxMicSlots())
		if len(room.GetActiveMicUids()) >= effectiveMax {
			return "", false, commonv1.ErrorErrorReasonMicSlotFull("mic slots are full")
		}
		room.ActiveMicUids = append(room.GetActiveMicUids(), uid)
	}
	r.setRoomLocked(room)
	return lkRoomName, alreadyActive, nil
}

// ReleaseMicSlot atomically deactivates a guest mic slot and optionally stops
// link-mic egress when the last active slot is removed.
func (r *MemoryLiveRepo) ReleaseMicSlot(_ context.Context, roomID, uid string, stopEgressOnEmpty bool) (*livev1.LiveRoom, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.rooms[roomID]
	if !ok {
		return nil, "", commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	room := proto.Clone(stored).(*livev1.LiveRoom)
	active := removeActiveMicUID(room.GetActiveMicUids(), uid)
	room.ActiveMicUids = active
	stoppedEgressID := ""
	if stopEgressOnEmpty && len(active) == 0 && room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		stoppedEgressID = room.GetEgressId()
		room.EgressId = ""
		room.Status = livev1.RoomStatus_ROOM_STATUS_LIVE
	}
	r.setRoomLocked(room)
	return proto.Clone(room).(*livev1.LiveRoom), stoppedEgressID, nil
}

// SyncEgressEnded atomically applies a LiveKit egress_ended callback without
// overwriting concurrent mic slot changes.
func (r *MemoryLiveRepo) SyncEgressEnded(_ context.Context, roomName, egressID string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	roomID, ok := r.livekitIdx[roomName]
	if !ok {
		return false, nil
	}
	stored, ok := r.rooms[roomID]
	if !ok {
		return false, nil
	}
	room := proto.Clone(stored).(*livev1.LiveRoom)
	if egressID == "" && room.GetEgressId() != "" {
		return false, nil
	}
	if egressID != "" && room.GetEgressId() != "" && egressID != room.GetEgressId() {
		return true, nil
	}
	room.EgressId = ""
	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		room.Status = livev1.RoomStatus_ROOM_STATUS_LIVE
		room.ActiveMicUids = nil
	}
	r.setRoomLocked(room)
	return true, nil
}

// ListLiveRooms returns all rooms currently in LIVE or LINK_MIC state.
func (r *MemoryLiveRepo) ListLiveRooms(_ context.Context) ([]biz.LivePublisher, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]biz.LivePublisher, 0)
	for _, room := range r.rooms {
		status := room.GetStatus()
		if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
			continue
		}
		out = append(out, biz.LivePublisher{LiveRoom: proto.Clone(room).(*livev1.LiveRoom), ClientID: r.clientIDs[room.RoomId]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GetRoomId() < out[j].GetRoomId() })
	return out, nil
}

func effectiveMicSlotLimit(requested, roomMax int32) int {
	effective := int(requested)
	if effective <= 0 {
		effective = int(roomMax)
	}
	if effective <= 0 {
		effective = 8
	}
	if effective > 9 {
		effective = 9
	}
	return effective
}

func removeActiveMicUID(uids []string, target string) []string {
	if target == "" {
		return uids
	}
	out := make([]string, 0, len(uids))
	for _, uid := range uids {
		if uid != target {
			out = append(out, uid)
		}
	}
	return out
}

// VodRPCTrigger invokes media-vod's gRPC interface to register DVR recordings as VOD.
type VodRPCTrigger struct {
	Client vodv1.VodServiceClient
	conn   *grpc.ClientConn
}

// NewVodRPCTrigger creates a VodRPCTrigger. When VOD_GRPC_ADDR is configured
// it dials media-vod and injects a real vodv1.VodServiceClient; otherwise the
// nil client falls back to the local recording ID.
func NewVodRPCTrigger() *VodRPCTrigger {
	trigger := &VodRPCTrigger{}
	if addr := strings.TrimSpace(os.Getenv("VOD_GRPC_ADDR")); addr != "" {
		conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err == nil {
			trigger.conn = conn
			trigger.Client = vodv1.NewVodServiceClient(conn)
		}
	}
	return trigger
}

// NewVodRPCTriggerWithAddr creates a VodRPCTrigger dialing the given media-vod address.
func NewVodRPCTriggerWithAddr(addr string) *VodRPCTrigger {
	trigger := &VodRPCTrigger{}
	if addr = strings.TrimSpace(addr); addr != "" {
		conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err == nil {
			trigger.conn = conn
			trigger.Client = vodv1.NewVodServiceClient(conn)
		}
	}
	return trigger
}

// Close releases the underlying gRPC connection, if any.
func (v *VodRPCTrigger) Close() {
	if v != nil && v.conn != nil {
		_ = v.conn.Close()
		v.conn = nil
		v.Client = nil
	}
}

func (v *VodRPCTrigger) CreateVodFromDVR(ctx context.Context, anchorUID, title, filePath string) (string, error) {
	if v.Client == nil {
		return "vod_dvr_local", nil
	}
	sess, err := v.Client.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid: anchorUID,
		Title:    title,
		Filename: filePath,
	})
	if err != nil {
		return "", err
	}
	_, err = v.Client.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId:      sess.GetVideoId(),
		RawObjectKey: filePath,
		OwnerUid:     anchorUID,
	})
	if err != nil {
		return "", err
	}
	return sess.GetVideoId(), nil
}

// SRSStreamController implements biz.StreamController via pkg/media/srs.
type SRSStreamController struct {
	Client *srs.Client
}

// NewSRSStreamController creates an SRSStreamController.
func NewSRSStreamController() *SRSStreamController {
	return NewSRSStreamControllerWithURL(os.Getenv("SRS_API_URL"))
}

// NewSRSStreamControllerWithURL creates an SRSStreamController targeting baseURL.
func NewSRSStreamControllerWithURL(baseURL string) *SRSStreamController {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		baseURL = "http://localhost:1985"
	}
	return &SRSStreamController{Client: srs.NewClient(baseURL)}
}

func (s *SRSStreamController) KickSRSClient(ctx context.Context, clientID string) error {
	return s.Client.KickClient(ctx, clientID)
}

// NewLiveKitRTCController constructs the LiveKit Twirp client from environment variables.
func NewLiveKitRTCController() *livekit.HTTPClient {
	return livekit.NewHTTPClient(os.Getenv("LIVEKIT_URL"), os.Getenv("LIVEKIT_API_KEY"), os.Getenv("LIVEKIT_API_SECRET"))
}

func (r *MemoryLiveRepo) ClaimStop(_ context.Context, req *livev1.StopPublishRequest, now int64) (biz.StopTarget, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	room := r.rooms[req.RoomId]
	t, err := biz.PlanStop(room, r.clientIDs[req.RoomId], req, now)
	if t.ClientID != "" {
		room.StopPendingUntil = t.Until
	}
	return t, err
}
