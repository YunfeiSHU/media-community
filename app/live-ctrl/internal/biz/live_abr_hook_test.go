package biz_test

import (
	"context"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/pkg/media/srs"
)

const hookABRToken = "hook-secret"

type hookStreamCtrl struct {
	mu     sync.Mutex
	kicked []string
	delay  time.Duration
}

func (s *hookStreamCtrl) KickSRSClient(ctx context.Context, clientID string) error {
	if s.delay > 0 {
		timer := time.NewTimer(s.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	s.kicked = append(s.kicked, clientID)
	s.mu.Unlock()
	return nil
}

func (s *hookStreamCtrl) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.kicked...)
}

func newHookABRManager(t *testing.T, mode biz.LiveABRMode, prober *fakeABRProber, runner *fakeABRRunner) *biz.LiveABRManager {
	t.Helper()
	if runner == nil {
		runner = newFakeABRRunner()
	}
	mgr := biz.NewLiveABRManager(biz.LiveABRConfig{
		Mode:          mode,
		IdleTTL:       time.Minute,
		InternalToken: hookABRToken,
		RTMPBaseURL:   "rtmp://127.0.0.1:1935",
	}, prober, runner)
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

func createHookRoom(t *testing.T, repo *data.MemoryLiveRepo, roomID string, status livev1.RoomStatus) *livev1.LiveRoom {
	t.Helper()
	room := &livev1.LiveRoom{
		RoomId:    roomID,
		AnchorUid: "anchor-1",
		Title:     "Hook room",
		StreamKey: "sk_hook",
		Status:    status,
		SrsApp:    "live",
		SrsStream: roomID,
	}
	if err := repo.CreateRoom(context.Background(), room); err != nil {
		t.Fatalf("CreateRoom(%s) failed: %v", roomID, err)
	}
	return room
}

func TestHook_DerivedPublishIsolationAndSecurity(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	room := createHookRoom(t, repo, "room_derived", livev1.RoomStatus_ROOM_STATUS_IDLE)
	runner := newFakeABRRunner()
	prober := &fakeABRProber{streams: []srs.StreamInfo{fullHDStream("room_derived")}}
	mgr := newHookABRManager(t, biz.LiveABRModePushEager, prober, runner)
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, nil, nil).WithABRController(mgr)

	// Valid derived publish is allowed without changing room status or starting transcode.
	resp, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:      room.GetSrsApp(),
		Stream:   room.GetSrsStream() + "_720p",
		ClientId: "derived-cid-1",
		Param:    "?abr_token=" + hookABRToken + "&key=" + room.GetStreamKey(),
	})
	if err != nil || resp.GetCode() != 0 {
		t.Fatalf("valid derived publish rejected: resp=%+v err=%v", resp, err)
	}
	stored, err := uc.GetRoom(ctx, room.GetRoomId())
	if err != nil {
		t.Fatalf("GetRoom failed: %v", err)
	}
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("derived publish must not change status, got %v", stored.GetStatus())
	}
	time.Sleep(50 * time.Millisecond)
	if runner.jobCount() != 0 {
		t.Fatalf("derived publish must not recursively start transcode")
	}
	if tracked := mgr.PopDerivedClients(room.GetRoomId()); len(tracked) != 1 || tracked[0] != "derived-cid-1" {
		t.Fatalf("derived clients = %v, want [derived-cid-1]", tracked)
	}

	// Forged token is rejected with 403.
	forged, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:      room.GetSrsApp(),
		Stream:   room.GetSrsStream() + "_480p",
		ClientId: "derived-cid-forged",
		Param:    "?abr_token=forged",
	})
	if err != nil || forged.GetCode() != 403 {
		t.Fatalf("forged derived token resp=%+v err=%v, want 403", forged, err)
	}
	if tracked := mgr.PopDerivedClients(room.GetRoomId()); len(tracked) != 0 {
		t.Fatalf("forged token must not track client, got %v", tracked)
	}

	// No controller configured: derived publish is rejected.
	noABR := biz.NewLiveUsecase(repo, &stubVodTrigger{}, nil, nil)
	noCtrl, err := noABR.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:    room.GetSrsApp(),
		Stream: room.GetSrsStream() + "_360p",
		Param:  "?abr_token=" + hookABRToken,
	})
	if err != nil || noCtrl.GetCode() != 403 {
		t.Fatalf("derived publish without controller resp=%+v err=%v, want 403", noCtrl, err)
	}

	// Missing base room -> 404.
	missing, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:    "live",
		Stream: "room_missing_720p",
		Param:  "?abr_token=" + hookABRToken,
	})
	if err != nil || missing.GetCode() != 404 {
		t.Fatalf("missing base room resp=%+v err=%v, want 404", missing, err)
	}

	// Banned base room -> 403 even with valid token.
	room.Status = livev1.RoomStatus_ROOM_STATUS_BANNED
	if err := repo.SaveRoom(ctx, room); err != nil {
		t.Fatalf("SaveRoom failed: %v", err)
	}
	banned, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:      room.GetSrsApp(),
		Stream:   room.GetSrsStream() + "_720p",
		ClientId: "derived-banned",
		Param:    "?abr_token=" + hookABRToken,
	})
	if err != nil || banned.GetCode() != 403 {
		t.Fatalf("banned room derived publish resp=%+v err=%v, want 403", banned, err)
	}
}

