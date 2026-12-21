package service

import (
	"context"

	interactv1 "github.com/media-project/media-project/api/interact/v1"
	"github.com/media-project/media-project/app/interact/internal/biz"
)

// InteractService is the thin gRPC adapter for the interact domain usecase.
type InteractService struct {
	interactv1.UnimplementedInteractServiceServer
	uc *biz.InteractUsecase
}

// NewInteractService constructs InteractService.
func NewInteractService(uc *biz.InteractUsecase) *InteractService {
	return &InteractService{uc: uc}
}

// IssueWsToken issues a room-scoped Centrifugo WSS connection token.
func (s *InteractService) IssueWsToken(ctx context.Context, req *interactv1.IssueWsTokenRequest) (*interactv1.IssueWsTokenResponse, error) {
	return s.uc.IssueWsToken(ctx, req)
}

// SendDanmaku publishes a rate-limited danmaku message.
func (s *InteractService) SendDanmaku(ctx context.Context, req *interactv1.SendDanmakuRequest) (*interactv1.SendDanmakuResponse, error) {
	return s.uc.SendDanmaku(ctx, req)
}

// SendLike records a like into the time-window aggregator.
func (s *InteractService) SendLike(ctx context.Context, req *interactv1.SendLikeRequest) (*interactv1.SendLikeResponse, error) {
	return s.uc.SendLike(ctx, req)
}

// SendGift performs the atomic idempotent gift deduction and broadcast pipeline.
func (s *InteractService) SendGift(ctx context.Context, req *interactv1.SendGiftRequest) (*interactv1.SendGiftResponse, error) {
	return s.uc.SendGift(ctx, req)
}

// BroadcastSystemEvent publishes a system signaling event to the room_sys channel.
func (s *InteractService) BroadcastSystemEvent(ctx context.Context, req *interactv1.BroadcastSystemEventRequest) (*interactv1.BroadcastSystemEventResponse, error) {
	return s.uc.BroadcastSystemEvent(ctx, req)
}

// GetWalletBalance returns the caller's real wallet balance.
func (s *InteractService) GetWalletBalance(ctx context.Context, req *interactv1.GetWalletBalanceRequest) (*interactv1.GetWalletBalanceResponse, error) {
	return s.uc.GetWalletBalance(ctx, req)
}

// RechargeWallet credits the caller's wallet idempotently.
func (s *InteractService) RechargeWallet(ctx context.Context, req *interactv1.RechargeWalletRequest) (*interactv1.RechargeWalletResponse, error) {
	return s.uc.RechargeWallet(ctx, req)
}

// GetRoomContributions returns the room gift contribution ranking.
func (s *InteractService) GetRoomContributions(ctx context.Context, req *interactv1.GetRoomContributionsRequest) (*interactv1.GetRoomContributionsResponse, error) {
	return s.uc.GetRoomContributions(ctx, req)
}
