package biz

import (
	"context"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/pkg/media/livekit"
)

const (
	defaultMicSlots     = 8
	maxAllowedMicSlots  = 9
	defaultEgressLayout = "grid"
	livekitRoomPrefix   = "lk_"
	forceCutoffTimeout  = 3 * time.Second
)

// StartLinkMic creates a LiveKit room, starts RTMP egress to SRS and issues the anchor token.
func (uc *LiveUsecase) StartLinkMic(ctx context.Context, req *livev1.StartLinkMicRequest) (*livev1.StartLinkMicResponse, error) {
	if req.GetRoomId() == "" || req.GetOperatorUid() == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id and operator_uid are required")
	}
	room, err := uc.repo.GetRoom(ctx, req.GetRoomId())
	if err != nil {
		return nil, err
	}
	if room.GetAnchorUid() != req.GetOperatorUid() {
		return nil, commonv1.ErrorErrorReasonForbidden("only anchor can start link mic")
	}
	status := room.GetStatus()
	if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return nil, commonv1.ErrorErrorReasonRoomNotLive("room is not live")
	}
	lkRoomName := room.GetLivekitRoomName()
	if lkRoomName == "" {
		lkRoomName = livekitRoomPrefix + room.GetRoomId()
	}
	if uc.rtc == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("rtc controller unavailable")
	}
	token, err := uc.rtc.IssueToken(lkRoomName, room.GetAnchorUid(), true)
	if err != nil {
		return nil, err
	}
	started := false
	egressID := room.GetEgressId()
	if status == livev1.RoomStatus_ROOM_STATUS_LIVE || egressID == "" {
		if err := uc.rtc.CreateRoom(ctx, lkRoomName); err != nil {
			return nil, err
		}
		layout := req.GetLayout()
		if layout == "" {
			layout = defaultEgressLayout
		}
		egressID, err = uc.rtc.StartRoomCompositeEgress(ctx, livekit.EgressRequest{
			RoomName:  lkRoomName,
			Layout:    layout,
			OutputURL: uc.buildPushURL(room),
		})
		if err != nil {
			return nil, err
		}
		started = true
	}
	saved, err := uc.repo.SetRoomLinkMic(ctx, room.GetRoomId(), lkRoomName, egressID)
	if started && (err != nil || saved.GetEgressId() != egressID) {
		// A concurrent start already won or persistence failed. Retire only our job.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if stopErr := uc.rtc.StopEgress(cleanup, egressID); stopErr != nil {
			log.Printf("live egress compensation failed room=%s err=%v", room.RoomId, stopErr)
		}
	}
	if err != nil {
		return nil, err
	}
	egressID = saved.GetEgressId()
	return &livev1.StartLinkMicResponse{
		LivekitRoomName: lkRoomName,
		EgressId:        egressID,
		AnchorRtcToken:  token,
	}, nil
}

// JoinLinkMic occupies a mic slot idempotently and issues an RTC token for the guest.
func (uc *LiveUsecase) JoinLinkMic(ctx context.Context, req *livev1.JoinLinkMicRequest) (*livev1.JoinLinkMicResponse, error) {
	if req.GetRoomId() == "" || req.GetUserUid() == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id and user_uid are required")
	}
	uid := req.GetUserUid()
	lkRoomName, alreadyActive, err := uc.repo.TryOccupyMicSlot(ctx, req.GetRoomId(), uid, 0)
	if err != nil {
		return nil, err
	}
	if uc.rtc == nil {
		if !alreadyActive {
			_, _, _ = uc.repo.ReleaseMicSlot(ctx, req.GetRoomId(), uid, false)
		}
		return nil, commonv1.ErrorErrorReasonUnspecified("rtc controller is not configured")
	}
	token, err := uc.rtc.IssueToken(lkRoomName, uid, true)
	if err != nil {
		if !alreadyActive {
			_, _, _ = uc.repo.ReleaseMicSlot(ctx, req.GetRoomId(), uid, false)
		}
		return nil, err
	}
	return &livev1.JoinLinkMicResponse{
		LivekitRoomName: lkRoomName,
		RtcToken:        token,
	}, nil
}

