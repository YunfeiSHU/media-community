package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/app/bff-web/internal/server"
	"github.com/media-project/media-project/app/bff-web/internal/service"
	"github.com/media-project/media-project/pkg/middleware"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
)

type mockLive struct {
	livev1.LiveServiceClient
}

func (m *mockLive) GetRoom(_ context.Context, req *livev1.GetRoomRequest, _ ...grpc.CallOption) (*livev1.GetRoomResponse, error) {
	return &livev1.GetRoomResponse{
		Room: &livev1.LiveRoom{
			RoomId:    req.GetRoomId(),
			Title:     "HTTP Integration Room",
			SrsApp:    "live",
			SrsStream: req.GetRoomId(),
			Status:    livev1.RoomStatus_ROOM_STATUS_LIVE,
		},
	}, nil
}

func TestBffHTTPServer_EnterRoomRouteAndJWT(t *testing.T) {
	const secret = "http-test-secret"
	uc := biz.NewBffUsecase(biz.DownstreamClients{Live: &mockLive{}})
	svc := service.NewBffService(uc)
	srv := server.NewHTTPServer(":0", secret, false, svc)

	// Unauthenticated request must return 401
	reqUnauth := httptest.NewRequest(http.MethodGet, "/api/v1/live/rooms/r100/enter", nil)
	recUnauth := httptest.NewRecorder()
	srv.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without JWT, got %d body=%s", recUnauth.Code, recUnauth.Body.String())
	}

	// Authenticated request succeeds with fallback SRS stream lines
	tok, err := middleware.SignJWT(middleware.UserClaims{
		UserID:  "u-http-1",
		Role:    "viewer",
		ExpUnix: time.Now().Add(time.Hour).Unix(),
	}, secret)
	if err != nil {
		t.Fatalf("SignJWT failed: %v", err)
	}
	reqAuth := httptest.NewRequest(http.MethodGet, "/api/v1/live/rooms/r100/enter", nil)
	reqAuth.Header.Set("Authorization", "Bearer "+tok)
	recAuth := httptest.NewRecorder()
	srv.ServeHTTP(recAuth, reqAuth)
	if recAuth.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d body=%s", recAuth.Code, recAuth.Body.String())
	}

	var parsed bffwebv1.EnterLiveRoomResponse
	if err := protojson.Unmarshal(recAuth.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("protojson unmarshal failed: %v body=%s", err, recAuth.Body.String())
	}
	if parsed.GetRoom() == nil || parsed.GetRoom().GetRoomId() != "r100" {
		t.Fatalf("unexpected room payload: %+v", parsed.GetRoom())
	}
}
