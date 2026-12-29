package biz_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/pkg/media/srs"
)

type stubVodTrigger struct {
	called int
	last   string
}

func (s *stubVodTrigger) CreateVodFromDVR(_ context.Context, _, _, filePath string) (string, error) {
	s.called++
	s.last = filePath
	return "vid_dvr_001", nil
}

func TestLiveUsecase_PublishAuthUnpublishAndDVR(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	vodTrig := &stubVodTrigger{}
	uc := biz.NewLiveUsecase(repo, vodTrig, data.NewSRSStreamController(), nil)

	created, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid:   "anchor-1",
		Title:       "Go Live Stream",
		MaxMicSlots: 6,
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	rm := created.GetRoom()

	// Reject wrong stream key
	badPub, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:    rm.GetSrsApp(),
		Stream: rm.GetSrsStream(),
		Param:  "?key=wrong_key",
	})
	if err != nil || badPub.GetCode() == 0 {
		t.Fatalf("expected non-zero rejection for bad key, got %+v err=%v", badPub, err)
	}

	// Accept valid stream key
	goodPub, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:      rm.GetSrsApp(),
		Stream:   rm.GetSrsStream(),
		ClientId: "srs-client-9",
		Param:    "?key=" + rm.GetStreamKey(),
	})
	if err != nil || goodPub.GetCode() != 0 {
		t.Fatalf("expected code 0 for valid key, got %+v err=%v", goodPub, err)
	}
	got, _ := uc.GetRoom(ctx, rm.GetRoomId())
	if got.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("expected LIVE status, got %v", got.GetStatus())
	}

	// DVR recording converts to VOD
	dvrResp, err := uc.OnSrsDvr(ctx, &livev1.OnSrsDvrRequest{
		App:    rm.GetSrsApp(),
		Stream: rm.GetSrsStream(),
		File:   "/data/dvr/room1.mp4",
	})
	if err != nil || dvrResp.GetCode() != 0 || vodTrig.called != 1 {
		t.Fatalf("DVR conversion failed: resp=%+v called=%d err=%v", dvrResp, vodTrig.called, err)
	}
	gotAfterDVR, _ := uc.GetRoom(ctx, rm.GetRoomId())
	if gotAfterDVR.GetDvrVideoId() != "vid_dvr_001" {
		t.Fatalf("expected dvr_video_id vid_dvr_001, got %s", gotAfterDVR.GetDvrVideoId())
	}

	// Unpublish transitions back to IDLE
	_, err = uc.OnSrsUnpublish(ctx, &livev1.OnSrsUnpublishRequest{ClientId: "srs-client-9",
		App:    rm.GetSrsApp(),
		Stream: rm.GetSrsStream(),
	})
	if err != nil {
		t.Fatalf("OnSrsUnpublish failed: %v", err)
	}
	gotIdle, _ := uc.GetRoom(ctx, rm.GetRoomId())
	if gotIdle.GetStatus() != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("expected IDLE after unpublish, got %v", gotIdle.GetStatus())
	}
}

func TestOnSrsPublish_PreservesLinkMicStatus(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	room := &livev1.LiveRoom{
		RoomId:          "room_link_preserve",
		AnchorUid:       "anchor-1",
		Title:           "Link mic egress push",
		StreamKey:       "sk_preserve",
		Status:          livev1.RoomStatus_ROOM_STATUS_LINK_MIC,
		SrsApp:          "live",
		SrsStream:       "room_link_preserve",
		LivekitRoomName: "lk_room_link_preserve",
		EgressId:        "EG_keep",
		MaxMicSlots:     4,
		ActiveMicUids:   []string{"guest-1"},
	}
	if err := repo.CreateRoom(ctx, room); err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, nil, nil)

	resp, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:    room.GetSrsApp(),
		Stream: room.GetSrsStream(),
		Param:  "?key=" + room.GetStreamKey(),
	})
	if err != nil || resp.GetCode() != 0 {
		t.Fatalf("OnSrsPublish failed: resp=%+v err=%v", resp, err)
	}
	stored, err := uc.GetRoom(ctx, room.GetRoomId())
	if err != nil {
		t.Fatalf("GetRoom failed: %v", err)
	}
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		t.Fatalf("LINK_MIC status must be preserved on egress republish, got %v", stored.GetStatus())
	}
	if stored.GetEgressId() != "EG_keep" || stored.GetLivekitRoomName() != "lk_room_link_preserve" {
		t.Fatalf("link mic egress metadata must be preserved: %+v", stored)
	}
}

