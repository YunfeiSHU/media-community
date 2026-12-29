-- Read only. No GSLB action is triggered by this view.
-- Session error ratio is all-cause. It must not be treated as CDN fault attribution.
CREATE VIEW IF NOT EXISTS v_qoe_shadow_3m AS
SELECT
    cdn_provider, region, media_type,
    uniqExact(session_id) AS sessions,
    uniqExact(resource_id) AS resources,
    max(ts) AS latest_ms,
    sum(played + stalled) AS observed_ms,
    sum(stalled) / nullIf(sum(played + stalled), 0) AS stall_ratio,
    uniqExactIf(session_id, failed) / nullIf(uniqExact(session_id), 0) AS error_ratio,
    multiIf(
        max(ts) < toUnixTimestamp64Milli(now64(3)) - 30000, 'stale',
        uniqExact(session_id) < 20 OR uniqExact(resource_id) < 2 OR sum(played + stalled) = 0, 'insufficient',
        'observe'
    ) AS coverage
FROM (
    SELECT
        resource_id, session_id, event_id,
        if(startsWith(resource_id, 'live:'), 'live', 'vod') AS media_type,
        any(qoe_player_metrics.cdn_provider) AS cdn_provider, any(qoe_player_metrics.region) AS region,
        max(timestamp_ms) AS ts, any(play_ms) AS played,
        toInt64(any(stall_duration_ms)) AS stalled, any(error_code) != 0 AS failed
    FROM qoe_player_metrics
    WHERE kind = 'interval' AND session_id != '' AND event_id != ''
      AND (startsWith(resource_id, 'live:') OR startsWith(resource_id, 'vod:'))
      AND qoe_player_metrics.region NOT IN ('', '*')
      AND qoe_player_metrics.cdn_provider NOT IN ('', 'minio', 'srs', 'local', 'demo')
      AND timestamp_ms BETWEEN toUnixTimestamp64Milli(now64(3)) - 180000 AND toUnixTimestamp64Milli(now64(3))
      AND event_time >= now() - INTERVAL 4 MINUTE
    GROUP BY resource_id, session_id, event_id
)
GROUP BY cdn_provider, region, media_type;
