package biz_test

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/pkg/media/livekit"
)

type failingTokenRTC struct {
	*stubRTC
	err error
}

func (f *failingTokenRTC) IssueToken(_, _ string, _ bool) (string, error) {
	return "", f.err
}

func TestJoinLinkMic_TokenFailureRollsBackNewSlotButKeepsExistingSlot(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	rtc := &failingTokenRTC{stubRTC: &stubRTC{}, err: errors.New("livekit unavailable")}
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, data.NewSRSStreamController(), rtc)
	rm := createLiveRoom(t, uc, "anchor-1", 2)
	if _, err := repo.SetRoomLinkMicState(ctx, rm.GetRoomId(), "lk_"+rm.GetRoomId(), "EG_rollback", "grid", ""); err != nil {
		t.Fatalf("SetRoomLinkMicState failed: %v", err)
	}
	if err := repo.ApproveLinkMicGuests(ctx, rm.GetRoomId(), []string{"guest-rollback"}); err != nil {
		t.Fatalf("ApproveLinkMicGuests failed: %v", err)
	}

	if _, err := uc.JoinLinkMic(ctx, &livev1.JoinLinkMicRequest{
		RoomId:  rm.GetRoomId(),
		UserUid: "guest-rollback",
	}); err == nil {
		t.Fatalf("expected IssueToken failure")
	}
	stored, _ := uc.GetRoom(ctx, rm.GetRoomId())
	if len(stored.GetActiveMicUids()) != 0 {
		t.Fatalf("failed new join must roll back mic slot, got %v", stored.GetActiveMicUids())
	}

	existingRoom := &livev1.LiveRoom{
		RoomId: "room_existing_slot", AnchorUid: "anchor-1", Title: "existing", StreamKey: "sk_existing",
		Status: livev1.RoomStatus_ROOM_STATUS_LINK_MIC, LinkmicEnabled: true, SrsApp: "live", SrsStream: "room_existing_slot",
		MaxMicSlots: 2, ActiveMicUids: []string{"guest-already"},
	}
	if err := repo.CreateRoom(ctx, existingRoom); err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	if _, err := uc.JoinLinkMic(ctx, &livev1.JoinLinkMicRequest{
		RoomId:  existingRoom.GetRoomId(),
		UserUid: "guest-already",
	}); err == nil {
		t.Fatalf("expected IssueToken failure for idempotent rejoin")
	}
	stored, _ = uc.GetRoom(ctx, existingRoom.GetRoomId())
	if got := stored.GetActiveMicUids(); len(got) != 1 || got[0] != "guest-already" {
		t.Fatalf("already-active guest must not be released on IssueToken failure, got %v", got)
	}
}

func TestJoinLinkMic_Concurrent20GuestsOneSlot(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	rtc := &stubRTC{}
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, data.NewSRSStreamController(), rtc)
	rm := createLiveRoom(t, uc, "anchor-1", 1)

	const guests = 20
	guestUIDs := make([]string, guests)
	for i := 0; i < guests; i++ {
		guestUIDs[i] = fmt.Sprintf("guest-%02d", i)
	}
	startLinkMic(t, uc, rm, guestUIDs...)
	rtc.mu.Lock()
	rtc.issued = nil
	rtc.mu.Unlock()
	start := make(chan struct{})
	results := make([]error, guests)
	var wg sync.WaitGroup
	for i := 0; i < guests; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			_, err := uc.JoinLinkMic(context.Background(), &livev1.JoinLinkMicRequest{
				RoomId:  rm.GetRoomId(),
				UserUid: fmt.Sprintf("guest-%02d", idx),
			})
			results[idx] = err
		}(i)
	}
	close(start)
	wg.Wait()

	success := 0
	full := 0
	for i, err := range results {
		switch {
		case err == nil:
			success++
		case commonv1.IsErrorReasonMicSlotFull(err):
			full++
		default:
			t.Fatalf("guest %d unexpected error: %v", i, err)
		}
	}
	if success != 1 || full != guests-1 {
		t.Fatalf("success=%d mic_slot_full=%d, want 1/%d", success, full, guests-1)
	}
	stored, err := uc.GetRoom(ctx, rm.GetRoomId())
	if err != nil {
		t.Fatalf("GetRoom failed: %v", err)
	}
	if len(stored.GetActiveMicUids()) > 1 {
		t.Fatalf("active mics = %v, exceeds max_mic_slots=1", stored.GetActiveMicUids())
	}
	if len(stored.GetActiveMicUids()) != 1 {
		t.Fatalf("active mics = %v, want exactly 1", stored.GetActiveMicUids())
	}
	rtc.mu.Lock()
	issued := len(rtc.issued)
	rtc.mu.Unlock()
	if issued != 1 {
		t.Fatalf("issued tokens = %d, want 1", issued)
	}
}