func TestWithPushDomainTrimsTrailingSlash(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, nil, nil).
		WithPushDomain("rtmp://push.example.com:1935///")

	created, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid:   "anchor-push",
		Title:       "Push domain test",
		MaxMicSlots: 2,
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	wantPrefix := "rtmp://push.example.com:1935/live/" + created.GetRoom().GetSrsStream() + "?key=" + created.GetRoom().GetStreamKey()
	if created.GetPushUrl() != wantPrefix {
		t.Fatalf("PushUrl = %q, want %q", created.GetPushUrl(), wantPrefix)
	}
	// An empty override must keep the previously configured push domain.
	uc.WithPushDomain("   ")
	second, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid:   "anchor-push-2",
		Title:       "Push domain test 2",
		MaxMicSlots: 2,
	})
	if err != nil {
		t.Fatalf("second CreateRoom failed: %v", err)
	}
	if !strings.HasPrefix(second.GetPushUrl(), "rtmp://push.example.com:1935/live/") {
		t.Fatalf("empty WithPushDomain must not reset domain, got %q", second.GetPushUrl())
	}
}

func TestReconcileLiveRooms_DriftGraceAndProberError(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	now := time.Now()
	rooms := []*livev1.LiveRoom{
		{
			RoomId: "room_active", AnchorUid: "a1", Title: "active", StreamKey: "sk1",
			Status: livev1.RoomStatus_ROOM_STATUS_LIVE, SrsApp: "live", SrsStream: "room_active",
			StartedAtUnix: now.Add(-2 * time.Hour).Unix(),
		},
		{
			RoomId: "room_drift", AnchorUid: "a2", Title: "drift", StreamKey: "sk2",
			Status: livev1.RoomStatus_ROOM_STATUS_LIVE, SrsApp: "live", SrsStream: "room_drift",
			StartedAtUnix: now.Add(-2 * time.Hour).Unix(),
		},
		{
			RoomId: "room_link_drift", AnchorUid: "a3", Title: "link drift", StreamKey: "sk3",
			Status: livev1.RoomStatus_ROOM_STATUS_LINK_MIC, SrsApp: "live", SrsStream: "room_link_drift",
			StartedAtUnix: now.Add(-2 * time.Hour).Unix(), EgressId: "EG_1", ActiveMicUids: []string{"guest-1"},
		},
		{
			RoomId: "room_fresh", AnchorUid: "a4", Title: "fresh", StreamKey: "sk4",
			Status: livev1.RoomStatus_ROOM_STATUS_LIVE, SrsApp: "live", SrsStream: "room_fresh",
			StartedAtUnix: now.Unix(),
		},
		{
			RoomId: "room_banned", AnchorUid: "a5", Title: "banned", StreamKey: "sk5",
			Status: livev1.RoomStatus_ROOM_STATUS_BANNED, SrsApp: "live", SrsStream: "room_banned",
			StartedAtUnix: now.Add(-2 * time.Hour).Unix(),
		},
	}
	for _, room := range rooms {
		if err := repo.CreateRoom(ctx, room); err != nil {
			t.Fatalf("CreateRoom(%s) failed: %v", room.GetRoomId(), err)
		}
	}
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, nil, nil)
	prober := &fakeABRProber{streams: []srs.StreamInfo{
		{App: "live", Name: "room_active", Active: true},
		{App: "live", Name: "room_drift", Active: false},
	}}

	count, err := uc.ReconcileLiveRooms(ctx, prober, time.Minute)
	if err != nil {
		t.Fatalf("ReconcileLiveRooms failed: %v", err)
	}
	if count != 2 {
		t.Fatalf("reconciled count = %d, want 2 (stale LIVE + stale LINK_MIC)", count)
	}
	wantStatuses := map[string]livev1.RoomStatus{
		"room_active":     livev1.RoomStatus_ROOM_STATUS_LIVE,
		"room_drift":      livev1.RoomStatus_ROOM_STATUS_IDLE,
		"room_link_drift": livev1.RoomStatus_ROOM_STATUS_IDLE,
		"room_fresh":      livev1.RoomStatus_ROOM_STATUS_LIVE,
		"room_banned":     livev1.RoomStatus_ROOM_STATUS_BANNED,
	}
	for roomID, want := range wantStatuses {
		got, err := repo.GetRoom(ctx, roomID)
		if err != nil {
			t.Fatalf("GetRoom(%s) failed: %v", roomID, err)
		}
		if got.GetStatus() != want {
			t.Fatalf("room %s status = %v, want %v", roomID, got.GetStatus(), want)
		}
	}

	// With zero grace period the freshly started room is reconciled too.
	count, err = uc.ReconcileLiveRooms(ctx, prober, 0)
	if err != nil {
		t.Fatalf("ReconcileLiveRooms grace=0 failed: %v", err)
	}
	if count != 1 {
		t.Fatalf("reconciled count with grace=0 = %d, want 1 (room_fresh)", count)
	}
	fresh, _ := repo.GetRoom(ctx, "room_fresh")
	if fresh.GetStatus() != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("room_fresh status = %v, want IDLE", fresh.GetStatus())
	}

	// Prober failure must be returned immediately without marking rooms offline.
	repo2 := data.NewMemoryLiveRepo()
	if err := repo2.CreateRoom(ctx, &livev1.LiveRoom{
		RoomId: "room_err", AnchorUid: "a6", Title: "err", StreamKey: "sk6",
		Status: livev1.RoomStatus_ROOM_STATUS_LIVE, SrsApp: "live", SrsStream: "room_err",
		StartedAtUnix: now.Add(-time.Hour).Unix(),
	}); err != nil {
		t.Fatalf("CreateRoom room_err failed: %v", err)
	}
	uc2 := biz.NewLiveUsecase(repo2, &stubVodTrigger{}, nil, nil)
	count, err = uc2.ReconcileLiveRooms(ctx, &fakeABRProber{err: errors.New("srs unavailable")}, 0)
	if err == nil || count != 0 {
		t.Fatalf("prober error must fail reconcile without changes, count=%d err=%v", count, err)
	}
	unchanged, _ := repo2.GetRoom(ctx, "room_err")
	if unchanged.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("prober error must not mark room offline, got %v", unchanged.GetStatus())
	}
	if _, err := uc2.ReconcileLiveRooms(ctx, nil, 0); err == nil {
		t.Fatalf("nil prober must return error")
	}
}

