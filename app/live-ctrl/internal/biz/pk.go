package biz

import (
	"context"
	"strings"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
)

const (
	defaultPkDurationSec int32 = 300
	minPkDurationSec     int32 = 30
	maxPkDurationSec     int32 = 3600
)

func pkSessionEventPayload(s *livev1.PkSession) map[string]any {
	if s == nil {
		return map[string]any{}
	}
	return map[string]any{
		"pk_id":            s.GetPkId(),
		"home_room_id":     s.GetHomeRoomId(),
		"away_room_id":     s.GetAwayRoomId(),
		"home_anchor_uid":  s.GetHomeAnchorUid(),
		"away_anchor_uid":  s.GetAwayAnchorUid(),
		"status":           s.GetStatus().String(),
		"duration_sec":     s.GetDurationSec(),
		"started_at_unix":  s.GetStartedAtUnix(),
		"ends_at_unix":     s.GetEndsAtUnix(),
		"home_score_cents": s.GetHomeScoreCents(),
		"away_score_cents": s.GetAwayScoreCents(),
	}
}

func (uc *LiveUsecase) notifyPkRooms(ctx context.Context, eventType string, session *livev1.PkSession) {
	if session == nil {
		return
	}
	payload := pkSessionEventPayload(session)
	uc.notifyRoomEvent(ctx, session.GetHomeRoomId(), eventType, payload)
	if session.GetAwayRoomId() != "" && session.GetAwayRoomId() != session.GetHomeRoomId() {
		uc.notifyRoomEvent(ctx, session.GetAwayRoomId(), eventType, payload)
	}
}

// StartPkBattle creates an INVITED PK battle between two live rooms.
func (uc *LiveUsecase) StartPkBattle(ctx context.Context, req *livev1.StartPkBattleRequest) (*livev1.StartPkBattleResponse, error) {
	if req == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("request is required")
	}
	homeRoomID := strings.TrimSpace(req.GetHomeRoomId())
	awayRoomID := strings.TrimSpace(req.GetAwayRoomId())
	operatorUID := strings.TrimSpace(req.GetOperatorUid())
	if homeRoomID == "" || awayRoomID == "" || operatorUID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("home_room_id, away_room_id and operator_uid are required")
	}
	if homeRoomID == awayRoomID {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("home_room_id and away_room_id must be distinct")
	}
	homeRoom, err := uc.repo.GetRoom(ctx, homeRoomID)
	if err != nil {
		return nil, err
	}
	if homeRoom.GetAnchorUid() != operatorUID {
		return nil, commonv1.ErrorErrorReasonForbidden("only home room anchor can start PK battle")
	}
	if homeRoom.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE && homeRoom.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return nil, commonv1.ErrorErrorReasonRoomNotLive("home room is not live")
	}
	awayRoom, err := uc.repo.GetRoom(ctx, awayRoomID)
	if err != nil {
		return nil, err
	}
	if awayRoom.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE && awayRoom.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		return nil, commonv1.ErrorErrorReasonRoomNotLive("away room is not live")
	}

	durationSec := req.GetDurationSec()
	if durationSec <= 0 {
		durationSec = defaultPkDurationSec
	}
	if durationSec < minPkDurationSec {
		durationSec = minPkDurationSec
	}
	if durationSec > maxPkDurationSec {
		durationSec = maxPkDurationSec
	}

	session := &livev1.PkSession{
		PkId:          "pk_" + randHex(8),
		HomeRoomId:    homeRoomID,
		AwayRoomId:    awayRoomID,
		HomeAnchorUid: homeRoom.GetAnchorUid(),
		AwayAnchorUid: awayRoom.GetAnchorUid(),
		Status:        livev1.PkSessionStatus_PK_SESSION_STATUS_INVITED,
		DurationSec:   durationSec,
	}
	created, err := uc.repo.CreatePkSession(ctx, session, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	uc.notifyPkRooms(ctx, "pk_invited", created)
	return &livev1.StartPkBattleResponse{Session: created}, nil
}

