package data

import (
	"context"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	livev1 "github.com/media-project/media-project/api/live/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"google.golang.org/grpc"
)

type fakeLiveRowScanner struct {
	values []any
}

func (f fakeLiveRowScanner) Scan(dest ...any) error {
	for i, d := range dest {
		switch p := d.(type) {
		case *string:
			*p = f.values[i].(string)
		case *int16:
			*p = int16(f.values[i].(int))
		case *int32:
			*p = int32(f.values[i].(int))
		case *pgtype.Timestamptz:
			*p = f.values[i].(pgtype.Timestamptz)
		}
	}
	return nil
}

func TestScanLiveRoom_MapsStatusAndStartedAt(t *testing.T) {
	started := pgtype.Timestamptz{Time: time.Unix(1_700_000_000, 0).UTC(), Valid: true}
	empty := pgtype.Timestamptz{}
	row := fakeLiveRowScanner{values: []any{
		"room_1", "anchor_1", "Live", "sk_1", 2, "live", "room_1",
		"lk_room_1", "eg_1", "vid_dvr", 8, started, empty, started, started,
	}}
	room, err := scanLiveRoom(row)
	if err != nil {
		t.Fatalf("scanLiveRoom failed: %v", err)
	}
	if room.GetRoomId() != "room_1" || room.GetAnchorUid() != "anchor_1" || room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("unexpected room fields: %+v", room)
	}
	if room.GetLivekitRoomName() != "lk_room_1" || room.GetEgressId() != "eg_1" || room.GetDvrVideoId() != "vid_dvr" {
		t.Fatalf("unexpected link fields: %+v", room)
	}
	if room.GetStartedAtUnix() != 1_700_000_000 {
		t.Fatalf("started_at_unix = %d", room.GetStartedAtUnix())
	}
}

type fakeVodRPCServer struct {
	vodv1.UnimplementedVodServiceServer
	mu        sync.Mutex
	createReq *vodv1.CreateUploadSessionRequest
	complete  *vodv1.CompleteUploadRequest
}

func (f *fakeVodRPCServer) CreateUploadSession(_ context.Context, req *vodv1.CreateUploadSessionRequest) (*vodv1.CreateUploadSessionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createReq = req
	return &vodv1.CreateUploadSessionResponse{VideoId: "vid_dvr_1", RawObjectKey: "raw/dvr/a.mp4"}, nil
}

func (f *fakeVodRPCServer) CompleteUpload(_ context.Context, req *vodv1.CompleteUploadRequest) (*vodv1.CompleteUploadResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.complete = req
	return &vodv1.CompleteUploadResponse{WorkflowId: "wf-vod-vid_dvr_1", Status: vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING}, nil
}

func TestVodRPCTrigger_CallsRealGRPCClient(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer lis.Close()
	gsrv := grpc.NewServer()
	fake := &fakeVodRPCServer{}
	vodv1.RegisterVodServiceServer(gsrv, fake)
	go func() { _ = gsrv.Serve(lis) }()
	defer gsrv.Stop()

	trigger := NewVodRPCTriggerWithAddr(lis.Addr().String())
	defer trigger.Close()
	videoID, err := trigger.CreateVodFromDVR(context.Background(), "anchor_1", "回放", "/dvr/a.mp4")
	if err != nil {
		t.Fatalf("CreateVodFromDVR failed: %v", err)
	}
	if videoID != "vid_dvr_1" {
		t.Fatalf("videoID = %q, want vid_dvr_1", videoID)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.createReq == nil || fake.createReq.GetOwnerUid() != "anchor_1" || fake.createReq.GetFilename() != "/dvr/a.mp4" {
		t.Fatalf("unexpected create request: %+v", fake.createReq)
	}
	if fake.complete == nil || fake.complete.GetVideoId() != "vid_dvr_1" || fake.complete.GetRawObjectKey() != "/dvr/a.mp4" {
		t.Fatalf("unexpected complete request: %+v", fake.complete)
	}
}

func TestVodRPCTrigger_NilClientLocalFallback(t *testing.T) {
	trigger := &VodRPCTrigger{}
	videoID, err := trigger.CreateVodFromDVR(context.Background(), "a", "t", "/dvr/x.mp4")
	if err != nil || videoID != "vod_dvr_local" {
		t.Fatalf("local fallback = %q, err=%v", videoID, err)
	}
}

func TestPostgresLiveRepo_Integration(t *testing.T) {
	if os.Getenv("RUN_INTEGRATION_TESTS") != "1" {
		t.Skip("set RUN_INTEGRATION_TESTS=1 to run PostgreSQL integration test")
	}
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		dsn = "postgres://app:app_dev_password@127.0.0.1:5432/video_platform?sslmode=disable"
	}
	ctx := context.Background()
	repo, err := NewPostgresLiveRepoWithDSN(ctx, dsn, strings.TrimSpace(os.Getenv("REDIS_ADDR")))
	if err != nil {
		t.Fatalf("connect postgres/redis failed: %v", err)
	}
	defer repo.Close()

	roomID := "room_it_" + randomHexForTest()
	defer func() {
		_, _ = repo.pool.Exec(context.Background(), `DELETE FROM live.rooms WHERE room_id = $1`, roomID)
	}()
	room := &livev1.LiveRoom{
		RoomId:          roomID,
		AnchorUid:       "anchor_it",
		Title:           "integration",
		StreamKey:       "sk_" + roomID,
		Status:          livev1.RoomStatus_ROOM_STATUS_LIVE,
		SrsApp:          "live",
		SrsStream:       roomID,
		LivekitRoomName: "lk_" + roomID,
		MaxMicSlots:     8,
		ActiveMicUids:   []string{"guest_1", "guest_2"},
		StartedAtUnix:   time.Now().Unix(),
	}
	if err := repo.CreateRoom(ctx, room); err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	got, err := repo.GetRoom(ctx, roomID)
	if err != nil {
		t.Fatalf("GetRoom failed: %v", err)
	}
	if len(got.GetActiveMicUids()) != 2 {
		t.Fatalf("active mic uids = %v, want 2", got.GetActiveMicUids())
	}
	room.ActiveMicUids = []string{"guest_2", "guest_3"}
	if err := repo.SaveRoom(ctx, room); err != nil {
		t.Fatalf("SaveRoom failed: %v", err)
	}
	byStream, err := repo.GetRoomByStream(ctx, "live", roomID)
	if err != nil || len(byStream.GetActiveMicUids()) != 2 {
		t.Fatalf("GetRoomByStream failed: %v room=%+v", err, byStream)
	}
	byLiveKit, err := repo.GetRoomByLiveKitName(ctx, "lk_"+roomID)
	if err != nil || byLiveKit.GetRoomId() != roomID {
		t.Fatalf("GetRoomByLiveKitName failed: %v room=%+v", err, byLiveKit)
	}
	if err := repo.SetActiveClientID(ctx, roomID, "client_42"); err != nil {
		t.Fatalf("SetActiveClientID failed: %v", err)
	}
	clientID, err := repo.GetActiveClientID(ctx, roomID)
	if err != nil || clientID != "client_42" {
		t.Fatalf("GetActiveClientID = %q err=%v", clientID, err)
	}
	if err := repo.RecordDVR(ctx, roomID, "/dvr/it.mp4", "vid_it"); err != nil {
		t.Fatalf("RecordDVR failed: %v", err)
	}
}

func randomHexForTest() string {
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}
