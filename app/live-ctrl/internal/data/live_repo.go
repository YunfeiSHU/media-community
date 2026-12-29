package data

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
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
	mu           sync.RWMutex
	rooms        map[string]*livev1.LiveRoom
	streamIndex  map[string]string
	livekitIdx   map[string]string
	clientIDs    map[string]string
	dvrFiles     map[string][]string
	applications map[string][]*livev1.LinkMicApplication
	pkSessions   map[string]*livev1.PkSession
}

// NewMemoryLiveRepo constructs MemoryLiveRepo.
func NewMemoryLiveRepo() *MemoryLiveRepo {
	return &MemoryLiveRepo{
		rooms:        make(map[string]*livev1.LiveRoom),
		streamIndex:  make(map[string]string),
		livekitIdx:   make(map[string]string),
		clientIDs:    make(map[string]string),
		dvrFiles:     make(map[string][]string),
		applications: make(map[string][]*livev1.LinkMicApplication),
		pkSessions:   make(map[string]*livev1.PkSession),
	}
}

func memRandHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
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
	room.LinkmicEnabled = false
	room.MixSrsStream = ""
	room.ActiveMicUids = nil
	r.expireRoomApplicationsLocked(roomID, time.Now().Unix())
	r.setRoomLocked(room)
	return true, nil
}

// SetRoomLinkMic atomically records link-mic room metadata without overwriting
// concurrent active mic slot updates.
func (r *MemoryLiveRepo) SetRoomLinkMic(ctx context.Context, roomID, livekitRoomName, egressID string) (*livev1.LiveRoom, error) {
	return r.SetRoomLinkMicState(ctx, roomID, livekitRoomName, egressID, "", "")
}

// SetRoomLinkMicState atomically enables link-mic and records room metadata,
// layout, and mix stream name without overwriting concurrent mic slots.
func (r *MemoryLiveRepo) SetRoomLinkMicState(_ context.Context, roomID, livekitRoomName, egressID, layout, mixStream string) (*livev1.LiveRoom, error) {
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
	room.LinkmicEnabled = true
	if strings.TrimSpace(layout) != "" {
		room.LinkmicLayout = strings.TrimSpace(layout)
	} else if room.GetLinkmicLayout() == "" {
		room.LinkmicLayout = "grid"
	}
	if strings.TrimSpace(mixStream) != "" {
		room.MixSrsStream = strings.TrimSpace(mixStream)
	}
	r.setRoomLocked(room)
	return proto.Clone(room).(*livev1.LiveRoom), nil
}

// ReserveLinkMicStart atomically claims an in-flight egress reservation so
// concurrent StartLinkMic callers never spawn duplicate Egress jobs.
func (r *MemoryLiveRepo) ReserveLinkMicStart(_ context.Context, roomID, livekitRoomName, pendingEgressID, layout, mixStream string) (*livev1.LiveRoom, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.rooms[roomID]
	if !ok {
		return nil, false, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	status := stored.GetStatus()
	if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return nil, false, commonv1.ErrorErrorReasonRoomNotLive("room is not live")
	}
	if status == livev1.RoomStatus_ROOM_STATUS_LINK_MIC && stored.GetEgressId() != "" {
		return proto.Clone(stored).(*livev1.LiveRoom), false, nil
	}
	room := proto.Clone(stored).(*livev1.LiveRoom)
	room.LivekitRoomName = livekitRoomName
	room.EgressId = pendingEgressID
	room.Status = livev1.RoomStatus_ROOM_STATUS_LINK_MIC
	room.LinkmicEnabled = true
	if strings.TrimSpace(layout) != "" {
		room.LinkmicLayout = strings.TrimSpace(layout)
	} else if room.GetLinkmicLayout() == "" {
		room.LinkmicLayout = "grid"
	}
	if strings.TrimSpace(mixStream) != "" {
		room.MixSrsStream = strings.TrimSpace(mixStream)
	}
	r.setRoomLocked(room)
	return proto.Clone(room).(*livev1.LiveRoom), true, nil
}

