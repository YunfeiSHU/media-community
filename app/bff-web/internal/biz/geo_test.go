package biz_test

import (
	"context"
	"sync"
	"testing"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/pkg/middleware"
	"google.golang.org/grpc"
)

type captureGeoGslbClient struct {
	gslbv1.GslbServiceClient
	mu         sync.Mutex
	lastRegion string
	lastISP    string
}

func (c *captureGeoGslbClient) DispatchStream(_ context.Context, in *gslbv1.DispatchStreamRequest, _ ...grpc.CallOption) (*gslbv1.DispatchStreamResponse, error) {
	c.mu.Lock()
	c.lastRegion = in.GetRegion()
	c.lastISP = in.GetIsp()
	c.mu.Unlock()
	return &gslbv1.DispatchStreamResponse{
		Lines: []*gslbv1.SignedStreamLine{{Provider: "aliyun", Priority: 1, Url: "https://cdn.test/a.m3u8"}},
	}, nil
}

type readyVodClient struct {
	vodv1.VodServiceClient
}

func (readyVodClient) GetVideo(_ context.Context, in *vodv1.GetVideoRequest, _ ...grpc.CallOption) (*vodv1.GetVideoResponse, error) {
	return &vodv1.GetVideoResponse{
		Video: &vodv1.VideoAsset{
			VideoId:          in.GetVideoId(),
			Status:           vodv1.VideoStatus_VIDEO_STATUS_READY,
			DashManifestPath: "/vod/v1/master.mpd",
			HlsManifestPath:  "/vod/v1/master.m3u8",
		},
	}, nil
}

func TestGetVodPlayback_TrustedGatewayGeoOverridesClientQuery(t *testing.T) {
	gslb := &captureGeoGslbClient{}
	uc := biz.NewBffUsecase(biz.DownstreamClients{
		Vod:  readyVodClient{},
		Gslb: gslb,
	})
	ctx := middleware.WithTrustedGeo(context.Background(), middleware.TrustedGeo{
		Region: "cn-north",
		ISP:    "unicom",
	})
	_, err := uc.GetVodPlayback(ctx, &bffwebv1.GetVodPlaybackRequest{
		VideoId: "v-geo-1",
		Region:  "spoofed-region",
		Isp:     "spoofed-isp",
	})
	if err != nil {
		t.Fatalf("GetVodPlayback failed: %v", err)
	}
	if gslb.lastRegion != "cn-north" || gslb.lastISP != "unicom" {
		t.Fatalf("GSLB received region=%q isp=%q, want trusted cn-north/unicom", gslb.lastRegion, gslb.lastISP)
	}
}
