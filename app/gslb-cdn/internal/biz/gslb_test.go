package biz_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	"github.com/media-project/media-project/app/gslb-cdn/internal/biz"
	"github.com/media-project/media-project/app/gslb-cdn/internal/data"
	"github.com/media-project/media-project/pkg/cdn"
	"github.com/media-project/media-project/pkg/config"
	"google.golang.org/grpc/metadata"
)

type testEnv struct {
	uc      *biz.GslbUsecase
	hot     *config.HotConfigStore
	store   *data.MemoryGslbStore
	signers map[string]cdn.Signer
	domains map[string]string
	cfg     biz.ProvidersConfig
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	hot := config.NewHotConfigStore()
	cfg := biz.ProvidersConfig{
		Providers: []biz.ProviderConfig{
			{
				Name:           "alpha",
				Type:           "A",
				Domain:         "alpha-cdn.test",
				Weight:         100,
				Regions:        []string{"cn-east"},
				ISPs:           []string{"telecom"},
				HEVCPathSuffix: "_hevc",
				TTLSeconds:     600,
			},
			{
				Name:           "beta",
				Type:           "C",
				Domain:         "beta-cdn.test",
				Weight:         90,
				Regions:        []string{"cn-east", "cn-south"},
				ISPs:           []string{"telecom", "mobile"},
				HEVCQueryParam: "codec=h265",
				TTLSeconds:     600,
			},
			{
				Name:           "gamma",
				Type:           "C",
				Domain:         "gamma-cdn.test",
				Weight:         80,
				Regions:        []string{"cn-south"},
				ISPs:           []string{"mobile"},
				HEVCPathSuffix: "_hevc",
				HEVCQueryParam: "codec=h265",
				TTLSeconds:     600,
			},
		},
	}
	if err := hot.UpdateJSON(biz.ProvidersConfigKey, cfg); err != nil {
		t.Fatalf("seed hot config: %v", err)
	}
	store, err := data.NewGslbStore(hot)
	if err != nil {
		t.Fatalf("NewGslbStore: %v", err)
	}

	registry := cdn.NewRegistry()
	signers := make(map[string]cdn.Signer, len(cfg.Providers))
	domains := make(map[string]string, len(cfg.Providers))
	for _, provider := range cfg.Providers {
		var signer cdn.Signer
		signerCfg := cdn.SignerConfig{
			AuthKey: "unit-test-key-" + provider.Name,
			Salt:    "unit-test-salt-" + provider.Name,
		}
		if provider.Type == "A" {
			signer, err = cdn.NewTypeASigner(signerCfg)
		} else {
			signer, err = cdn.NewTypeCSigner(signerCfg)
		}
		if err != nil {
			t.Fatalf("build signer for %s: %v", provider.Name, err)
		}
		if err := registry.Register(provider.Name, signer); err != nil {
			t.Fatalf("register signer for %s: %v", provider.Name, err)
		}
		signers[provider.Name] = signer
		domains[provider.Name] = provider.Domain
	}

	uc, err := biz.NewGslbUsecase(hot, registry, store)
	if err != nil {
		t.Fatalf("NewGslbUsecase: %v", err)
	}
	return &testEnv{
		uc:      uc,
		hot:     hot,
		store:   store,
		signers: signers,
		domains: domains,
		cfg:     cfg,
	}
}

func dispatch(t *testing.T, uc *biz.GslbUsecase, req *gslbv1.DispatchStreamRequest) *gslbv1.DispatchStreamResponse {
	t.Helper()
	resp, err := uc.DispatchStream(context.Background(), req)
	if err != nil {
		t.Fatalf("DispatchStream failed: %v", err)
	}
	return resp
}