type failOnceSaveRepo struct {
	*data.MemoryLiveRepo
	fail atomic.Bool
}

func (r *failOnceSaveRepo) TransitionRoomIdle(ctx context.Context, roomID, expected string) (bool, error) {
	if r.fail.CompareAndSwap(true, false) {
		return false, errors.New("simulated postgres outage")
	}
	return r.MemoryLiveRepo.TransitionRoomIdle(ctx, roomID, expected)
}

func TestOnSrsUnpublish_PersistFailureReturnsZeroAndReconcilerHeals(t *testing.T) {
	ctx := context.Background()
	base := data.NewMemoryLiveRepo()
	room := &livev1.LiveRoom{
		RoomId: "room_dt012", AnchorUid: "anchor-1", Title: "dt012", StreamKey: "sk_dt012",
		Status: livev1.RoomStatus_ROOM_STATUS_LIVE, SrsApp: "live", SrsStream: "room_dt012",
		StartedAtUnix: time.Now().Add(-time.Hour).Unix(),
	}
	if err := base.CreateRoom(ctx, room); err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	if err := base.SetActiveClientID(ctx, room.GetRoomId(), "srs-cid-1"); err != nil {
		t.Fatalf("SetActiveClientID failed: %v", err)
	}
	repo := &failOnceSaveRepo{MemoryLiveRepo: base}
	repo.fail.Store(true)
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, nil, nil)

	resp, err := uc.OnSrsUnpublish(ctx, &livev1.OnSrsUnpublishRequest{ClientId: "srs-cid-1",
		App:    room.GetSrsApp(),
		Stream: room.GetSrsStream(),
	})
	if err != nil || resp.GetCode() != 0 {
		t.Fatalf("OnSrsUnpublish must still return code=0 on persist failure, resp=%+v err=%v", resp, err)
	}
	if id, _ := repo.GetActiveClientID(ctx, room.GetRoomId()); id != "srs-cid-1" {
		t.Fatal("failed transaction must preserve publisher")
	}
	stored, _ := repo.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatalf("failed save should leave room LIVE until reconciliation, got %v", stored.GetStatus())
	}

	count, err := uc.ReconcileLiveRooms(ctx, &fakeABRProber{}, 0)
	if err != nil {
		t.Fatalf("ReconcileLiveRooms failed: %v", err)
	}
	if count != 1 {
		t.Fatalf("reconciled count = %d, want 1", count)
	}
	stored, _ = repo.GetRoom(ctx, room.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("reconciler must heal drifted room to IDLE, got %v", stored.GetStatus())
	}
}

