// Package mediavod exports an in-memory loopback assembly for integration tests.
package mediavod

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"time"

	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
	"github.com/media-project/media-project/app/media-vod/internal/data"
	"github.com/media-project/media-project/app/media-vod/internal/service"
	"google.golang.org/grpc"
)

// LoopbackServer bundles media-vod's in-memory gRPC loopback server.
type LoopbackServer struct {
	GRPCAddr string

	server *grpc.Server
	lis    net.Listener
}

type loopbackSigner struct{}

func (loopbackSigner) PresignUpload(_ context.Context, ownerUID, videoID, filename string, _ int64) (biz.UploadPresign, error) {
	rawKey := fmt.Sprintf("raw/%s/%s%s", ownerUID, videoID, filepath.Ext(filename))
	return biz.UploadPresign{
		UploadURL:     "http://127.0.0.1/upload/" + videoID,
		RawObjectKey:  rawKey,
		ExpiresAtUnix: time.Now().Add(15 * time.Minute).Unix(),
	}, nil
}

// StartLoopback starts an in-memory media-vod gRPC server for integration tests.
func StartLoopback() (*LoopbackServer, error) {
	repo := data.NewMemoryVodRepo()
	workflow := data.NewLocalTemporalClient()
	workflow.AttachRepo(repo)
	usecase := biz.NewVodUsecase(repo, loopbackSigner{}, workflow)
	svc := service.NewVodService(usecase)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	srv := grpc.NewServer()
	vodv1.RegisterVodServiceServer(srv, svc)
	go func() {
		_ = srv.Serve(lis)
	}()
	return &LoopbackServer{
		GRPCAddr: lis.Addr().String(),
		server:   srv,
		lis:      lis,
	}, nil
}

// Stop gracefully stops the loopback server.
func (s *LoopbackServer) Stop() {
	if s == nil {
		return
	}
	if s.server != nil {
		s.server.Stop()
	}
	if s.lis != nil {
		_ = s.lis.Close()
	}
}
