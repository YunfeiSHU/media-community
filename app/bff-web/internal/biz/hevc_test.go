package biz

import (
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/media-project/media-project/pkg/config"
)

func independentFNV32a(s string) uint32 {
	hash := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		hash ^= uint32(s[i])
		hash *= 16777619
	}
	return hash
}

func newPolicyUsecase() (*BffUsecase, *config.HotConfigStore) {
	store := config.NewHotConfigStore()
	uc := NewBffUsecase(DownstreamClients{}).WithHotConfigStore(store)
	return uc, store
}

func TestHEVCPolicyHotReloadGrayRate(t *testing.T) {
	uc, store := newPolicyUsecase()

	// Legacy default remains fully enabled until a hot config arrives.
	if !uc.isHEVCAllowed("u-88", true) {
		t.Fatalf("expected default policy to allow H.265")
	}

	if err := store.UpdateJSON(HEVCPolicyConfigKey, HEVCPolicy{Enabled: true, GrayRate: 0}); err != nil {
		t.Fatalf("update gray_rate=0 failed: %v", err)
	}
	if uc.isHEVCAllowed("u-88", true) {
		t.Fatalf("expected gray_rate=0 to disable H.265")
	}

	if err := store.UpdateJSON(HEVCPolicyConfigKey, HEVCPolicy{Enabled: true, GrayRate: 50}); err != nil {
		t.Fatalf("update gray_rate=50 failed: %v", err)
	}
	allowed, denied := 0, 0
	for i := 0; i < 200; i++ {
		uid := fmt.Sprintf("user-%03d", i)
		want := int(independentFNV32a(uid)%100) < 50
		if got := uc.isHEVCAllowed(uid, true); got != want {
			t.Fatalf("uid %s at gray_rate=50: got %v, want %v", uid, got, want)
		}
		if want {
			allowed++
		} else {
			denied++
		}
	}
	if allowed == 0 || denied == 0 {
		t.Fatalf("expected gray_rate=50 to split users, got allowed=%d denied=%d", allowed, denied)
	}

	if err := store.UpdateJSON(HEVCPolicyConfigKey, HEVCPolicy{Enabled: true, GrayRate: 100}); err != nil {
		t.Fatalf("update gray_rate=100 failed: %v", err)
	}
	if !uc.isHEVCAllowed("user-000", true) || !uc.isHEVCAllowed("user-199", true) {
		t.Fatalf("expected gray_rate=100 to allow all users")
	}
	if uc.isHEVCAllowed("user-000", false) {
		t.Fatalf("expected client without HEVC support to be rejected even at gray_rate=100")
	}
}

func TestHEVCPolicyKillSwitchInstantDowngrade(t *testing.T) {
	uc, store := newPolicyUsecase()
	if err := store.UpdateJSON(HEVCPolicyConfigKey, HEVCPolicy{Enabled: true, GrayRate: 100}); err != nil {
		t.Fatalf("update policy failed: %v", err)
	}
	uid := "vip-user-1"
	if !uc.isHEVCAllowed(uid, true) {
		t.Fatalf("expected H.265 allowed before kill switch")
	}

	if err := store.UpdateJSON(HEVCPolicyConfigKey, HEVCPolicy{
		Enabled:    true,
		GrayRate:   100,
		KillSwitch: true,
	}); err != nil {
		t.Fatalf("enable kill switch failed: %v", err)
	}
	for i := 0; i < 50; i++ {
		if uc.isHEVCAllowed(fmt.Sprintf("user-%d", i), true) {
			t.Fatalf("kill_switch=true must force H.264 for every user")
		}
	}

	if err := store.UpdateJSON(HEVCPolicyConfigKey, HEVCPolicy{Enabled: true, GrayRate: 100}); err != nil {
		t.Fatalf("disable kill switch failed: %v", err)
	}
	if !uc.isHEVCAllowed(uid, true) {
		t.Fatalf("expected H.265 restored after kill switch released")
	}

	if err := store.UpdateJSON(HEVCPolicyConfigKey, HEVCPolicy{
		Enabled:  false,
		GrayRate: 100,
	}); err != nil {
		t.Fatalf("disable policy failed: %v", err)
	}
	if uc.isHEVCAllowed(uid, true) {
		t.Fatalf("enabled=false must force H.264")
	}
}

