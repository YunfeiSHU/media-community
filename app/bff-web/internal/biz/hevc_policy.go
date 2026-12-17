package biz

import (
	"encoding/json"
	"fmt"
	"hash/fnv"

	"github.com/media-project/media-project/pkg/config"
)

const (
	// HEVCPolicyConfigKey is the HotConfigStore key controlling H.265 rollout.
	HEVCPolicyConfigKey = "bff.hevc.policy"

	// HEVCBandwidthSavingFactor models the theoretical CDN bandwidth saved by
	// delivering H.265 instead of H.264 (30% cost reduction model).
	HEVCBandwidthSavingFactor = 0.30
)

// HEVCPolicy is the hot-reloadable H.265/HEVC rollout policy.
type HEVCPolicy struct {
	Enabled    bool `json:"enabled"`
	GrayRate   int  `json:"gray_rate"`
	KillSwitch bool `json:"kill_switch"`
}

// DefaultHEVCPolicy preserves the legacy all-enabled behavior when no hot
// configuration has been published yet.
func DefaultHEVCPolicy() HEVCPolicy {
	return HEVCPolicy{Enabled: true, GrayRate: 100}
}

// Allowed reports whether a user is eligible for H.265 delivery under this
// policy, using FNV-1a to assign the user to a stable bucket in [0, 100).
func (p HEVCPolicy) Allowed(userUID string) bool {
	if !p.Enabled || p.KillSwitch || p.GrayRate <= 0 {
		return false
	}
	if p.GrayRate >= 100 {
		return true
	}
	return hevcBucket(userUID) < p.GrayRate
}

// hevcBucket maps a UID to a stable bucket in [0, 100) using FNV-1a.
func hevcBucket(userUID string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(userUID))
	return int(h.Sum32() % 100)
}

func parseHEVCPolicy(raw []byte) (HEVCPolicy, error) {
	var policy HEVCPolicy
	if err := json.Unmarshal(raw, &policy); err != nil {
		return HEVCPolicy{}, fmt.Errorf("parse %s: %w", HEVCPolicyConfigKey, err)
	}
	if policy.GrayRate < 0 || policy.GrayRate > 100 {
		return HEVCPolicy{}, fmt.Errorf("%s gray_rate must be within [0,100], got %d", HEVCPolicyConfigKey, policy.GrayRate)
	}
	return policy, nil
}

// WithHotConfigStore subscribes to "bff.hevc.policy" so gray rate and kill
// switch changes take effect immediately without restarting bff-web.
// Invalid payloads are rejected so HotConfigStore rolls back to the previous
// snapshot while the in-memory policy stays unchanged.
func (uc *BffUsecase) WithHotConfigStore(store *config.HotConfigStore) *BffUsecase {
	if store == nil {
		return uc
	}
	_ = store.Watch(HEVCPolicyConfigKey, func(raw []byte) error {
		next, err := parseHEVCPolicy(raw)
		if err != nil {
			return err
		}
		uc.mu.Lock()
		uc.policy = next
		uc.mu.Unlock()
		return nil
	})
	return uc
}

// CurrentHEVCPolicy returns a snapshot of the active H.265 policy.
func (uc *BffUsecase) CurrentHEVCPolicy() HEVCPolicy {
	uc.mu.RLock()
	defer uc.mu.RUnlock()
	return uc.policy
}

// HEVCBandwidthStats summarizes H.265 rollout adoption and the estimated
// theoretical bandwidth saving under the 30% H.265 cost-reduction model.
type HEVCBandwidthStats struct {
	TotalRequests        int64   `json:"total_requests"`
	HEVCEnabledRequests  int64   `json:"hevc_enabled_requests"`
	HEVCEnabledRatio     float64 `json:"hevc_enabled_ratio"`
	BandwidthSavingRatio float64 `json:"bandwidth_saving_ratio"`
}

// EstimateHEVCBandwidthSaving computes the share of requests that received
// H.265 and the theoretical bandwidth saving ratio (30% of that share).
func EstimateHEVCBandwidthSaving(totalRequests, hevcEnabledRequests int64) HEVCBandwidthStats {
	stats := HEVCBandwidthStats{
		TotalRequests:       totalRequests,
		HEVCEnabledRequests: hevcEnabledRequests,
	}
	if totalRequests <= 0 || hevcEnabledRequests <= 0 {
		return stats
	}
	stats.HEVCEnabledRatio = float64(hevcEnabledRequests) / float64(totalRequests)
	stats.BandwidthSavingRatio = stats.HEVCEnabledRatio * HEVCBandwidthSavingFactor
	return stats
}

// HEVCBandwidthStats returns rollout statistics accumulated by playback requests.
func (uc *BffUsecase) HEVCBandwidthStats() HEVCBandwidthStats {
	return EstimateHEVCBandwidthSaving(
		uc.hevcTotalRequests.Load(),
		uc.hevcEnabledRequests.Load(),
	)
}

func (uc *BffUsecase) recordHEVCRequest(enabled bool) {
	uc.hevcTotalRequests.Add(1)
	if enabled {
		uc.hevcEnabledRequests.Add(1)
	}
}