func TestHook_DerivedUnpublishAndDVRIgnored(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	room := createHookRoom(t, repo, "room_ignore", livev1.RoomStatus_ROOM_STATUS_LIVE)
	mgr := newHookABRManager(t, biz.LiveABRModePullOnDemand, &fakeABRProber{}, nil)
	vodTrig := &stubVodTrigger{}
	uc := biz.NewLiveUsecase(repo, vodTrig, nil, nil).WithABRController(mgr)

	unpub, err := uc.OnSrsUnpublish(ctx, &livev1.OnSrsUnpublishRequest{
		App:    room.GetSrsApp(),
		Stream: room.GetSrsStream() + "_480p",
	})
	if err != nil || unpub.GetCode() != 0 {
		t.Fatalf("derived unpublish resp=%+v err=%v, want code 0", unpub, err)
	}
	stored, _ := uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("derived unpublish must not change status, got %v", stored.GetStatus())
	}

	dvrDerived, err := uc.OnSrsDvr(ctx, &livev1.OnSrsDvrRequest{
		App:    room.GetSrsApp(),
		Stream: room.GetSrsStream() + "_360p",
		File:   "/data/dvr/derived.mp4",
	})
	if err != nil || dvrDerived.GetCode() != 0 {
		t.Fatalf("derived DVR resp=%+v err=%v, want code 0", dvrDerived, err)
	}
	if vodTrig.called != 0 {
		t.Fatalf("derived DVR must not trigger VOD, called=%d", vodTrig.called)
	}

	dvrOrigin, err := uc.OnSrsDvr(ctx, &livev1.OnSrsDvrRequest{
		App:    room.GetSrsApp(),
		Stream: room.GetSrsStream(),
		File:   "/data/dvr/origin.mp4",
	})
	if err != nil || dvrOrigin.GetCode() != 0 || vodTrig.called != 1 {
		t.Fatalf("origin DVR failed: resp=%+v called=%d err=%v", dvrOrigin, vodTrig.called, err)
	}
}

