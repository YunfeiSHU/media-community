package middleware

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	kratoserrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/transport"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
)

var (
	metricsServiceMu sync.RWMutex
	metricsService   = "media-service"

	// Standard RED metrics exported by every Kratos service.
	mediaRequestsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "media_requests_total",
		Help: "Total number of RPC/HTTP requests handled by media platform services.",
	}, []string{"service", "kind", "operation", "code"})

	mediaRequestDurationSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "media_request_duration_seconds",
		Help:    "Request latency distribution in seconds.",
		Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.2, 0.5, 1.0, 2.5, 5.0},
	}, []string{"service", "kind", "operation"})

	// BBR adaptive overload limiter metrics referenced by deploy/monitoring/alerts.yaml.
	kratosBBRRequestsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "kratos_bbr_requests_total",
		Help: "Total requests evaluated by Kratos BBR overload limiter.",
	}, []string{"service", "operation"})

	kratosBBRRejectedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "kratos_bbr_rejected_total",
		Help: "Total requests rejected by Kratos BBR overload limiter.",
	}, []string{"service", "operation"})

	// Kafka production/consumption error metric.
	kafkaPublishErrorsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "kafka_publish_errors_total",
		Help: "Total Kafka publish failures.",
	}, []string{"service", "topic"})

	// GPU queue backlog metrics referenced by deploy/monitoring/alerts.yaml.
	transcodeGPUQueueBacklog = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "transcode_gpu_queue_backlog",
		Help: "Pending GPU VOD transcode tasks in the Temporal/Kafka queue.",
	}, []string{"queue"})

	livekitEgressQueueBacklog = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "livekit_egress_queue_backlog",
		Help: "Pending LiveKit Egress GPU composition tasks.",
	}, []string{"queue"})

	// Player QoE metrics referenced by deploy/monitoring/alerts.yaml.
	qoePlayerStallSecondsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "qoe_player_stall_seconds_total",
		Help: "Total player stall duration in seconds by CDN provider and region.",
	}, []string{"cdn_provider", "region"})

	qoePlayerPlaySecondsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "qoe_player_play_seconds_total",
		Help: "Total player active playback duration in seconds by CDN provider and region.",
	}, []string{"cdn_provider", "region"})

	qoePlayerErrorsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "qoe_player_errors_total",
		Help: "Total player playback error events by CDN provider and region.",
	}, []string{"cdn_provider", "region"})

	qoePlayerHeartbeatsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "qoe_player_heartbeats_total",
		Help: "Total player QoE heartbeat/interval samples by CDN provider and region.",
	}, []string{"cdn_provider", "region"})
)

func currentServiceName() string {
	metricsServiceMu.RLock()
	name := metricsService
	metricsServiceMu.RUnlock()
	if name == "" {
		return "media-service"
	}
	return name
}

// SetServiceName configures the service label for process-wide RED/BBR metrics.
func SetServiceName(name string) {
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		metricsServiceMu.Lock()
		metricsService = trimmed
		metricsServiceMu.Unlock()
	}
}

// InitObservability initializes the process-wide OpenTelemetry TracerProvider
// with W3C TraceContext propagation and configures the Prometheus service label.
func InitObservability(serviceName string) (shutdown func(context.Context) error, err error) {
	name := strings.TrimSpace(serviceName)
	if envName := strings.TrimSpace(os.Getenv("OTEL_SERVICE_NAME")); envName != "" {
		name = envName
	}
	if name == "" {
		name = "media-service"
	}
	SetServiceName(name)

	res := resource.NewWithAttributes(
		semconv.SchemaURL,
		semconv.ServiceName(name),
	)
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.AlwaysSample())),
	)
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	return tp.Shutdown, nil
}