func TestDispatchStream_MultiVendorSignedLinesAndHEVC(t *testing.T) {
	env := newTestEnv(t)
	before := time.Now().Unix()
	resp := dispatch(t, env.uc, &gslbv1.DispatchStreamRequest{
		ResourceId:    "vid-1",
		ObjectPath:    "vod/demo/master.mpd",
		Kind:          gslbv1.StreamKind_STREAM_KIND_VOD_DASH,
		Region:        "cn-east",
		Isp:           "telecom",
		UserUid:       "user-1",
		HevcSupported: true,
	})
	after := time.Now().Unix()

	lines := resp.GetLines()
	if len(lines) != 3 {
		t.Fatalf("expected 3 signed lines across vendors, got %d", len(lines))
	}
	seenProviders := make(map[string]struct{}, len(lines))
	minExpiry := int64(0)
	for i, line := range lines {
		if line.GetPriority() != int32(i+1) {
			t.Fatalf("line[%d] priority = %d, want %d", i, line.GetPriority(), i+1)
		}
		if _, dup := seenProviders[line.GetProvider()]; dup {
			t.Fatalf("duplicate provider %q in dispatch lines", line.GetProvider())
		}
		seenProviders[line.GetProvider()] = struct{}{}
		if line.GetExpiresAtUnix() < before+600 || line.GetExpiresAtUnix() > after+600 {
			t.Fatalf("line[%d] expires_at_unix %d outside expected 10-minute window", i, line.GetExpiresAtUnix())
		}
		if line.GetCodec() != commonv1.VideoCodec_VIDEO_CODEC_H265 {
			t.Fatalf("line[%d] codec = %v, want H265", i, line.GetCodec())
		}
		if minExpiry == 0 || line.GetExpiresAtUnix() < minExpiry {
			minExpiry = line.GetExpiresAtUnix()
		}

		signer := env.signers[line.GetProvider()]
		domain := env.domains[line.GetProvider()]
		if signer == nil {
			t.Fatalf("no signer for provider %q", line.GetProvider())
		}
		verifyPath := "/vod/demo/master.mpd"
		switch line.GetProvider() {
		case "alpha":
			if !strings.Contains(line.GetUrl(), "/vod/demo/master_hevc.mpd?auth_key=") {
				t.Fatalf("alpha HEVC suffix missing: %s", line.GetUrl())
			}
			if strings.Contains(line.GetUrl(), "codec=") {
				t.Fatalf("alpha should not append HEVC query param: %s", line.GetUrl())
			}
			verifyPath = "/vod/demo/master_hevc.mpd"
		case "beta":
			if !strings.Contains(line.GetUrl(), "codec=h265") {
				t.Fatalf("beta HEVC query param missing: %s", line.GetUrl())
			}
			if strings.Contains(line.GetUrl(), "master_hevc.mpd") {
				t.Fatalf("beta should not rewrite HEVC path suffix: %s", line.GetUrl())
			}
		case "gamma":
			if !strings.Contains(line.GetUrl(), "/vod/demo/master_hevc.mpd?codec=h265") {
				t.Fatalf("gamma HEVC suffix+param missing: %s", line.GetUrl())
			}
			verifyPath = "/vod/demo/master_hevc.mpd"
		}
		if err := signer.Verify(domain, verifyPath, "user-1", line.GetUrl()); err != nil {
			t.Fatalf("signed URL for %s failed verification: %v", line.GetProvider(), err)
		}
	}
	if resp.GetRefreshBeforeUnix() != minExpiry-120 {
		t.Fatalf("refresh_before_unix = %d, want %d", resp.GetRefreshBeforeUnix(), minExpiry-120)
	}
	if env.cfg.Providers[0].Name != "alpha" || lines[0].GetProvider() != "alpha" {
		t.Fatalf("expected highest Region/ISP score provider alpha first, got %q", lines[0].GetProvider())
	}

	// H.264 fallback must not rewrite paths or append HEVC params.
	h264Resp := dispatch(t, env.uc, &gslbv1.DispatchStreamRequest{
		ResourceId:    "vid-1",
		ObjectPath:    "/vod/demo/master.mpd",
		Kind:          gslbv1.StreamKind_STREAM_KIND_VOD_DASH,
		Region:        "cn-east",
		Isp:           "telecom",
		UserUid:       "user-1",
		HevcSupported: false,
	})
	for _, line := range h264Resp.GetLines() {
		if line.GetCodec() != commonv1.VideoCodec_VIDEO_CODEC_H264 {
			t.Fatalf("expected H264 codec, got %v", line.GetCodec())
		}
		if strings.Contains(line.GetUrl(), "_hevc") || strings.Contains(line.GetUrl(), "codec=h265") {
			t.Fatalf("H264 line must not carry HEVC selector: %s", line.GetUrl())
		}
		if err := env.signers[line.GetProvider()].Verify(
			env.domains[line.GetProvider()], "/vod/demo/master.mpd", "user-1", line.GetUrl(),
		); err != nil {
			t.Fatalf("H264 URL for %s failed verification: %v", line.GetProvider(), err)
		}
	}
}