func TestHook_MainPublishAsyncAndUnpublishStopsABR(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	room := createHookRoom(t, repo, "room_main", livev1.RoomStatus_ROOM_STATUS_IDLE)
	runner := newFakeABRRunner()
	prober := &fakeABRProber{
		streams: []srs.StreamInfo{fullHDStream("room_main")},
		delay:   250 * time.Millisecond,
	}
	mgr := newHookABRManager(t, biz.LiveABRModePushEager, prober, runner)
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, nil, nil).WithABRController(mgr)

	start := time.Now()
	pub, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:      room.GetSrsApp(),
		Stream:   room.GetSrsStream(),
		ClientId: "main-cid",
		Param:    "?key=" + room.GetStreamKey(),
	})
	elapsed := time.Since(start)
	if err != nil || pub.GetCode() != 0 {
		t.Fatalf("origin publish failed: resp=%+v err=%v", pub, err)
	}
	if elapsed > 150*time.Millisecond {
		t.Fatalf("OnSrsPublish blocked on ABR notification for %s", elapsed)
	}
	stored, _ := uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("origin publish status = %v, want LIVE", stored.GetStatus())
	}
	runner.waitStarted(t)
	if runner.jobCount() != 1 {
		t.Fatalf("push_eager origin publish jobs = %d, want 1", runner.jobCount())
	}

	unpub, err := uc.OnSrsUnpublish(ctx, &livev1.OnSrsUnpublishRequest{ClientId: "main-cid",
		App:    room.GetSrsApp(),
		Stream: room.GetSrsStream(),
	})
	if err != nil || unpub.GetCode() != 0 {
		t.Fatalf("origin unpublish failed: resp=%+v err=%v", unpub, err)
	}
	runner.waitStopped(t)
	if runner.activeCount() != 0 {
		t.Fatalf("main unpublish must stop transcode synchronously")
	}
	stored, _ = uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("main unpublish status = %v, want IDLE", stored.GetStatus())
	}
}

func TestHook_ForceCutoffStopsABRAndKicksDerivedWithin3s(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	room := createHookRoom(t, repo, "room_cutoff", livev1.RoomStatus_ROOM_STATUS_LIVE)
	if err := repo.SetActiveClientID(ctx, room.GetRoomId(), "main-cid"); err != nil {
		t.Fatalf("SetActiveClientID failed: %v", err)
	}
	runner := newFakeABRRunner()
	runner.stopDelay = 150 * time.Millisecond
	prober := &fakeABRProber{streams: []srs.StreamInfo{fullHDStream("room_cutoff")}}
	mgr := newHookABRManager(t, biz.LiveABRModePullOnDemand, prober, runner)
	streamCtrl := &hookStreamCtrl{delay: 150 * time.Millisecond}
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, streamCtrl, nil).WithABRController(mgr)

	if _, err := mgr.EnsureRoomABR(ctx, room, false); err != nil {
		t.Fatalf("EnsureRoomABR failed: %v", err)
	}
	runner.waitStarted(t)
	mgr.TrackDerivedClient(room.GetRoomId(), "derived-cid-1")
	mgr.TrackDerivedClient(room.GetRoomId(), "derived-cid-2")

	start := time.Now()
	resp, err := uc.ForceCutoff(ctx, &livev1.ForceCutoffRequest{
		RoomId: room.GetRoomId(),
		Reason: "compliance cutoff",
	})
	wall := time.Since(start)
	if err != nil {
		t.Fatalf("ForceCutoff failed: %v", err)
	}
	if !resp.GetDisconnected() || wall > 3*time.Second {
		t.Fatalf("ForceCutoff resp=%+v wall=%s, want disconnected within 3s", resp, wall)
	}
	if wall > 900*time.Millisecond {
		t.Fatalf("ForceCutoff ops were not concurrent, took %s", wall)
	}
	runner.waitStopped(t)
	if runner.activeCount() != 0 || runner.stopCount() != 1 {
		t.Fatalf("ForceCutoff did not stop ABR: active=%d stops=%d", runner.activeCount(), runner.stopCount())
	}
	kicked := streamCtrl.snapshot()
	kickSet := make(map[string]bool, len(kicked))
	for _, id := range kicked {
		kickSet[id] = true
	}
	for _, want := range []string{"main-cid", "derived-cid-1", "derived-cid-2"} {
		if !kickSet[want] {
			t.Fatalf("ForceCutoff kicked = %v, missing %s", kicked, want)
		}
	}
	if len(kicked) != 3 {
		t.Fatalf("ForceCutoff kicked = %v, want main + 2 derived", kicked)
	}
	if left := mgr.PopDerivedClients(room.GetRoomId()); len(left) != 0 {
		t.Fatalf("derived clients not drained by ForceCutoff: %v", left)
	}
	stored, _ := uc.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_BANNED {
		t.Fatalf("room status = %v, want BANNED", stored.GetStatus())
	}
}