// RecordQoeEvent updates the four Prometheus counters scraped by alerts.yaml
// (CDNStallRateHigh and QoEErrorRateHigh) labeled by (cdn_provider, region).
func RecordQoeEvent(cdnProvider, region string, playSeconds, stallSeconds float64, hasError bool) {
	provider := strings.TrimSpace(cdnProvider)
	if provider == "" {
		provider = "unknown"
	}
	reg := strings.TrimSpace(region)
	if reg == "" {
		reg = "unknown"
	}
	qoePlayerHeartbeatsTotal.WithLabelValues(provider, reg).Inc()
	if playSeconds > 0 {
		qoePlayerPlaySecondsTotal.WithLabelValues(provider, reg).Add(playSeconds)
	}
	if stallSeconds > 0 {
		qoePlayerStallSecondsTotal.WithLabelValues(provider, reg).Add(stallSeconds)
	}
	if hasError {
		qoePlayerErrorsTotal.WithLabelValues(provider, reg).Inc()
	}
}

// RecordKafkaPublishError increments the Kafka failure counter.
func RecordKafkaPublishError(topic string) {
	kafkaPublishErrorsTotal.WithLabelValues(currentServiceName(), strings.TrimSpace(topic)).Inc()
}

// SetTranscodeGPUQueueBacklog publishes the pending GPU transcode backlog gauge.
func SetTranscodeGPUQueueBacklog(queue string, backlog float64) {
	if strings.TrimSpace(queue) == "" {
		queue = "vod-transcode-gpu"
	}
	if backlog < 0 {
		backlog = 0
	}
	transcodeGPUQueueBacklog.WithLabelValues(queue).Set(backlog)
}

var (
	backlogMu          sync.Mutex
	transcodeBacklogs  = make(map[string]float64)
	egressBacklogs     = make(map[string]float64)
)

// AddTranscodeGPUQueueBacklog adjusts the transcode queue gauge by delta,
// clamping at zero so concurrent workers never report negative depth.
func AddTranscodeGPUQueueBacklog(queue string, delta float64) {
	if strings.TrimSpace(queue) == "" {
		queue = "vod-transcode-gpu"
	}
	backlogMu.Lock()
	next := transcodeBacklogs[queue] + delta
	if next < 0 {
		next = 0
	}
	transcodeBacklogs[queue] = next
	backlogMu.Unlock()
	transcodeGPUQueueBacklog.WithLabelValues(queue).Set(next)
}

// SetLiveKitEgressQueueBacklog publishes the pending LiveKit Egress GPU backlog gauge.
func SetLiveKitEgressQueueBacklog(queue string, backlog float64) {
	if strings.TrimSpace(queue) == "" {
		queue = "livekit-egress"
	}
	if backlog < 0 {
		backlog = 0
	}
	backlogMu.Lock()
	egressBacklogs[queue] = backlog
	backlogMu.Unlock()
	livekitEgressQueueBacklog.WithLabelValues(queue).Set(backlog)
}

// AddLiveKitEgressQueueBacklog adjusts the LiveKit Egress queue gauge by delta,
// clamping at zero.
func AddLiveKitEgressQueueBacklog(queue string, delta float64) {
	if strings.TrimSpace(queue) == "" {
		queue = "livekit-egress"
	}
	backlogMu.Lock()
	next := egressBacklogs[queue] + delta
	if next < 0 {
		next = 0
	}
	egressBacklogs[queue] = next
	backlogMu.Unlock()
	livekitEgressQueueBacklog.WithLabelValues(queue).Set(next)
}

// RecordHTTPRequest records RED metrics for standalone HTTP/H3 edge servers
// (such as vod-edge) that do not route through Kratos middleware.
func RecordHTTPRequest(service, operation string, statusCode int, duration time.Duration) {
	svc := strings.TrimSpace(service)
	if svc == "" {
		svc = currentServiceName()
	}
	op := strings.TrimSpace(operation)
	if op == "" {
		op = "/"
	}
	code := strconv.Itoa(statusCode)
	if statusCode <= 0 {
		code = "200"
	}
	mediaRequestsTotal.WithLabelValues(svc, "http", op, code).Inc()
	mediaRequestDurationSeconds.WithLabelValues(svc, "http", op).Observe(duration.Seconds())
}

