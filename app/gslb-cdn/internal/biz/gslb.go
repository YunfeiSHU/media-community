package biz

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	"github.com/media-project/media-project/pkg/cdn"
	"github.com/media-project/media-project/pkg/config"
	"google.golang.org/grpc/metadata"
)

const (
	// ProvidersConfigKey is the Nacos/HotConfigStore key for the GSLB route table.
	ProvidersConfigKey = "gslb.providers"

	// DefaultSignTTLSeconds is the default signed URL lifetime (10 minutes).
	DefaultSignTTLSeconds = 600
	// MinSignTTLSeconds is the minimum allowed signed URL lifetime (5 minutes).
	MinSignTTLSeconds = 300
	// MaxSignTTLSeconds is the maximum allowed signed URL lifetime (15 minutes).
	MaxSignTTLSeconds = 900
	// MaxDispatchLines caps how many different-provider lines are returned.
	MaxDispatchLines = 3

	// RefreshBeforeMargin is subtracted from expiry to produce refresh_before_unix.
	RefreshBeforeMargin = 2 * time.Minute

	// DegradeStallRateThreshold triggers automatic removal above 5% stalling.
	DegradeStallRateThreshold = 0.05
	// DegradeErrorRateThreshold triggers automatic removal above 2% errors.
	DegradeErrorRateThreshold = 0.02

	// DefaultDegradeConsecutive (M=3) requires 3 consecutive abnormal windows before degrading.
	DefaultDegradeConsecutive = 3
	// DefaultRecoverConsecutive (K=3) requires 3 consecutive healthy windows to recover early.
	DefaultRecoverConsecutive = 3
	// DefaultDegradeCooldown auto-recovers a degraded provider after cooldown TTL.
	DefaultDegradeCooldown = 5 * time.Minute

	defaultProviderWeight = 100

	degradeReasonFlag     = "degraded_flag"
	degradeReasonStall    = "stall_rate"
	degradeReasonError    = "error_rate"
	degradeReasonHealthy  = "healthy"
	globalHealthRegionKey = "*"

	// InternalAuthTokenHeader carries the shared internal caller secret for UpdateCdnHealth.
	InternalAuthTokenHeader = "x-internal-token"
	// InternalCallerRoleHeader identifies the internal service role (qoe-ingest / ops-override).
	InternalCallerRoleHeader = "x-caller-role"
	// GlobalScopeHeader permits explicit global health updates via metadata scope=global.
	GlobalScopeHeader = "x-gslb-scope"
)

// ProviderConfig describes one CDN vendor route entry in "gslb.providers".
type ProviderConfig struct {
	Name     string  `json:"name"`
	Type     string  `json:"type,omitempty"`
	Domain   string  `json:"domain"`
	Weight   float64 `json:"weight"`
	Disabled bool    `json:"disabled,omitempty"`
	// Regions/ISPs grant the design-doc match bonus (1.5x / 1.2x) when matched.
	Regions []string `json:"regions,omitempty"`
	ISPs    []string `json:"isps,omitempty"`
	// RegionWeights/ISPWeights multiply the base weight for matching Region/ISP.
	RegionWeights map[string]float64 `json:"region_weights,omitempty"`
	ISPWeights    map[string]float64 `json:"isp_weights,omitempty"`
	// HEVCPathSuffix is inserted before the file extension (e.g. "_hevc").
	HEVCPathSuffix string `json:"hevc_path_suffix,omitempty"`
	// HEVCQueryParam is appended to the signed URL (e.g. "codec=h265").
	HEVCQueryParam string `json:"hevc_query_param,omitempty"`
	TTLSeconds     int    `json:"ttl_seconds,omitempty"`
}

// ProvidersConfig is the hot-reloadable GSLB route and weight table.
type ProvidersConfig struct {
	Providers []ProviderConfig `json:"providers"`
}