func TestDispatchStream_RegionAndISPWeights(t *testing.T) {
	hot := config.NewHotConfigStore()
	cfg := biz.ProvidersConfig{
		Providers: []biz.ProviderConfig{
			{
				Name:       "north",
				Type:       "A",
				Domain:     "north-cdn.test",
				Weight:     100,
				Regions:    []string{"cn-north"},
				ISPs:       []string{"unicom"},
				TTLSeconds: 600,
			},
			{
				Name:       "south",
				Type:       "C",
				Domain:     "south-cdn.test",
				Weight:     90,
				Regions:    []string{"cn-south"},
				ISPs:       []string{"mobile"},
				TTLSeconds: 600,
			},
			{
				Name:          "west",
				Type:          "C",
				Domain:        "west-cdn.test",
				Weight:        50,
				RegionWeights: map[string]float64{"cn-west": 3.0},
				TTLSeconds:    600,
			},
		},
	}
	if err := hot.UpdateJSON(biz.ProvidersConfigKey, cfg); err != nil {
		t.Fatalf("seed hot config: %v", err)
	}
	store, err := data.NewGslbStore(hot)
	if err != nil {
		t.Fatalf("NewGslbStore: %v", err)
	}
	registry := cdn.NewRegistry()
	for _, provider := range cfg.Providers {
		var (
			signer  cdn.Signer
			signErr error
		)
		if provider.Type == "A" {
			signer, signErr = cdn.NewTypeASigner(cdn.SignerConfig{AuthKey: "key-" + provider.Name})
		} else {
			signer, signErr = cdn.NewTypeCSigner(cdn.SignerConfig{AuthKey: "key-" + provider.Name})
		}
		if signErr != nil {
			t.Fatalf("build signer: %v", signErr)
		}
		if err := registry.Register(provider.Name, signer); err != nil {
			t.Fatalf("register signer: %v", err)
		}
	}
	uc, err := biz.NewGslbUsecase(hot, registry, store)
	if err != nil {
		t.Fatalf("NewGslbUsecase: %v", err)
	}

	southResp := dispatch(t, uc, &gslbv1.DispatchStreamRequest{
		ObjectPath: "/vod/a.mpd",
		Region:     "cn-south",
		Isp:        "mobile",
		UserUid:    "u1",
	})
	if southResp.GetLines()[0].GetProvider() != "south" {
		t.Fatalf("expected south provider (90*1.5*1.2) to outrank north (100), got %q", southResp.GetLines()[0].GetProvider())
	}
	westResp := dispatch(t, uc, &gslbv1.DispatchStreamRequest{
		ObjectPath: "/vod/a.mpd",
		Region:     "cn-west",
		Isp:        "other",
		UserUid:    "u1",
	})
	if westResp.GetLines()[0].GetProvider() != "west" {
		t.Fatalf("expected west provider (50*3.0) to outrank north (100), got %q", westResp.GetLines()[0].GetProvider())
	}
}