// LeaveLinkMic mutes or removes a participant and stops egress when the last guest leaves.
func (uc *LiveUsecase) LeaveLinkMic(ctx context.Context, req *livev1.LeaveLinkMicRequest) (*livev1.LeaveLinkMicResponse, error) {
	if req.GetRoomId() == "" || req.GetOperatorUid() == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id and operator_uid are required")
	}
	room, err := uc.repo.GetRoom(ctx, req.GetRoomId())
	if err != nil {
		return nil, err
	}
	status := room.GetStatus()
	if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return nil, commonv1.ErrorErrorReasonRoomNotLive("room is not live")
	}
	target := req.GetTargetUid()
	if target == "" {
		target = req.GetOperatorUid()
	}
	if req.GetOperatorUid() != room.GetAnchorUid() && req.GetOperatorUid() != target {
		return nil, commonv1.ErrorErrorReasonForbidden("only anchor or self can leave link mic")
	}
	lkRoomName := room.GetLivekitRoomName()
	if lkRoomName == "" {
		lkRoomName = livekitRoomPrefix + room.GetRoomId()
	}
	if req.GetMuteOnly() {
		if err := uc.rtc.MuteParticipant(ctx, lkRoomName, target, true); err != nil {
			return nil, err
		}
		return &livev1.LeaveLinkMicResponse{
			Status:        room.GetStatus(),
			ActiveMicUids: room.GetActiveMicUids(),
		}, nil
	}
	if err := uc.rtc.RemoveParticipant(ctx, lkRoomName, target); err != nil {
		return nil, err
	}
	updated, _, err := uc.repo.ReleaseMicSlot(ctx, req.GetRoomId(), target, false)
	if err != nil {
		return nil, err
	}
	if len(updated.GetActiveMicUids()) == 0 &&
		updated.GetStatus() == livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		egressID := updated.GetEgressId()
		if egressID != "" {
			if err := uc.rtc.StopEgress(ctx, egressID); err != nil {
				return nil, err
			}
		}
		completed, err := uc.repo.CompleteLinkMicStopIfEmpty(ctx, req.GetRoomId(), egressID)
		if err != nil {
			return nil, err
		}
		if completed {
			updated.Status = livev1.RoomStatus_ROOM_STATUS_LIVE
			updated.EgressId = ""
		} else if latest, getErr := uc.repo.GetRoom(ctx, req.GetRoomId()); getErr == nil {
			updated = latest
		}
	}
	return &livev1.LeaveLinkMicResponse{
		Status:        updated.GetStatus(),
		ActiveMicUids: updated.GetActiveMicUids(),
	}, nil
}

// OnLiveKitWebhook synchronizes mic slots and egress state from LiveKit events.
func (uc *LiveUsecase) OnLiveKitWebhook(ctx context.Context, req *livev1.OnLiveKitWebhookRequest) (*livev1.OnLiveKitWebhookResponse, error) {
	if req.GetRoomName() == "" {
		return &livev1.OnLiveKitWebhookResponse{Accepted: false}, nil
	}
	room, err := uc.repo.GetRoomByLiveKitName(ctx, req.GetRoomName())
	if err != nil {
		return &livev1.OnLiveKitWebhookResponse{Accepted: false}, nil
	}
	switch strings.ToLower(strings.TrimSpace(req.GetEvent())) {
	case "participant_left":
		if req.GetParticipantIdentity() == "" {
			return &livev1.OnLiveKitWebhookResponse{Accepted: false}, nil
		}
		updated, _, err := uc.repo.ReleaseMicSlot(ctx, room.GetRoomId(), req.GetParticipantIdentity(), false)
		if err != nil {
			return nil, err
		}
		if len(updated.GetActiveMicUids()) == 0 &&
			updated.GetStatus() == livev1.RoomStatus_ROOM_STATUS_LINK_MIC &&
			updated.GetEgressId() != "" && uc.rtc != nil {
			egressID := updated.GetEgressId()
			if err := uc.rtc.StopEgress(ctx, egressID); err != nil {
				return nil, err
			}
			if _, err := uc.repo.CompleteLinkMicStopIfEmpty(ctx, room.GetRoomId(), egressID); err != nil {
				return nil, err
			}
		}
		return &livev1.OnLiveKitWebhookResponse{Accepted: true}, nil
	case "egress_ended":
		accepted, err := uc.repo.SyncEgressEnded(ctx, req.GetRoomName(), req.GetEgressId())
		if err != nil {
			return nil, err
		}
		return &livev1.OnLiveKitWebhookResponse{Accepted: accepted}, nil
	default:
		return &livev1.OnLiveKitWebhookResponse{Accepted: false}, nil
	}
}

