package biz_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/pkg/media/centrifugo"
)

func newLinkMicPkEnv() (*biz.LiveUsecase, *data.MemoryLiveRepo, *stubRTC, *centrifugo.MemoryPublisher) {
	repo := data.NewMemoryLiveRepo()
	rtc := &stubRTC{}
	pub := centrifugo.NewMemoryPublisher()
	notifier := data.NewCentrifugoSystemNotifierWithPublisher(pub)
	uc := biz.NewLiveUsecaseWithNotifier(repo, &stubVodTrigger{}, data.NewSRSStreamController(), rtc, notifier)
	return uc, repo, rtc, pub
}

func TestLinkMicApprovalFlow_ConcurrentApplyApproveCapacityAndStop(t *testing.T) {
	ctx := context.Background()
	uc, _, rtc, pub := newLinkMicPkEnv()
	rm := createLiveRoom(t, uc, "anchor-1", 2)

	// 1. ApplyLinkMic before StartLinkMic is forbidden.
	if _, err := uc.ApplyLinkMic(ctx, &livev1.ApplyLinkMicRequest{
		RoomId:       rm.GetRoomId(),
		ApplicantUid: "guest-01",
	}); !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected FORBIDDEN before StartLinkMic, got %v", err)
	}

	// 2. StartLinkMic enables link-mic mode and records layout.
	startResp, err := uc.StartLinkMic(ctx, &livev1.StartLinkMicRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "anchor-1",
		Layout:      "speaker",
	})
	if err != nil {
		t.Fatalf("StartLinkMic failed: %v", err)
	}
	stored, _ := uc.GetRoom(ctx, rm.GetRoomId())
	if !stored.GetLinkmicEnabled() || stored.GetLinkmicLayout() != "speaker" {
		t.Fatalf("unexpected room link-mic metadata: %+v", stored)
	}

	// 3. 20 concurrent viewers apply (including duplicates for idempotency).
	const applicants = 20
	var wg sync.WaitGroup
	errCh := make(chan error, applicants*2)
	for i := 0; i < applicants; i++ {
		uid := fmt.Sprintf("viewer-%02d", i)
		for dup := 0; dup < 2; dup++ {
			wg.Add(1)
			go func(applicant string) {
				defer wg.Done()
				resp, applyErr := uc.ApplyLinkMic(ctx, &livev1.ApplyLinkMicRequest{
					RoomId:       rm.GetRoomId(),
					ApplicantUid: applicant,
				})
				if applyErr != nil {
					errCh <- applyErr
					return
				}
				if resp.GetApplication().GetStatus() != livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_PENDING {
					errCh <- fmt.Errorf("unexpected status for %s: %v", applicant, resp.GetApplication().GetStatus())
				}
			}(uid)
		}
	}
	wg.Wait()
	close(errCh)
	for applyErr := range errCh {
		t.Fatalf("concurrent ApplyLinkMic failed: %v", applyErr)
	}

	// Non-anchor cannot list or decide applications.
	if _, err := uc.ListLinkMicApplications(ctx, &livev1.ListLinkMicApplicationsRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "viewer-00",
	}); !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected FORBIDDEN for non-anchor listing, got %v", err)
	}

	listed, err := uc.ListLinkMicApplications(ctx, &livev1.ListLinkMicApplicationsRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "anchor-1",
	})
	if err != nil {
		t.Fatalf("ListLinkMicApplications failed: %v", err)
	}
	if len(listed.GetApplications()) != applicants {
		t.Fatalf("expected %d unique pending applications, got %d", applicants, len(listed.GetApplications()))
	}

	// 4. Reject viewer-00 -> cannot join; approve viewer-01, viewer-02, viewer-03.
	rejected, err := uc.DecideLinkMicApplication(ctx, &livev1.DecideLinkMicApplicationRequest{
		RoomId:       rm.GetRoomId(),
		OperatorUid:  "anchor-1",
		ApplicantUid: "viewer-00",
		Approve:      false,
	})
	if err != nil || rejected.GetApplication().GetStatus() != livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_REJECTED {
		t.Fatalf("reject failed: resp=%+v err=%v", rejected, err)
	}
	if _, err := uc.JoinLinkMic(ctx, &livev1.JoinLinkMicRequest{
		RoomId:  rm.GetRoomId(),
		UserUid: "viewer-00",
	}); !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("rejected viewer must be FORBIDDEN, got %v", err)
	}

	for _, uid := range []string{"viewer-01", "viewer-02", "viewer-03"} {
		decided, decErr := uc.DecideLinkMicApplication(ctx, &livev1.DecideLinkMicApplicationRequest{
			RoomId:       rm.GetRoomId(),
			OperatorUid:  "anchor-1",
			ApplicantUid: uid,
			Approve:      true,
		})
		if decErr != nil || decided.GetApplication().GetStatus() != livev1.LinkMicApplicationStatus_LINK_MIC_APPLICATION_STATUS_APPROVED {
			t.Fatalf("approve %s failed: resp=%+v err=%v", uid, decided, decErr)
		}
	}

	// 5. viewer-01 and viewer-02 occupy both slots; viewer-03 gets MIC_SLOT_FULL.
	joinLinkMic(t, uc, rm.GetRoomId(), "viewer-01")
	joinLinkMic(t, uc, rm.GetRoomId(), "viewer-02")
	if _, err := uc.JoinLinkMic(ctx, &livev1.JoinLinkMicRequest{
		RoomId:  rm.GetRoomId(),
		UserUid: "viewer-03",
	}); !commonv1.IsErrorReasonMicSlotFull(err) {
		t.Fatalf("expected MIC_SLOT_FULL for 3rd approved guest, got %v", err)
	}

	// 6. Kicked viewer-01 cannot immediately rejoin without re-approval.
	if _, err := uc.LeaveLinkMic(ctx, &livev1.LeaveLinkMicRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "anchor-1",
		TargetUid:   "viewer-01",
	}); err != nil {
		t.Fatalf("kick viewer-01 failed: %v", err)
	}
	if _, err := uc.JoinLinkMic(ctx, &livev1.JoinLinkMicRequest{
		RoomId:  rm.GetRoomId(),
		UserUid: "viewer-01",
	}); !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("kicked guest must require re-approval, got %v", err)
	}

	// 7. StopLinkMic stops egress, removes remaining participants, and resets room to LIVE.
	stopResp, err := uc.StopLinkMic(ctx, &livev1.StopLinkMicRequest{
		RoomId:      rm.GetRoomId(),
		OperatorUid: "anchor-1",
	})
	if err != nil {
		t.Fatalf("StopLinkMic failed: %v", err)
	}
	if stopResp.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE || stopResp.GetStoppedEgressId() != startResp.GetEgressId() {
		t.Fatalf("unexpected StopLinkMic response: %+v", stopResp)
	}
	stored, _ = uc.GetRoom(ctx, rm.GetRoomId())
	if stored.GetLinkmicEnabled() || stored.GetEgressId() != "" || len(stored.GetActiveMicUids()) != 0 {
		t.Fatalf("StopLinkMic did not clean up room state: %+v", stored)
	}
	if len(rtc.stoppedEgress) != 1 || rtc.stoppedEgress[0] != startResp.GetEgressId() {
		t.Fatalf("expected egress stopped once, got %v", rtc.stoppedEgress)
	}
	if len(pub.MessagesByChannel(centrifugo.SystemChannel(rm.GetRoomId()))) == 0 {
		t.Fatalf("expected room_sys notifications for link-mic lifecycle")
	}
}