type failingKick struct{}

func (failingKick) KickSRSClient(context.Context, string) error { return errors.New("SRS unavailable") }
func TestReconnectAndFailedKick(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	u := biz.NewLiveUsecase(repo, nil, failingKick{}, nil)
	c, err := u.CreateRoom(ctx, &livev1.CreateRoomRequest{AnchorUid: "anchor", Title: "reconnect"})
	if err != nil {
		t.Fatal(err)
	}
	r := c.Room
	for _, id := range []string{"A", "B", "B"} {
		p, e := u.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{App: r.SrsApp, Stream: r.SrsStream, ClientId: id, Param: "?key=" + r.StreamKey})
		if e != nil || p.Code != 0 {
			t.Fatal(p, e)
		}
	}
	for _, id := range []string{"A", "", "A"} {
		_, err = u.OnSrsUnpublish(ctx, &livev1.OnSrsUnpublishRequest{App: r.SrsApp, Stream: r.SrsStream, ClientId: id})
		if err != nil {
			t.Fatal(err)
		}
		row, err := repo.GetRoom(ctx, r.RoomId)
		if err != nil || row.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
			t.Fatal("stale callback stopped B")
		}
	}
	f, e := u.ForceCutoff(ctx, &livev1.ForceCutoffRequest{RoomId: r.RoomId})
	if e != nil || f.GetDisconnected() {
		t.Fatal("kick failed but reported success", e)
	}
}

type countedKick struct{ calls atomic.Int32 }

func (s *countedKick) KickSRSClient(_ context.Context, client string) error {
	if client != "B" {
		return errors.New("wrong target")
	}
	s.calls.Add(1)
	return nil
}
func TestStopPublishIsBoundToCurrentConnection(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	stream := &countedKick{}
	u := biz.NewLiveUsecase(repo, nil, stream, nil)
	c, err := u.CreateRoom(ctx, &livev1.CreateRoomRequest{AnchorUid: "owner", Title: "normal stop"})
	if err != nil {
		t.Fatal(err)
	}
	r := c.Room
	publish := func(client string) string {
		p, e := u.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{App: r.SrsApp, Stream: r.SrsStream, ClientId: client, Param: "?key=" + r.StreamKey})
		if e != nil || p.Code != 0 {
			t.Fatal(p, e)
		}
		got, _ := repo.GetRoom(ctx, r.RoomId)
		return got.GetPublishId()
	}
	a, b := publish("A"), publish("B")
	if a == b || b == "" || publish("B") != b {
		t.Fatal("invalid publish generation")
	}
	req := &livev1.StopPublishRequest{RoomId: r.RoomId, PublishId: b, OperatorUid: "other"}
	if _, err := u.StopPublish(ctx, req); err == nil {
		t.Fatal("non-owner accepted")
	}
	req.OperatorUid = "owner"
	req.PublishId = a
	if out, err := u.StopPublish(ctx, req); err != nil || !out.Stale {
		t.Fatal("stale publish accepted", out, err)
	}
	req.PublishId = b
	done := make(chan bool, 10)
	for i := 0; i < 10; i++ {
		go func() { res, e := u.StopPublish(ctx, req); done <- e == nil && res.PendingUntil > 0 }()
	}
	for i := 0; i < 10; i++ {
		if !<-done {
			t.Fatal("missing receipt")
		}
	}
	got, _ := repo.GetRoom(ctx, r.RoomId)
	if stream.calls.Load() != 1 || got.Status != livev1.RoomStatus_ROOM_STATUS_LIVE {
		t.Fatal("stop reissued or prematurely confirmed")
	}
	_, err = u.OnSrsUnpublish(ctx, &livev1.OnSrsUnpublishRequest{App: r.SrsApp, Stream: r.SrsStream, ClientId: "B"})
	got, _ = repo.GetRoom(ctx, r.RoomId)
	if err != nil || got.Status != livev1.RoomStatus_ROOM_STATUS_IDLE || got.PublishId != "" || got.StopPendingUntil != 0 {
		t.Fatal("not confirmed")
	}
	if publish("C") == b {
		t.Fatal("normal stop should allow a fresh publication")
	}
}
