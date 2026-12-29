package biz

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	qoev1 "github.com/media-project/media-project/api/qoe/v1"
	"github.com/media-project/media-project/pkg/middleware"
)

const (
	// QoeMetricsTopic is the Kafka topic carrying sanitized QoE playback events.
	QoeMetricsTopic = "qoe.player.metrics"

	// DefaultHealthWindow is the sliding window used by QoeHealthEvaluator.
	DefaultHealthWindow = 3 * time.Minute
	// DefaultMinHealthSamples avoids degrading a CDN based on tiny samples.
	DefaultMinHealthSamples = 20
	// DefaultStallRateThreshold triggers de-weighting above 5% stalling.
	DefaultStallRateThreshold = 0.05
	// DefaultErrorRateThreshold triggers de-weighting above 2% errors.
	DefaultErrorRateThreshold = 0.02
)

// KafkaBatchProducer publishes sanitized QoE event batches asynchronously.
// Production implementations publish to QoeMetricsTopic; qoe-ingest never
// writes to PostgreSQL synchronously or otherwise.
type KafkaBatchProducer interface {
	ProduceQoeBatch(ctx context.Context, topic string, events []*qoev1.QoeEvent) error
}

// GslbHealthUpdater invokes gslb-cdn.UpdateCdnHealth to de-weight or restore
// a CDN provider for a region.
type GslbHealthUpdater interface {
	UpdateCdnHealth(ctx context.Context, req *gslbv1.UpdateCdnHealthRequest) error
}

// QoeHealthStats is the current sliding-window snapshot for a (provider, region).
type QoeHealthStats struct {
	CdnProvider string
	Region      string
	Samples     int
	StallRate   float64
	ErrorRate   float64
	Degraded    bool
}

type qoeHealthKey struct {
	provider string
	region   string
}

type qoeSample struct {
	session string
	at      time.Time
	stalled bool
	errored bool
}

// QoeHealthEvaluator emulates the ClickHouse 3-minute sliding-window
// aggregation by (cdn_provider, region) and drives the GSLB health callback.
type QoeHealthEvaluator struct {
	mu             sync.Mutex
	updater        GslbHealthUpdater
	window         time.Duration
	minSamples     int
	stallThreshold float64
	errorThreshold float64
	nowFn          func() time.Time
	logger         *slog.Logger

	samples  map[qoeHealthKey][]qoeSample
	degraded map[qoeHealthKey]bool
	stats    map[qoeHealthKey]QoeHealthStats
}

// NewQoeHealthEvaluator constructs an evaluator with the reviewed defaults:
// 3-minute window, minimum 20 samples, stall_rate > 5% or error_rate > 2%.
func NewQoeHealthEvaluator(updater GslbHealthUpdater) *QoeHealthEvaluator {
	return &QoeHealthEvaluator{
		updater:        updater,
		window:         DefaultHealthWindow,
		minSamples:     DefaultMinHealthSamples,
		stallThreshold: DefaultStallRateThreshold,
		errorThreshold: DefaultErrorRateThreshold,
		nowFn:          time.Now,
		logger:         slog.Default(),
		samples:        make(map[qoeHealthKey][]qoeSample),
		degraded:       make(map[qoeHealthKey]bool),
		stats:          make(map[qoeHealthKey]QoeHealthStats),
	}
}

// WithClock overrides the clock used for sliding-window eviction.
func (e *QoeHealthEvaluator) WithClock(nowFn func() time.Time) *QoeHealthEvaluator {
	if nowFn != nil {
		e.nowFn = nowFn
	}
	return e
}

// WithWindow overrides the sliding-window duration (must be positive).
func (e *QoeHealthEvaluator) WithWindow(window time.Duration) *QoeHealthEvaluator {
	if window > 0 {
		e.window = window
	}
	return e
}

// WithMinSamples overrides the minimum sample count required for decisions.
func (e *QoeHealthEvaluator) WithMinSamples(minSamples int) *QoeHealthEvaluator {
	if minSamples > 0 {
		e.minSamples = minSamples
	}
	return e
}