func TestDispatchStream_HotConfigWeightSwitchAndRollback(t *testing.T) {
	env := newTestEnv(t)
	baseResp := dispatch(t, env.uc, &gslbv1.DispatchStreamRequest{
		ObjectPath: "/vod/a.mpd",
		Region:     "cn-east",
		Isp:        "telecom",
		UserUid:    "u1",
	})
	if baseResp.GetLines()[0].GetProvider() != "alpha" {
		t.Fatalf("initial primary = %q, want alpha", baseResp.GetLines()[0].GetProvider())
	}

	updated := env.cfg
	updated.Providers = append([]biz.ProviderConfig(nil), env.cfg.Providers...)
	updated.Providers[0].Weight = 100
	updated.Providers[1].Weight = 250
	if err := env.hot.UpdateJSON(biz.ProvidersConfigKey, updated); err != nil {
		t.Fatalf("hot update weights failed: %v", err)
	}
	switched := dispatch(t, env.uc, &gslbv1.DispatchStreamRequest{
		ObjectPath: "/vod/a.mpd",
		Region:     "cn-east",
		Isp:        "telecom",
		UserUid:    "u1",
	})
	if switched.GetLines()[0].GetProvider() != "beta" {
		t.Fatalf("after hot weight update primary = %q, want beta", switched.GetLines()[0].GetProvider())
	}
	if switched.GetLines()[1].GetProvider() != "alpha" {
		t.Fatalf("after hot weight update backup = %q, want alpha", switched.GetLines()[1].GetProvider())
	}

	// Invalid payload must be rejected and keep the previous snapshot active.
	invalid := updated
	invalid.Providers = append([]biz.ProviderConfig(nil), updated.Providers...)
	invalid.Providers[1].Weight = -5
	if err := env.hot.UpdateJSON(biz.ProvidersConfigKey, invalid); err == nil {
		t.Fatalf("expected invalid negative weight config to be rejected")
	}
	afterRollback := dispatch(t, env.uc, &gslbv1.DispatchStreamRequest{
		ObjectPath: "/vod/a.mpd",
		Region:     "cn-east",
		Isp:        "telecom",
		UserUid:    "u1",
	})
	if afterRollback.GetLines()[0].GetProvider() != "beta" {
		t.Fatalf("rollback should preserve beta primary, got %q", afterRollback.GetLines()[0].GetProvider())
	}
}

