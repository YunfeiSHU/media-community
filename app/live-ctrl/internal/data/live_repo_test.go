package data

import (
	"context"
	"testing"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
)

func TestMemoryLiveRepo_AtomicMicSlotAndEgressOps(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryLiveRepo()
	roomLive := &livev1.LiveRoom{
		RoomId: "room_atomic", AnchorUid: "anchor-1", Title: "atomic", StreamKey: "sk_atomic",
		Status: livev1.RoomStatus_ROOM_STATUS_LIVE, SrsApp: "live", SrsStream: "room_atomic",
		MaxMicSlots: 2,
	}
	if err := repo.CreateRoom(ctx, roomLive); err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	if _, _, err := repo.TryOccupyMicSlot(ctx, roomLive.GetRoomId(), "guest-1", 0); !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("occupy before linkmic enabled = %v, want Forbidden", err)
	}
	if _, err := repo.SetRoomLinkMic(ctx, roomLive.GetRoomId(), "lk_room_atomic", "EG_atomic"); err != nil {
		t.Fatalf("SetRoomLinkMic failed: %v", err)
	}
	if _, _, err := repo.TryOccupyMicSlot(ctx, roomLive.GetRoomId(), "guest-1", 0); !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("occupy unapproved guest = %v, want Forbidden", err)
	}
	if err := repo.ApproveLinkMicGuests(ctx, roomLive.GetRoomId(), []string{"guest-1", "guest-2", "guest-3"}); err != nil {
		t.Fatalf("ApproveLinkMicGuests failed: %v", err)
	}

	lkName, already, err := repo.TryOccupyMicSlot(ctx, roomLive.GetRoomId(), "guest-1", 0)
	if err != nil || already || lkName != "lk_room_atomic" {
		t.Fatalf("first occupy = (%q, %v, %v), want (lk_room_atomic, false, nil)", lkName, already, err)
	}
	lkName, already, err = repo.TryOccupyMicSlot(ctx, roomLive.GetRoomId(), "guest-1", 0)
	if err != nil || !already || lkName != "lk_room_atomic" {
		t.Fatalf("idempotent occupy = (%q, %v, %v), want (lk_room_atomic, true, nil)", lkName, already, err)
	}
	if _, _, err := repo.TryOccupyMicSlot(ctx, roomLive.GetRoomId(), "guest-2", 0); err != nil {
		t.Fatalf("second occupy failed: %v", err)
	}
	if _, _, err := repo.TryOccupyMicSlot(ctx, roomLive.GetRoomId(), "guest-3", 0); !commonv1.IsErrorReasonMicSlotFull(err) {
		t.Fatalf("third occupy error = %v, want MicSlotFull", err)
	}
	if _, _, err := repo.TryOccupyMicSlot(ctx, "missing", "guest-1", 0); !commonv1.IsErrorReasonRoomNotFound(err) {
		t.Fatalf("missing room error = %v, want RoomNotFound", err)
	}

	roomIdle := &livev1.LiveRoom{
		RoomId: "room_idle", AnchorUid: "anchor-1", Title: "idle", StreamKey: "sk_idle",
		Status: livev1.RoomStatus_ROOM_STATUS_IDLE, SrsApp: "live", SrsStream: "room_idle",
		MaxMicSlots: 1,
	}
	if err := repo.CreateRoom(ctx, roomIdle); err != nil {
		t.Fatalf("CreateRoom idle failed: %v", err)
	}
	if _, _, err := repo.TryOccupyMicSlot(ctx, roomIdle.GetRoomId(), "guest-1", 0); !commonv1.IsErrorReasonRoomNotLive(err) {
		t.Fatalf("idle occupy error = %v, want RoomNotLive", err)
	}

	// LINK_MIC release with stopEgressOnEmpty transitions room back to LIVE.
	roomLink := &livev1.LiveRoom{
		RoomId: "room_link", AnchorUid: "anchor-1", Title: "link", StreamKey: "sk_link",
		Status: livev1.RoomStatus_ROOM_STATUS_LINK_MIC, LinkmicEnabled: true, SrsApp: "live", SrsStream: "room_link",
		LivekitRoomName: "lk_room_link", EgressId: "EG_link", MaxMicSlots: 1,
	}
	if err := repo.CreateRoom(ctx, roomLink); err != nil {
		t.Fatalf("CreateRoom link failed: %v", err)
	}
	if err := repo.ApproveLinkMicGuests(ctx, roomLink.GetRoomId(), []string{"guest-link"}); err != nil {
		t.Fatalf("ApproveLinkMicGuests link failed: %v", err)
	}
	if _, _, err := repo.TryOccupyMicSlot(ctx, roomLink.GetRoomId(), "guest-link", 0); err != nil {
		t.Fatalf("occupy link room failed: %v", err)
	}
	// stopEgressOnEmpty=false keeps LINK_MIC/egress untouched.
	released, stopped, err := repo.ReleaseMicSlot(ctx, roomLink.GetRoomId(), "guest-link", false)
	if err != nil || stopped != "" || released.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC || released.GetEgressId() != "EG_link" {
		t.Fatalf("non-empty release = room=%+v stopped=%q err=%v", released, stopped, err)
	}
	if _, _, err := repo.TryOccupyMicSlot(ctx, roomLink.GetRoomId(), "guest-link", 0); err != nil {
		t.Fatalf("re-occupy link room failed: %v", err)
	}
	released, stopped, err = repo.ReleaseMicSlot(ctx, roomLink.GetRoomId(), "guest-link", true)
	if err != nil || stopped != "EG_link" || released.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE || released.GetEgressId() != "" {
		t.Fatalf("last release = room=%+v stopped=%q err=%v", released, stopped, err)
	}
	if len(released.GetActiveMicUids()) != 0 {
		t.Fatalf("active mics after release = %v, want empty", released.GetActiveMicUids())
	}

	// SyncEgressEnded handles stale egress IDs and matching IDs atomically.
	roomEgress := &livev1.LiveRoom{
		RoomId: "room_egress", AnchorUid: "anchor-1", Title: "egress", StreamKey: "sk_egress",
		Status: livev1.RoomStatus_ROOM_STATUS_LINK_MIC, SrsApp: "live", SrsStream: "room_egress",
		LivekitRoomName: "lk_room_egress", EgressId: "EG_current", MaxMicSlots: 2,
		ActiveMicUids: []string{"guest-egress"},
	}
	if err := repo.CreateRoom(ctx, roomEgress); err != nil {
		t.Fatalf("CreateRoom egress failed: %v", err)
	}
	accepted, err := repo.SyncEgressEnded(ctx, "lk_room_egress", "EG_stale")
	if err != nil || !accepted {
		t.Fatalf("stale egress ended = (%v, %v), want (true, nil)", accepted, err)
	}
	afterStale, _ := repo.GetRoom(ctx, roomEgress.GetRoomId())
	if afterStale.GetEgressId() != "EG_current" || afterStale.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC || len(afterStale.GetActiveMicUids()) != 1 {
		t.Fatalf("stale egress ended mutated room: %+v", afterStale)
	}
	accepted, err = repo.SyncEgressEnded(ctx, "lk_room_egress", "EG_current")
	if err != nil || !accepted {
		t.Fatalf("current egress ended = (%v, %v), want (true, nil)", accepted, err)
	}
	afterMatch, _ := repo.GetRoom(ctx, roomEgress.GetRoomId())
	if afterMatch.GetEgressId() != "" || afterMatch.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE || len(afterMatch.GetActiveMicUids()) != 0 {
		t.Fatalf("matching egress ended not applied: %+v", afterMatch)
	}
	accepted, err = repo.SyncEgressEnded(ctx, "lk_missing", "EG_any")
	if err != nil || accepted {
		t.Fatalf("unknown room egress ended = (%v, %v), want (false, nil)", accepted, err)
	}

	liveRooms, err := repo.ListLiveRooms(ctx)
	if err != nil {
		t.Fatalf("ListLiveRooms failed: %v", err)
	}
	if len(liveRooms) != 3 {
		t.Fatalf("ListLiveRooms returned %d rooms, want 3 (room_atomic, room_link, room_egress)", len(liveRooms))
	}
	for _, room := range liveRooms {
		status := room.GetStatus()
		if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
			t.Fatalf("ListLiveRooms returned non-live room: %+v", room)
		}
	}
}

