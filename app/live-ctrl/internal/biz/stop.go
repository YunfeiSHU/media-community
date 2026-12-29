package biz

import (
	"context"
	"strings"
	"time"

	common "github.com/media-project/media-project/api/common/v1"
	live "github.com/media-project/media-project/api/live/v1"
)

// StopTarget captures the exact media resources owned by the requested publication.
// An empty client with a nonzero Until means another caller has already claimed it.
type StopTarget struct {
	ClientID, EgressID string
	Until              int64
}

func NewPublishID(client string) string {
	if strings.TrimSpace(client) == "" {
		return ""
	}
	return randHex(16)
}

// PlanStop must run under the room lock. Never retry a stop against a different publication.
func PlanStop(r *live.LiveRoom, client string, req *live.StopPublishRequest, now int64) (StopTarget, error) {
	if r.GetRoomId() != req.RoomId {
		return StopTarget{}, common.ErrorErrorReasonRoomNotFound("room not found")
	}
	if r.AnchorUid != req.OperatorUid {
		return StopTarget{}, common.ErrorErrorReasonForbidden("anchor required")
	}
	if client == "" || r.PublishId != req.PublishId || (r.Status != live.RoomStatus_ROOM_STATUS_LIVE && r.Status != live.RoomStatus_ROOM_STATUS_LINK_MIC) {
		return StopTarget{}, nil
	}
	if r.StopPendingUntil > now {
		return StopTarget{Until: r.StopPendingUntil}, nil
	}
	return StopTarget{ClientID: client, EgressID: r.EgressId, Until: now + 15}, nil
}

func (uc *LiveUsecase) StopPublish(ctx context.Context, req *live.StopPublishRequest) (*live.StopPublishResponse, error) {
	if req.GetRoomId() == "" || req.GetOperatorUid() == "" || req.GetPublishId() == "" {
		return nil, common.ErrorErrorReasonInvalidArgument("room, operator and publication required")
	}
	if uc.streamCtrl == nil {
		return nil, common.ErrorErrorReasonUnspecified("stream controller unavailable")
	}
	target, err := uc.repo.ClaimStop(ctx, req, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	if target.ClientID != "" {
		// A transport timeout is ambiguous. Leave the short lease in place, then
		// allow the operator to retry if no webhook or reconciliation has arrived.
		if target.EgressID != "" {
			if uc.rtc == nil || uc.rtc.StopEgress(ctx, target.EgressID) != nil {
				return nil, common.ErrorErrorReasonOverloaded("egress stop unconfirmed")
			}
		}
		if err := uc.streamCtrl.KickSRSClient(ctx, target.ClientID); err != nil {
			return nil, common.ErrorErrorReasonOverloaded("publisher stop unconfirmed")
		}
	}
	return &live.StopPublishResponse{Stale: target.Until == 0, PendingUntil: target.Until}, nil
}
