package biz_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/pkg/media/livekit"
)

const (
	testRTCAPIKey    = "test-key"
	testRTCAPISecret = "test-secret"
)

type muteCall struct {
	room     string
	identity string
	muted    bool
}

type removeCall struct {
	room     string
	identity string
}

type tokenCall struct {
	room       string
	identity   string
	canPublish bool
}

type stubRTC struct {
	mu            sync.Mutex
	createdRooms  []string
	egressReqs    []livekit.EgressRequest
	stoppedEgress []string
	muted         []muteCall
	removed       []removeCall
	issued        []tokenCall
}

func (s *stubRTC) CreateRoom(_ context.Context, roomName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.createdRooms = append(s.createdRooms, roomName)
	return nil
}

func (s *stubRTC) StartRoomCompositeEgress(_ context.Context, req livekit.EgressRequest) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.egressReqs = append(s.egressReqs, req)
	return fmt.Sprintf("EG_%03d", len(s.egressReqs)), nil
}

func (s *stubRTC) StopEgress(_ context.Context, egressID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stoppedEgress = append(s.stoppedEgress, egressID)
	return nil
}

func (s *stubRTC) MuteParticipant(_ context.Context, roomName, identity string, muted bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.muted = append(s.muted, muteCall{room: roomName, identity: identity, muted: muted})
	return nil
}

func (s *stubRTC) RemoveParticipant(_ context.Context, roomName, identity string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removed = append(s.removed, removeCall{room: roomName, identity: identity})
	return nil
}

func (s *stubRTC) IssueToken(roomName, identity string, canPublish bool) (string, error) {
	s.mu.Lock()
	s.issued = append(s.issued, tokenCall{room: roomName, identity: identity, canPublish: canPublish})
	s.mu.Unlock()
	return livekit.IssueAccessToken(testRTCAPIKey, testRTCAPISecret, roomName, identity, canPublish, time.Hour)
}

type stopEgressFailRTC struct {
	*stubRTC
	err error
}

func (f *stopEgressFailRTC) StopEgress(_ context.Context, _ string) error {
	return f.err
}

func newLinkMicUsecase() (*biz.LiveUsecase, *data.MemoryLiveRepo, *stubRTC) {
	repo := data.NewMemoryLiveRepo()
	rtc := &stubRTC{}
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, data.NewSRSStreamController(), rtc)
	return uc, repo, rtc
}

func createLiveRoom(t *testing.T, uc *biz.LiveUsecase, anchorUID string, maxSlots int32) *livev1.LiveRoom {
	t.Helper()
	ctx := context.Background()
	created, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid:   anchorUID,
		Title:       "Link mic test",
		MaxMicSlots: maxSlots,
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	rm := created.GetRoom()
	pub, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:      rm.GetSrsApp(),
		Stream:   rm.GetSrsStream(),
		ClientId: "srs-client-1",
		Param:    "?key=" + rm.GetStreamKey(),
	})
	if err != nil || pub.GetCode() != 0 {
		t.Fatalf("OnSrsPublish failed: resp=%+v err=%v", pub, err)
	}
	return rm
}

func startLinkMic(t *testing.T, uc *biz.LiveUsecase, room *livev1.LiveRoom, guestUIDs ...string) *livev1.StartLinkMicResponse {
	t.Helper()
	resp, err := uc.StartLinkMic(context.Background(), &livev1.StartLinkMicRequest{
		RoomId:      room.GetRoomId(),
		OperatorUid: room.GetAnchorUid(),
		GuestUids:   guestUIDs,
		Layout:      "grid",
	})
	if err != nil {
		t.Fatalf("StartLinkMic failed: %v", err)
	}
	return resp
}

func joinLinkMic(t *testing.T, uc *biz.LiveUsecase, roomID, uid string) *livev1.JoinLinkMicResponse {
	t.Helper()
	resp, err := uc.JoinLinkMic(context.Background(), &livev1.JoinLinkMicRequest{
		RoomId:  roomID,
		UserUid: uid,
	})
	if err != nil {
		t.Fatalf("JoinLinkMic(%s) failed: %v", uid, err)
	}
	return resp
}

