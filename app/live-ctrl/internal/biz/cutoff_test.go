package biz_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/pkg/media/centrifugo"
	"github.com/media-project/media-project/pkg/media/livekit"
)

type cutoffRemoveCall struct {
	room     string
	identity string
}

type cutoffRTCStub struct {
	mu            sync.Mutex
	stoppedEgress []string
	removed       []cutoffRemoveCall
	delay         time.Duration
	hang          <-chan struct{}
	finished      chan struct{}
	finishOnce    sync.Once
}

func (s *cutoffRTCStub) wait(ctx context.Context) {
	if s.hang != nil {
		<-s.hang
	} else if s.delay > 0 {
		timer := time.NewTimer(s.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	if s.finished != nil {
		s.finishOnce.Do(func() { close(s.finished) })
	}
}

func (s *cutoffRTCStub) CreateRoom(_ context.Context, _ string) error { return nil }

func (s *cutoffRTCStub) StartRoomCompositeEgress(_ context.Context, _ livekit.EgressRequest) (string, error) {
	return "EG_stub", nil
}

func (s *cutoffRTCStub) StopEgress(ctx context.Context, egressID string) error {
	s.wait(ctx)
	s.mu.Lock()
	s.stoppedEgress = append(s.stoppedEgress, egressID)
	s.mu.Unlock()
	return nil
}

func (s *cutoffRTCStub) MuteParticipant(_ context.Context, _, _ string, _ bool) error { return nil }

func (s *cutoffRTCStub) RemoveParticipant(ctx context.Context, roomName, identity string) error {
	s.wait(ctx)
	s.mu.Lock()
	s.removed = append(s.removed, cutoffRemoveCall{room: roomName, identity: identity})
	s.mu.Unlock()
	return nil
}

func (s *cutoffRTCStub) IssueToken(_, _ string, _ bool) (string, error) { return "token", nil }

func (s *cutoffRTCStub) snapshot() ([]string, []cutoffRemoveCall) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.stoppedEgress...), append([]cutoffRemoveCall(nil), s.removed...)
}

type cutoffStreamStub struct {
	mu       sync.Mutex
	kicked   []string
	delay    time.Duration
	hang     <-chan struct{}
	finished chan struct{}
	once     sync.Once
}

func (s *cutoffStreamStub) KickSRSClient(_ context.Context, clientID string) error {
	if s.hang != nil {
		<-s.hang
	} else if s.delay > 0 {
		time.Sleep(s.delay)
	}
	s.mu.Lock()
	s.kicked = append(s.kicked, clientID)
	s.mu.Unlock()
	if s.finished != nil {
		s.once.Do(func() { close(s.finished) })
	}
	return nil
}

func (s *cutoffStreamStub) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.kicked...)
}

type notifyCall struct {
	roomID string
	reason string
}

type cutoffNotifierStub struct {
	mu     sync.Mutex
	calls  []notifyCall
	delay  time.Duration
	hang   <-chan struct{}
	finish chan struct{}
	once   sync.Once
}

func (s *cutoffNotifierStub) NotifyRoomBanned(_ context.Context, roomID, reason string) error {
	if s.hang != nil {
		<-s.hang
	} else if s.delay > 0 {
		time.Sleep(s.delay)
	}
	s.mu.Lock()
	s.calls = append(s.calls, notifyCall{roomID: roomID, reason: reason})
	s.mu.Unlock()
	if s.finish != nil {
		s.once.Do(func() { close(s.finish) })
	}
	return nil
}

func (s *cutoffNotifierStub) snapshot() []notifyCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]notifyCall(nil), s.calls...)
}

func createCutoffRoom(t *testing.T, repo *data.MemoryLiveRepo, roomID, clientID string, status livev1.RoomStatus, mics []string, egressID string) *livev1.LiveRoom {
	t.Helper()
	room := &livev1.LiveRoom{
		RoomId:          roomID,
		AnchorUid:       "anchor-1",
		Title:           "Cutoff room",
		StreamKey:       "sk_cutoff",
		Status:          status,
		SrsApp:          "live",
		SrsStream:       roomID,
		LivekitRoomName: "lk_" + roomID,
		EgressId:        egressID,
		ActiveMicUids:   mics,
	}
	if err := repo.CreateRoom(context.Background(), room); err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	if clientID != "" {
		if err := repo.SetActiveClientID(context.Background(), roomID, clientID); err != nil {
			t.Fatalf("SetActiveClientID failed: %v", err)
		}
	}
	return room
}