// racyLiveRepo simulates a non-atomic read-modify-write window between
// GetRoom and SaveRoom while the atomic repo methods remain lock-protected.
type racyLiveRepo struct {
	*data.MemoryLiveRepo
	readDelay time.Duration
	saveDelay time.Duration
	getCalls  atomic.Int32
	saveCalls atomic.Int32
	tryCalls  atomic.Int32
}

func (r *racyLiveRepo) GetRoom(ctx context.Context, roomID string) (*livev1.LiveRoom, error) {
	r.getCalls.Add(1)
	room, err := r.MemoryLiveRepo.GetRoom(ctx, roomID)
	if err == nil {
		time.Sleep(r.readDelay)
	}
	return room, err
}

func (r *racyLiveRepo) SaveRoom(ctx context.Context, room *livev1.LiveRoom) error {
	r.saveCalls.Add(1)
	time.Sleep(r.saveDelay)
	return r.MemoryLiveRepo.SaveRoom(ctx, room)
}

func (r *racyLiveRepo) TryOccupyMicSlot(ctx context.Context, roomID, uid string, maxSlots int32) (string, bool, error) {
	r.tryCalls.Add(1)
	return r.MemoryLiveRepo.TryOccupyMicSlot(ctx, roomID, uid, maxSlots)
}

func TestJoinLinkMic_RacyReadWriteWindowStubDoesNotOversell(t *testing.T) {
	ctx := context.Background()
	repo := &racyLiveRepo{
		MemoryLiveRepo: data.NewMemoryLiveRepo(),
		readDelay:      10 * time.Millisecond,
		saveDelay:      10 * time.Millisecond,
	}
	room := &livev1.LiveRoom{
		RoomId: "room_racy", AnchorUid: "anchor-1", Title: "racy", StreamKey: "sk_racy",
		Status: livev1.RoomStatus_ROOM_STATUS_LINK_MIC, LinkmicEnabled: true, SrsApp: "live", SrsStream: "room_racy",
		MaxMicSlots: 1,
	}
	if err := repo.CreateRoom(ctx, room); err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, data.NewSRSStreamController(), &stubRTC{})

	const guests = 20
	guestUIDs := make([]string, guests)
	for i := 0; i < guests; i++ {
		guestUIDs[i] = fmt.Sprintf("racy-guest-%02d", i)
	}
	if err := repo.ApproveLinkMicGuests(ctx, room.GetRoomId(), guestUIDs); err != nil {
		t.Fatalf("ApproveLinkMicGuests failed: %v", err)
	}
	start := make(chan struct{})
	results := make([]error, guests)
	var wg sync.WaitGroup
	for i := 0; i < guests; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			_, err := uc.JoinLinkMic(context.Background(), &livev1.JoinLinkMicRequest{
				RoomId:  room.GetRoomId(),
				UserUid: fmt.Sprintf("racy-guest-%02d", idx),
			})
			results[idx] = err
		}(i)
	}
	close(start)
	wg.Wait()

	success := 0
	for _, err := range results {
		if err == nil {
			success++
			continue
		}
		if !commonv1.IsErrorReasonMicSlotFull(err) {
			t.Fatalf("unexpected join error: %v", err)
		}
	}
	if success != 1 {
		t.Fatalf("racy stub success = %d, want 1", success)
	}
	if repo.tryCalls.Load() != guests {
		t.Fatalf("atomic TryOccupyMicSlot calls = %d, want %d", repo.tryCalls.Load(), guests)
	}
	if repo.getCalls.Load() != 0 || repo.saveCalls.Load() != 0 {
		t.Fatalf("JoinLinkMic must avoid GetRoom/SaveRoom race window, get=%d save=%d",
			repo.getCalls.Load(), repo.saveCalls.Load())
	}
	stored, err := repo.MemoryLiveRepo.GetRoom(ctx, room.GetRoomId())
	if err != nil {
		t.Fatalf("GetRoom failed: %v", err)
	}
	if len(stored.GetActiveMicUids()) != 1 {
		t.Fatalf("active mics = %v, want 1", stored.GetActiveMicUids())
	}
}