func TestStartLinkMic(t *testing.T) {
	ctx := context.Background()
	uc, _, rtc := newLinkMicUsecase()
	rm := createLiveRoom(t, uc, "anchor-1", 4)

	_, err := uc.StartLinkMic(ctx, &livev1.StartLinkMicRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "guest-1",
	})
	if !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected forbidden for non-anchor, got %v", err)
	}

	idle, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid:   "anchor-2",
		Title:       "Idle room",
		MaxMicSlots: 4,
	})
	if err != nil {
		t.Fatalf("CreateRoom idle failed: %v", err)
	}
	_, err = uc.StartLinkMic(ctx, &livev1.StartLinkMicRequest{
		RoomId:      idle.GetRoom().GetRoomId(),
		OperatorUid: "anchor-2",
	})
	if !commonv1.IsErrorReasonRoomNotLive(err) {
		t.Fatalf("expected room not live, got %v", err)
	}

	resp, err := uc.StartLinkMic(ctx, &livev1.StartLinkMicRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "anchor-1",
		Layout:      "",
	})
	if err != nil {
		t.Fatalf("StartLinkMic failed: %v", err)
	}
	if resp.GetLivekitRoomName() == "" || resp.GetEgressId() != "EG_001" {
		t.Fatalf("unexpected start response: %+v", resp)
	}
	if len(rtc.createdRooms) != 1 || rtc.createdRooms[0] != resp.GetLivekitRoomName() {
		t.Fatalf("unexpected created rooms: %+v", rtc.createdRooms)
	}
	if len(rtc.egressReqs) != 1 {
		t.Fatalf("expected 1 egress request, got %d", len(rtc.egressReqs))
	}
	egressReq := rtc.egressReqs[0]
	if egressReq.RoomName != resp.GetLivekitRoomName() || egressReq.Layout != "grid" {
		t.Fatalf("unexpected egress request: %+v", egressReq)
	}
	expectedMixStream := rm.GetSrsStream() + "_mix"
	if !strings.Contains(egressReq.OutputURL, rm.GetSrsApp()+"/"+expectedMixStream) ||
		!strings.Contains(egressReq.OutputURL, "egress_token=") ||
		strings.Contains(egressReq.OutputURL, rm.GetStreamKey()) {
		t.Fatalf("egress url must target conflict-free _mix stream with egress_token (never anchor stream_key): %s", egressReq.OutputURL)
	}
	if resp.GetMixSrsStream() != expectedMixStream {
		t.Fatalf("mix_srs_stream = %q, want %q", resp.GetMixSrsStream(), expectedMixStream)
	}
	claims, err := livekit.VerifyToken(testRTCAPIKey, testRTCAPISecret, resp.GetAnchorRtcToken())
	if err != nil {
		t.Fatalf("anchor token invalid: %v", err)
	}
	if claims.Subject != "anchor-1" || claims.Video.Room != resp.GetLivekitRoomName() || !claims.Video.CanPublish {
		t.Fatalf("unexpected anchor token claims: %+v", claims)
	}

	stored, err := uc.GetRoom(ctx, rm.GetRoomId())
	if err != nil {
		t.Fatalf("GetRoom failed: %v", err)
	}
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC ||
		stored.GetLivekitRoomName() != resp.GetLivekitRoomName() ||
		stored.GetEgressId() != "EG_001" {
		t.Fatalf("room not updated for link mic: %+v", stored)
	}

	// Calling StartLinkMic while already in LINK_MIC reuses the existing room and egress.
	resp2, err := uc.StartLinkMic(ctx, &livev1.StartLinkMicRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "anchor-1",
		Layout:      "tile",
	})
	if err != nil {
		t.Fatalf("second StartLinkMic failed: %v", err)
	}
	if resp2.GetEgressId() != "EG_001" || len(rtc.createdRooms) != 1 || len(rtc.egressReqs) != 1 {
		t.Fatalf("expected reused egress, rooms=%d egress=%d resp=%+v", len(rtc.createdRooms), len(rtc.egressReqs), resp2)
	}
}

