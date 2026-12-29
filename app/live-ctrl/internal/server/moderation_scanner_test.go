package server

import (
	"context"
	"testing"
	"time"

	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/live-ctrl/internal/biz"
	"github.com/media-project/media-project/app/live-ctrl/internal/data"
	"github.com/media-project/media-project/pkg/media/livekit"
	"github.com/media-project/media-project/pkg/moderation"
)

type stubLiveFrameSampler struct {
	samples map[string]LiveFrameSample
	calls   map[string]int
}

func (s *stubLiveFrameSampler) SampleRoom(_ context.Context, room *livev1.LiveRoom) (LiveFrameSample, error) {
	if s.calls == nil {
		s.calls = make(map[string]int)
	}
	s.calls[room.GetRoomId()]++
	if sample, ok := s.samples[room.GetRoomId()]; ok {
		return sample, nil
	}
	return LiveFrameSample{RoomID: room.GetRoomId(), AnchorUID: room.GetAnchorUid()}, nil
}

type moderationStreamStub struct {
	kicked []string
}

func (s *moderationStreamStub) KickSRSClient(_ context.Context, clientID string) error {
	s.kicked = append(s.kicked, clientID)
	return nil
}

type moderationRTCStub struct {
	stoppedEgress []string
}

func (r *moderationRTCStub) CreateRoom(_ context.Context, _ string) error { return nil }
func (r *moderationRTCStub) StartRoomCompositeEgress(_ context.Context, _ livekit.EgressRequest) (string, error) {
	return "EG_1", nil
}
func (r *moderationRTCStub) StopEgress(_ context.Context, egressID string) error {
	r.stoppedEgress = append(r.stoppedEgress, egressID)
	return nil
}
func (r *moderationRTCStub) MuteParticipant(_ context.Context, _, _ string, _ bool) error { return nil }
func (r *moderationRTCStub) RemoveParticipant(_ context.Context, _, _ string) error       { return nil }
func (r *moderationRTCStub) IssueToken(_, _ string, _ bool) (string, error)               { return "tok", nil }

var _ livekit.RTCController = (*moderationRTCStub)(nil)

func TestLiveModerationScanner_HighRiskTriggersForceCutoffWithin3Seconds(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	stream := &moderationStreamStub{}
	rtc := &moderationRTCStub{}
	uc := biz.NewLiveUsecase(repo, nil, stream, rtc)

	created, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid: "anchor-mod-1",
		Title:     "实时抽审测试间",
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	room := created.GetRoom()
	if _, err := uc.OnSrsPublish(ctx, &livev1.OnSrsPublishRequest{
		App:      room.GetSrsApp(),
		Stream:   room.GetSrsStream(),
		ClientId: "srs-client-mod-1",
		Param:    "?key=" + room.GetStreamKey(),
	}); err != nil {
		t.Fatalf("OnSrsPublish: %v", err)
	}
	if _, err := repo.SetRoomLinkMicState(ctx, room.GetRoomId(), "lk_"+room.GetRoomId(), "EG_MOD_1", "grid", room.GetRoomId()+"_mix"); err != nil {
		t.Fatalf("SetRoomLinkMicState: %v", err)
	}

	sampler := &stubLiveFrameSampler{
		samples: map[string]LiveFrameSample{
			room.GetRoomId(): {
				RoomID:      room.GetRoomId(),
				AnchorUID:   room.GetAnchorUid(),
				FrameLabels: []string{"nsfw_explicit"},
			},
		},
	}
	auditStore := &MemoryModerationAuditStore{}
	auditor := moderation.NewRuleContentAuditor(moderation.NewTrieFilter(moderation.DefaultSensitiveWords()))
	scanner := NewLiveModerationScanner(uc, sampler, auditor, auditStore)

	start := time.Now()
	cutoffs, err := scanner.ScanOnce(ctx)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ScanOnce failed: %v", err)
	}
	if cutoffs != 1 {
		t.Fatalf("cutoffs = %d, want 1", cutoffs)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("ForceCutoff took %s, exceeded 3s SLA", elapsed)
	}
	after, err := repo.GetRoom(ctx, room.GetRoomId())
	if err != nil {
		t.Fatalf("GetRoom: %v", err)
	}
	if after.GetStatus() != livev1.RoomStatus_ROOM_STATUS_BANNED {
		t.Fatalf("room status = %v, want BANNED", after.GetStatus())
	}
	if len(stream.kicked) != 1 || stream.kicked[0] != "srs-client-mod-1" {
		t.Fatalf("kicked = %v, want [srs-client-mod-1]", stream.kicked)
	}
	if len(rtc.stoppedEgress) != 1 || rtc.stoppedEgress[0] != "EG_MOD_1" {
		t.Fatalf("stoppedEgress = %v, want [EG_MOD_1]", rtc.stoppedEgress)
	}
	records := auditStore.Snapshot()
	if len(records) != 1 || records[0].RoomID != room.GetRoomId() || records[0].Action != "force_cutoff" || !records[0].Disconnected {
		t.Fatalf("unexpected audit records: %+v", records)
	}
}

