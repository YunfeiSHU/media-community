package data

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClickHouseHeatProvider_QueryAndJSONEachRowParsing(t *testing.T) {
	type captured struct {
		method   string
		query    string
		user     string
		password string
		ok       bool
	}
	requests := make(chan captured, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		requests <- captured{
			method:   r.Method,
			query:    r.URL.Query().Get("query"),
			user:     user,
			password: password,
			ok:       ok,
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"video_id":"vid_hot","unique_sessions":80,"sample_count":500}
{"resource_id":"vid_alt","unique_sessions":60,"sample_count":100}
{"video_id":"vid_low","unique_sessions":10,"sample_count":20}
`))
	}))
	defer server.Close()

	provider, err := NewClickHouseHeatProvider(server.URL, "analytics", "secret")
	if err != nil {
		t.Fatalf("NewClickHouseHeatProvider failed: %v", err)
	}
	samples, err := provider.QueryHotVideos(context.Background(), time.Hour, 50)
	if err != nil {
		t.Fatalf("QueryHotVideos failed: %v", err)
	}
	if len(samples) != 2 {
		t.Fatalf("samples = %d, want 2: %+v", len(samples), samples)
	}
	if samples[0].VideoID != "vid_hot" || samples[0].UniqueSessions != 80 || samples[0].SampleCount != 500 {
		t.Fatalf("unexpected first sample: %+v", samples[0])
	}
	if samples[1].VideoID != "vid_alt" || samples[1].UniqueSessions != 60 || samples[1].SampleCount != 100 {
		t.Fatalf("unexpected second sample: %+v", samples[1])
	}
	req := <-requests
	if req.method != http.MethodPost {
		t.Fatalf("method = %s, want POST", req.method)
	}
	if !req.ok || req.user != "analytics" || req.password != "secret" {
		t.Fatalf("unexpected basic auth: ok=%v user=%q password=%q", req.ok, req.user, req.password)
	}
	for _, needle := range []string{
		"FROM qoe_player_metrics",
		"uniqExactIf(session_id, session_id != '')",
		"count() AS sample_count",
		"GROUP BY resource_id",
		"HAVING unique_sessions >= 50",
		"INTERVAL 3600 SECOND",
		"ORDER BY unique_sessions DESC",
		"FORMAT JSONEachRow",
	} {
		if !strings.Contains(req.query, needle) {
			t.Fatalf("clickhouse query missing %q:\n%s", needle, req.query)
		}
	}
}

func TestClickHouseHeatProvider_Errors(t *testing.T) {
	if _, err := NewClickHouseHeatProvider("", "", ""); err == nil {
		t.Fatalf("expected error for empty CLICKHOUSE_HTTP_URL")
	}
	t.Setenv("CLICKHOUSE_HTTP_URL", "")
	if _, err := NewClickHouseHeatProviderFromEnv(); err == nil {
		t.Fatalf("expected error for missing env CLICKHOUSE_HTTP_URL")
	}
	t.Setenv("CLICKHOUSE_HTTP_URL", "clickhouse:8123/")
	t.Setenv("CLICKHOUSE_USER", "u")
	t.Setenv("CLICKHOUSE_PASSWORD", "p")
	provider, err := NewClickHouseHeatProviderFromEnv()
	if err != nil {
		t.Fatalf("NewClickHouseHeatProviderFromEnv failed: %v", err)
	}
	if provider.baseURL != "http://clickhouse:8123" || provider.user != "u" || provider.password != "p" {
		t.Fatalf("unexpected provider config: %+v", provider)
	}

	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad sql", http.StatusBadRequest)
	}))
	defer failServer.Close()
	failing, err := NewClickHouseHeatProvider(failServer.URL, "", "")
	if err != nil {
		t.Fatalf("construct failing provider: %v", err)
	}
	if _, err := failing.QueryHotVideos(context.Background(), time.Hour, 10); err == nil {
		t.Fatalf("expected error for non-2xx ClickHouse response")
	}
	var nilProvider *ClickHouseHeatProvider
	if _, err := nilProvider.QueryHotVideos(context.Background(), time.Hour, 10); err == nil {
		t.Fatalf("expected error for nil provider")
	}
}

func TestBuildHeatUpgradeQuery_Defaults(t *testing.T) {
	query := BuildHeatUpgradeQuery(0, -1)
	if !strings.Contains(query, "INTERVAL 86400 SECOND") {
		t.Fatalf("default window query = %s", query)
	}
	if !strings.Contains(query, "HAVING unique_sessions >= 0") {
		t.Fatalf("negative minSessions should clamp to 0: %s", query)
	}
}