func TestJoinLinkMicCapacityAndIdempotency(t *testing.T) {
	ctx := context.Background()
	uc, _, _ := newLinkMicUsecase()
	rm := createLiveRoom(t, uc, "anchor-1", 2)
	start := startLinkMic(t, uc, rm, "guest-1", "guest-2", "guest-3")

	_, err := uc.JoinLinkMic(ctx, &livev1.JoinLinkMicRequest{
		RoomId:  "missing-room",
		UserUid: "guest-1",
	})
	if !commonv1.IsErrorReasonRoomNotFound(err) {
		t.Fatalf("expected room not found, got %v", err)
	}
	idle, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid:   "anchor-2",
		Title:       "Idle",
		MaxMicSlots: 2,
	})
	if err != nil {
		t.Fatalf("CreateRoom idle failed: %v", err)
	}
	_, err = uc.JoinLinkMic(ctx, &livev1.JoinLinkMicRequest{
		RoomId:  idle.GetRoom().GetRoomId(),
		UserUid: "guest-1",
	})
	if !commonv1.IsErrorReasonRoomNotLive(err) {
		t.Fatalf("expected room not live, got %v", err)
	}

	guest1 := joinLinkMic(t, uc, rm.GetRoomId(), "guest-1")
	if guest1.GetLivekitRoomName() != start.GetLivekitRoomName() {
		t.Fatalf("unexpected livekit room name: %+v", guest1)
	}
	claims, err := livekit.VerifyToken(testRTCAPIKey, testRTCAPISecret, guest1.GetRtcToken())
	if err != nil {
		t.Fatalf("guest token invalid: %v", err)
	}
	if claims.Subject != "guest-1" || claims.Video.Room != start.GetLivekitRoomName() || !claims.Video.CanPublish {
		t.Fatalf("unexpected guest token claims: %+v", claims)
	}

	// Joining again is idempotent and does not consume another slot.
	guest1Again := joinLinkMic(t, uc, rm.GetRoomId(), "guest-1")
	if guest1Again.GetRtcToken() == "" {
		t.Fatalf("expected token on idempotent rejoin")
	}
	stored, _ := uc.GetRoom(ctx, rm.GetRoomId())
	if got := stored.GetActiveMicUids(); len(got) != 1 || got[0] != "guest-1" {
		t.Fatalf("expected single slot for guest-1, got %v", got)
	}

	joinLinkMic(t, uc, rm.GetRoomId(), "guest-2")
	stored, _ = uc.GetRoom(ctx, rm.GetRoomId())
	if got := stored.GetActiveMicUids(); len(got) != 2 {
		t.Fatalf("expected 2 active mics, got %v", got)
	}

	_, err = uc.JoinLinkMic(ctx, &livev1.JoinLinkMicRequest{
		RoomId:  rm.GetRoomId(),
		UserUid: "guest-3",
	})
	if !commonv1.IsErrorReasonMicSlotFull(err) {
		t.Fatalf("expected mic slot full, got %v", err)
	}
	stored, _ = uc.GetRoom(ctx, rm.GetRoomId())
	if got := stored.GetActiveMicUids(); len(got) != 2 {
		t.Fatalf("mic slot full must not mutate active mics, got %v", got)
	}
}