func TestLinkMic_ConcurrentInterleavedJoinLeave100Rounds(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	rtc := &stubRTC{}
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, data.NewSRSStreamController(), rtc)
	const maxSlots = 4
	room := &livev1.LiveRoom{
		RoomId: "room_rounds", AnchorUid: "anchor-1", Title: "100 rounds", StreamKey: "sk_rounds",
		Status: livev1.RoomStatus_ROOM_STATUS_LINK_MIC, LinkmicEnabled: true, SrsApp: "live", SrsStream: "room_rounds",
		MaxMicSlots: maxSlots, ActiveMicUids: []string{"anchor-1"},
	}
	if err := repo.CreateRoom(ctx, room); err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	model := map[string]bool{"anchor-1": true}
	for round := 0; round < 100; round++ {
		oldActive := make([]string, 0, len(model))
		for uid := range model {
			if uid == "anchor-1" {
				continue
			}
			oldActive = append(oldActive, uid)
		}
		sort.Strings(oldActive)

		const joinAttempts = maxSlots + 2
		roundGuests := make([]string, joinAttempts)
		for i := 0; i < joinAttempts; i++ {
			roundGuests[i] = fmt.Sprintf("r%03d-g%02d", round, i)
		}
		if err := repo.ApproveLinkMicGuests(ctx, room.GetRoomId(), roundGuests); err != nil {
			t.Fatalf("round %d ApproveLinkMicGuests failed: %v", round, err)
		}
		var (
			mu  sync.Mutex
			log []string
		)
		start := make(chan struct{})
		errCh := make(chan error, joinAttempts+len(oldActive))
		var wg sync.WaitGroup
		for i := 0; i < joinAttempts; i++ {
			uid := fmt.Sprintf("r%03d-g%02d", round, i)
			wg.Add(1)
			go func(uid string) {
				defer wg.Done()
				<-start
				_, err := uc.JoinLinkMic(context.Background(), &livev1.JoinLinkMicRequest{
					RoomId:  room.GetRoomId(),
					UserUid: uid,
				})
				if err == nil {
					mu.Lock()
					log = append(log, "join:"+uid)
					mu.Unlock()
				} else if !commonv1.IsErrorReasonMicSlotFull(err) {
					errCh <- fmt.Errorf("join %s: %w", uid, err)
				}
			}(uid)
		}
		for _, uid := range oldActive {
			wg.Add(1)
			go func(uid string) {
				defer wg.Done()
				<-start
				_, err := uc.LeaveLinkMic(context.Background(), &livev1.LeaveLinkMicRequest{
					RoomId:      room.GetRoomId(),
					OperatorUid: "anchor-1",
					TargetUid:   uid,
				})
				if err != nil {
					errCh <- fmt.Errorf("leave %s: %w", uid, err)
					return
				}
				mu.Lock()
				log = append(log, "leave:"+uid)
				mu.Unlock()
			}(uid)
		}
		close(start)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("round %d error: %v", round, err)
		}

		replayed := make(map[string]bool, len(model))
		for uid := range model {
			replayed[uid] = true
		}
		for _, entry := range log {
			switch entry[:4] {
			case "join":
				replayed[entry[5:]] = true
			case "leav":
				delete(replayed, entry[6:])
			}
		}
		stored, err := uc.GetRoom(ctx, room.GetRoomId())
		if err != nil {
			t.Fatalf("round %d GetRoom failed: %v", round, err)
		}
		actual := make(map[string]bool, len(stored.GetActiveMicUids()))
		for _, uid := range stored.GetActiveMicUids() {
			actual[uid] = true
		}
		if len(actual) != len(stored.GetActiveMicUids()) {
			t.Fatalf("round %d duplicate active mic uids: %v", round, stored.GetActiveMicUids())
		}
		if len(actual) > maxSlots {
			t.Fatalf("round %d active mics=%d exceed max_mic_slots=%d", round, len(actual), maxSlots)
		}
		if !stringSetEqual(actual, replayed) {
			t.Fatalf("round %d state/log mismatch actual=%v replay=%v log=%v",
				round, actual, replayed, log)
		}
		model = actual
	}
}