func TestForceCutoff_ConcurrentKickStopEgressRemoveNotifyBanPublish(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	stream := &cutoffStreamStub{delay: 150 * time.Millisecond}
	rtc := &cutoffRTCStub{delay: 150 * time.Millisecond}
	notifier := &cutoffNotifierStub{delay: 150 * time.Millisecond}
	room := createCutoffRoom(t, repo, "room-cutoff-1", "srs-client-42",
		livev1.RoomStatus_ROOM_STATUS_LINK_MIC, []string{"guest-1", "guest-2"}, "EG_9")
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, stream, rtc).WithSystemNotifier(notifier)

	start := time.Now()
	resp, err := uc.ForceCutoff(ctx, &livev1.ForceCutoffRequest{
		RoomId:      room.GetRoomId(),
		Reason:      "high-risk violation",
		OperatorUid: "moderator-1",
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ForceCutoff failed: %v", err)
	}
	if resp.GetDisconnected() != true {
		t.Fatalf("disconnected = false, want true")
	}
	if resp.GetElapsedMs() < 0 || resp.GetElapsedMs() > 1000 {
		t.Fatalf("elapsed_ms = %d, want real measured duration <= 1000", resp.GetElapsedMs())
	}
	// Five 150ms operations must execute concurrently (~150ms), not serially (~750ms).
	if elapsed >= 700*time.Millisecond {
		t.Fatalf("ForceCutoff took %s, operations do not appear concurrent", elapsed)
	}

	if kicked := stream.snapshot(); len(kicked) != 1 || kicked[0] != "srs-client-42" {
		t.Fatalf("kicked clients = %v, want [srs-client-42]", kicked)
	}
	stopped, removed := rtc.snapshot()
	if len(stopped) != 1 || stopped[0] != "EG_9" {
		t.Fatalf("stopped egress = %v, want [EG_9]", stopped)
	}
	if len(removed) != 2 {
		t.Fatalf("removed participants = %+v, want 2 guests", removed)
	}
	seen := map[string]bool{}
	for _, call := range removed {
		if call.room != "lk_room-cutoff-1" {
			t.Fatalf("RemoveParticipant room = %q, want lk_room-cutoff-1", call.room)
		}
		seen[call.identity] = true
	}
	if !seen["guest-1"] || !seen["guest-2"] {
		t.Fatalf("removed participants = %+v, want guest-1 and guest-2", removed)
	}
	calls := notifier.snapshot()
	if len(calls) != 1 || calls[0].roomID != room.GetRoomId() || calls[0].reason != "high-risk violation" {
		t.Fatalf("notifier calls = %+v, want room_cutoff_1/high-risk violation", calls)
	}

	stored, err := uc.GetRoom(ctx, room.GetRoomId())
	if err != nil {
		t.Fatalf("GetRoom failed: %v", err)
	}
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_BANNED {
		t.Fatalf("room status = %v, want BANNED", stored.GetStatus())
	}

	// Banned rooms must be rejected by the SRS publish hook even with a valid key.
	pubResp, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:      stored.GetSrsApp(),
		Stream:   stored.GetSrsStream(),
		ClientId: "srs-client-43",
		Param:    "?key=" + stored.GetStreamKey(),
	})
	if err != nil {
		t.Fatalf("OnSrsPublish returned error: %v", err)
	}
	if pubResp.GetCode() != 403 || pubResp.GetMessage() != "room banned" {
		t.Fatalf("banned OnSrsPublish response = %+v, want code 403 room banned", pubResp)
	}
}