func TestJoinLinkMicForbiddenBeforeStartAndWithoutApproval(t *testing.T) {
	ctx := context.Background()
	uc, _, rtc := newLinkMicUsecase()
	rm := createLiveRoom(t, uc, "anchor-1", 2)

	// Before anchor calls StartLinkMic, any guest join must be rejected with FORBIDDEN.
	_, err := uc.JoinLinkMic(ctx, &livev1.JoinLinkMicRequest{
		RoomId:  rm.GetRoomId(),
		UserUid: "guest-1",
	})
	if !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected FORBIDDEN before StartLinkMic, got %v", err)
	}
	if len(rtc.egressReqs) != 0 {
		t.Fatalf("JoinLinkMic must not start egress")
	}

	// After StartLinkMic, unapproved guest is still rejected with FORBIDDEN.
	startLinkMic(t, uc, rm)
	_, err = uc.JoinLinkMic(ctx, &livev1.JoinLinkMicRequest{
		RoomId:  rm.GetRoomId(),
		UserUid: "guest-unapproved",
	})
	if !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected FORBIDDEN for unapproved guest, got %v", err)
	}

	// Applying alone (PENDING) is still rejected until anchor approves.
	if _, err := uc.ApplyLinkMic(ctx, &livev1.ApplyLinkMicRequest{
		RoomId:       rm.GetRoomId(),
		ApplicantUid: "guest-1",
	}); err != nil {
		t.Fatalf("ApplyLinkMic failed: %v", err)
	}
	_, err = uc.JoinLinkMic(ctx, &livev1.JoinLinkMicRequest{
		RoomId:  rm.GetRoomId(),
		UserUid: "guest-1",
	})
	if !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected FORBIDDEN for pending guest, got %v", err)
	}

	// Once approved by anchor, JoinLinkMic succeeds.
	if _, err := uc.DecideLinkMicApplication(ctx, &livev1.DecideLinkMicApplicationRequest{
		RoomId:       rm.GetRoomId(),
		OperatorUid:  "anchor-1",
		ApplicantUid: "guest-1",
		Approve:      true,
	}); err != nil {
		t.Fatalf("approve failed: %v", err)
	}
	resp := joinLinkMic(t, uc, rm.GetRoomId(), "guest-1")
	if resp.GetLivekitRoomName() == "" || resp.GetRtcToken() == "" {
		t.Fatalf("unexpected join response: %+v", resp)
	}
}

func TestLeaveLinkMicMuteAndStopEgress(t *testing.T) {
	ctx := context.Background()
	uc, _, rtc := newLinkMicUsecase()
	rm := createLiveRoom(t, uc, "anchor-1", 3)
	start := startLinkMic(t, uc, rm, "guest-1", "guest-2")
	joinLinkMic(t, uc, rm.GetRoomId(), "guest-1")
	joinLinkMic(t, uc, rm.GetRoomId(), "guest-2")

	_, err := uc.LeaveLinkMic(ctx, &livev1.LeaveLinkMicRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "guest-1",
		TargetUid:   "guest-2",
	})
	if !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected forbidden for guest kicking another guest, got %v", err)
	}

	mutedResp, err := uc.LeaveLinkMic(ctx, &livev1.LeaveLinkMicRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "anchor-1",
		TargetUid:   "guest-1",
		MuteOnly:    true,
	})
	if err != nil {
		t.Fatalf("mute LeaveLinkMic failed: %v", err)
	}
	if mutedResp.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC || len(mutedResp.GetActiveMicUids()) != 2 {
		t.Fatalf("unexpected mute response: %+v", mutedResp)
	}
	if len(rtc.muted) != 1 || rtc.muted[0] != (muteCall{room: start.GetLivekitRoomName(), identity: "guest-1", muted: true}) {
		t.Fatalf("unexpected mute calls: %+v", rtc.muted)
	}
	if len(rtc.removed) != 0 || len(rtc.stoppedEgress) != 0 {
		t.Fatalf("mute_only must not remove or stop egress")
	}

	kick1, err := uc.LeaveLinkMic(ctx, &livev1.LeaveLinkMicRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "anchor-1",
		TargetUid:   "guest-1",
	})
	if err != nil {
		t.Fatalf("kick guest-1 failed: %v", err)
	}
	if kick1.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC ||
		len(kick1.GetActiveMicUids()) != 1 || kick1.GetActiveMicUids()[0] != "guest-2" {
		t.Fatalf("unexpected kick1 response: %+v", kick1)
	}
	if len(rtc.removed) != 1 || rtc.removed[0].identity != "guest-1" || len(rtc.stoppedEgress) != 0 {
		t.Fatalf("unexpected rtc state after first kick: removed=%+v stopped=%+v", rtc.removed, rtc.stoppedEgress)
	}

	kick2, err := uc.LeaveLinkMic(ctx, &livev1.LeaveLinkMicRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "anchor-1",
		TargetUid:   "guest-2",
	})
	if err != nil {
		t.Fatalf("kick guest-2 failed: %v", err)
	}
	if kick2.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE || len(kick2.GetActiveMicUids()) != 0 {
		t.Fatalf("expected LIVE with empty mics, got %+v", kick2)
	}
	if len(rtc.removed) != 2 || len(rtc.stoppedEgress) != 1 || rtc.stoppedEgress[0] != start.GetEgressId() {
		t.Fatalf("expected egress stop with %s, stopped=%+v", start.GetEgressId(), rtc.stoppedEgress)
	}
	stored, _ := uc.GetRoom(ctx, rm.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE || stored.GetEgressId() != "" {
		t.Fatalf("expected restored LIVE room without egress, got %+v", stored)
	}
}

