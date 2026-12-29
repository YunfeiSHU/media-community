package biz_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/pkg/media/centrifugo"
	"github.com/media-project/media-project/pkg/media/livekit"
)

func TestEgressMixStreamPublishAuthAndRouteEvents(t *testing.T) {
	ctx := context.Background()
	uc, repo, _, pub := newLinkMicPkEnv()
	uc.WithEgressToken("eg_secret_test_token").WithEgressPushDomain("rtmp://srs-internal:1935")

	rm := createLiveRoom(t, uc, "anchor-1", 4)
	anchorBefore, _ := uc.GetRoom(ctx, rm.GetRoomId())
	origPublishID := anchorBefore.GetPublishId()
	origClientID, _ := repo.GetActiveClientID(ctx, rm.GetRoomId())

	startResp, err := uc.StartLinkMic(ctx, &livev1.StartLinkMicRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "anchor-1",
		Layout:      "pk-split",
	})
	if err != nil {
		t.Fatalf("StartLinkMic failed: %v", err)
	}
	mixStream := rm.GetSrsStream() + "_mix"
	if startResp.GetMixSrsStream() != mixStream {
		t.Fatalf("mix_srs_stream = %q, want %q", startResp.GetMixSrsStream(), mixStream)
	}

	// Wrong or empty egress_token must be rejected with 403.
	badResp, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:      rm.GetSrsApp(),
		Stream:   mixStream,
		ClientId: "egress-cid-bad",
		Param:    "?egress_token=wrong",
	})
	if err != nil || badResp.GetCode() != 403 {
		t.Fatalf("invalid egress_token must be 403, got resp=%+v err=%v", badResp, err)
	}

	// Valid egress_token allows <roomId>_mix WITHOUT overwriting anchor publish_id or active_client_id.
	okResp, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:      rm.GetSrsApp(),
		Stream:   mixStream,
		ClientId: "egress-cid-1",
		Param:    "?egress_token=" + uc.EgressToken(),
	})
	if err != nil || okResp.GetCode() != 0 {
		t.Fatalf("valid mix publish failed: resp=%+v err=%v", okResp, err)
	}

	afterMix, _ := uc.GetRoom(ctx, rm.GetRoomId())
	if afterMix.GetPublishId() != origPublishID {
		t.Fatalf("mix publish overwrote anchor publish_id: got %q want %q", afterMix.GetPublishId(), origPublishID)
	}
	afterClientID, _ := repo.GetActiveClientID(ctx, rm.GetRoomId())
	if afterClientID != origClientID {
		t.Fatalf("mix publish overwrote anchor client_id: got %q want %q", afterClientID, origClientID)
	}

	// Unpublishing <roomId>_mix must NOT mark anchor's live room IDLE, and must
	// broadcast stream_route_changed back to origin.
	unpubResp, err := uc.OnSrsUnpublish(ctx, &livev1.OnSrsUnpublishRequest{
		App:      rm.GetSrsApp(),
		Stream:   mixStream,
		ClientId: "egress-cid-1",
	})
	if err != nil || unpubResp.GetCode() != 0 {
		t.Fatalf("mix unpublish failed: resp=%+v err=%v", unpubResp, err)
	}
	afterUnpub, _ := uc.GetRoom(ctx, rm.GetRoomId())
	if afterUnpub.GetStatus() == livev1.RoomStatus_ROOM_STATUS_IDLE {
		t.Fatalf("mix unpublish must not transition anchor room to IDLE")
	}
	if afterUnpub.GetMixSrsStream() != "" {
		t.Fatalf("mix unpublish should clear mix_srs_stream, got %q", afterUnpub.GetMixSrsStream())
	}

	// Verify stream_route_changed events for both mix and origin were broadcast.
	msgs := pub.MessagesByChannel(centrifugo.SystemChannel(rm.GetRoomId()))
	sawMixRoute, sawOriginRoute := false, false
	for _, msg := range msgs {
		var ev struct {
			EventType string         `json:"event_type"`
			Payload   map[string]any `json:"payload"`
		}
		if err := json.Unmarshal([]byte(msg.Payload), &ev); err != nil {
			continue
		}
		if ev.EventType == "stream_route_changed" {
			if ev.Payload["mode"] == "mix" && ev.Payload["srs_stream"] == mixStream {
				sawMixRoute = true
			}
			if ev.Payload["mode"] == "origin" && ev.Payload["srs_stream"] == rm.GetSrsStream() {
				sawOriginRoute = true
			}
		}
	}
	if !sawMixRoute || !sawOriginRoute {
		t.Fatalf("expected both mix and origin stream_route_changed events, mix=%v origin=%v", sawMixRoute, sawOriginRoute)
	}
}