// ParseProvidersConfig decodes and validates a "gslb.providers" payload.
// Invalid payloads return an error so HotConfigStore rolls back atomically.
func ParseProvidersConfig(raw []byte) (*ProvidersConfig, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, errors.New("gslb: providers config is empty")
	}

	var cfg ProvidersConfig
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal(raw, &cfg.Providers); err != nil {
			return nil, fmt.Errorf("gslb: decode providers array: %w", err)
		}
	} else if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("gslb: decode providers config: %w", err)
	}
	if len(cfg.Providers) == 0 {
		return nil, errors.New("gslb: at least one CDN provider is required")
	}

	seen := make(map[string]struct{}, len(cfg.Providers))
	for i := range cfg.Providers {
		p := &cfg.Providers[i]
		p.Name = strings.TrimSpace(p.Name)
		p.Domain = strings.TrimSpace(p.Domain)
		p.Type = strings.ToUpper(strings.TrimSpace(p.Type))
		if p.Type == "" {
			p.Type = "A"
		}
		if p.Name == "" || p.Domain == "" {
			return nil, fmt.Errorf("gslb: provider[%d] requires non-empty name and domain", i)
		}
		if _, dup := seen[p.Name]; dup {
			return nil, fmt.Errorf("gslb: duplicate provider %q", p.Name)
		}
		seen[p.Name] = struct{}{}
		if p.Type != "A" && p.Type != "C" {
			return nil, fmt.Errorf("gslb: provider %q has unsupported type %q", p.Name, p.Type)
		}
		if p.Weight < 0 {
			return nil, fmt.Errorf("gslb: provider %q weight must not be negative", p.Name)
		}
		if p.Weight == 0 && !p.Disabled {
			p.Weight = defaultProviderWeight
		}
		if p.TTLSeconds == 0 {
			p.TTLSeconds = DefaultSignTTLSeconds
		}
		if p.TTLSeconds < MinSignTTLSeconds || p.TTLSeconds > MaxSignTTLSeconds {
			return nil, fmt.Errorf("gslb: provider %q ttl_seconds %d out of range [%d,%d]",
				p.Name, p.TTLSeconds, MinSignTTLSeconds, MaxSignTTLSeconds)
		}
		for region, weight := range p.RegionWeights {
			if weight < 0 {
				return nil, fmt.Errorf("gslb: provider %q region weight for %q must not be negative", p.Name, region)
			}
		}
		for isp, weight := range p.ISPWeights {
			if weight < 0 {
				return nil, fmt.Errorf("gslb: provider %q isp weight for %q must not be negative", p.Name, isp)
			}
		}
	}
	return &cfg, nil
}

// HealthEvent is a QoE health update recorded for a provider/region pair,
// carrying hysteresis streak counters, cooldown expiry, and monotonic version.
type HealthEvent struct {
	Provider       string    `json:"provider"`
	Region         string    `json:"region"`
	StallRate      float64   `json:"stall_rate"`
	ErrorRate      float64   `json:"error_rate"`
	Degraded       bool      `json:"degraded"`
	Reason         string    `json:"reason"`
	UpdatedAt      time.Time `json:"updated_at"`
	AbnormalStreak int       `json:"abnormal_streak,omitempty"`
	HealthyStreak  int       `json:"healthy_streak,omitempty"`
	CooldownUntil  time.Time `json:"cooldown_until,omitempty"`
	Version        int64     `json:"version,omitempty"`
}

// HealthStateStore stores the latest health state and an event history.
// The gslb-cdn service never connects to a business database.
type HealthStateStore interface {
	RecordHealthEvent(event HealthEvent)
	GetHealthState(provider, region string) (HealthEvent, bool)
	ListHealthEvents() []HealthEvent
}

// SignerResolver resolves an injected CDN signer by provider name.
type SignerResolver interface {
	Get(provider string) (cdn.Signer, bool)
}

// GslbUsecase implements multi-CDN routing, weighted scoring, hysteresis health
// degradation and signed URL dispatch driven by HotConfigStore.
type GslbUsecase struct {
	hotConfig         *config.HotConfigStore
	signers           SignerResolver
	health            HealthStateStore
	nowFn             func() time.Time
	degradeThreshold  int
	recoverThreshold  int
	degradeCooldown   time.Duration
	internalAuthToken string

	providersMu sync.RWMutex
	providers   []ProviderConfig
	healthMu    sync.Mutex
}

// NewGslbUsecase subscribes to "gslb.providers" and constructs the usecase.
func NewGslbUsecase(
	hotConfig *config.HotConfigStore,
	signers SignerResolver,
	health HealthStateStore,
) (*GslbUsecase, error) {
	if hotConfig == nil {
		return nil, errors.New("gslb: hot config store is required")
	}
	if signers == nil {
		return nil, errors.New("gslb: signer resolver is required")
	}
	if health == nil {
		return nil, errors.New("gslb: health state store is required")
	}
	uc := &GslbUsecase{
		hotConfig:         hotConfig,
		signers:           signers,
		health:            health,
		nowFn:             time.Now,
		degradeThreshold:  DefaultDegradeConsecutive,
		recoverThreshold:  DefaultRecoverConsecutive,
		degradeCooldown:   DefaultDegradeCooldown,
		internalAuthToken: strings.TrimSpace(os.Getenv("GSLB_INTERNAL_AUTH_TOKEN")),
	}
	if err := hotConfig.Watch(ProvidersConfigKey, uc.handleProvidersUpdate); err != nil {
		return nil, fmt.Errorf("gslb: watch %s: %w", ProvidersConfigKey, err)
	}
	return uc, nil
}