func TestLiveModerationScanner_NewRoomFastIntervalVsSteadyInterval(t *testing.T) {
	ctx := context.Background()
	repo := data.NewMemoryLiveRepo()
	uc := biz.NewLiveUsecase(repo, nil, &moderationStreamStub{}, &moderationRTCStub{})

	created, err := uc.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid: "anchor-safe",
		Title:     "合规直播间",
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	room := created.GetRoom()
	baseTime := time.Unix(1_700_000_000, 0)
	if _, err := repo.TransitionRoomLive(ctx, room.GetRoomId(), baseTime.Unix(), "c1"); err != nil {
		t.Fatalf("TransitionRoomLive: %v", err)
	}

	now := baseTime.Add(10 * time.Second)
	sampler := &stubLiveFrameSampler{}
	scanner := NewLiveModerationScanner(uc, sampler, nil, nil).
		WithIntervals(10*time.Second, 5*time.Second).
		WithNow(func() time.Time { return now })

	if _, err := scanner.ScanOnce(ctx); err != nil {
		t.Fatalf("scan 1: %v", err)
	}
	if sampler.calls[room.GetRoomId()] != 1 {
		t.Fatalf("calls after scan 1 = %d, want 1", sampler.calls[room.GetRoomId()])
	}

	// +3s: not yet due for new room (5s)
	now = now.Add(3 * time.Second)
	_, _ = scanner.ScanOnce(ctx)
	if sampler.calls[room.GetRoomId()] != 1 {
		t.Fatalf("calls after +3s = %d, want 1", sampler.calls[room.GetRoomId()])
	}

	// +5s total: new room fast probe triggers
	now = now.Add(2 * time.Second)
	_, _ = scanner.ScanOnce(ctx)
	if sampler.calls[room.GetRoomId()] != 2 {
		t.Fatalf("calls after +5s = %d, want 2", sampler.calls[room.GetRoomId()])
	}

	// Steady state (> 60s since start): +6s should NOT scan, +10s SHOULD scan
	now = baseTime.Add(120 * time.Second)
	_, _ = scanner.ScanOnce(ctx)
	if sampler.calls[room.GetRoomId()] != 3 {
		t.Fatalf("calls after steady first = %d, want 3", sampler.calls[room.GetRoomId()])
	}
	now = now.Add(6 * time.Second)
	_, _ = scanner.ScanOnce(ctx)
	if sampler.calls[room.GetRoomId()] != 3 {
		t.Fatalf("calls after steady +6s = %d, want 3", sampler.calls[room.GetRoomId()])
	}
	now = now.Add(4 * time.Second)
	_, _ = scanner.ScanOnce(ctx)
	if sampler.calls[room.GetRoomId()] != 4 {
		t.Fatalf("calls after steady +10s = %d, want 4", sampler.calls[room.GetRoomId()])
	}
}