// WithThresholds overrides the stall_rate and error_rate thresholds.
func (e *QoeHealthEvaluator) WithThresholds(stallRate, errorRate float64) *QoeHealthEvaluator {
	if stallRate >= 0 {
		e.stallThreshold = stallRate
	}
	if errorRate >= 0 {
		e.errorThreshold = errorRate
	}
	return e
}

// WithLogger overrides the structured logger.
func (e *QoeHealthEvaluator) WithLogger(logger *slog.Logger) *QoeHealthEvaluator {
	if logger != nil {
		e.logger = logger
	}
	return e
}

// Stats returns the latest computed statistics for provider/region.
func (e *QoeHealthEvaluator) Stats(provider, region string) (QoeHealthStats, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	stats, ok := e.stats[qoeHealthKey{provider: strings.TrimSpace(provider), region: strings.TrimSpace(region)}]
	return stats, ok
}

// IsDegraded reports whether provider/region is currently de-weighted.
func (e *QoeHealthEvaluator) IsDegraded(provider, region string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.degraded[qoeHealthKey{provider: strings.TrimSpace(provider), region: strings.TrimSpace(region)}]
}

// RecordBatch feeds sanitized events into the sliding window and notifies
// GslbHealthUpdater on healthy <-> degraded state transitions.
func (e *QoeHealthEvaluator) RecordBatch(ctx context.Context, events []*qoev1.QoeEvent) error {
	if e == nil || len(events) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.nowFn == nil {
		e.nowFn = time.Now
	}
	now := e.nowFn()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.samples == nil {
		e.samples = make(map[qoeHealthKey][]qoeSample)
	}
	if e.degraded == nil {
		e.degraded = make(map[qoeHealthKey]bool)
	}
	if e.stats == nil {
		e.stats = make(map[qoeHealthKey]QoeHealthStats)
	}

	affected := make(map[qoeHealthKey]struct{})
	for _, event := range events {
		if event == nil {
			continue
		}
		provider := strings.TrimSpace(event.GetCdnProvider())
		if provider == "" {
			continue
		}
		region := strings.TrimSpace(event.GetRegion())
		if region == "" || region == "*" || event.SessionId == "" || event.Kind != "" {
			continue
		}
		key := qoeHealthKey{provider: provider, region: region}
		at := now
		if event.GetTimestampMs() > 0 {
			at = time.UnixMilli(event.GetTimestampMs())
		}
		if at.After(now) {
			continue
		}
		e.samples[key] = append(e.samples[key], qoeSample{session: event.SessionId,
			at:      at,
			stalled: event.GetStallCount() > 0 || event.GetStallDurationMs() > 0,
			errored: event.GetErrorCode() != 0,
		})
		affected[key] = struct{}{}
	}

	var errs []error
	logger := e.logger
	if logger == nil {
		logger = slog.Default()
	}
	for key := range affected {
		e.pruneLocked(key, now)
		stats := e.computeLocked(key)
		e.stats[key] = stats
		if stats.Samples < e.minSamples {
			continue
		}
		shouldDegrade := stats.StallRate > e.stallThreshold || stats.ErrorRate > e.errorThreshold
		currentlyDegraded := e.degraded[key]
		if shouldDegrade == currentlyDegraded {
			continue
		}
		if e.updater == nil {
			e.degraded[key] = shouldDegrade
			stats.Degraded = shouldDegrade
			e.stats[key] = stats
			continue
		}
		req := &gslbv1.UpdateCdnHealthRequest{
			Provider:  key.provider,
			Region:    key.region,
			StallRate: stats.StallRate,
			ErrorRate: stats.ErrorRate,
			Degraded:  shouldDegrade,
		}
		if err := e.updater.UpdateCdnHealth(ctx, req); err != nil {
			logger.Warn("qoe health callback failed",
				"cdn_provider", key.provider,
				"region", key.region,
				"degraded", shouldDegrade,
				"error", err,
			)
			errs = append(errs, err)
			continue
		}
		e.degraded[key] = shouldDegrade
		stats.Degraded = shouldDegrade
		e.stats[key] = stats
	}
	return errors.Join(errs...)
}