func recordRequestObservability(ctx context.Context, start time.Time, err error, bbrRejected bool) {
	svc := currentServiceName()
	kind := "internal"
	op := "unknown"
	if tr, ok := transport.FromServerContext(ctx); ok {
		kind = tr.Kind().String()
		if o := strings.TrimSpace(tr.Operation()); o != "" {
			op = o
		}
	}
	code := "200"
	if err != nil {
		if se := kratoserrors.FromError(err); se != nil {
			code = strconv.Itoa(int(se.Code))
		} else {
			code = "500"
		}
	}
	mediaRequestsTotal.WithLabelValues(svc, kind, op, code).Inc()
	mediaRequestDurationSeconds.WithLabelValues(svc, kind, op).Observe(time.Since(start).Seconds())
	kratosBBRRequestsTotal.WithLabelValues(svc, op).Inc()
	if bbrRejected {
		kratosBBRRejectedTotal.WithLabelValues(svc, op).Inc()
	}
}

func startRequestSpan(ctx context.Context) (context.Context, trace.Span) {
	op := "request"
	kind := "internal"
	if tr, ok := transport.FromServerContext(ctx); ok {
		kind = tr.Kind().String()
		if o := strings.TrimSpace(tr.Operation()); o != "" {
			op = o
		}
	}
	tracer := otel.Tracer("github.com/media-project/media-project/" + currentServiceName())
	return tracer.Start(ctx, op, trace.WithAttributes(
		attribute.String("rpc.system", kind),
		attribute.String("service.name", currentServiceName()),
	))
}

func finishRequestSpan(span trace.Span, err error) {
	if span == nil {
		return
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	} else {
		span.SetStatus(codes.Ok, "")
	}
	span.End()
}

// ResolveOpsAddrFromEnv returns the Prometheus/probe bind address for serviceName.
// Explicit METRICS_ADDR always wins ("off"/"disabled" disables the ops server).
// Non-local environments default to ":9090" matching K8s manifests; local mode
// uses defaultLocalAddr so multiple services can run side-by-side on one host.
func ResolveOpsAddrFromEnv(defaultLocalAddr string) string {
	if raw := strings.TrimSpace(os.Getenv("METRICS_ADDR")); raw != "" {
		lower := strings.ToLower(raw)
		if lower == "off" || lower == "disabled" || lower == "none" {
			return ""
		}
		return raw
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) {
	case "production", "prod", "staging":
		return ":9090"
	default:
		return strings.TrimSpace(defaultLocalAddr)
	}
}

var _ transport.Server = (*OpsServer)(nil)

// OpsServer serves /metrics (Prometheus), /healthz, and /livez on a dedicated
// operational port (default :9090 in K8s) as a Kratos transport.Server.
type OpsServer struct {
	serviceName string
	addr        string
	server      *http.Server
	mu          sync.Mutex
	listener    net.Listener
}

// NewOpsServer constructs an OpsServer for serviceName bound to addr.
// Passing an empty addr returns nil (nil-safe when appending to Kratos servers).
func NewOpsServer(serviceName, addr string) *OpsServer {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/livez", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return &OpsServer{
		serviceName: strings.TrimSpace(serviceName),
		addr:        addr,
		server: &http.Server{
			Addr:              addr,
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
		},
	}
}

// Addr returns the bound network address after Start has opened its listener.
func (s *OpsServer) Addr() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil {
		return s.listener.Addr().String()
	}
	return s.addr
}

// Start binds the TCP listener and serves /metrics, /healthz, and /livez.
func (s *OpsServer) Start(ctx context.Context) error {
	if s == nil || s.server == nil {
		return nil
	}
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.listener = ln
	s.mu.Unlock()
	// Prime service baseline metric series so Prometheus always sees the service.
	if s.serviceName != "" {
		SetServiceName(s.serviceName)
		kratosBBRRequestsTotal.WithLabelValues(s.serviceName, "startup").Add(0)
		kratosBBRRejectedTotal.WithLabelValues(s.serviceName, "startup").Add(0)
	}
	go func() {
		if ctx == nil {
			return
		}
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.server.Shutdown(shutCtx)
	}()
	err = s.server.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Stop gracefully shuts down the ops HTTP server.
func (s *OpsServer) Stop(ctx context.Context) error {
	if s == nil || s.server == nil {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
	}
	err := s.server.Shutdown(ctx)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
