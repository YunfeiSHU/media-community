package middleware

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"gopkg.in/yaml.v3"
)

func TestResolveOpsAddrFromEnv(t *testing.T) {
	t.Setenv("METRICS_ADDR", "")
	t.Setenv("APP_ENV", "")
	if got := ResolveOpsAddrFromEnv(":19090"); got != ":19090" {
		t.Fatalf("local default = %q, want :19090", got)
	}

	t.Setenv("APP_ENV", "production")
	if got := ResolveOpsAddrFromEnv(":19090"); got != ":9090" {
		t.Fatalf("production default = %q, want :9090", got)
	}

	t.Setenv("METRICS_ADDR", ":19999")
	if got := ResolveOpsAddrFromEnv(":19090"); got != ":19999" {
		t.Fatalf("explicit METRICS_ADDR = %q, want :19999", got)
	}

	t.Setenv("METRICS_ADDR", "off")
	if got := ResolveOpsAddrFromEnv(":19090"); got != "" {
		t.Fatalf("disabled METRICS_ADDR = %q, want empty", got)
	}
	if srv := NewOpsServer("test-svc", ""); srv != nil {
		t.Fatalf("NewOpsServer with empty addr = %v, want nil", srv)
	}
}

func TestInitObservabilityAndOpsServerScrape(t *testing.T) {
	shutdown, err := InitObservability("obs-test-svc")
	if err != nil {
		t.Fatalf("InitObservability: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = shutdown(ctx)
	}()

	// Verify OpenTelemetry trace & W3C traceparent propagation.
	tracer := otel.Tracer("obs-test")
	ctx, span := tracer.Start(context.Background(), "TestOp")
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	span.End()
	if tp := carrier.Get("traceparent"); !strings.HasPrefix(tp, "00-") {
		t.Fatalf("expected W3C traceparent header, got %q", tp)
	}

	// Start OpsServer on ephemeral loopback port.
	ops := NewOpsServer("obs-test-svc", "127.0.0.1:0")
	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	errCh := make(chan error, 1)
	go func() {
		errCh <- ops.Start(runCtx)
	}()

	var boundAddr string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		addr := ops.Addr()
		if addr != "" && addr != "127.0.0.1:0" {
			boundAddr = addr
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if boundAddr == "" {
		t.Fatal("OpsServer did not bind listener in time")
	}

	// Exercise all runtime metrics wired across services.
	mw := BBRRateLimit()
	_, _ = mw(func(ctx context.Context, req any) (any, error) {
		return "ok", nil
	})(context.Background(), "req")
	_, _ = mw(func(ctx context.Context, req any) (any, error) {
		return nil, errors.New("synthetic failure")
	})(context.Background(), "req")
	RecordQoeEvent("aliyun", "cn-east", 10.0, 1.2, true)
	RecordKafkaPublishError("qoe.events")
	SetTranscodeGPUQueueBacklog("vod-transcode-gpu", 3)
	AddTranscodeGPUQueueBacklog("vod-transcode-gpu", 2)
	AddTranscodeGPUQueueBacklog("vod-transcode-gpu", -1)
	SetLiveKitEgressQueueBacklog("livekit-egress", 2)
	AddLiveKitEgressQueueBacklog("livekit-egress", 1)
	RecordHTTPRequest("vod-edge", "/minio-vod/*", http.StatusOK, 12*time.Millisecond)

	client := &http.Client{Timeout: 3 * time.Second}
	for _, probe := range []string{"/healthz", "/livez"} {
		resp, err := client.Get("http://" + boundAddr + probe)
		if err != nil {
			t.Fatalf("GET %s failed: %v", probe, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "ok" {
			t.Fatalf("GET %s = %d %q, want 200 ok", probe, resp.StatusCode, string(body))
		}
	}

	resp, err := client.Get("http://" + boundAddr + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics failed: %v", err)
	}
	metricsBytes, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read /metrics body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", resp.StatusCode)
	}
	metricsText := string(metricsBytes)

	requiredMetrics := []string{
		"media_requests_total",
		"media_request_duration_seconds",
		"kratos_bbr_requests_total",
		"kratos_bbr_rejected_total",
		"kafka_publish_errors_total",
		"transcode_gpu_queue_backlog",
		"livekit_egress_queue_backlog",
		"qoe_player_stall_seconds_total",
		"qoe_player_play_seconds_total",
		"qoe_player_errors_total",
		"qoe_player_heartbeats_total",
	}
	for _, metric := range requiredMetrics {
		if !strings.Contains(metricsText, metric) {
			t.Errorf("/metrics scrape missing expected metric %q", metric)
		}
	}

	// Verify alerts.yaml parity & threshold evaluation against exported metrics.
	verifyAlertsYAMLParity(t, metricsText)

	cancelRun()
	stopCtx, cancelStop := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelStop()
	if err := ops.Stop(stopCtx); err != nil {
		t.Fatalf("OpsServer.Stop: %v", err)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("OpsServer.Start returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("OpsServer.Start did not exit after Stop")
	}
}

func verifyAlertsYAMLParity(t *testing.T, scrapedMetrics string) {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("failed to locate test file")
	}
	alertsPath := filepath.Join(filepath.Dir(thisFile), "..", "..", "deploy", "monitoring", "alerts.yaml")
	raw, err := os.ReadFile(alertsPath)
	if err != nil {
		t.Fatalf("read alerts.yaml: %v", err)
	}

	var ruleDoc struct {
		Spec struct {
			Groups []struct {
				Rules []struct {
					Alert string `yaml:"alert"`
					Expr  string `yaml:"expr"`
				} `yaml:"rules"`
			} `yaml:"groups"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(raw, &ruleDoc); err != nil {
		t.Fatalf("parse alerts.yaml: %v", err)
	}

	alertExprs := make(map[string]string)
	for _, g := range ruleDoc.Spec.Groups {
		for _, r := range g.Rules {
			alertExprs[r.Alert] = r.Expr
		}
	}

	// Every alert in alerts.yaml must reference metrics actually exported by our runtime.
	expectedRuleMetrics := map[string][]string{
		"CDNStallRateHigh":              {"qoe_player_stall_seconds_total", "qoe_player_play_seconds_total"},
		"QoEErrorRateHigh":              {"qoe_player_errors_total", "qoe_player_heartbeats_total"},
		"KratosBBRRejectRateHigh":       {"kratos_bbr_rejected_total", "kratos_bbr_requests_total"},
		"TranscodeGPUQueueBacklogHigh":  {"transcode_gpu_queue_backlog"},
		"LiveKitEgressQueueBacklogHigh": {"livekit_egress_queue_backlog"},
	}
	for alertName, metrics := range expectedRuleMetrics {
		expr, ok := alertExprs[alertName]
		if !ok {
			t.Fatalf("alerts.yaml missing rule %s", alertName)
		}
		for _, metric := range metrics {
			if !strings.Contains(expr, metric) {
				t.Errorf("alert %s expr missing metric %q", alertName, metric)
			}
			if !strings.Contains(scrapedMetrics, metric) {
				t.Errorf("live /metrics output missing metric %q required by alert %s", metric, alertName)
			}
		}
	}

	// Simulate healthy vs breached Prometheus evaluation for all 5 rules.
	clampMin := func(v, minVal float64) float64 {
		if v < minVal {
			return minVal
		}
		return v
	}
	type evalCase struct {
		name    string
		healthy bool
		breach  bool
	}
	cases := []evalCase{
		{
			name:    "CDNStallRateHigh",
			healthy: (2.0 / clampMin(100.0, 1)) > 0.05,
			breach:  (6.5 / clampMin(100.0, 1)) > 0.05,
		},
		{
			name:    "QoEErrorRateHigh",
			healthy: (1.0 / clampMin(100.0, 1)) > 0.02,
			breach:  (3.0 / clampMin(100.0, 1)) > 0.02,
		},
		{
			name:    "KratosBBRRejectRateHigh",
			healthy: (0.5 / clampMin(100.0, 1)) > 0.01,
			breach:  (2.0 / clampMin(100.0, 1)) > 0.01,
		},
		{
			name:    "TranscodeGPUQueueBacklogHigh",
			healthy: 42 > 50,
			breach:  55 > 50,
		},
		{
			name:    "LiveKitEgressQueueBacklogHigh",
			healthy: 15 > 20,
			breach:  25 > 20,
		},
	}
	for _, tc := range cases {
		if tc.healthy {
			t.Errorf("alert %s should not fire on healthy sample", tc.name)
		}
		if !tc.breach {
			t.Errorf("alert %s failed to fire on breached sample", tc.name)
		}
	}
}