// WithClock overrides the clock used for cooldown TTL and event timestamps.
func (uc *GslbUsecase) WithClock(nowFn func() time.Time) *GslbUsecase {
	if nowFn != nil {
		uc.nowFn = nowFn
	}
	return uc
}

// WithHysteresis customizes consecutive degrade/recover thresholds and cooldown TTL.
func (uc *GslbUsecase) WithHysteresis(degradeN, recoverN int, cooldown time.Duration) *GslbUsecase {
	if degradeN > 0 {
		uc.degradeThreshold = degradeN
	}
	if recoverN > 0 {
		uc.recoverThreshold = recoverN
	}
	if cooldown > 0 {
		uc.degradeCooldown = cooldown
	}
	return uc
}

// WithInternalAuthToken enforces internal caller auth on UpdateCdnHealth.
func (uc *GslbUsecase) WithInternalAuthToken(token string) *GslbUsecase {
	uc.internalAuthToken = strings.TrimSpace(token)
	return uc
}

func (uc *GslbUsecase) handleProvidersUpdate(raw []byte) error {
	cfg, err := ParseProvidersConfig(raw)
	if err != nil {
		return err
	}
	next := append([]ProviderConfig(nil), cfg.Providers...)
	uc.providersMu.Lock()
	uc.providers = next
	uc.providersMu.Unlock()
	return nil
}

func (uc *GslbUsecase) currentProviders() []ProviderConfig {
	uc.providersMu.RLock()
	defer uc.providersMu.RUnlock()
	return append([]ProviderConfig(nil), uc.providers...)
}

// DispatchStream selects healthy CDN providers by Region/ISP score and returns
// signed primary/backup lines from distinct vendors plus refresh_before_unix.
func (uc *GslbUsecase) DispatchStream(
	_ context.Context,
	req *gslbv1.DispatchStreamRequest,
) (*gslbv1.DispatchStreamResponse, error) {
	if req == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("request is required")
	}
	objectPath := strings.TrimSpace(req.GetObjectPath())
	if objectPath == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("object_path is required")
	}
	if !strings.HasPrefix(objectPath, "/") {
		objectPath = "/" + objectPath
	}

	region := strings.TrimSpace(req.GetRegion())
	isp := strings.TrimSpace(req.GetIsp())
	providers := uc.currentProviders()
	if len(providers) == 0 {
		return nil, commonv1.ErrorErrorReasonCdnUnavailable("no CDN providers configured")
	}

	type candidate struct {
		provider ProviderConfig
		score    float64
	}
	candidates := make([]candidate, 0, len(providers))
	degradedFallbacks := make([]candidate, 0, len(providers))
	for _, provider := range providers {
		// Hard-disabled providers are never routed.
		if provider.Disabled || provider.Weight <= 0 {
			continue
		}
		score := scoreProvider(provider, region, isp)
		if score <= 0 {
			continue
		}
		if uc.isDegraded(provider.Name, region) {
			degradedFallbacks = append(degradedFallbacks, candidate{provider: provider, score: score})
			continue
		}
		candidates = append(candidates, candidate{provider: provider, score: score})
	}
	// Last-healthy-line protection (REQ-13.1 / DT-017): never drop all enabled
	// CDN lines due to dynamic health degradation; keep the highest-scoring
	// line as a lifeline fallback so playback stays online.
	if len(candidates) == 0 && len(degradedFallbacks) > 0 {
		sort.SliceStable(degradedFallbacks, func(i, j int) bool {
			return degradedFallbacks[i].score > degradedFallbacks[j].score
		})
		candidates = degradedFallbacks[:1]
	}
	if len(candidates) == 0 {
		return nil, commonv1.ErrorErrorReasonCdnUnavailable("all CDN providers are unavailable")
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].score > candidates[j].score
	})
	if len(candidates) > MaxDispatchLines {
		candidates = candidates[:MaxDispatchLines]
	}

	lines := make([]*gslbv1.SignedStreamLine, 0, len(candidates))
	var earliestExpiry int64
	for _, candidate := range candidates {
		provider := candidate.provider
		signer, ok := uc.signers.Get(provider.Name)
		if !ok || signer == nil {
			continue
		}
		signingPath, hevcApplied := applyHEVCSelection(objectPath, provider, req.GetHevcSupported())
		ttl := time.Duration(provider.TTLSeconds) * time.Second
		signedURL, expiresAt, err := signer.Sign(provider.Domain, signingPath, req.GetUserUid(), ttl)
		if err != nil {
			continue
		}
		if hevcApplied && provider.HEVCQueryParam != "" {
			signedURL = appendQueryParam(signedURL, provider.HEVCQueryParam)
		}
		codec := commonv1.VideoCodec_VIDEO_CODEC_H264
		if hevcApplied && req.GetHevcSupported() {
			codec = commonv1.VideoCodec_VIDEO_CODEC_H265
		}
		lines = append(lines, &gslbv1.SignedStreamLine{
			Provider:      provider.Name,
			Priority:      int32(len(lines) + 1),
			Url:           signedURL,
			ExpiresAtUnix: expiresAt,
			Codec:         codec,
		})
		if earliestExpiry == 0 || expiresAt < earliestExpiry {
			earliestExpiry = expiresAt
		}
	}
	if len(lines) == 0 {
		return nil, commonv1.ErrorErrorReasonCdnUnavailable("no CDN provider could sign stream URL")
	}

	refreshBefore := earliestExpiry - int64(RefreshBeforeMargin/time.Second)
	if refreshBefore < 0 {
		refreshBefore = 0
	}
	return &gslbv1.DispatchStreamResponse{
		Lines:             lines,
		RefreshBeforeUnix: refreshBefore,
	}, nil
}

