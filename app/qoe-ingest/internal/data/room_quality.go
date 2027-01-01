package data

import (
	"context"
	"encoding/json"
	"fmt"
	q "github.com/media-project/media-project/api/qoe/v1"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// ReadRoomQuality uses only measured intervals. V1 summaries have no time denominator.
func (p *MemoryKafkaBatchProducer) ReadRoomQuality(ctx context.Context, resource string, from, to int64) (*q.RoomQualityResponse, error) {
	out := &q.RoomQualityResponse{Source: "memory"}
	sessions := map[string]bool{}
	seen := map[[2]string]bool{}
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, batch := range p.batches {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, e := range batch.Events {
			k := [2]string{e.SessionId, e.EventId}
			if e.ResourceId != resource || e.Kind != "interval" || e.TimestampMs < from || e.TimestampMs > to || seen[k] {
				continue
			}
			seen[k] = true
			sessions[e.SessionId] = sessions[e.SessionId] || e.ErrorCode != 0
			out.PlayMs += e.PlayMs
			out.StallMs += e.StallDurationMs
			out.LatestMs = max(out.LatestMs, e.TimestampMs)
			if e.TtffMs > 0 {
				out.Starts++
				out.TtffSumMs += e.TtffMs
			}
		}
	}
	out.Sessions = int32(len(sessions))
	for _, bad := range sessions {
		if bad {
			out.Errors++
		}
	}
	return out, nil
}

// Group before aggregating so Kafka redelivery does not double-count an interval.
const qualitySQL = `SELECT uniqExact(session_id) AS sessions, uniqExactIf(session_id,err!=0) AS errors,
 sum(played) AS play_ms, sum(stall) AS stall_ms, max(ts) AS latest_ms,
 countIf(ttff>0) AS starts, sum(ttff) AS ttff_sum_ms
 FROM (SELECT session_id,event_id,any(error_code) err,any(play_ms) played,
 any(stall_duration_ms) stall,any(ttff_ms) ttff,max(timestamp_ms) ts
 FROM qoe_player_metrics WHERE kind='interval' AND resource_id={resource:String}
 AND event_time >= now() - INTERVAL 4 MINUTE
 AND timestamp_ms BETWEEN {start:Int64} AND {end:Int64}
 GROUP BY session_id,event_id)
 SETTINGS output_format_json_quote_64bit_integers=0 FORMAT JSONEachRow`

func (c *ClickHouseQoeConsumer) ReadRoomQuality(ctx context.Context, resource string, from, to int64) (*q.RoomQualityResponse, error) {
	params := url.Values{"param_resource": {resource}, "param_start": {strconv.FormatInt(from, 10)}, "param_end": {strconv.FormatInt(to, 10)}}
	req, err := http.NewRequestWithContext(ctx, "POST", c.baseURL+"/?"+params.Encode(), strings.NewReader(qualitySQL))
	if err != nil {
		return nil, err
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.password)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("quality query status %d", resp.StatusCode)
	}
	out := &q.RoomQualityResponse{Source: "clickhouse"}
	if err = json.NewDecoder(resp.Body).Decode(out); err != nil {
		return nil, err
	}
	return out, nil
}