func TestUpdateCdnHealth_AutoRemovalThresholdsAndRecovery(t *testing.T) {
	env := newTestEnv(t)
	now := time.Unix(1_700_000_000, 0)
	env.uc.WithClock(func() time.Time { return now })
	ctx := context.Background()
	req := &gslbv1.DispatchStreamRequest{
		ObjectPath: "/vod/a.mpd",
		Region:     "cn-east",
		Isp:        "telecom",
		UserUid:    "u1",
	}

	initial := dispatch(t, env.uc, req)
	if len(initial.GetLines()) != 3 || initial.GetLines()[0].GetProvider() != "alpha" {
		t.Fatalf("unexpected initial dispatch: %+v", initial.GetLines())
	}

	// Empty region must be rejected (prevents accidental global wipeout, DT-017).
	if _, err := env.uc.UpdateCdnHealth(ctx, &gslbv1.UpdateCdnHealthRequest{
		Provider: "alpha",
		Degraded: true,
	}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for empty region, got %v", err)
	}

	// 1) Hysteresis M=3: single abnormal report must NOT degrade alpha yet.
	for i := 0; i < 2; i++ {
		resp, err := env.uc.UpdateCdnHealth(ctx, &gslbv1.UpdateCdnHealthRequest{
			Provider: "alpha",
			Region:   "cn-east",
			Degraded: true,
		})
		if err != nil || !resp.GetAccepted() {
			t.Fatalf("UpdateCdnHealth[%d] failed: resp=%v err=%v", i, resp, err)
		}
	}
	beforeThird := dispatch(t, env.uc, req)
	if !hasProvider(beforeThird.GetLines(), "alpha") {
		t.Fatalf("alpha must stay active before 3rd consecutive abnormal report")
	}

	// 3rd consecutive abnormal report degrades alpha in cn-east only.
	if _, err := env.uc.UpdateCdnHealth(ctx, &gslbv1.UpdateCdnHealthRequest{
		Provider: "alpha",
		Region:   "cn-east",
		Degraded: true,
	}); err != nil {
		t.Fatalf("UpdateCdnHealth 3rd report failed: %v", err)
	}
	afterFlag := dispatch(t, env.uc, req)
	if len(afterFlag.GetLines()) != 2 {
		t.Fatalf("expected 2 lines after removing alpha, got %d", len(afterFlag.GetLines()))
	}
	if hasProvider(afterFlag.GetLines(), "alpha") || afterFlag.GetLines()[0].GetProvider() != "beta" {
		t.Fatalf("expected beta as new primary without alpha, got %+v", afterFlag.GetLines())
	}
	// Other regions stay unaffected by a region-scoped degradation.
	south := dispatch(t, env.uc, &gslbv1.DispatchStreamRequest{
		ObjectPath: "/vod/a.mpd",
		Region:     "cn-south",
		Isp:        "mobile",
		UserUid:    "u1",
	})
	if !hasProvider(south.GetLines(), "alpha") {
		t.Fatalf("alpha should still serve cn-south, got %+v", south.GetLines())
	}

	// 2) 3 consecutive stall_rate > 0.05 reports degrade beta.
	for i := 0; i < 3; i++ {
		if _, err := env.uc.UpdateCdnHealth(ctx, &gslbv1.UpdateCdnHealthRequest{
			Provider:  "beta",
			Region:    "cn-east",
			StallRate: 0.06,
		}); err != nil {
			t.Fatalf("UpdateCdnHealth stall_rate[%d] failed: %v", i, err)
		}
	}
	afterStall := dispatch(t, env.uc, req)
	if len(afterStall.GetLines()) != 1 || afterStall.GetLines()[0].GetProvider() != "gamma" {
		t.Fatalf("expected only gamma after stall degradation, got %+v", afterStall.GetLines())
	}

	// 3) 3 consecutive error_rate > 0.02 reports mark gamma degraded too ->
	// LAST-HEALTHY-LINE PROTECTION keeps highest-scoring fallback instead of 503 outage!
	for i := 0; i < 3; i++ {
		if _, err := env.uc.UpdateCdnHealth(ctx, &gslbv1.UpdateCdnHealthRequest{
			Provider:  "gamma",
			Region:    "cn-east",
			ErrorRate: 0.03,
		}); err != nil {
			t.Fatalf("UpdateCdnHealth error_rate[%d] failed: %v", i, err)
		}
	}
	lifeline := dispatch(t, env.uc, req)
	if len(lifeline.GetLines()) != 1 || lifeline.GetLines()[0].GetProvider() != "alpha" {
		t.Fatalf("last-line protection should keep top-scoring fallback alpha, got %+v", lifeline.GetLines())
	}

	// 4) Recovery requires K=3 consecutive healthy reports at threshold boundary (0.05 / 0.02).
	for i := 0; i < 2; i++ {
		_, _ = env.uc.UpdateCdnHealth(ctx, &gslbv1.UpdateCdnHealthRequest{
			Provider:  "beta",
			Region:    "cn-east",
			StallRate: 0.05,
			ErrorRate: 0.02,
		})
	}
	if st, ok := env.store.GetHealthState("beta", "cn-east"); !ok || !st.Degraded {
		t.Fatalf("beta must remain degraded after only 2 healthy reports, got %+v", st)
	}
	if _, err := env.uc.UpdateCdnHealth(ctx, &gslbv1.UpdateCdnHealthRequest{
		Provider:  "beta",
		Region:    "cn-east",
		StallRate: 0.05,
		ErrorRate: 0.02,
	}); err != nil {
		t.Fatalf("3rd healthy report failed: %v", err)
	}
	recovered := dispatch(t, env.uc, req)
	if len(recovered.GetLines()) != 1 || recovered.GetLines()[0].GetProvider() != "beta" {
		t.Fatalf("expected beta to recover after 3 healthy reports, got %+v", recovered.GetLines())
	}

	// 5) Cooldown TTL auto-recovers alpha and gamma without manual intervention.
	now = now.Add(biz.DefaultDegradeCooldown + time.Second)
	afterCooldown := dispatch(t, env.uc, req)
	if len(afterCooldown.GetLines()) != 3 {
		t.Fatalf("expected all 3 providers available after cooldown TTL, got %+v", afterCooldown.GetLines())
	}

	// 6) Explicit scope=global degrades provider across all regions; internal auth enforced when configured.
	env.uc.WithInternalAuthToken("gslb-internal-secret")
	if _, err := env.uc.UpdateCdnHealth(ctx, &gslbv1.UpdateCdnHealthRequest{
		Provider: "gamma",
		Region:   "global",
		Degraded: true,
	}); !commonv1.IsErrorReasonForbidden(err) {
		t.Fatalf("expected Forbidden without internal auth token, got %v", err)
	}
	authCtx := metadata.NewIncomingContext(ctx, metadata.Pairs(
		biz.InternalAuthTokenHeader, "gslb-internal-secret",
		biz.InternalCallerRoleHeader, "ops-override",
	))
	for i := 0; i < 3; i++ {
		if _, err := env.uc.UpdateCdnHealth(authCtx, &gslbv1.UpdateCdnHealthRequest{
			Provider: "gamma",
			Region:   "global",
			Degraded: true,
		}); err != nil {
			t.Fatalf("authorized global degrade[%d] failed: %v", i, err)
		}
	}
	afterGlobal := dispatch(t, env.uc, req)
	if hasProvider(afterGlobal.GetLines(), "gamma") {
		t.Fatalf("global scope should remove gamma across regions, got %+v", afterGlobal.GetLines())
	}

	// Provider validation.
	if _, err := env.uc.UpdateCdnHealth(authCtx, &gslbv1.UpdateCdnHealthRequest{Region: "cn-east"}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for missing provider, got %v", err)
	}
}