// ForceCutoff forcefully disconnects a high-risk live room: it bans and
// persists the room, concurrently kicks the active SRS publisher, stops
// LiveKit egress, removes link-mic guests and notifies room_sys. The whole
// operation is guarded by a hard <= 3s deadline.
func (uc *LiveUsecase) ForceCutoff(ctx context.Context, req *livev1.ForceCutoffRequest) (*livev1.ForceCutoffResponse, error) {
	start := time.Now()
	if req == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("request is required")
	}
	roomID := strings.TrimSpace(req.GetRoomId())
	if roomID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > forceCutoffTimeout {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, forceCutoffTimeout)
		defer cancel()
	}

	room, err := uc.repo.GetRoom(ctx, roomID)
	if err != nil {
		return nil, err
	}
	originalStatus := room.GetStatus()
	room, err = uc.repo.BanRoom(ctx, roomID)
	if err != nil {
		return nil, err
	}

	// Ban first so no new publisher can replace the client we kick.
	clientID, lookupErr := uc.repo.GetActiveClientID(ctx, roomID)
	var failed atomic.Bool
	if lookupErr != nil || (originalStatus != livev1.RoomStatus_ROOM_STATUS_IDLE && (strings.TrimSpace(clientID) == "" || uc.streamCtrl == nil)) {
		failed.Store(true)
	}
	var derivedClients []string
	if uc.abr != nil {
		derivedClients = uc.abr.PopDerivedClients(roomID)
	}

	type cutoffOp func(context.Context) error
	ops := make([]cutoffOp, 0, 3+len(room.GetActiveMicUids())+len(derivedClients))
	if uc.abr != nil {
		abr := uc.abr
		ops = append(ops, func(c context.Context) error {
			return abr.StopRoomABR(c, roomID)
		})
	}
	if uc.streamCtrl != nil {
		seen := make(map[string]bool, 1+len(derivedClients))
		clientID = strings.TrimSpace(clientID)
		if clientID != "" {
			seen[clientID] = true
			client := clientID
			ops = append(ops, func(c context.Context) error {
				return uc.streamCtrl.KickSRSClient(c, client)
			})
		}
		for _, derivedID := range derivedClients {
			derivedID = strings.TrimSpace(derivedID)
			if derivedID == "" || seen[derivedID] {
				continue
			}
			seen[derivedID] = true
			client := derivedID
			ops = append(ops, func(c context.Context) error {
				return uc.streamCtrl.KickSRSClient(c, client)
			})
		}
	}

	linkMicActive := originalStatus == livev1.RoomStatus_ROOM_STATUS_LINK_MIC ||
		len(room.GetActiveMicUids()) > 0 || room.GetEgressId() != ""
	if linkMicActive && uc.rtc == nil {
		failed.Store(true)
	}
	if linkMicActive && uc.rtc != nil {
		lkRoomName := room.GetLivekitRoomName()
		if lkRoomName == "" {
			lkRoomName = livekitRoomPrefix + roomID
		}
		if egressID := strings.TrimSpace(room.GetEgressId()); egressID != "" {
			egress := egressID
			ops = append(ops, func(c context.Context) error {
				return uc.rtc.StopEgress(c, egress)
			})
		}
		for _, uid := range room.GetActiveMicUids() {
			identity := strings.TrimSpace(uid)
			if identity == "" {
				continue
			}
			ops = append(ops, func(c context.Context) error {
				return uc.rtc.RemoveParticipant(c, lkRoomName, identity)
			})
		}
	}

	if uc.notifier != nil {
		reason := req.GetReason()
		ops = append(ops, func(c context.Context) error {
			if err := uc.notifier.NotifyRoomBanned(c, roomID, reason); err != nil {
				log.Printf("ban notification failed for %s: %v", roomID, err)
			}
			return nil
		})
	}

	if len(ops) > 0 {
		var wg sync.WaitGroup
		wg.Add(len(ops))
		for _, op := range ops {
			run := op
			go func() {
				defer wg.Done()
				if err := run(ctx); err != nil {
					failed.Store(true)
					log.Printf("cutoff failed for %s: %v", roomID, err)
				}
			}()
		}
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-ctx.Done():
		}
	}

	return &livev1.ForceCutoffResponse{
		Disconnected: !failed.Load() && ctx.Err() == nil,
		ElapsedMs:    time.Since(start).Milliseconds(),
	}, nil
}
