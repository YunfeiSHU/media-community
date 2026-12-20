package data

import (
	"context"
	"os"
	"strings"
	"sync"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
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
	return &SRSStreamController{Client: srs.NewClient("")}
}

func (s *SRSStreamController) KickSRSClient(ctx context.Context, clientID string) error {
	return s.Client.KickClient(ctx, clientID)
}

// NewLiveKitRTCController constructs the LiveKit Twirp client from environment variables.
func NewLiveKitRTCController() *livekit.HTTPClient {
	return livekit.NewHTTPClient(os.Getenv("LIVEKIT_URL"), os.Getenv("LIVEKIT_API_KEY"), os.Getenv("LIVEKIT_API_SECRET"))
}