func TestDispatchStream_AllHardDisabledReturnsCdnUnavailable(t *testing.T) {
	env := newTestEnv(t)
	disabled := env.cfg
	disabled.Providers = append([]biz.ProviderConfig(nil), env.cfg.Providers...)
	for i := range disabled.Providers {
		disabled.Providers[i].Disabled = true
	}
	if err := env.hot.UpdateJSON(biz.ProvidersConfigKey, disabled); err != nil {
		t.Fatalf("update disabled config failed: %v", err)
	}
	_, err := env.uc.DispatchStream(context.Background(), &gslbv1.DispatchStreamRequest{
		ObjectPath: "/vod/a.mpd",
		Region:     "cn-east",
		Isp:        "telecom",
		UserUid:    "u1",
	})
	if !commonv1.IsErrorReasonCdnUnavailable(err) {
		t.Fatalf("expected CDN_UNAVAILABLE 503 when all providers are hard-disabled, got %v", err)
	}
}

func TestDispatchStream_ValidationAndDefaultSeed(t *testing.T) {
	env := newTestEnv(t)
	if _, err := env.uc.DispatchStream(context.Background(), &gslbv1.DispatchStreamRequest{Region: "cn-east"}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for empty object_path, got %v", err)
	}
	if _, err := env.uc.DispatchStream(context.Background(), nil); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for nil request, got %v", err)
	}

	// Default seeding produces a multi-vendor route table with non-production domains.
	hot := config.NewHotConfigStore()
	if err := data.SeedInitialProviders(hot); err != nil {
		t.Fatalf("SeedInitialProviders failed: %v", err)
	}
	raw, ok := hot.Get(biz.ProvidersConfigKey)
	if !ok {
		t.Fatalf("expected %s to be seeded", biz.ProvidersConfigKey)
	}
	var seeded biz.ProvidersConfig
	if err := json.Unmarshal(raw, &seeded); err != nil {
		t.Fatalf("unmarshal seeded config: %v", err)
	}
	if len(seeded.Providers) < 2 {
		t.Fatalf("expected at least 2 default providers, got %d", len(seeded.Providers))
	}
	domains := map[string]struct{}{}
	for _, provider := range seeded.Providers {
		if provider.Domain == "" || strings.Contains(provider.Domain, "aliyun.com") {
			t.Fatalf("unexpected production-like default domain: %q", provider.Domain)
		}
		domains[provider.Domain] = struct{}{}
	}
	if len(domains) < 2 {
		t.Fatalf("expected multiple distinct CDN domains, got %v", domains)
	}
}

func hasProvider(lines []*gslbv1.SignedStreamLine, provider string) bool {
	for _, line := range lines {
		if line.GetProvider() == provider {
			return true
		}
	}
	return false
}