func stringSetEqual(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

type blockingEgressRTC struct {
	*stubRTC
	egressStarted chan struct{}
	releaseEgress chan struct{}
	once          sync.Once
}

func (b *blockingEgressRTC) StartRoomCompositeEgress(ctx context.Context, req livekit.EgressRequest) (string, error) {
	b.once.Do(func() { close(b.egressStarted) })
	select {
	case <-b.releaseEgress:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return b.stubRTC.StartRoomCompositeEgress(ctx, req)
}

func TestStartLinkMic_PreservesConcurrentJoinLinkMic(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	rtc := &blockingEgressRTC{
		stubRTC:       &stubRTC{},
		egressStarted: make(chan struct{}),
		releaseEgress: make(chan struct{}),
	}
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, data.NewSRSStreamController(), rtc)
	rm := createLiveRoom(t, uc, "anchor-1", 4)
	if _, err := repo.SetRoomLinkMicState(ctx, rm.GetRoomId(), "lk_"+rm.GetRoomId(), "", "grid", ""); err != nil {
		t.Fatalf("SetRoomLinkMicState failed: %v", err)
	}
	if err := repo.ApproveLinkMicGuests(ctx, rm.GetRoomId(), []string{"guest-concurrent"}); err != nil {
		t.Fatalf("ApproveLinkMicGuests failed: %v", err)
	}

	type startResult struct {
		resp *livev1.StartLinkMicResponse
		err  error
	}
	startDone := make(chan startResult, 1)
	go func() {
		resp, err := uc.StartLinkMic(ctx, &livev1.StartLinkMicRequest{
			RoomId:      rm.GetRoomId(),
			OperatorUid: rm.GetAnchorUid(),
			Layout:      "grid",
		})
		startDone <- startResult{resp: resp, err: err}
	}()

	select {
	case <-rtc.egressStarted:
	case <-time.After(time.Second):
		t.Fatalf("StartLinkMic did not reach StartRoomCompositeEgress")
	}
	// A guest joins after StartLinkMic read its room snapshot and before it
	// persists the LINK_MIC transition.
	joinLinkMic(t, uc, rm.GetRoomId(), "guest-concurrent")
	close(rtc.releaseEgress)

	var result startResult
	select {
	case result = <-startDone:
	case <-time.After(time.Second):
		t.Fatalf("StartLinkMic did not finish")
	}
	if result.err != nil {
		t.Fatalf("StartLinkMic failed: %v", result.err)
	}
	stored, err := uc.GetRoom(ctx, rm.GetRoomId())
	if err != nil {
		t.Fatalf("GetRoom failed: %v", err)
	}
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		t.Fatalf("status = %v, want LINK_MIC", stored.GetStatus())
	}
	if stored.GetEgressId() != result.resp.GetEgressId() || stored.GetEgressId() == "" {
		t.Fatalf("egress_id = %q, want %q", stored.GetEgressId(), result.resp.GetEgressId())
	}
	if got := stored.GetActiveMicUids(); len(got) != 1 || got[0] != "guest-concurrent" {
		t.Fatalf("SetRoomLinkMic must not overwrite concurrent join, got active mics %v", got)
	}
}

type snapshotPauseRepo struct {
	*data.MemoryLiveRepo
	gate          chan struct{}
	snapshotTaken chan struct{}
	once          sync.Once
}

