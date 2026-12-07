package metrics

import (
	"bytes"
	"strings"
	"testing"
)

func TestRegistryWritePrometheusFormatsCounterGaugeHistogram(t *testing.T) {
	reg := NewRegistry()
	cnt := NewCounterVec(reg, "demo_requests_total", "Total demo requests", "method")
	cnt.Inc("GET")
	cnt.Add(2, "GET")

	g := NewGaugeVec(reg, "demo_active_conns", "Active connections", "node")
	g.Set(42, "edge-1")

	h := NewHistogramVec(reg, "demo_duration_seconds", "Duration histogram", []float64{0.1, 0.5, 1.0}, "op")
	h.Observe(0.2, "transcode")
	h.Observe(0.8, "transcode")

	var buf bytes.Buffer
	reg.WritePrometheus(&buf)
	out := buf.String()

	for _, want := range []string{
		"# TYPE demo_requests_total counter",
		`demo_requests_total{method="GET"} 3`,
		"# TYPE demo_active_conns gauge",
		`demo_active_conns{node="edge-1"} 42`,
		"# TYPE demo_duration_seconds histogram",
		`demo_duration_seconds_bucket{op="transcode",le="0.1"} 0`,
		`demo_duration_seconds_bucket{op="transcode",le="0.5"} 1`,
		`demo_duration_seconds_bucket{op="transcode",le="1"} 2`,
		`demo_duration_seconds_bucket{op="transcode",le="+Inf"} 2`,
		`demo_duration_seconds_count{op="transcode"} 2`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in metrics output:\n%s", want, out)
		}
	}
}