func TestLeaveLinkMicSelfLeave(t *testing.T) {
	ctx := context.Background()
	uc, _, rtc := newLinkMicUsecase()
	rm := createLiveRoom(t, uc, "anchor-1", 2)
	start := startLinkMic(t, uc, rm, "guest-1")
	joinLinkMic(t, uc, rm.GetRoomId(), "guest-1")

	resp, err := uc.LeaveLinkMic(ctx, &livev1.LeaveLinkMicRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "guest-1",
	})
	if err != nil {
		t.Fatalf("self LeaveLinkMic failed: %v", err)
	}
	if resp.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE || len(resp.GetActiveMicUids()) != 0 {
		t.Fatalf("unexpected self leave response: %+v", resp)
	}
	if len(rtc.removed) != 1 || rtc.removed[0].identity != "guest-1" {
		t.Fatalf("unexpected removed calls: %+v", rtc.removed)
	}
	if len(rtc.stoppedEgress) != 1 || rtc.stoppedEgress[0] != start.GetEgressId() {
		t.Fatalf("expected egress stop, got %+v", rtc.stoppedEgress)
	}
}

func TestOnLiveKitWebhookSync(t *testing.T) {
	ctx := context.Background()
	uc, repo, _ := newLinkMicUsecase()
	rm := createLiveRoom(t, uc, "anchor-1", 3)
	start := startLinkMic(t, uc, rm, "guest-1", "guest-2")
	joinLinkMic(t, uc, rm.GetRoomId(), "guest-1")
	joinLinkMic(t, uc, rm.GetRoomId(), "guest-2")

	unknownRoom, err := uc.OnLiveKitWebhook(ctx, &livev1.OnLiveKitWebhookRequest{
		Event:    "participant_left",
		RoomName: "lk_missing",
	})
	if err != nil || unknownRoom.GetAccepted() {
		t.Fatalf("expected unknown room rejected with nil error, resp=%+v err=%v", unknownRoom, err)
	}
	unknownEvent, err := uc.OnLiveKitWebhook(ctx, &livev1.OnLiveKitWebhookRequest{
		Event:    "unknown_event",
		RoomName: start.GetLivekitRoomName(),
	})
	if err != nil || unknownEvent.GetAccepted() {
		t.Fatalf("expected unknown event rejected, resp=%+v err=%v", unknownEvent, err)
	}

	left, err := uc.OnLiveKitWebhook(ctx, &livev1.OnLiveKitWebhookRequest{
		Event:               "participant_left",
		RoomName:            start.GetLivekitRoomName(),
		ParticipantIdentity: "guest-1",
	})
	if err != nil || !left.GetAccepted() {
		t.Fatalf("participant_left failed: resp=%+v err=%v", left, err)
	}
	stored, err := uc.GetRoom(ctx, rm.GetRoomId())
	if err != nil {
		t.Fatalf("GetRoom failed: %v", err)
	}
	if got := stored.GetActiveMicUids(); len(got) != 1 || got[0] != "guest-2" {
		t.Fatalf("expected guest-1 removed from mics, got %v", got)
	}

	staleEnded, err := uc.OnLiveKitWebhook(ctx, &livev1.OnLiveKitWebhookRequest{
		Event:    "egress_ended",
		RoomName: start.GetLivekitRoomName(),
		EgressId: "EG_other",
	})
	if err != nil || !staleEnded.GetAccepted() {
		t.Fatalf("stale egress_ended failed: resp=%+v err=%v", staleEnded, err)
	}
	stored, _ = uc.GetRoom(ctx, rm.GetRoomId())
	if stored.GetEgressId() != start.GetEgressId() || stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		t.Fatalf("stale egress_ended must not change room: %+v", stored)
	}

	ended, err := uc.OnLiveKitWebhook(ctx, &livev1.OnLiveKitWebhookRequest{
		Event:    "egress_ended",
		RoomName: start.GetLivekitRoomName(),
		EgressId: start.GetEgressId(),
	})
	if err != nil || !ended.GetAccepted() {
		t.Fatalf("egress_ended failed: resp=%+v err=%v", ended, err)
	}
	stored, _ = uc.GetRoom(ctx, rm.GetRoomId())
	if stored.GetEgressId() != "" || stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE || len(stored.GetActiveMicUids()) != 0 {
		t.Fatalf("expected egress cleared and LIVE restored, got %+v", stored)
	}

	// Verify the LiveKit lookup index is maintained as well.
	if _, err := repo.GetRoomByLiveKitName(ctx, start.GetLivekitRoomName()); err != nil {
		t.Fatalf("GetRoomByLiveKitName failed: %v", err)
	}
}

