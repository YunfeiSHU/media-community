package data

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	commonv1 "github.com/media-project/media-project/api/common/v1"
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
		case *int64:
			*p = f.values[i].(int64)
		case *int16:
			*p = int16(f.values[i].(int))
		case *int32:
			*p = int32(f.values[i].(int))
		case *bool:
			*p = f.values[i].(bool)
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
		"lk_room_1", "eg_1", "vid_dvr", 8, started, empty, started, started, "pub_ver", int64(1700000015),
		true, "room_1_mix", "pk-split",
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
	if room.PublishId != "pub_ver" || room.StopPendingUntil != 1700000015 {
		t.Fatal("missing publication fields")
	}
	if !room.GetLinkmicEnabled() || room.GetMixSrsStream() != "room_1_mix" || room.GetLinkmicLayout() != "pk-split" {
		t.Fatalf("missing link-mic metadata fields: %+v", room)
	}
	if room.GetStartedAtUnix() != 1_700_000_000 {
		t.Fatalf("started_at_unix = %d", room.GetStartedAtUnix())
	}
}

type fakeVodRPCServer struct {
	vodv1.UnimplementedVodServiceServer
	mu        sync.Mutex
	uploadURL string
	createReq *vodv1.CreateUploadSessionRequest
	complete  *vodv1.CompleteUploadRequest
}

func (f *fakeVodRPCServer) CreateUploadSession(_ context.Context, req *vodv1.CreateUploadSessionRequest) (*vodv1.CreateUploadSessionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createReq = req
	return &vodv1.CreateUploadSessionResponse{
		VideoId:      "vid_dvr_1",
		RawObjectKey: "raw/dvr/a.mp4",
		UploadUrl:    f.uploadURL,
		UploadMode:   "single",
	}, nil
}

func (f *fakeVodRPCServer) CompleteUpload(_ context.Context, req *vodv1.CompleteUploadRequest) (*vodv1.CompleteUploadResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.complete = req
	return &vodv1.CompleteUploadResponse{WorkflowId: "wf-vod-vid_dvr_1", Status: vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING}, nil
}