func (e *QoeHealthEvaluator) pruneLocked(key qoeHealthKey, now time.Time) {
	list := e.samples[key]
	if len(list) == 0 {
		return
	}
	cutoff := now.Add(-e.window)
	kept := list[:0]
	for _, sample := range list {
		if sample.at.After(cutoff) {
			kept = append(kept, sample)
		}
	}
	if len(kept) == 0 {
		delete(e.samples, key)
		return
	}
	e.samples[key] = kept
}

func (e *QoeHealthEvaluator) computeLocked(key qoeHealthKey) QoeHealthStats {
	list := e.samples[key]
	stats := QoeHealthStats{
		CdnProvider: key.provider,
		Region:      key.region,
		Samples:     len(list),
		Degraded:    e.degraded[key],
	}
	if len(list) == 0 {
		return stats
	}
	unique := map[string]qoeSample{}
	for _, sample := range list {
		prev := unique[sample.session]
		sample.stalled = sample.stalled || prev.stalled
		sample.errored = sample.errored || prev.errored
		unique[sample.session] = sample
	}
	stats.Samples = len(unique)
	stalled := 0
	errored := 0
	for _, sample := range unique {
		if sample.stalled {
			stalled++
		}
		if sample.errored {
			errored++
		}
	}
	stats.StallRate = float64(stalled) / float64(stats.Samples)
	stats.ErrorRate = float64(errored) / float64(stats.Samples)
	return stats
}

// QoeUsecase sanitizes QoE batches, emits them to Kafka and feeds the health
// evaluator. It has no PostgreSQL dependency.
type QoeUsecase struct {
	producer  KafkaBatchProducer
	evaluator *QoeHealthEvaluator
	logger    *slog.Logger
	nowFn     func() time.Time
}

// NewQoeUsecase constructs a QoeUsecase.
func NewQoeUsecase(producer KafkaBatchProducer, evaluator *QoeHealthEvaluator) *QoeUsecase {
	return &QoeUsecase{
		producer:  producer,
		evaluator: evaluator,
		logger:    slog.Default(),
		nowFn:     time.Now,
	}
}

// WithLogger overrides the structured logger.
func (uc *QoeUsecase) WithLogger(logger *slog.Logger) *QoeUsecase {
	if logger != nil {
		uc.logger = logger
	}
	return uc
}

// WithClock overrides the clock used to fill missing event timestamps.
func (uc *QoeUsecase) WithClock(nowFn func() time.Time) *QoeUsecase {
	if nowFn != nil {
		uc.nowFn = nowFn
	}
	return uc
}