// AcceptPkBattle accepts an INVITED PK battle as the away anchor and starts the countdown.
func (uc *LiveUsecase) AcceptPkBattle(ctx context.Context, req *livev1.AcceptPkBattleRequest) (*livev1.AcceptPkBattleResponse, error) {
	if req == nil || strings.TrimSpace(req.GetPkId()) == "" || strings.TrimSpace(req.GetOperatorUid()) == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("pk_id and operator_uid are required")
	}
	pkID := strings.TrimSpace(req.GetPkId())
	operatorUID := strings.TrimSpace(req.GetOperatorUid())

	existing, err := uc.repo.GetPkSession(ctx, pkID)
	if err != nil {
		return nil, err
	}
	if existing.GetAwayAnchorUid() != operatorUID {
		return nil, commonv1.ErrorErrorReasonForbidden("only away room anchor can accept PK battle")
	}
	for _, rid := range []string{existing.GetHomeRoomId(), existing.GetAwayRoomId()} {
		room, roomErr := uc.repo.GetRoom(ctx, rid)
		if roomErr != nil {
			return nil, roomErr
		}
		if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LIVE && room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
			return nil, commonv1.ErrorErrorReasonRoomNotLive("room %s is not live", rid)
		}
	}
	session, err := uc.repo.AcceptPkSession(ctx, pkID, operatorUID, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	uc.notifyPkRooms(ctx, "pk_started", session)
	return &livev1.AcceptPkBattleResponse{Session: session}, nil
}

// EndPkBattle settles an ACTIVE PK battle or cancels an INVITED PK battle.
func (uc *LiveUsecase) EndPkBattle(ctx context.Context, req *livev1.EndPkBattleRequest) (*livev1.EndPkBattleResponse, error) {
	if req == nil || strings.TrimSpace(req.GetPkId()) == "" || strings.TrimSpace(req.GetOperatorUid()) == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("pk_id and operator_uid are required")
	}
	session, err := uc.repo.EndPkSession(ctx, strings.TrimSpace(req.GetPkId()), strings.TrimSpace(req.GetOperatorUid()))
	if err != nil {
		return nil, err
	}
	eventType := "pk_settled"
	if session.GetStatus() == livev1.PkSessionStatus_PK_SESSION_STATUS_CANCELLED {
		eventType = "pk_cancelled"
	}
	uc.notifyPkRooms(ctx, eventType, session)
	return &livev1.EndPkBattleResponse{Session: session}, nil
}

// GetActivePkSession returns the current INVITED or ACTIVE PK session for a room,
// auto-settling any expired ACTIVE session.
func (uc *LiveUsecase) GetActivePkSession(ctx context.Context, req *livev1.GetActivePkSessionRequest) (*livev1.GetActivePkSessionResponse, error) {
	if req == nil || strings.TrimSpace(req.GetRoomId()) == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
	}
	session, autoSettled, err := uc.repo.GetActivePkSession(ctx, strings.TrimSpace(req.GetRoomId()), time.Now().Unix())
	if err != nil {
		return nil, err
	}
	if autoSettled {
		uc.notifyPkRooms(ctx, "pk_settled", session)
		return &livev1.GetActivePkSessionResponse{}, nil
	}
	return &livev1.GetActivePkSessionResponse{Session: session}, nil
}

// AddPkScore credits gift cents to the matching camp of an ACTIVE PK battle and
// broadcasts a real-time pk_score_update event to both participating rooms.
func (uc *LiveUsecase) AddPkScore(ctx context.Context, req *livev1.AddPkScoreRequest) (*livev1.AddPkScoreResponse, error) {
	if req == nil || strings.TrimSpace(req.GetRoomId()) == "" || req.GetDeltaCents() <= 0 {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id and positive delta_cents are required")
	}
	session, updated, autoSettled, err := uc.repo.AddPkScore(ctx, strings.TrimSpace(req.GetRoomId()), req.GetDeltaCents(), time.Now().Unix())
	if err != nil {
		return nil, err
	}
	if autoSettled {
		uc.notifyPkRooms(ctx, "pk_settled", session)
		return &livev1.AddPkScoreResponse{Session: session, Updated: false}, nil
	}
	if updated {
		uc.notifyPkRooms(ctx, "pk_score_update", session)
	}
	return &livev1.AddPkScoreResponse{
		Session: session,
		Updated: updated,
	}, nil
}