func TestForceCutoff_NotifiesRoomSysChannel(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	createCutoffRoom(t, repo, "room-sys-1", "", livev1.RoomStatus_ROOM_STATUS_LIVE, nil, "")
	pub := centrifugo.NewMemoryPublisher()
	notifier := data.NewCentrifugoSystemNotifierWithPublisher(pub)
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, nil, nil).WithSystemNotifier(notifier)

	resp, err := uc.ForceCutoff(ctx, &livev1.ForceCutoffRequest{
		RoomId: "room-sys-1",
		Reason: "violence detected",
	})
	if err != nil || resp.GetDisconnected() {
		t.Fatalf("ForceCutoff failed: resp=%+v err=%v", resp, err)
	}
	msgs := pub.MessagesByChannel(centrifugo.SystemChannel("room-sys-1"))
	if len(msgs) != 1 {
		t.Fatalf("room_sys messages = %d, want 1", len(msgs))
	}
	var payload struct {
		Type      string `json:"type"`
		EventType string `json:"event_type"`
		RoomID    string `json:"room_id"`
		Payload   struct {
			Reason string `json:"reason"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(msgs[0].Payload), &payload); err != nil {
		t.Fatalf("unmarshal room_sys event: %v", err)
	}
	if payload.Type != "system_event" || payload.EventType != "room_banned" ||
		payload.RoomID != "room-sys-1" || payload.Payload.Reason != "violence detected" {
		t.Fatalf("unexpected room_sys payload: %+v", payload)
	}
}

func TestForceCutoff_HardTimeoutAndShorterCallerDeadline(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	createCutoffRoom(t, repo, "room-timeout", "srs-hanging", livev1.RoomStatus_ROOM_STATUS_LIVE, nil, "")
	hang := make(chan struct{})
	finished := make(chan struct{})
	stream := &cutoffStreamStub{hang: hang, finished: finished}
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, stream, nil)

	// The stub ignores ctx and blocks until released; ForceCutoff must still
	// return at its hard 3s deadline.
	start := time.Now()
	resp, err := uc.ForceCutoff(ctx, &livev1.ForceCutoffRequest{RoomId: "room-timeout", Reason: "timeout test"})
	wall := time.Since(start)
	close(hang)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatalf("hanging stub did not finish after release")
	}
	if err != nil {
		t.Fatalf("ForceCutoff timeout path returned error: %v", err)
	}
	if resp.GetDisconnected() {
		t.Fatal("timed out kick was not confirmed")
	}
	if wall > 3500*time.Millisecond {
		t.Fatalf("ForceCutoff blocked for %s, exceeding 3s hard timeout", wall)
	}
	if resp.GetElapsedMs() < 2500 || resp.GetElapsedMs() > 3500 {
		t.Fatalf("elapsed_ms = %d, want around 3000ms", resp.GetElapsedMs())
	}
	stored, _ := uc.GetRoom(context.Background(), "room-timeout")
	if stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_BANNED {
		t.Fatalf("room must be persisted BANNED even on timeout, got %v", stored.GetStatus())
	}

	// A caller-supplied shorter deadline must be respected instead of the 3s cap.
	createCutoffRoom(t, repo, "room-short", "srs-hanging-2", livev1.RoomStatus_ROOM_STATUS_LIVE, nil, "")
	hang2 := make(chan struct{})
	finished2 := make(chan struct{})
	stream2 := &cutoffStreamStub{hang: hang2, finished: finished2}
	uc2 := biz.NewLiveUsecase(repo, &stubVodTrigger{}, stream2, nil)
	shortCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start = time.Now()
	shortResp, err := uc2.ForceCutoff(shortCtx, &livev1.ForceCutoffRequest{RoomId: "room-short"})
	shortWall := time.Since(start)
	close(hang2)
	select {
	case <-finished2:
	case <-time.After(time.Second):
		t.Fatalf("short-deadline stub did not finish after release")
	}
	if err != nil {
		t.Fatalf("ForceCutoff short deadline returned error: %v", err)
	}
	if shortWall > 800*time.Millisecond {
		t.Fatalf("ForceCutoff ignored shorter caller deadline: took %s", shortWall)
	}
	if shortResp.GetElapsedMs() > 800 {
		t.Fatalf("elapsed_ms = %d, want <= 800 for 100ms caller deadline", shortResp.GetElapsedMs())
	}
}

func TestForceCutoff_ValidationAndNotFound(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	uc := biz.NewLiveUsecase(repo, &stubVodTrigger{}, nil, nil)
	if _, err := uc.ForceCutoff(ctx, nil); err == nil {
		t.Fatalf("expected error for nil request")
	}
	if _, err := uc.ForceCutoff(ctx, &livev1.ForceCutoffRequest{RoomId: " "}); err == nil {
		t.Fatalf("expected error for empty room_id")
	}
	if _, err := uc.ForceCutoff(ctx, &livev1.ForceCutoffRequest{RoomId: "missing-room"}); err == nil {
		t.Fatalf("expected error for missing room")
	}
}