func TestMemoryLiveRepo_SyncEgressEndedEmptyIDGuard(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryLiveRepo()
	room := &livev1.LiveRoom{
		RoomId: "room_empty_egress_guard", AnchorUid: "anchor-1", Title: "guard",
		StreamKey: "sk_guard", Status: livev1.RoomStatus_ROOM_STATUS_LINK_MIC,
		SrsApp: "live", SrsStream: "room_empty_egress_guard",
		LivekitRoomName: "lk_room_empty_egress_guard", EgressId: "EG_active",
		MaxMicSlots: 2, ActiveMicUids: []string{"guest-1"},
	}
	if err := repo.CreateRoom(ctx, room); err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	accepted, err := repo.SyncEgressEnded(ctx, room.GetLivekitRoomName(), "")
	if err != nil || accepted {
		t.Fatalf("empty egressID sync = (%v, %v), want (false, nil)", accepted, err)
	}
	stored, err := repo.GetRoom(ctx, room.GetRoomId())
	if err != nil {
		t.Fatalf("GetRoom failed: %v", err)
	}
	if stored.GetEgressId() != "EG_active" ||
		stored.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC ||
		len(stored.GetActiveMicUids()) != 1 {
		t.Fatalf("empty egressID must not clear active egress/mics: %+v", stored)
	}
}

func TestNewSRSStreamControllerWithURLAndEnv(t *testing.T) {
	t.Setenv("SRS_API_URL", "http://srs.example.com:1985")
	if got := NewSRSStreamController().Client.BaseURL; got != "http://srs.example.com:1985" {
		t.Fatalf("SRS_API_URL controller base = %q", got)
	}
	t.Setenv("SRS_API_URL", "")
	if got := NewSRSStreamController().Client.BaseURL; got != "http://localhost:1985" {
		t.Fatalf("default controller base = %q, want http://localhost:1985", got)
	}
	if got := NewSRSStreamControllerWithURL(" http://custom-srs:1985 ").Client.BaseURL; got != "http://custom-srs:1985" {
		t.Fatalf("WithURL base = %q", got)
	}
	if got := NewSRSStreamControllerWithURL("").Client.BaseURL; got != "http://localhost:1985" {
		t.Fatalf("WithURL empty base = %q, want default", got)
	}
}