func TestVodRPCTrigger_CallsRealGRPCClient(t *testing.T) {
	var uploaded int
	putSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			uploaded++
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer putSrv.Close()

	dvrDir := t.TempDir()
	dvrFile := filepath.Join(dvrDir, "a.mp4")
	if err := os.WriteFile(dvrFile, []byte("dvr-mp4-data"), 0o600); err != nil {
		t.Fatalf("write dvr file: %v", err)
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = lis.Close() }()
	gsrv := grpc.NewServer()
	fake := &fakeVodRPCServer{uploadURL: putSrv.URL + "/raw-upload/raw/dvr/a.mp4"}
	vodv1.RegisterVodServiceServer(gsrv, fake)
	go func() { _ = gsrv.Serve(lis) }()
	defer gsrv.Stop()

	trigger := NewVodRPCTriggerWithAddr(lis.Addr().String())
	defer trigger.Close()
	videoID, err := trigger.CreateVodFromDVR(context.Background(), "anchor_1", "回放", dvrFile)
	if err != nil {
		t.Fatalf("CreateVodFromDVR failed: %v", err)
	}
	if videoID != "vid_dvr_1" {
		t.Fatalf("videoID = %q, want vid_dvr_1", videoID)
	}
	if uploaded != 1 {
		t.Fatalf("uploaded PUT count = %d, want 1", uploaded)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.createReq == nil || fake.createReq.GetOwnerUid() != "anchor_1" || fake.createReq.GetFilename() != "a.mp4" || fake.createReq.GetSizeBytes() != 12 {
		t.Fatalf("unexpected create request: %+v", fake.createReq)
	}
	if fake.complete == nil || fake.complete.GetVideoId() != "vid_dvr_1" || fake.complete.GetRawObjectKey() != "raw/dvr/a.mp4" {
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
	if err := repo.SetRoomDVRVideo(ctx, roomID, "vid_it_dvr"); err != nil {
		t.Fatalf("SetRoomDVRVideo failed: %v", err)
	}
	dvrRoom, err := repo.GetRoom(ctx, roomID)
	if err != nil {
		t.Fatalf("GetRoom after SetRoomDVRVideo failed: %v", err)
	}
	if dvrRoom.GetDvrVideoId() != "vid_it_dvr" ||
		dvrRoom.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE ||
		len(dvrRoom.GetActiveMicUids()) != 2 {
		t.Fatalf("SetRoomDVRVideo must only update dvr_video_id: %+v", dvrRoom)
	}

	micRoomID := "room_it_mic_" + randomHexForTest()
	defer func() {
		_, _ = repo.pool.Exec(context.Background(), `DELETE FROM live.rooms WHERE room_id = $1`, micRoomID)
	}()
	micRoom := &livev1.LiveRoom{
		RoomId:         micRoomID,
		AnchorUid:      "anchor_it",
		Title:          "integration mic",
		StreamKey:      "sk_" + micRoomID,
		Status:         livev1.RoomStatus_ROOM_STATUS_LINK_MIC,
		LinkmicEnabled: true,
		SrsApp:         "live",
		SrsStream:      micRoomID,
		MaxMicSlots:    1,
	}
	if err := repo.CreateRoom(ctx, micRoom); err != nil {
		t.Fatalf("CreateRoom mic room failed: %v", err)
	}

	// Unapproved guest must be rejected with FORBIDDEN.
	if _, _, err := repo.TryOccupyMicSlot(ctx, micRoomID, "guest_unapproved", 0); !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected FORBIDDEN for unapproved guest, got %v", err)
	}

	// TryOccupyMicSlot: 20 concurrent approved guests competing for 1 slot.
	const micGuests = 20
	guestList := make([]string, micGuests)
	for i := 0; i < micGuests; i++ {
		guestList[i] = "guest_it_" + strconv.Itoa(i)
	}
	if err := repo.ApproveLinkMicGuests(ctx, micRoomID, guestList); err != nil {
		t.Fatalf("ApproveLinkMicGuests failed: %v", err)
	}
	release := make(chan struct{})
	occupyErrs := make([]error, micGuests)
	var wg sync.WaitGroup
	for i := 0; i < micGuests; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-release
			_, _, err := repo.TryOccupyMicSlot(ctx, micRoomID, "guest_it_"+strconv.Itoa(idx), 0)
			occupyErrs[idx] = err
		}(i)
	}
	close(release)
	wg.Wait()
	success := 0
	full := 0
	var winner string
	for i, err := range occupyErrs {
		switch {
		case err == nil:
			success++
			winner = "guest_it_" + strconv.Itoa(i)
		case commonv1.IsErrorReasonMicSlotFull(err):
			full++
		default:
			t.Fatalf("TryOccupyMicSlot guest %d unexpected error: %v", i, err)
		}
	}
	if success != 1 || full != micGuests-1 {
		t.Fatalf("TryOccupyMicSlot success=%d full=%d, want 1/%d", success, full, micGuests-1)
	}
	gotMic, err := repo.GetRoom(ctx, micRoomID)
	if err != nil {
		t.Fatalf("GetRoom mic room failed: %v", err)
	}
	if got := gotMic.GetActiveMicUids(); len(got) != 1 || got[0] != winner {
		t.Fatalf("active mics = %v, want [%s]", got, winner)
	}

	// ReleaseMicSlot without stopping egress keeps LINK_MIC status.
	released, stopped, err := repo.ReleaseMicSlot(ctx, micRoomID, winner, false)
	if err != nil || stopped != "" || len(released.GetActiveMicUids()) != 0 ||
		released.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		t.Fatalf("ReleaseMicSlot(false) = room=%+v stopped=%q err=%v", released, stopped, err)
	}

	// SetRoomLinkMic persists link-mic metadata without overwriting mic slots.
	if err := repo.ApproveLinkMicGuests(ctx, micRoomID, []string{"guest_link_it"}); err != nil {
		t.Fatalf("ApproveLinkMicGuests for link mic failed: %v", err)
	}
	if _, _, err := repo.TryOccupyMicSlot(ctx, micRoomID, "guest_link_it", 0); err != nil {
		t.Fatalf("TryOccupyMicSlot for link mic failed: %v", err)
	}
	linked, err := repo.SetRoomLinkMic(ctx, micRoomID, "lk_"+micRoomID, "EG_it_link")
	if err != nil {
		t.Fatalf("SetRoomLinkMic failed: %v", err)
	}
	if linked.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC ||
		linked.GetEgressId() != "EG_it_link" ||
		len(linked.GetActiveMicUids()) != 1 || linked.GetActiveMicUids()[0] != "guest_link_it" {
		t.Fatalf("SetRoomLinkMic returned unexpected room: %+v", linked)
	}
	fetchedLink, err := repo.GetRoom(ctx, micRoomID)
	if err != nil || fetchedLink.GetLivekitRoomName() != "lk_"+micRoomID ||
		fetchedLink.GetEgressId() != "EG_it_link" ||
		len(fetchedLink.GetActiveMicUids()) != 1 {
		t.Fatalf("GetRoom after SetRoomLinkMic = %+v err=%v", fetchedLink, err)
	}

	// TransitionRoomLive preserves LINK_MIC status, egress and active mics.
	liveRoom, err := repo.TransitionRoomLive(ctx, micRoomID, time.Now().Unix(), "")
	if err != nil {
		t.Fatalf("TransitionRoomLive on LINK_MIC failed: %v", err)
	}
	if liveRoom.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC ||
		liveRoom.GetEgressId() != "EG_it_link" ||
		len(liveRoom.GetActiveMicUids()) != 1 || liveRoom.GetActiveMicUids()[0] != "guest_link_it" {
		t.Fatalf("TransitionRoomLive LINK_MIC mutated room: %+v", liveRoom)
	}

	// TransitionRoomIdle clears egress and deactivates active mic sessions.
	updated, err := repo.TransitionRoomIdle(ctx, micRoomID, "")
	if err != nil || !updated {
		t.Fatalf("TransitionRoomIdle = (%v, %v), want (true, nil)", updated, err)
	}
	idleRoom, err := repo.GetRoom(ctx, micRoomID)
	if err != nil {
		t.Fatalf("GetRoom after TransitionRoomIdle failed: %v", err)
	}
	if idleRoom.GetStatus() != livev1.RoomStatus_ROOM_STATUS_IDLE ||
		idleRoom.GetEgressId() != "" || len(idleRoom.GetActiveMicUids()) != 0 {
		t.Fatalf("TransitionRoomIdle left unexpected room: %+v", idleRoom)
	}
	if updated, err := repo.TransitionRoomIdle(ctx, micRoomID, ""); err != nil || updated {
		t.Fatalf("second TransitionRoomIdle = (%v, %v), want (false, nil)", updated, err)
	}

	// TransitionRoomLive from IDLE sets LIVE and started_at.
	startedAt := time.Now().Unix()
	liveAgain, err := repo.TransitionRoomLive(ctx, micRoomID, startedAt, "")
	if err != nil || liveAgain.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE ||
		liveAgain.GetStartedAtUnix() != startedAt {
		t.Fatalf("TransitionRoomLive from IDLE = room=%+v err=%v", liveAgain, err)
	}

	// SyncEgressEnded stale/empty guard/matching behavior.
	if _, err := repo.SetRoomLinkMic(ctx, micRoomID, "lk_"+micRoomID, "EG_sync_it"); err != nil {
		t.Fatalf("SetRoomLinkMic for egress sync failed: %v", err)
	}
	if err := repo.ApproveLinkMicGuests(ctx, micRoomID, []string{"guest_sync_it"}); err != nil {
		t.Fatalf("ApproveLinkMicGuests for egress sync failed: %v", err)
	}
	if _, _, err := repo.TryOccupyMicSlot(ctx, micRoomID, "guest_sync_it", 0); err != nil {
		t.Fatalf("TryOccupyMicSlot for egress sync failed: %v", err)
	}
	accepted, err := repo.SyncEgressEnded(ctx, "lk_"+micRoomID, "EG_stale")
	if err != nil || !accepted {
		t.Fatalf("stale SyncEgressEnded = (%v, %v), want (true, nil)", accepted, err)
	}
	afterStale, _ := repo.GetRoom(ctx, micRoomID)
	if afterStale.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC ||
		afterStale.GetEgressId() != "EG_sync_it" || len(afterStale.GetActiveMicUids()) != 1 {
		t.Fatalf("stale SyncEgressEnded mutated room: %+v", afterStale)
	}
	accepted, err = repo.SyncEgressEnded(ctx, "lk_"+micRoomID, "")
	if err != nil || accepted {
		t.Fatalf("empty-egress SyncEgressEnded = (%v, %v), want (false, nil)", accepted, err)
	}
	afterEmpty, _ := repo.GetRoom(ctx, micRoomID)
	if afterEmpty.GetEgressId() != "EG_sync_it" || len(afterEmpty.GetActiveMicUids()) != 1 {
		t.Fatalf("empty-egress SyncEgressEnded cleared active egress: %+v", afterEmpty)
	}
	accepted, err = repo.SyncEgressEnded(ctx, "lk_"+micRoomID, "EG_sync_it")
	if err != nil || !accepted {
		t.Fatalf("matching SyncEgressEnded = (%v, %v), want (true, nil)", accepted, err)
	}
	afterSync, _ := repo.GetRoom(ctx, micRoomID)
	if afterSync.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE ||
		afterSync.GetEgressId() != "" || len(afterSync.GetActiveMicUids()) != 0 {
		t.Fatalf("matching SyncEgressEnded did not restore LIVE: %+v", afterSync)
	}

	// CompleteLinkMicStopIfEmpty rejects mismatched egress and non-empty mics,
	// then restores LIVE once the last mic is released and egress matches.
	if _, err := repo.SetRoomLinkMic(ctx, micRoomID, "lk_"+micRoomID, "EG_complete_it"); err != nil {
		t.Fatalf("SetRoomLinkMic for complete failed: %v", err)
	}
	if err := repo.ApproveLinkMicGuests(ctx, micRoomID, []string{"guest_complete_it"}); err != nil {
		t.Fatalf("ApproveLinkMicGuests for complete failed: %v", err)
	}
	if _, _, err := repo.TryOccupyMicSlot(ctx, micRoomID, "guest_complete_it", 0); err != nil {
		t.Fatalf("TryOccupyMicSlot for complete failed: %v", err)
	}
	completed, err := repo.CompleteLinkMicStopIfEmpty(ctx, micRoomID, "EG_wrong")
	if err != nil || completed {
		t.Fatalf("CompleteLinkMicStopIfEmpty mismatch = (%v, %v), want (false, nil)", completed, err)
	}
	afterMismatch, _ := repo.GetRoom(ctx, micRoomID)
	if afterMismatch.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC ||
		afterMismatch.GetEgressId() != "EG_complete_it" ||
		len(afterMismatch.GetActiveMicUids()) != 1 {
		t.Fatalf("CompleteLinkMicStopIfEmpty mismatch mutated room: %+v", afterMismatch)
	}
	completed, err = repo.CompleteLinkMicStopIfEmpty(ctx, micRoomID, "EG_complete_it")
	if err != nil || completed {
		t.Fatalf("CompleteLinkMicStopIfEmpty with active mic = (%v, %v), want (false, nil)", completed, err)
	}
	afterActiveMic, _ := repo.GetRoom(ctx, micRoomID)
	if afterActiveMic.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC ||
		afterActiveMic.GetEgressId() != "EG_complete_it" ||
		len(afterActiveMic.GetActiveMicUids()) != 1 {
		t.Fatalf("CompleteLinkMicStopIfEmpty with active mic mutated room: %+v", afterActiveMic)
	}
	if _, _, err := repo.ReleaseMicSlot(ctx, micRoomID, "guest_complete_it", false); err != nil {
		t.Fatalf("ReleaseMicSlot before complete failed: %v", err)
	}
	completed, err = repo.CompleteLinkMicStopIfEmpty(ctx, micRoomID, "EG_complete_it")
	if err != nil || !completed {
		t.Fatalf("CompleteLinkMicStopIfEmpty matching = (%v, %v), want (true, nil)", completed, err)
	}
	afterComplete, _ := repo.GetRoom(ctx, micRoomID)
	if afterComplete.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE ||
		afterComplete.GetEgressId() != "" || len(afterComplete.GetActiveMicUids()) != 0 {
		t.Fatalf("CompleteLinkMicStopIfEmpty did not restore LIVE: %+v", afterComplete)
	}

	// ReleaseMicSlot(stopEgressOnEmpty=true) restores LIVE and returns egress.
	if _, err := repo.SetRoomLinkMic(ctx, micRoomID, "lk_"+micRoomID, "EG_release_it"); err != nil {
		t.Fatalf("SetRoomLinkMic for release failed: %v", err)
	}
	if err := repo.ApproveLinkMicGuests(ctx, micRoomID, []string{"guest_release_it"}); err != nil {
		t.Fatalf("ApproveLinkMicGuests for release failed: %v", err)
	}
	if _, _, err := repo.TryOccupyMicSlot(ctx, micRoomID, "guest_release_it", 0); err != nil {
		t.Fatalf("TryOccupyMicSlot for release failed: %v", err)
	}
	released, stopped, err = repo.ReleaseMicSlot(ctx, micRoomID, "guest_release_it", true)
	if err != nil || stopped != "EG_release_it" ||
		released.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE ||
		released.GetEgressId() != "" || len(released.GetActiveMicUids()) != 0 {
		t.Fatalf("ReleaseMicSlot(true) = room=%+v stopped=%q err=%v", released, stopped, err)
	}

	// BanRoom persists BANNED and returns the latest active mic/egress state.
	banRoomID := "room_it_ban_" + randomHexForTest()
	defer func() {
		_, _ = repo.pool.Exec(context.Background(), `DELETE FROM live.rooms WHERE room_id = $1`, banRoomID)
	}()
	banRoom := &livev1.LiveRoom{
		RoomId:          banRoomID,
		AnchorUid:       "anchor_it",
		Title:           "integration ban",
		StreamKey:       "sk_" + banRoomID,
		Status:          livev1.RoomStatus_ROOM_STATUS_LINK_MIC,
		LinkmicEnabled:  true,
		SrsApp:          "live",
		SrsStream:       banRoomID,
		LivekitRoomName: "lk_" + banRoomID,
		EgressId:        "EG_ban_it",
		MaxMicSlots:     4,
		ActiveMicUids:   []string{"guest_ban_1", "guest_ban_2"},
	}
	if err := repo.CreateRoom(ctx, banRoom); err != nil {
		t.Fatalf("CreateRoom ban room failed: %v", err)
	}
	if err := repo.ApproveLinkMicGuests(ctx, banRoomID, []string{"guest_ban_3"}); err != nil {
		t.Fatalf("ApproveLinkMicGuests before BanRoom failed: %v", err)
	}
	if _, _, err := repo.TryOccupyMicSlot(ctx, banRoomID, "guest_ban_3", 0); err != nil {
		t.Fatalf("TryOccupyMicSlot before BanRoom failed: %v", err)
	}
	banned, err := repo.BanRoom(ctx, banRoomID)
	if err != nil {
		t.Fatalf("BanRoom failed: %v", err)
	}
	if banned.GetStatus() != livev1.RoomStatus_ROOM_STATUS_BANNED ||
		banned.GetEgressId() != "EG_ban_it" ||
		len(banned.GetActiveMicUids()) != 3 {
		t.Fatalf("BanRoom returned unexpected room: %+v", banned)
	}
	persistedBan, err := repo.GetRoom(ctx, banRoomID)
	if err != nil {
		t.Fatalf("GetRoom after BanRoom failed: %v", err)
	}
	if persistedBan.GetStatus() != livev1.RoomStatus_ROOM_STATUS_BANNED ||
		persistedBan.GetEgressId() != "EG_ban_it" ||
		len(persistedBan.GetActiveMicUids()) != 3 {
		t.Fatalf("BanRoom did not persist expected state: %+v", persistedBan)
	}

	// ListLiveRooms returns LIVE/LINK_MIC rooms including the test rooms.
	liveRooms, err := repo.ListLiveRooms(ctx)
	if err != nil {
		t.Fatalf("ListLiveRooms failed: %v", err)
	}
	found := make(map[string]livev1.RoomStatus, len(liveRooms))
	for _, r := range liveRooms {
		found[r.GetRoomId()] = r.GetStatus()
	}
	if found[roomID] != livev1.RoomStatus_ROOM_STATUS_LIVE ||
		found[micRoomID] != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("ListLiveRooms missing test rooms: room=%v micRoom=%v",
			found[roomID], found[micRoomID])
	}
	if _, ok := found[banRoomID]; ok {
		t.Fatalf("ListLiveRooms must exclude BANNED room %s", banRoomID)
	}
}

func randomHexForTest() string {
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}