func TestHook_EnsureLiveABR_Branches(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	createHookRoom(t, repo, "room_ensure", livev1.RoomStatus_ROOM_STATUS_LIVE)
	createHookRoom(t, repo, "room_banned", livev1.RoomStatus_ROOM_STATUS_BANNED)

	// Nil ABR controller degrades to origin-only response.
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, nil, nil)
	resp, err := uc.EnsureLiveABR(ctx, &livev1.EnsureLiveABRRequest{RoomId: "room_ensure"})
	if err != nil {
		t.Fatalf("EnsureLiveABR degraded failed: %v", err)
	}
	if resp.GetMode() != string(biz.LiveABRModeOff) || resp.GetTranscodingActive() ||
		resp.GetSrsApp() != "live" || resp.GetMasterStream() != "room_ensure" ||
		len(resp.GetProfiles()) != 1 ||
		resp.GetProfiles()[0].GetPlaylistPath() != "/live/room_ensure.m3u8" {
		t.Fatalf("unexpected degraded EnsureLiveABR response: %+v", resp)
	}

	if _, err := uc.EnsureLiveABR(ctx, &livev1.EnsureLiveABRRequest{RoomId: "missing"}); !commonv1.IsErrorReasonRoomNotFound(err) {
		t.Fatalf("missing room error = %v, want RoomNotFound", err)
	}
	if _, err := uc.EnsureLiveABR(ctx, &livev1.EnsureLiveABRRequest{RoomId: "room_banned"}); !commonv1.IsErrorReasonContentModerationBlocked(err) {
		t.Fatalf("banned room error = %v, want ContentModerationBlocked", err)
	}
	if _, err := uc.EnsureLiveABR(ctx, &livev1.EnsureLiveABRRequest{RoomId: " "}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("empty room_id error = %v, want InvalidArgument", err)
	}

	// With ABR manager, EnsureLiveABR starts transcode and returns profiles.
	runner := newFakeABRRunner()
	prober := &fakeABRProber{streams: []srs.StreamInfo{fullHDStream("room_ensure")}}
	mgr := newHookABRManager(t, biz.LiveABRModePullOnDemand, prober, runner)
	ucABR := biz.NewLiveUsecase(repo, &stubVodTrigger{}, nil, nil).WithABRController(mgr)
	active, err := ucABR.EnsureLiveABR(ctx, &livev1.EnsureLiveABRRequest{RoomId: "room_ensure"})
	if err != nil {
		t.Fatalf("EnsureLiveABR failed: %v", err)
	}
	if !active.GetTranscodingActive() || active.GetMode() != string(biz.LiveABRModePullOnDemand) ||
		len(active.GetProfiles()) != 4 {
		t.Fatalf("unexpected active EnsureLiveABR response: %+v", active)
	}
	runner.waitStarted(t)

	// force_eager can force-start even when global mode is off.
	offRunner := newFakeABRRunner()
	offProber := &fakeABRProber{streams: []srs.StreamInfo{fullHDStream("room_ensure")}}
	offMgr := newHookABRManager(t, biz.LiveABRModeOff, offProber, offRunner)
	ucOff := biz.NewLiveUsecase(repo, &stubVodTrigger{}, nil, nil).WithABRController(offMgr)
	forced, err := ucOff.EnsureLiveABR(ctx, &livev1.EnsureLiveABRRequest{
		RoomId:     "room_ensure",
		ForceEager: true,
	})
	if err != nil {
		t.Fatalf("force EnsureLiveABR failed: %v", err)
	}
	if !forced.GetTranscodingActive() || len(forced.GetProfiles()) != 4 {
		t.Fatalf("unexpected force EnsureLiveABR response: %+v", forced)
	}
	offRunner.waitStarted(t)
}