// UpdateCdnHealth records a QoE report through a hysteresis state machine:
// requires M consecutive abnormal windows (default 3) to degrade, and K
// consecutive healthy windows (default 3) or cooldown TTL expiry to recover.
// Empty region is rejected unless explicit scope=global is supplied.
func (uc *GslbUsecase) UpdateCdnHealth(
	ctx context.Context,
	req *gslbv1.UpdateCdnHealthRequest,
) (*gslbv1.UpdateCdnHealthResponse, error) {
	if err := uc.verifyInternalHealthCaller(ctx); err != nil {
		return nil, err
	}
	if req == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("request is required")
	}
	provider := strings.TrimSpace(req.GetProvider())
	if provider == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("provider is required")
	}
	region, err := resolveHealthUpdateRegion(ctx, req.GetRegion())
	if err != nil {
		return nil, err
	}

	uc.healthMu.Lock()
	defer uc.healthMu.Unlock()

	now := uc.nowFn()
	prev, _ := uc.health.GetHealthState(provider, region)
	rawAbnormal, rawReason := evaluateHealth(req)

	degradeM := uc.degradeThreshold
	if degradeM <= 0 {
		degradeM = DefaultDegradeConsecutive
	}
	recoverK := uc.recoverThreshold
	if recoverK <= 0 {
		recoverK = DefaultRecoverConsecutive
	}
	cooldown := uc.degradeCooldown
	if cooldown <= 0 {
		cooldown = DefaultDegradeCooldown
	}

	next := HealthEvent{
		Provider:       provider,
		Region:         region,
		StallRate:      req.GetStallRate(),
		ErrorRate:      req.GetErrorRate(),
		Degraded:       prev.Degraded,
		Reason:         rawReason,
		UpdatedAt:      now,
		AbnormalStreak: prev.AbnormalStreak,
		HealthyStreak:  prev.HealthyStreak,
		CooldownUntil:  prev.CooldownUntil,
		Version:        prev.Version + 1,
	}

	// If previously degraded but cooldown already elapsed, treat current baseline as recovered.
	if next.Degraded && !next.CooldownUntil.IsZero() && !now.Before(next.CooldownUntil) {
		next.Degraded = false
		next.CooldownUntil = time.Time{}
	}

	if rawAbnormal {
		next.AbnormalStreak++
		next.HealthyStreak = 0
		if next.AbnormalStreak >= degradeM {
			next.Degraded = true
			next.CooldownUntil = now.Add(cooldown)
		}
	} else {
		next.AbnormalStreak = 0
		next.HealthyStreak++
		if next.Degraded && next.HealthyStreak >= recoverK {
			next.Degraded = false
			next.CooldownUntil = time.Time{}
			next.Reason = degradeReasonHealthy
		}
	}

	uc.health.RecordHealthEvent(next)
	return &gslbv1.UpdateCdnHealthResponse{Accepted: true}, nil
}

