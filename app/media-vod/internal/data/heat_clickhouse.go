package data

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/media-project/media-project/app/media-vod/internal/biz"
)

const defaultHeatQueryWindow = 24 * time.Hour

// ClickHouseHeatProvider queries qoe_player_metrics through the ClickHouse HTTP
// interface to aggregate per-video playback heat.
type ClickHouseHeatProvider struct {
	baseURL  string
	queryURL string
	user     string
	password string
	client   *http.Client
}

var _ biz.HeatMetricProvider = (*ClickHouseHeatProvider)(nil)

// NewClickHouseHeatProvider constructs a provider from an explicit URL and
// optional user/password credentials (defaulting to CLICKHOUSE_USER/PASSWORD
// environment variables when credentials are omitted).
func NewClickHouseHeatProvider(clickHouseURL string, credentials ...string) (*ClickHouseHeatProvider, error) {
	base := strings.TrimRight(strings.TrimSpace(clickHouseURL), "/")
	if base == "" {
		return nil, errors.New("heat clickhouse: CLICKHOUSE_HTTP_URL is required")
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	user := strings.TrimSpace(os.Getenv("CLICKHOUSE_USER"))
	password := os.Getenv("CLICKHOUSE_PASSWORD")
	if len(credentials) > 0 {
		user = strings.TrimSpace(credentials[0])
		password = ""
	}
	if len(credentials) > 1 {
		password = credentials[1]
	}
	return &ClickHouseHeatProvider{
		baseURL:  base,
		queryURL: base + "/?query=",
		user:     user,
		password: password,
		client:   &http.Client{Timeout: 15 * time.Second},
	}, nil
}

// NewClickHouseHeatProviderFromEnv constructs a provider from CLICKHOUSE_HTTP_URL,
// CLICKHOUSE_USER and CLICKHOUSE_PASSWORD.
func NewClickHouseHeatProviderFromEnv() (*ClickHouseHeatProvider, error) {
	return NewClickHouseHeatProvider(
		os.Getenv("CLICKHOUSE_HTTP_URL"),
		os.Getenv("CLICKHOUSE_USER"),
		os.Getenv("CLICKHOUSE_PASSWORD"),
	)
}

// BuildHeatUpgradeQuery renders the ClickHouse JSONEachRow query used to find
// hot videos in the trailing window.
func BuildHeatUpgradeQuery(window time.Duration, minSessions int64) string {
	if window <= 0 {
		window = defaultHeatQueryWindow
	}
	if minSessions < 0 {
		minSessions = 0
	}
	windowSeconds := int64(window / time.Second)
	if windowSeconds <= 0 {
		windowSeconds = 1
	}
	return fmt.Sprintf(`SELECT
    resource_id AS video_id,
    uniqExactIf(session_id, session_id != '') AS unique_sessions,
    count() AS sample_count
FROM qoe_player_metrics
WHERE event_time >= now() - INTERVAL %d SECOND
    AND resource_id != '' AND NOT startsWith(resource_id, 'live:')
GROUP BY resource_id
HAVING unique_sessions >= %d
ORDER BY unique_sessions DESC
FORMAT JSONEachRow`, windowSeconds, minSessions)
}

type clickHouseHeatRow struct {
	VideoID        string `json:"video_id"`
	ResourceID     string `json:"resource_id"`
	UniqueSessions int64  `json:"unique_sessions"`
	Sessions       int64  `json:"sessions"`
	SampleCount    int64  `json:"sample_count"`
	Count          int64  `json:"count"`
}

// QueryHotVideos aggregates unique playback sessions and sample counts per
// resource_id from qoe_player_metrics and returns videos meeting minSessions.
func (p *ClickHouseHeatProvider) QueryHotVideos(ctx context.Context, window time.Duration, minSessions int64) ([]biz.VideoHeatSample, error) {
	if p == nil {
		return nil, errors.New("heat clickhouse: provider is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	query := BuildHeatUpgradeQuery(window, minSessions)
	endpoint := p.queryURL + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("heat clickhouse: build query request: %w", err)
	}
	if p.user != "" {
		req.SetBasicAuth(p.user, p.password)
	}
	client := p.client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("heat clickhouse: query: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("heat clickhouse: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("heat clickhouse: query failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return decodeHeatJSONEachRow(body, minSessions)
}

func decodeHeatJSONEachRow(body []byte, minSessions int64) ([]biz.VideoHeatSample, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	samples := make([]biz.VideoHeatSample, 0)
	for {
		var row clickHouseHeatRow
		err := decoder.Decode(&row)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("heat clickhouse: decode JSONEachRow: %w", err)
		}
		videoID := strings.TrimSpace(row.VideoID)
		if videoID == "" {
			videoID = strings.TrimSpace(row.ResourceID)
		}
		videoID = strings.TrimPrefix(videoID, "vod:")
		if videoID == "" {
			continue
		}
		if minSessions > 0 && row.UniqueSessions < minSessions {
			if row.Sessions < minSessions {
				continue
			}
			row.UniqueSessions = row.Sessions
		}
		if row.UniqueSessions < row.Sessions {
			row.UniqueSessions = row.Sessions
		}
		if row.SampleCount <= 0 && row.Count > 0 {
			row.SampleCount = row.Count
		}
		samples = append(samples, biz.VideoHeatSample{
			VideoID:        videoID,
			UniqueSessions: row.UniqueSessions,
			SampleCount:    row.SampleCount,
		})
	}
	return samples, nil
}