func TestStartLinkMic_ConcurrentCallsProduceSingleEgress(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	rtc := &blockingEgressRTC{
		stubRTC:       &stubRTC{},
		egressStarted: make(chan struct{}),
		releaseEgress: make(chan struct{}),
	}
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, data.NewSRSStreamController(), rtc)
	rm := createLiveRoom(t, uc, "anchor-1", 4)

	type res struct {
		resp *livev1.StartLinkMicResponse
		err  error
	}
	out := make([]res, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		resp, err := uc.StartLinkMic(ctx, &livev1.StartLinkMicRequest{
			RoomId: rm.GetRoomId(), OperatorUid: "anchor-1", Layout: "grid",
		})
		out[0] = res{resp: resp, err: err}
	}()
	select {
	case <-rtc.egressStarted:
	case <-time.After(time.Second):
		t.Fatal("first StartLinkMic did not start egress")
	}
	go func() {
		defer wg.Done()
		resp, err := uc.StartLinkMic(ctx, &livev1.StartLinkMicRequest{
			RoomId: rm.GetRoomId(), OperatorUid: "anchor-1", Layout: "grid",
		})
		out[1] = res{resp: resp, err: err}
	}()
	time.Sleep(40 * time.Millisecond)
	close(rtc.releaseEgress)
	wg.Wait()

	for i, r := range out {
		if r.err != nil {
			t.Fatalf("caller %d failed: %v", i, r.err)
		}
		if r.resp.GetEgressId() != "EG_001" {
			t.Fatalf("caller %d egress_id = %q, want EG_001", i, r.resp.GetEgressId())
		}
	}
	rtc.mu.Lock()
	egressCount := len(rtc.egressReqs)
	rtc.mu.Unlock()
	if egressCount != 1 {
		t.Fatalf("concurrent StartLinkMic started %d egress jobs, want 1", egressCount)
	}
}

type failingEgressRTC struct {
	*stubRTC
	err error
}

func (f *failingEgressRTC) StartRoomCompositeEgress(_ context.Context, _ livekit.EgressRequest) (string, error) {
	return "", f.err
}

func TestStartLinkMic_FailureRollsBackReservationAndBanCompensatesEgress(t *testing.T) {
	ctx := context.Background()

	// Part 1: Egress startup error rolls back pending reservation to LIVE.
	repo1 := data.NewMemoryLiveRepo()
	rtcFail := &failingEgressRTC{stubRTC: &stubRTC{}, err: errors.New("egress node unavailable")}
	ucFail := biz.NewLiveUsecase(repo1, &stubVodTrigger{}, data.NewSRSStreamController(), rtcFail)
	rm1 := createLiveRoom(t, ucFail, "anchor-1", 4)
	if _, err := ucFail.StartLinkMic(ctx, &livev1.StartLinkMicRequest{
		RoomId: rm1.GetRoomId(), OperatorUid: "anchor-1",
	}); err == nil {
		t.Fatal("expected StartLinkMic error on egress failure")
	}
	stored1, _ := ucFail.GetRoom(ctx, rm1.GetRoomId())
	if stored1.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE || stored1.GetEgressId() != "" || stored1.GetLinkmicEnabled() {
		t.Fatalf("reservation rollback failed: %+v", stored1)
	}

	// Part 2: Room banned while Egress is starting triggers compensation StopEgress.
	repo2 := data.NewMemoryLiveRepo()
	rtcBlock := &blockingEgressRTC{
		stubRTC:       &stubRTC{},
		egressStarted: make(chan struct{}),
		releaseEgress: make(chan struct{}),
	}
	ucBlock := biz.NewLiveUsecase(repo2, &stubVodTrigger{}, data.NewSRSStreamController(), rtcBlock)
	rm2 := createLiveRoom(t, ucBlock, "anchor-1", 4)

	errCh := make(chan error, 1)
	go func() {
		_, err := ucBlock.StartLinkMic(ctx, &livev1.StartLinkMicRequest{
			RoomId: rm2.GetRoomId(), OperatorUid: "anchor-1",
		})
		errCh <- err
	}()
	select {
	case <-rtcBlock.egressStarted:
	case <-time.After(time.Second):
		t.Fatal("StartLinkMic did not reach StartRoomCompositeEgress")
	}
	if _, err := repo2.BanRoom(ctx, rm2.GetRoomId()); err != nil {
		t.Fatalf("BanRoom failed: %v", err)
	}
	close(rtcBlock.releaseEgress)

	if err := <-errCh; !commonv1.IsErrorReasonContentModerationBlocked(err) {
		t.Fatalf("expected ContentModerationBlocked after concurrent ban, got %v", err)
	}
	rtcBlock.mu.Lock()
	stopped := append([]string(nil), rtcBlock.stoppedEgress...)
	rtcBlock.mu.Unlock()
	if len(stopped) != 1 || !strings.HasPrefix(stopped[0], "EG_") {
		t.Fatalf("expected orphaned egress compensated via StopEgress, stopped=%v", stopped)
	}
}