func (r *snapshotPauseRepo) GetRoomByStream(ctx context.Context, app, stream string) (*livev1.LiveRoom, error) {
	room, err := r.MemoryLiveRepo.GetRoomByStream(ctx, app, stream)
	r.once.Do(func() {
		close(r.snapshotTaken)
		<-r.gate
	})
	return room, err
}

func TestOnSrsPublish_ConcurrentLeaveOrEgressEndedDoesNotWriteStaleState(t *testing.T) {
	for _, tc := range []struct {
		name string
		race func(t *testing.T, uc *biz.LiveUsecase, rm *livev1.LiveRoom, egressID string)
	}{
		{
			name: "leave_link_mic",
			race: func(t *testing.T, uc *biz.LiveUsecase, rm *livev1.LiveRoom, _ string) {
				t.Helper()
				if _, err := uc.LeaveLinkMic(context.Background(), &livev1.LeaveLinkMicRequest{
					RoomId:      rm.GetRoomId(),
					OperatorUid: rm.GetAnchorUid(),
					TargetUid:   "guest-1",
				}); err != nil {
					t.Fatalf("LeaveLinkMic failed: %v", err)
				}
			},
		},
		{
			name: "sync_egress_ended",
			race: func(t *testing.T, uc *biz.LiveUsecase, rm *livev1.LiveRoom, egressID string) {
				t.Helper()
				resp, err := uc.OnLiveKitWebhook(context.Background(), &livev1.OnLiveKitWebhookRequest{
					Event:    "egress_ended",
					RoomName: "lk_" + rm.GetRoomId(),
					EgressId: egressID,
				})
				if err != nil || !resp.GetAccepted() {
					t.Fatalf("egress_ended = (resp=%+v, err=%v), want accepted", resp, err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			base := data.NewMemoryLiveRepo()
			rtc := &stubRTC{}
			setupUC := biz.NewLiveUsecase(base, &stubVodTrigger{}, data.NewSRSStreamController(), rtc)
			rm := createLiveRoom(t, setupUC, "anchor-1", 2)
			start := startLinkMic(t, setupUC, rm, "guest-1")
			joinLinkMic(t, setupUC, rm.GetRoomId(), "guest-1")

			paused := &snapshotPauseRepo{
				MemoryLiveRepo: base,
				gate:           make(chan struct{}),
				snapshotTaken:  make(chan struct{}),
			}
			publishUC := biz.NewLiveUsecase(paused, &stubVodTrigger{}, data.NewSRSStreamController(), rtc)
			type publishResult struct {
				resp *livev1.OnSrsPublishResponse
				err  error
			}
			pubDone := make(chan publishResult, 1)
			go func() {
				resp, err := publishUC.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
					App:    rm.GetSrsApp(),
					Stream: rm.GetSrsStream(),
					Param:  "?key=" + rm.GetStreamKey(),
				})
				pubDone <- publishResult{resp: resp, err: err}
			}()

			select {
			case <-paused.snapshotTaken:
			case <-time.After(time.Second):
				t.Fatalf("OnSrsPublish did not read room snapshot")
			}
			tc.race(t, setupUC, rm, start.GetEgressId())
			close(paused.gate)

			var pubResult publishResult
			select {
			case pubResult = <-pubDone:
			case <-time.After(time.Second):
				t.Fatalf("OnSrsPublish did not finish")
			}
			if pubResult.err != nil || pubResult.resp.GetCode() != 0 {
				t.Fatalf("OnSrsPublish resp=%+v err=%v, want code 0", pubResult.resp, pubResult.err)
			}
			stored, err := base.GetRoom(ctx, rm.GetRoomId())
			if err != nil {
				t.Fatalf("GetRoom failed: %v", err)
			}
			if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE {
				t.Fatalf("status = %v, want LIVE", stored.GetStatus())
			}
			if stored.GetEgressId() != "" {
				t.Fatalf("OnSrsPublish must not restore stale egress_id, got %q", stored.GetEgressId())
			}
			if len(stored.GetActiveMicUids()) != 0 {
				t.Fatalf("OnSrsPublish must not restore stale mic slots, got %v", stored.GetActiveMicUids())
			}
		})
	}
}