func TestPkBattleLifecycle_InviteAcceptScoreAndSettle(t *testing.T) {
	ctx := context.Background()
	uc, repo, _, pub := newLinkMicPkEnv()
	home := createLiveRoom(t, uc, "anchor-home", 4)
	away := createLiveRoom(t, uc, "anchor-away", 4)

	// Non-anchor cannot initiate PK.
	if _, err := uc.StartPkBattle(ctx, &livev1.StartPkBattleRequest{
		HomeRoomId:  home.GetRoomId(),
		AwayRoomId:  away.GetRoomId(),
		OperatorUid: "intruder",
		DurationSec: 120,
	}); !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected FORBIDDEN for non-anchor PK start, got %v", err)
	}

	// Start PK battle -> INVITED.
	started, err := uc.StartPkBattle(ctx, &livev1.StartPkBattleRequest{
		HomeRoomId:  home.GetRoomId(),
		AwayRoomId:  away.GetRoomId(),
		OperatorUid: "anchor-home",
		DurationSec: 180,
	})
	if err != nil {
		t.Fatalf("StartPkBattle failed: %v", err)
	}
	pk := started.GetSession()
	if pk.GetStatus() != livev1.PkSessionStatus_PK_SESSION_STATUS_INVITED || pk.GetDurationSec() != 180 {
		t.Fatalf("unexpected invited PK session: %+v", pk)
	}

	// Duplicate overlapping PK is rejected.
	if _, err := uc.StartPkBattle(ctx, &livev1.StartPkBattleRequest{
		HomeRoomId:  home.GetRoomId(),
		AwayRoomId:  away.GetRoomId(),
		OperatorUid: "anchor-home",
		DurationSec: 180,
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected conflict for duplicate PK, got %v", err)
	}

	// Home anchor cannot accept own invitation; away anchor accepts.
	if _, err := uc.AcceptPkBattle(ctx, &livev1.AcceptPkBattleRequest{
		PkId:        pk.GetPkId(),
		OperatorUid: "anchor-home",
	}); !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected FORBIDDEN when home anchor accepts, got %v", err)
	}
	accepted, err := uc.AcceptPkBattle(ctx, &livev1.AcceptPkBattleRequest{
		PkId:        pk.GetPkId(),
		OperatorUid: "anchor-away",
	})
	if err != nil {
		t.Fatalf("AcceptPkBattle failed: %v", err)
	}
	if accepted.GetSession().GetStatus() != livev1.PkSessionStatus_PK_SESSION_STATUS_ACTIVE ||
		accepted.GetSession().GetEndsAtUnix() <= accepted.GetSession().GetStartedAtUnix() {
		t.Fatalf("unexpected active PK session: %+v", accepted.GetSession())
	}

	// Gifts in home and away rooms accumulate independently and broadcast pk_score_update.
	homeScore, err := uc.AddPkScore(ctx, &livev1.AddPkScoreRequest{
		RoomId:      home.GetRoomId(),
		ReceiverUid: "anchor-home",
		DeltaCents:  5200,
	})
	if err != nil || !homeScore.GetUpdated() || homeScore.GetSession().GetHomeScoreCents() != 5200 {
		t.Fatalf("AddPkScore(home) failed: resp=%+v err=%v", homeScore, err)
	}
	awayScore, err := uc.AddPkScore(ctx, &livev1.AddPkScoreRequest{
		RoomId:      away.GetRoomId(),
		ReceiverUid: "anchor-away",
		DeltaCents:  18800,
	})
	if err != nil || !awayScore.GetUpdated() || awayScore.GetSession().GetAwayScoreCents() != 18800 {
		t.Fatalf("AddPkScore(away) failed: resp=%+v err=%v", awayScore, err)
	}

	// GetActivePkSession returns current scores for both rooms.
	activeResp, err := uc.GetActivePkSession(ctx, &livev1.GetActivePkSessionRequest{RoomId: away.GetRoomId()})
	if err != nil || activeResp.GetSession().GetHomeScoreCents() != 5200 || activeResp.GetSession().GetAwayScoreCents() != 18800 {
		t.Fatalf("GetActivePkSession unexpected: resp=%+v err=%v", activeResp, err)
	}

	// EndPkBattle settles the session; subsequent gifts do not update scores.
	ended, err := uc.EndPkBattle(ctx, &livev1.EndPkBattleRequest{
		PkId:        pk.GetPkId(),
		OperatorUid: "anchor-home",
	})
	if err != nil || ended.GetSession().GetStatus() != livev1.PkSessionStatus_PK_SESSION_STATUS_SETTLED {
		t.Fatalf("EndPkBattle failed: resp=%+v err=%v", ended, err)
	}
	afterEnd, err := uc.AddPkScore(ctx, &livev1.AddPkScoreRequest{
		RoomId:     home.GetRoomId(),
		DeltaCents: 1000,
	})
	if err != nil || afterEnd.GetUpdated() {
		t.Fatalf("settled PK must not accept score updates: resp=%+v err=%v", afterEnd, err)
	}

	// Auto-settlement on countdown expiry via repo.
	pk2, err := uc.StartPkBattle(ctx, &livev1.StartPkBattleRequest{
		HomeRoomId:  home.GetRoomId(),
		AwayRoomId:  away.GetRoomId(),
		OperatorUid: "anchor-home",
		DurationSec: 30,
	})
	if err != nil {
		t.Fatalf("second StartPkBattle failed: %v", err)
	}
	pastStart := time.Now().Add(-2 * time.Minute).Unix()
	if _, err := repo.AcceptPkSession(ctx, pk2.GetSession().GetPkId(), "anchor-away", pastStart); err != nil {
		t.Fatalf("repo.AcceptPkSession failed: %v", err)
	}
	expiredCheck, err := uc.GetActivePkSession(ctx, &livev1.GetActivePkSessionRequest{RoomId: home.GetRoomId()})
	if err != nil || expiredCheck.GetSession() != nil {
		t.Fatalf("expected expired PK to auto-settle and return nil active session, got %+v err=%v", expiredCheck, err)
	}
	finalPk2, err := repo.GetPkSession(ctx, pk2.GetSession().GetPkId())
	if err != nil || finalPk2.GetStatus() != livev1.PkSessionStatus_PK_SESSION_STATUS_SETTLED {
		t.Fatalf("expected expired PK status SETTLED, got %+v err=%v", finalPk2, err)
	}

	// Both rooms received room_sys PK notifications.
	if len(pub.MessagesByChannel(centrifugo.SystemChannel(home.GetRoomId()))) < 4 ||
		len(pub.MessagesByChannel(centrifugo.SystemChannel(away.GetRoomId()))) < 4 {
		t.Fatalf("expected PK events broadcast to both rooms: home=%d away=%d",
			len(pub.MessagesByChannel(centrifugo.SystemChannel(home.GetRoomId()))),
			len(pub.MessagesByChannel(centrifugo.SystemChannel(away.GetRoomId()))))
	}
}