// FinalizeLinkMicEgress commits the real LiveKit egress ID only if the room
// still holds pendingEgressID and was not banned/stopped concurrently.
func (r *MemoryLiveRepo) FinalizeLinkMicEgress(_ context.Context, roomID, pendingEgressID, egressID string) (*livev1.LiveRoom, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.rooms[roomID]
	if !ok {
		return nil, false, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC || stored.GetEgressId() != pendingEgressID {
		return proto.Clone(stored).(*livev1.LiveRoom), false, nil
	}
	room := proto.Clone(stored).(*livev1.LiveRoom)
	room.EgressId = egressID
	r.setRoomLocked(room)
	return proto.Clone(room).(*livev1.LiveRoom), true, nil
}

// CancelLinkMicReservation rolls back a failed StartLinkMic reservation only
// when the room still holds pendingEgressID.
func (r *MemoryLiveRepo) CancelLinkMicReservation(_ context.Context, roomID, pendingEgressID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.rooms[roomID]
	if !ok {
		return nil
	}
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC || stored.GetEgressId() != pendingEgressID {
		return nil
	}
	room := proto.Clone(stored).(*livev1.LiveRoom)
	room.Status = livev1.RoomStatus_ROOM_STATUS_LIVE
	room.EgressId = ""
	room.LinkmicEnabled = false
	room.MixSrsStream = ""
	r.setRoomLocked(room)
	return nil
}

// SetRoomMixStream updates only mix_srs_stream without mutating anchor publish state.
func (r *MemoryLiveRepo) SetRoomMixStream(_ context.Context, roomID, mixStream string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.rooms[roomID]
	if !ok {
		return commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	room := proto.Clone(stored).(*livev1.LiveRoom)
	room.MixSrsStream = strings.TrimSpace(mixStream)
	r.setRoomLocked(room)
	return nil
}

// StopRoomLinkMic atomically turns off link-mic, clears mic slots, and expires
// pending/approved guest applications.
func (r *MemoryLiveRepo) StopRoomLinkMic(_ context.Context, roomID string) (*livev1.LiveRoom, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.rooms[roomID]
	if !ok {
		return nil, "", commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	status := stored.GetStatus()
	if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return nil, "", commonv1.ErrorErrorReasonRoomNotLive("room is not live")
	}
	room := proto.Clone(stored).(*livev1.LiveRoom)
	stoppedEgress := room.GetEgressId()
	room.Status = livev1.RoomStatus_ROOM_STATUS_LIVE
	room.EgressId = ""
	room.LinkmicEnabled = false
	room.MixSrsStream = ""
	room.ActiveMicUids = nil
	r.expireRoomApplicationsLocked(roomID, time.Now().Unix())
	r.setRoomLocked(room)
	return proto.Clone(room).(*livev1.LiveRoom), stoppedEgress, nil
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
	room.LinkmicEnabled = false
	room.MixSrsStream = ""
	r.expireRoomApplicationsLocked(roomID, time.Now().Unix())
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

// TryOccupyMicSlot atomically checks link-mic enablement, anchor approval, and
// capacity, then occupies a mic slot under the repository write lock.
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
	if status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC || !room.GetLinkmicEnabled() {
		return "", false, commonv1.ErrorErrorReasonForbidden("link mic is not enabled for this room")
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
		if uid != room.GetAnchorUid() && !r.hasApprovedApplicationLocked(roomID, uid) {
			return "", false, commonv1.ErrorErrorReasonForbidden("user %s is not approved for link mic", uid)
		}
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
		room.LinkmicEnabled = false
		room.MixSrsStream = ""
		r.expireRoomApplicationsLocked(roomID, time.Now().Unix())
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
		room.LinkmicEnabled = false
		room.MixSrsStream = ""
		room.ActiveMicUids = nil
		r.expireRoomApplicationsLocked(roomID, time.Now().Unix())
	}
	r.setRoomLocked(room)
	return true, nil
}

func (r *MemoryLiveRepo) hasApprovedApplicationLocked(roomID, uid string) bool {
	for _, app := range r.applications[roomID] {
		if app.GetApplicantUid() == uid && app.GetStatus() == livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_APPROVED {
			return true
		}
	}
	return false
}

func (r *MemoryLiveRepo) expireRoomApplicationsLocked(roomID string, nowUnix int64) {
	for _, app := range r.applications[roomID] {
		if app.GetStatus() == livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_PENDING ||
			app.GetStatus() == livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_APPROVED {
			app.Status = livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_EXPIRED
			if app.GetDecidedAtUnix() == 0 {
				app.DecidedAtUnix = nowUnix
			}
		}
	}
}

func (r *MemoryLiveRepo) ApplyLinkMic(_ context.Context, roomID, applicantUID string) (*livev1.LinkMicApplication, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	room, ok := r.rooms[roomID]
	if !ok {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_BANNED {
		return nil, commonv1.ErrorErrorReasonContentModerationBlocked("room is banned")
	}
	if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE && room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return nil, commonv1.ErrorErrorReasonRoomNotLive("room is not live")
	}
	if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC || !room.GetLinkmicEnabled() {
		return nil, commonv1.ErrorErrorReasonForbidden("link mic is not enabled for this room")
	}
	if applicantUID == room.GetAnchorUid() {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("anchor does not need to apply for link mic")
	}
	for _, existing := range r.applications[roomID] {
		if existing.GetApplicantUid() == applicantUID &&
			(existing.GetStatus() == livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_PENDING ||
				existing.GetStatus() == livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_APPROVED) {
			return proto.Clone(existing).(*livev1.LinkMicApplication), nil
		}
	}
	app := &livev1.LinkMicApplication{
		ApplicationId: "app_" + memRandHex(8),
		RoomId:        roomID,
		ApplicantUid:  applicantUID,
		Status:        livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_PENDING,
		CreatedAtUnix: time.Now().Unix(),
	}
	r.applications[roomID] = append(r.applications[roomID], app)
	return proto.Clone(app).(*livev1.LinkMicApplication), nil
}

func (r *MemoryLiveRepo) ListLinkMicApplications(_ context.Context, roomID string) ([]*livev1.LinkMicApplication, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if _, ok := r.rooms[roomID]; !ok {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	src := r.applications[roomID]
	out := make([]*livev1.LinkMicApplication, 0, len(src))
	for i := len(src) - 1; i >= 0; i-- {
		out = append(out, proto.Clone(src[i]).(*livev1.LinkMicApplication))
	}
	return out, nil
}

func (r *MemoryLiveRepo) DecideLinkMicApplication(_ context.Context, roomID, applicantUID string, approve bool) (*livev1.LinkMicApplication, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	room, ok := r.rooms[roomID]
	if !ok {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC || !room.GetLinkmicEnabled() {
		return nil, commonv1.ErrorErrorReasonForbidden("link mic is not enabled for this room")
	}
	now := time.Now().Unix()
	apps := r.applications[roomID]
	for i := len(apps) - 1; i >= 0; i-- {
		app := apps[i]
		if app.GetApplicantUid() != applicantUID {
			continue
		}
		if app.GetStatus() == livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_PENDING {
			if approve {
				app.Status = livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_APPROVED
			} else {
				app.Status = livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_REJECTED
			}
			app.DecidedAtUnix = now
			return proto.Clone(app).(*livev1.LinkMicApplication), nil
		}
		if approve && app.GetStatus() == livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_APPROVED {
			return proto.Clone(app).(*livev1.LinkMicApplication), nil
		}
	}
	return nil, commonv1.ErrorErrorReasonInvalidArgument("no pending link mic application for user %s", applicantUID)
}

func (r *MemoryLiveRepo) ApproveLinkMicGuests(_ context.Context, roomID string, guestUIDs []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	room, ok := r.rooms[roomID]
	if !ok {
		return commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	now := time.Now().Unix()
	for _, rawUID := range guestUIDs {
		uid := strings.TrimSpace(rawUID)
		if uid == "" || uid == room.GetAnchorUid() {
			continue
		}
		if r.hasApprovedApplicationLocked(roomID, uid) {
			continue
		}
		promoted := false
		for i := len(r.applications[roomID]) - 1; i >= 0; i-- {
			app := r.applications[roomID][i]
			if app.GetApplicantUid() == uid && app.GetStatus() == livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_PENDING {
				app.Status = livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_APPROVED
				app.DecidedAtUnix = now
				promoted = true
				break
			}
		}
		if !promoted {
			r.applications[roomID] = append(r.applications[roomID], &livev1.LinkMicApplication{
				ApplicationId: "app_" + memRandHex(8),
				RoomId:        roomID,
				ApplicantUid:  uid,
				Status:        livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_APPROVED,
				CreatedAtUnix: now,
				DecidedAtUnix: now,
			})
		}
	}
	return nil
}

func (r *MemoryLiveRepo) ExpireGuestApplication(_ context.Context, roomID, applicantUID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().Unix()
	for _, app := range r.applications[roomID] {
		if app.GetApplicantUid() == applicantUID &&
			app.GetStatus() == livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_APPROVED {
			app.Status = livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_EXPIRED
			app.DecidedAtUnix = now
		}
	}
	return nil
}

func (r *MemoryLiveRepo) settleExpiredPkLocked(nowUnix int64) {
	for _, s := range r.pkSessions {
		if s.GetStatus() == livev1.PkSessionStatus_PK_SESSION_STATUS_ACTIVE &&
			s.GetEndsAtUnix() > 0 && nowUnix >= s.GetEndsAtUnix() {
			s.Status = livev1.PkSessionStatus_PK_SESSION_STATUS_SETTLED
		}
	}
}

func (r *MemoryLiveRepo) CreatePkSession(_ context.Context, session *livev1.PkSession, nowUnix int64) (*livev1.PkSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settleExpiredPkLocked(nowUnix)
	for _, existing := range r.pkSessions {
		if existing.GetStatus() != livev1.PkSessionStatus_PK_SESSION_STATUS_INVITED &&
			existing.GetStatus() != livev1.PkSessionStatus_PK_SESSION_STATUS_ACTIVE {
			continue
		}
		if existing.GetHomeRoomId() == session.GetHomeRoomId() ||
			existing.GetAwayRoomId() == session.GetHomeRoomId() ||
			existing.GetHomeRoomId() == session.GetAwayRoomId() ||
			existing.GetAwayRoomId() == session.GetAwayRoomId() {
			return nil, commonv1.ErrorErrorReasonInvalidArgument("one of the rooms already has an active or invited PK session")
		}
	}
	stored := proto.Clone(session).(*livev1.PkSession)
	r.pkSessions[stored.GetPkId()] = stored
	return proto.Clone(stored).(*livev1.PkSession), nil
}

func (r *MemoryLiveRepo) GetPkSession(_ context.Context, pkID string) (*livev1.PkSession, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.pkSessions[pkID]
	if !ok {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("pk session %s not found", pkID)
	}
	return proto.Clone(s).(*livev1.PkSession), nil
}

func (r *MemoryLiveRepo) GetActivePkSession(_ context.Context, roomID string, nowUnix int64) (*livev1.PkSession, bool, error) {
	r.mu.RLock()
	var expiredID string
	for _, s := range r.pkSessions {
		if s.GetHomeRoomId() != roomID && s.GetAwayRoomId() != roomID {
			continue
		}
		if s.GetStatus() == livev1.PkSessionStatus_PK_SESSION_STATUS_ACTIVE {
			if s.GetEndsAtUnix() > 0 && nowUnix >= s.GetEndsAtUnix() {
				expiredID = s.GetPkId()
				break
			}
			cloned := proto.Clone(s).(*livev1.PkSession)
			r.mu.RUnlock()
			return cloned, false, nil
		}
		if s.GetStatus() == livev1.PkSessionStatus_PK_SESSION_STATUS_INVITED {
			cloned := proto.Clone(s).(*livev1.PkSession)
			r.mu.RUnlock()
			return cloned, false, nil
		}
	}
	r.mu.RUnlock()
	if expiredID == "" {
		return nil, false, nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.pkSessions[expiredID]; ok &&
		s.GetStatus() == livev1.PkSessionStatus_PK_SESSION_STATUS_ACTIVE &&
		s.GetEndsAtUnix() > 0 && nowUnix >= s.GetEndsAtUnix() {
		s.Status = livev1.PkSessionStatus_PK_SESSION_STATUS_SETTLED
		return proto.Clone(s).(*livev1.PkSession), true, nil
	}
	return nil, false, nil
}

func (r *MemoryLiveRepo) AcceptPkSession(_ context.Context, pkID, operatorUID string, nowUnix int64) (*livev1.PkSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.pkSessions[pkID]
	if !ok {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("pk session %s not found", pkID)
	}
	if s.GetAwayAnchorUid() != operatorUID {
		return nil, commonv1.ErrorErrorReasonForbidden("only away room anchor can accept PK battle")
	}
	if s.GetStatus() != livev1.PkSessionStatus_PK_SESSION_STATUS_INVITED {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("pk session %s is not in INVITED state", pkID)
	}
	s.Status = livev1.PkSessionStatus_PK_SESSION_STATUS_ACTIVE
	s.StartedAtUnix = nowUnix
	s.EndsAtUnix = nowUnix + int64(s.GetDurationSec())
	return proto.Clone(s).(*livev1.PkSession), nil
}

func (r *MemoryLiveRepo) EndPkSession(_ context.Context, pkID, operatorUID string) (*livev1.PkSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.pkSessions[pkID]
	if !ok {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("pk session %s not found", pkID)
	}
	if s.GetHomeAnchorUid() != operatorUID && s.GetAwayAnchorUid() != operatorUID {
		return nil, commonv1.ErrorErrorReasonForbidden("only participating anchors can end PK battle")
	}
	switch s.GetStatus() {
	case livev1.PkSessionStatus_PK_SESSION_STATUS_INVITED:
		s.Status = livev1.PkSessionStatus_PK_SESSION_STATUS_CANCELLED
	case livev1.PkSessionStatus_PK_SESSION_STATUS_ACTIVE:
		s.Status = livev1.PkSessionStatus_PK_SESSION_STATUS_SETTLED
	}
	return proto.Clone(s).(*livev1.PkSession), nil
}

func (r *MemoryLiveRepo) AddPkScore(_ context.Context, roomID string, deltaCents int64, nowUnix int64) (*livev1.PkSession, bool, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.pkSessions {
		if s.GetStatus() != livev1.PkSessionStatus_PK_SESSION_STATUS_ACTIVE {
			continue
		}
		if s.GetHomeRoomId() != roomID && s.GetAwayRoomId() != roomID {
			continue
		}
		if s.GetEndsAtUnix() > 0 && nowUnix >= s.GetEndsAtUnix() {
			s.Status = livev1.PkSessionStatus_PK_SESSION_STATUS_SETTLED
			return proto.Clone(s).(*livev1.PkSession), false, true, nil
		}
		if s.GetHomeRoomId() == roomID {
			s.HomeScoreCents += deltaCents
		} else {
			s.AwayScoreCents += deltaCents
		}
		return proto.Clone(s).(*livev1.PkSession), true, false, nil
	}
	return nil, false, false, nil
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

// VodRPCTrigger invokes media-vod's gRPC interface to upload verified DVR
// recordings to MinIO raw-upload and trigger normal Temporal transcoding.
type VodRPCTrigger struct {
	Client   vodv1.VodServiceClient
	DVRRoot  string
	Uploader DVRFileUploader
	conn     *grpc.ClientConn
}

// NewVodRPCTrigger creates a VodRPCTrigger. When VOD_GRPC_ADDR is configured
// it dials media-vod and injects a real vodv1.VodServiceClient; otherwise the
// nil client falls back to the local recording ID.
func NewVodRPCTrigger() *VodRPCTrigger {
	trigger := &VodRPCTrigger{
		DVRRoot:  strings.TrimSpace(os.Getenv("SRS_DVR_ROOT")),
		Uploader: NewPresignedHTTPDVRUploader(nil),
	}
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
	trigger := &VodRPCTrigger{
		DVRRoot:  strings.TrimSpace(os.Getenv("SRS_DVR_ROOT")),
		Uploader: NewPresignedHTTPDVRUploader(nil),
	}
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
	resolvedPath, err := ResolveDVRFilePath(v.DVRRoot, filePath)
	if err != nil {
		return "", err
	}
	sizeBytes, sha256Hex, err := VerifyAndHashDVRFile(resolvedPath)
	if err != nil {
		return "", err
	}
	filename := filepath.Base(resolvedPath)
	if filename == "" || filename == "." || filename == string(filepath.Separator) {
		filename = "dvr_recording.mp4"
	}
	sess, err := v.Client.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid:  anchorUID,
		Title:     title,
		Filename:  filename,
		SizeBytes: sizeBytes,
		Sha256:    sha256Hex,
	})
	if err != nil {
		return "", err
	}
	if sess.GetInstantHit() && strings.TrimSpace(sess.GetUploadUrl()) == "" && !strings.EqualFold(sess.GetUploadMode(), "multipart") {
		return sess.GetVideoId(), nil
	}
	uploader := v.Uploader
	if uploader == nil {
		uploader = NewPresignedHTTPDVRUploader(nil)
	}
	rawKey := strings.TrimSpace(sess.GetRawObjectKey())
	if rawKey == "" {
		rawKey = filePath
	}
	completeReq := &vodv1.CompleteUploadRequest{
		VideoId:      sess.GetVideoId(),
		RawObjectKey: rawKey,
		OwnerUid:     anchorUID,
	}
	if strings.EqualFold(sess.GetUploadMode(), "multipart") && strings.TrimSpace(sess.GetUploadId()) != "" {
		parts, err := uploader.UploadMultipart(ctx, v.Client, anchorUID, sess, resolvedPath, sizeBytes)
		if err != nil {
			return "", err
		}
		completeReq.UploadId = sess.GetUploadId()
		completeReq.Parts = parts
	} else {
		if err := uploader.UploadSingle(ctx, sess.GetUploadUrl(), resolvedPath, sizeBytes); err != nil {
			return "", err
		}
	}
	if _, err := v.Client.CompleteUpload(ctx, completeReq); err != nil {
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