func TestLeaveLinkMic_StopEgressFailureKeepsEgressAndLinkMic(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	rtc := &stopEgressFailRTC{stubRTC: &stubRTC{}, err: errors.New("livekit stop egress failed")}
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, data.NewSRSStreamController(), rtc)
	rm := createLiveRoom(t, uc, "anchor-1", 2)
	start := startLinkMic(t, uc, rm, "guest-1")
	joinLinkMic(t, uc, rm.GetRoomId(), "guest-1")

	_, err := uc.LeaveLinkMic(ctx, &livev1.LeaveLinkMicRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "guest-1",
	})
	if err == nil {
		t.Fatalf("expected StopEgress failure to be returned")
	}
	stored, getErr := uc.GetRoom(ctx, rm.GetRoomId())
	if getErr != nil {
		t.Fatalf("GetRoom failed: %v", getErr)
	}
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		t.Fatalf("failed StopEgress must keep LINK_MIC, got %v", stored.GetStatus())
	}
	if stored.GetEgressId() != start.GetEgressId() || stored.GetEgressId() == "" {
		t.Fatalf("failed StopEgress must keep egress_id=%q, got %q", start.GetEgressId(), stored.GetEgressId())
	}
	if len(stored.GetActiveMicUids()) != 0 {
		t.Fatalf("guest mic slot should already be released, got %v", stored.GetActiveMicUids())
	}
}

func TestOnLiveKitWebhook_LastParticipantLeftStopsEgress(t *testing.T) {
	ctx := context.Background()
	uc, _, rtc := newLinkMicUsecase()
	rm := createLiveRoom(t, uc, "anchor-1", 2)
	start := startLinkMic(t, uc, rm, "guest-1")
	joinLinkMic(t, uc, rm.GetRoomId(), "guest-1")

	resp, err := uc.OnLiveKitWebhook(ctx, &livev1.OnLiveKitWebhookRequest{
		Event:               "participant_left",
		RoomName:            start.GetLivekitRoomName(),
		ParticipantIdentity: "guest-1",
	})
	if err != nil || !resp.GetAccepted() {
		t.Fatalf("participant_left failed: resp=%+v err=%v", resp, err)
	}
	if len(rtc.stoppedEgress) != 1 || rtc.stoppedEgress[0] != start.GetEgressId() {
		t.Fatalf("expected egress stop %s, got %+v", start.GetEgressId(), rtc.stoppedEgress)
	}
	stored, _ := uc.GetRoom(ctx, rm.GetRoomId())
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE || stored.GetEgressId() != "" || len(stored.GetActiveMicUids()) != 0 {
		t.Fatalf("expected LIVE without egress after last guest left, got %+v", stored)
	}
}