// ReportQoeBatch cleans dirty events, publishes the valid batch to Kafka and
// feeds the evaluator for the CDN auto-degradation closed loop.
func (uc *QoeUsecase) ReportQoeBatch(
	ctx context.Context,
	req *qoev1.ReportQoeBatchRequest,
) (*qoev1.ReportQoeBatchResponse, error) {
	if req == nil {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("request is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	nowFn := uc.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	if len(req.Events) > 128 {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("maximum 128 QoE events")
	}
	seen := map[[2]string]bool{}
	cleaned := make([]*qoev1.QoeEvent, 0, len(req.GetEvents()))
	for _, raw := range req.GetEvents() {
		event, ok := SanitizeQoeEvent(raw, now)
		if !ok {
			continue
		}
		if event.EventId != "" {
			key := [2]string{event.SessionId, event.EventId}
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		cleaned = append(cleaned, event)
	}
	if len(cleaned) == 0 {
		return &qoev1.ReportQoeBatchResponse{Accepted: 0}, nil
	}

	if uc.producer == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("qoe kafka batch producer is not configured")
	}
	if err := uc.producer.ProduceQoeBatch(ctx, QoeMetricsTopic, cleaned); err != nil {
		middleware.RecordKafkaPublishError(QoeMetricsTopic)
		return nil, commonv1.ErrorErrorReasonOverloaded("qoe kafka batch publish failed: %v", err)
	}
	for _, ev := range cleaned {
		playSec := float64(ev.GetPlayMs()) / 1000.0
		if playSec <= 0 {
			playSec = 10.0 // Default 10s heartbeat window when play_ms is omitted.
		}
		stallSec := float64(ev.GetStallDurationMs()) / 1000.0
		middleware.RecordQoeEvent(
			ev.GetCdnProvider(),
			ev.GetRegion(),
			playSec,
			stallSec,
			ev.GetErrorCode() != 0,
		)
	}
	if uc.evaluator != nil {
		if err := uc.evaluator.RecordBatch(ctx, cleaned); err != nil {
			logger := uc.logger
			if logger == nil {
				logger = slog.Default()
			}
			logger.Warn("qoe health evaluation callback failed", "error", err)
		}
	}
	return &qoev1.ReportQoeBatchResponse{Accepted: int32(len(cleaned))}, nil
}

// SanitizeQoeEvent validates and cleans one raw event. Missing resource_id or
// cdn_provider events are rejected; negative duration/error fields are clamped
// to zero and a missing timestamp is filled with now.
func SanitizeQoeEvent(raw *qoev1.QoeEvent, now time.Time) (*qoev1.QoeEvent, bool) {
	if raw == nil {
		return nil, false
	}
	resourceID := strings.TrimSpace(raw.GetResourceId())
	provider := strings.TrimSpace(raw.GetCdnProvider())
	if resourceID == "" || provider == "" {
		return nil, false
	}
	if now.IsZero() {
		now = time.Now()
	}
	timestampMs := raw.GetTimestampMs()
	if timestampMs <= 0 {
		timestampMs = now.UnixMilli()
	}
	if timestampMs > now.Add(30*time.Second).UnixMilli() || timestampMs < now.Add(-24*time.Hour).UnixMilli() {
		return nil, false
	}
	for _, v := range []string{raw.SessionId, raw.EventId, resourceID, provider, raw.Region, raw.Isp, raw.Codec, raw.PlayerKernel, raw.UserUid, raw.Kind} {
		if len(v) > 160 {
			return nil, false
		}
	}
	if raw.Kind != "" && (raw.Kind != "interval" || strings.TrimSpace(raw.SessionId) == "" || strings.TrimSpace(raw.EventId) == "" || raw.PlayMs < 0 || raw.PlayMs > 60000 || raw.StallDurationMs < 0 || raw.StallDurationMs > 60000-raw.PlayMs) {
		return nil, false
	}
	ttffMs := raw.GetTtffMs()
	if ttffMs < 0 {
		ttffMs = 0
	}
	stallCount := raw.GetStallCount()
	if stallCount < 0 {
		stallCount = 0
	}
	stallDurationMs := raw.GetStallDurationMs()
	if stallDurationMs < 0 {
		stallDurationMs = 0
	}
	errorCode := raw.GetErrorCode()
	if errorCode < 0 {
		errorCode = 0
	}
	return &qoev1.QoeEvent{
		SessionId: strings.TrimSpace(raw.GetSessionId()), EventId: strings.TrimSpace(raw.EventId), Kind: raw.Kind, PlayMs: raw.PlayMs,
		ResourceId:      resourceID,
		UserUid:         strings.TrimSpace(raw.GetUserUid()),
		CdnProvider:     provider,
		Region:          strings.TrimSpace(raw.GetRegion()),
		Isp:             strings.TrimSpace(raw.GetIsp()),
		PlayerKernel:    strings.TrimSpace(raw.GetPlayerKernel()),
		Codec:           strings.TrimSpace(raw.GetCodec()),
		TtffMs:          ttffMs,
		StallCount:      stallCount,
		StallDurationMs: stallDurationMs,
		ErrorCode:       errorCode,
		SwitchedCdn:     raw.GetSwitchedCdn(),
		TimestampMs:     timestampMs,
	}, true
}