func TestHEVCPolicyInvalidJSONRollsBackAndKeepsPrevious(t *testing.T) {
	uc, store := newPolicyUsecase()
	good := HEVCPolicy{Enabled: true, GrayRate: 37}
	if err := store.UpdateJSON(HEVCPolicyConfigKey, good); err != nil {
		t.Fatalf("seed policy failed: %v", err)
	}
	beforeRaw, ok := store.Get(HEVCPolicyConfigKey)
	if !ok {
		t.Fatalf("expected stored policy snapshot")
	}

	if err := store.Update(HEVCPolicyConfigKey, []byte(`{invalid-json`)); err == nil {
		t.Fatalf("expected invalid JSON config to be rejected")
	}
	afterRaw, ok := store.Get(HEVCPolicyConfigKey)
	if !ok {
		t.Fatalf("expected previous policy snapshot to be restored")
	}
	if string(afterRaw) != string(beforeRaw) {
		t.Fatalf("store snapshot not rolled back: got %s, want %s", afterRaw, beforeRaw)
	}
	if got := uc.CurrentHEVCPolicy(); got != good {
		t.Fatalf("in-memory policy changed on invalid JSON: got %+v, want %+v", got, good)
	}
	for i := 0; i < 100; i++ {
		uid := fmt.Sprintf("rollback-user-%d", i)
		want := int(independentFNV32a(uid)%100) < 37
		if got := uc.isHEVCAllowed(uid, true); got != want {
			t.Fatalf("previous policy not preserved for %s: got %v, want %v", uid, got, want)
		}
	}

	if err := store.Update(HEVCPolicyConfigKey, []byte(`{"enabled":true,"gray_rate":150}`)); err == nil {
		t.Fatalf("expected out-of-range gray_rate to be rejected")
	}
	if got := uc.CurrentHEVCPolicy(); got != good {
		t.Fatalf("in-memory policy changed on out-of-range config: got %+v, want %+v", got, good)
	}
}

func TestHEVCPolicyReplaysExistingSnapshotOnSubscribe(t *testing.T) {
	store := config.NewHotConfigStore()
	if err := store.UpdateJSON(HEVCPolicyConfigKey, HEVCPolicy{Enabled: true, GrayRate: 0}); err != nil {
		t.Fatalf("seed policy failed: %v", err)
	}
	uc := NewBffUsecase(DownstreamClients{}).WithHotConfigStore(store)
	if uc.isHEVCAllowed("u-1", true) {
		t.Fatalf("expected replayed gray_rate=0 policy to disable H.265")
	}
}

func TestHEVCPolicyStableBucketing(t *testing.T) {
	uc, store := newPolicyUsecase()
	if err := store.UpdateJSON(HEVCPolicyConfigKey, HEVCPolicy{Enabled: true, GrayRate: 50}); err != nil {
		t.Fatalf("update policy failed: %v", err)
	}
	uids := []string{"", "guest", "u-88", "user-alpha", "user-beta", "10086", "uid-😀-unicode"}
	firstPass := make(map[string]bool, len(uids))
	for _, uid := range uids {
		want := int(independentFNV32a(uid)%100) < 50
		got := uc.isHEVCAllowed(uid, true)
		if got != want {
			t.Fatalf("uid %q bucket mismatch: got %v, want %v", uid, got, want)
		}
		firstPass[uid] = got
	}
	for round := 0; round < 20; round++ {
		for _, uid := range uids {
			if got := uc.isHEVCAllowed(uid, true); got != firstPass[uid] {
				t.Fatalf("uid %q bucketing not stable on round %d", uid, round)
			}
		}
	}
}

func TestHEVCPolicyConcurrentHotReload(t *testing.T) {
	uc, store := newPolicyUsecase()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				rate := (worker*100 + j) % 101
				if err := store.UpdateJSON(HEVCPolicyConfigKey, HEVCPolicy{
					Enabled:    j%7 != 0,
					GrayRate:   rate,
					KillSwitch: j%13 == 0,
				}); err != nil {
					t.Errorf("update failed: %v", err)
					return
				}
				_ = uc.isHEVCAllowed(fmt.Sprintf("user-%d", j), true)
				_ = uc.HEVCBandwidthStats()
			}
		}(i)
	}
	wg.Wait()
}

func TestEstimateHEVCBandwidthSaving(t *testing.T) {
	stats := EstimateHEVCBandwidthSaving(200, 50)
	if stats.TotalRequests != 200 || stats.HEVCEnabledRequests != 50 {
		t.Fatalf("unexpected counters: %+v", stats)
	}
	if math.Abs(stats.HEVCEnabledRatio-0.25) > 1e-9 {
		t.Fatalf("expected hevc ratio 0.25, got %v", stats.HEVCEnabledRatio)
	}
	if math.Abs(stats.BandwidthSavingRatio-0.075) > 1e-9 {
		t.Fatalf("expected bandwidth saving ratio 0.075, got %v", stats.BandwidthSavingRatio)
	}
	if zero := EstimateHEVCBandwidthSaving(0, 0); zero != (HEVCBandwidthStats{}) {
		t.Fatalf("expected zero stats for empty input, got %+v", zero)
	}

	uc := NewBffUsecase(DownstreamClients{})
	uc.recordHEVCRequest(true)
	uc.recordHEVCRequest(true)
	uc.recordHEVCRequest(false)
	uc.recordHEVCRequest(false)
	got := uc.HEVCBandwidthStats()
	if got.TotalRequests != 4 || got.HEVCEnabledRequests != 2 {
		t.Fatalf("unexpected accumulated counters: %+v", got)
	}
	if math.Abs(got.HEVCEnabledRatio-0.5) > 1e-9 {
		t.Fatalf("expected hevc ratio 0.5, got %v", got.HEVCEnabledRatio)
	}
	if math.Abs(got.BandwidthSavingRatio-0.15) > 1e-9 {
		t.Fatalf("expected bandwidth saving ratio 0.15, got %v", got.BandwidthSavingRatio)
	}
}
