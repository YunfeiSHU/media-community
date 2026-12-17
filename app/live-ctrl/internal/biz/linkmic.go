package biz

import (
	"context"
	"strings"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/pkg/media/livekit"
)

const (
	defaultMicSlots     = 8
	maxAllowedMicSlots  = 9
	defaultEgressLayout = "grid"
	livekitRoomPrefix   = "lk_"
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
	}
	token, err := uc.rtc.IssueToken(lkRoomName, room.GetAnchorUid(), true)
	if err != nil {
		return nil, err
	}
	room.LivekitRoomName = lkRoomName
	room.EgressId = egressID
	room.Status = livev1.RoomStatus_ROOM_STATUS_LINK_MIC
	if err := uc.repo.SaveRoom(ctx, room); err != nil {
		return nil, err
	}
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
	room, err := uc.repo.GetRoom(ctx, req.GetRoomId())
	if err != nil {
		return nil, err
	}
	status := room.GetStatus()
	if status != livev1.RoomStatus_ROOM_STATUS_LIVE && status != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return nil, commonv1.ErrorErrorReasonRoomNotLive("room is not live")
	}
	changed := false
	lkRoomName := room.GetLivekitRoomName()
	if lkRoomName == "" {
		lkRoomName = livekitRoomPrefix + room.GetRoomId()
		room.LivekitRoomName = lkRoomName
		changed = true
	}
	uid := req.GetUserUid()
	active := room.GetActiveMicUids()
	alreadyActive := false
	for _, existing := range active {
		if existing == uid {
			alreadyActive = true
			break
		}
	}
	if !alreadyActive {
		maxSlots := int(room.GetMaxMicSlots())
		if maxSlots <= 0 {
			maxSlots = defaultMicSlots
		}
		if maxSlots > maxAllowedMicSlots {
			maxSlots = maxAllowedMicSlots
		}
		if len(active) >= maxSlots {
			return nil, commonv1.ErrorErrorReasonMicSlotFull("mic slots are full")
		}
		active = append(active, uid)
		room.ActiveMicUids = active
		changed = true
	}
	token, err := uc.rtc.IssueToken(lkRoomName, uid, true)
	if err != nil {
		return nil, err
	}
	if changed {
		if err := uc.repo.SaveRoom(ctx, room); err != nil {
			return nil, err
		}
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
	active := removeUID(room.GetActiveMicUids(), target)
	room.ActiveMicUids = active
	if len(active) == 0 && room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		if room.GetEgressId() != "" {
			if err := uc.rtc.StopEgress(ctx, room.GetEgressId()); err != nil {
				return nil, err
			}
		}
		room.EgressId = ""
		room.Status = livev1.RoomStatus_ROOM_STATUS_LIVE
	}
	if err := uc.repo.SaveRoom(ctx, room); err != nil {
		return nil, err
	}
	return &livev1.LeaveLinkMicResponse{
		Status:        room.GetStatus(),
		ActiveMicUids: room.GetActiveMicUids(),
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
		room.ActiveMicUids = removeUID(room.GetActiveMicUids(), req.GetParticipantIdentity())
		if err := uc.repo.SaveRoom(ctx, room); err != nil {
			return nil, err
		}
		return &livev1.OnLiveKitWebhookResponse{Accepted: true}, nil
	case "egress_ended":
		if req.GetEgressId() != "" && room.GetEgressId() != "" && req.GetEgressId() != room.GetEgressId() {
			return &livev1.OnLiveKitWebhookResponse{Accepted: true}, nil
		}
		room.EgressId = ""
		if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
			room.Status = livev1.RoomStatus_ROOM_STATUS_LIVE
			room.ActiveMicUids = nil
		}
		if err := uc.repo.SaveRoom(ctx, room); err != nil {
			return nil, err
		}
		return &livev1.OnLiveKitWebhookResponse{Accepted: true}, nil
	default:
		return &livev1.OnLiveKitWebhookResponse{Accepted: false}, nil
	}
}

func removeUID(uids []string, target string) []string {
	if target == "" {
		return uids
	}
	out := make([]string, 0, len(uids))
	for _, uid := range uids {
		if uid != target {
			out = append(out, uid)
		}
	}
	return out
}