func (uc *GslbUsecase) verifyInternalHealthCaller(ctx context.Context) error {
	if uc.internalAuthToken == "" {
		return nil
	}
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return commonv1.ErrorErrorReasonForbidden("internal auth metadata required for UpdateCdnHealth")
	}
	tokens := md.Get(InternalAuthTokenHeader)
	if len(tokens) == 0 || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(tokens[0])), []byte(uc.internalAuthToken)) != 1 {
		return commonv1.ErrorErrorReasonForbidden("invalid internal auth token for UpdateCdnHealth")
	}
	roles := md.Get(InternalCallerRoleHeader)
	if len(roles) > 0 {
		role := strings.ToLower(strings.TrimSpace(roles[0]))
		if role != "qoe-ingest" && role != "ops-override" {
			return commonv1.ErrorErrorReasonForbidden("caller role %q not authorized for UpdateCdnHealth", role)
		}
	}
	return nil
}

func resolveHealthUpdateRegion(ctx context.Context, rawRegion string) (string, error) {
	region := strings.TrimSpace(rawRegion)
	if region == "" {
		if md, ok := metadata.FromIncomingContext(ctx); ok {
			for _, scope := range md.Get(GlobalScopeHeader) {
				if strings.EqualFold(strings.TrimSpace(scope), "global") {
					return globalHealthRegionKey, nil
				}
			}
		}
		return "", commonv1.ErrorErrorReasonInvalidArgument("region is required (use region=global or x-gslb-scope=global for global scope)")
	}
	if strings.EqualFold(region, "global") || strings.EqualFold(region, "scope=global") {
		return globalHealthRegionKey, nil
	}
	if region == globalHealthRegionKey {
		return "", commonv1.ErrorErrorReasonInvalidArgument("wildcard '*' region is rejected; pass explicit scope=global")
	}
	return region, nil
}

func evaluateHealth(req *gslbv1.UpdateCdnHealthRequest) (bool, string) {
	switch {
	case req.GetDegraded():
		return true, degradeReasonFlag
	case req.GetStallRate() > DegradeStallRateThreshold:
		return true, degradeReasonStall
	case req.GetErrorRate() > DegradeErrorRateThreshold:
		return true, degradeReasonError
	default:
		return false, degradeReasonHealthy
	}
}

func (uc *GslbUsecase) isEventCurrentlyDegraded(event HealthEvent) bool {
	if !event.Degraded {
		return false
	}
	if !event.CooldownUntil.IsZero() && !uc.nowFn().Before(event.CooldownUntil) {
		return false
	}
	return true
}

func (uc *GslbUsecase) isDegraded(provider, region string) bool {
	if region != "" && region != globalHealthRegionKey {
		if event, ok := uc.health.GetHealthState(provider, region); ok && uc.isEventCurrentlyDegraded(event) {
			return true
		}
	}
	if event, ok := uc.health.GetHealthState(provider, globalHealthRegionKey); ok && uc.isEventCurrentlyDegraded(event) {
		return true
	}
	return false
}

func scoreProvider(provider ProviderConfig, region, isp string) float64 {
	effective := provider.Weight
	if weight, ok := provider.RegionWeights[region]; ok {
		effective *= weight
	}
	if weight, ok := provider.ISPWeights[isp]; ok {
		effective *= weight
	}
	score := effective
	if region != "" && containsString(provider.Regions, region) {
		score *= 1.5
	}
	if isp != "" && containsString(provider.ISPs, isp) {
		score *= 1.2
	}
	return score
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func applyHEVCSelection(objectPath string, provider ProviderConfig, hevcSupported bool) (string, bool) {
	if !hevcSupported {
		return objectPath, false
	}
	applied := false
	result := objectPath
	if provider.HEVCPathSuffix != "" {
		result = insertPathSuffix(result, provider.HEVCPathSuffix)
		applied = true
	}
	if provider.HEVCQueryParam != "" {
		applied = true
	}
	if !applied {
		return objectPath, false
	}
	return result, true
}

// insertPathSuffix inserts suffix before the file extension, preserving the
// directory and extension (e.g. "/vod/a.mpd" + "_hevc" -> "/vod/a_hevc.mpd").
func insertPathSuffix(objectPath, suffix string) string {
	normalized := objectPath
	if !strings.HasPrefix(normalized, "/") {
		normalized = "/" + normalized
	}
	dir, file := path.Split(normalized)
	if file == "" {
		return normalized + strings.TrimPrefix(suffix, "/")
	}
	ext := path.Ext(file)
	if ext == "" {
		return dir + file + suffix
	}
	return dir + strings.TrimSuffix(file, ext) + suffix + ext
}

func appendQueryParam(rawURL, param string) string {
	clean := strings.TrimPrefix(strings.TrimSpace(param), "?")
	if clean == "" {
		return rawURL
	}
	separator := "?"
	if strings.Contains(rawURL, "?") {
		separator = "&"
	}
	return rawURL + separator + clean
}
