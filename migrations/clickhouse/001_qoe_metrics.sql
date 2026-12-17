-- REQ-4.1: QoE raw playback metrics and minute-level CDN aggregation.
-- Raw table: one row per sanitized QoeEvent delivered through Kafka topic
-- "qoe.player.metrics". Partitioned by day and auto-expired after 30 days.

CREATE TABLE IF NOT EXISTS qoe_player_metrics
(
    event_time DateTime64(3) DEFAULT now64(3),
    session_id String DEFAULT '',
    resource_id String,
    user_uid String DEFAULT '',
    cdn_provider LowCardinality(String),
    region LowCardinality(String) DEFAULT '',
    isp LowCardinality(String) DEFAULT '',
    player_kernel LowCardinality(String) DEFAULT '',
    codec LowCardinality(String) DEFAULT '',
    ttff_ms UInt64 DEFAULT 0,
    stall_count UInt32 DEFAULT 0,
    stall_duration_ms UInt64 DEFAULT 0,
    error_code Int32 DEFAULT 0,
    switched_cdn UInt8 DEFAULT 0,
    timestamp_ms Int64 DEFAULT 0
)
ENGINE = MergeTree
PARTITION BY toYYYYMMDD(event_time)
ORDER BY (cdn_provider, region, isp, player_kernel, codec, event_time)
TTL toDateTime(event_time) + INTERVAL 30 DAY
SETTINGS index_granularity = 8192;

-- Minute-level aggregation target table. P95/avg TTFF are stored as aggregate
-- states so the materialized view can be merged incrementally and queried
-- with quantileMerge/avgMerge. Counts use SimpleAggregateFunction(sum, ...) so
-- merging partial minute rows never loses samples.

CREATE TABLE IF NOT EXISTS qoe_cdn_1m
(
    event_minute DateTime,
    cdn_provider LowCardinality(String),
    region LowCardinality(String),
    isp LowCardinality(String),
    player_kernel LowCardinality(String),
    codec LowCardinality(String),
    sample_count SimpleAggregateFunction(sum, UInt64),
    stall_samples SimpleAggregateFunction(sum, UInt64),
    error_samples SimpleAggregateFunction(sum, UInt64),
    ttff_p95_state AggregateFunction(quantile(0.95), UInt64),
    ttff_avg_state AggregateFunction(avg, UInt64)
)
ENGINE = AggregatingMergeTree
PARTITION BY toYYYYMMDD(event_minute)
ORDER BY (event_minute, cdn_provider, region, isp, player_kernel, codec)
TTL event_minute + INTERVAL 30 DAY;

-- Incremental minute-level aggregation by CDN provider, region, ISP, player
-- kernel and codec. A sample counts as stalled when either stall_count > 0 or
-- stall_duration_ms > 0, and as errored when error_code != 0.
CREATE MATERIALIZED VIEW IF NOT EXISTS mv_qoe_cdn_1m
TO qoe_cdn_1m
AS
SELECT
    toStartOfMinute(event_time) AS event_minute,
    cdn_provider,
    region,
    isp,
    player_kernel,
    codec,
    count() AS sample_count,
    countIf(stall_count > 0 OR stall_duration_ms > 0) AS stall_samples,
    countIf(error_code != 0) AS error_samples,
    quantileState(0.95)(ttff_ms) AS ttff_p95_state,
    avgState(ttff_ms) AS ttff_avg_state
FROM qoe_player_metrics
GROUP BY event_minute, cdn_provider, region, isp, player_kernel, codec;

-- Query view exposing final minute-level metrics with P95/avg TTFF and
-- stall_rate/error_rate used by the CDN auto-degradation loop.
CREATE VIEW IF NOT EXISTS v_qoe_cdn_1m_rates AS
SELECT
    event_minute,
    cdn_provider,
    region,
    isp,
    player_kernel,
    codec,
    sample_count,
    stall_samples,
    error_samples,
    if(sample_count = 0, 0, stall_samples / sample_count) AS stall_rate,
    if(sample_count = 0, 0, error_samples / sample_count) AS error_rate,
    ttff_p95_ms,
    ttff_avg_ms
FROM (
    SELECT
        event_minute,
        cdn_provider,
        region,
        isp,
        player_kernel,
        codec,
        sum(sample_count) AS sample_count,
        sum(stall_samples) AS stall_samples,
        sum(error_samples) AS error_samples,
        quantileMerge(0.95)(ttff_p95_state) AS ttff_p95_ms,
        avgMerge(ttff_avg_state) AS ttff_avg_ms
    FROM qoe_cdn_1m
    GROUP BY event_minute, cdn_provider, region, isp, player_kernel, codec
);
