package media

import (
	"testing"

	"github.com/example/media-platform/internal/live/config"
)

func testURLs(publicBase string) urls {
	return urls{cfg: config.Media{
		App:        "live",
		RTMPHost:   "srs.example.com",
		RTMPPort:   1935,
		HTTPPort:   8088,
		WebRTCHost: "srs.example.com",
		WebRTCPort: 8000,
		PublicBase: publicBase,
	}}
}

func TestPlayURLsUsesPublicBase(t *testing.T) {
	got := testURLs("https://site/live/").PlayURLs("key1")

	// 末尾斜杠要归一，否则会出现 https://site/live//live/key1.m3u8
	if want := "https://site/live/live/key1.m3u8"; got.HLS != want {
		t.Fatalf("HLS = %q, 期望 %q", got.HLS, want)
	}
	if want := "https://site/live/live/key1.flv"; got.HTTPFLV != want {
		t.Fatalf("HTTPFLV = %q, 期望 %q", got.HTTPFLV, want)
	}
}

func TestPlayURLsFallsBackToDirectSRS(t *testing.T) {
	got := testURLs("").PlayURLs("key1")

	// 没配 public_base 时保持旧行为：直连 SRS（仅本地调试可用）
	if want := "http://srs.example.com:8088/live/key1.m3u8"; got.HLS != want {
		t.Fatalf("HLS = %q, 期望 %q", got.HLS, want)
	}
}

func TestGSLBEdgeSchedulerSelectsByRegionCIDRAndHealth(t *testing.T) {
	healthyTrue := true
	healthyFalse := false
	u := newURLs(config.Media{
		App:        "live",
		RTMPHost:   "origin.example.com",
		RTMPPort:   1935,
		HTTPPort:   8088,
		PublicBase: "https://origin.example.com/live",
		Edges: []config.EdgeNode{
			{
				Name:       "edge-east-1",
				Region:     "cn-east",
				PublicBase: "https://east.live.example.com/live",
				CIDRs:      []string{"10.10.0.0/16"},
				Healthy:    &healthyTrue,
			},
			{
				Name:       "edge-south-down",
				Region:     "cn-south",
				PublicBase: "https://south-down.live.example.com/live",
				CIDRs:      []string{"10.20.0.0/16"},
				Healthy:    &healthyFalse,
			},
			{
				Name:       "edge-south-2",
				Region:     "cn-south",
				PublicBase: "https://south.live.example.com/live",
				CIDRs:      []string{"10.20.0.0/16"},
				Healthy:    &healthyTrue,
			},
		},
	})

	// 1. Region 提示优先（跳过 healthy=false 的节点）
	gotSouth, tag := u.PlayURLsForClient("streamA", "", "cn-south")
	if tag != "edge-south-2" || gotSouth.HLS != "https://south.live.example.com/live/live/streamA.m3u8" {
		t.Fatalf("unexpected region match: tag=%s hls=%s", tag, gotSouth.HLS)
	}

	// 2. CIDR 匹配（未传 regionHint 时依据客户端 IP 就近调度）
	gotEast, tagEast := u.PlayURLsForClient("streamA", "10.10.5.8", "")
	if tagEast != "edge-east-1" || gotEast.HTTPFLV != "https://east.live.example.com/live/live/streamA.flv" {
		t.Fatalf("unexpected CIDR match: tag=%s flv=%s", tagEast, gotEast.HTTPFLV)
	}
}
