#!/usr/bin/env bash
#
# SRS + LiveKit load test wrapper for REQ-4.4.
# Integrates ossrs/srs-bench (RTMP publish + HTTP-FLV/HLS high-concurrency pull)
# and livekit-cli load-test (link-mic simulation).
#
# Usage:
#   SRS_PUSH_DOMAIN=rtmp://127.0.0.1:1935 \
#   SRS_HTTP_DOMAIN=http://127.0.0.1:8080 \
#   ROOM=bench_room \
#   FLV_CONCURRENCY=10000 \
#   HLS_CONCURRENCY=10000 \
#   ./scripts/loadtest/srs-livekit-bench.sh
#
# Set DRY_RUN=1 to print the planned commands without executing them.

set -euo pipefail

# SRS / ossrs/srs-bench parameters.
SRS_BENCH_MODE="${SRS_BENCH_MODE:-docker}" # docker | local
SRS_BENCH_IMAGE="${SRS_BENCH_IMAGE:-ossrs/srs:sb}"
SRS_BENCH_BIN_DIR="${SRS_BENCH_BIN_DIR:-./objs}"
SRS_PUSH_DOMAIN="${SRS_PUSH_DOMAIN:-rtmp://127.0.0.1:1935}"
SRS_HTTP_DOMAIN="${SRS_HTTP_DOMAIN:-http://127.0.0.1:8080}"
SRS_APP="${SRS_APP:-live}"
ROOM="${ROOM:-bench_room}"
SRS_STREAM="${SRS_STREAM:-$ROOM}"
SRS_STREAM_KEY="${SRS_STREAM_KEY:-dev_stream_key}"

PUBLISH_CONCURRENCY="${PUBLISH_CONCURRENCY:-1}"
CONCURRENCY="${CONCURRENCY:-10000}"
FLV_CONCURRENCY="${FLV_CONCURRENCY:-$CONCURRENCY}"
HLS_CONCURRENCY="${HLS_CONCURRENCY:-$CONCURRENCY}"
SRS_BENCH_DURATION="${SRS_BENCH_DURATION:-60}"

# LiveKit / livekit-cli load-test parameters.
LIVEKIT_CLI_BIN="${LIVEKIT_CLI_BIN:-livekit-cli}"
LIVEKIT_URL="${LIVEKIT_URL:-ws://127.0.0.1:7880}"
LIVEKIT_API_KEY="${LIVEKIT_API_KEY:-devkey}"
LIVEKIT_API_SECRET="${LIVEKIT_API_SECRET:-devsecret_local_only_must_be_at_least_32_chars}"
LIVEKIT_ROOM="${LIVEKIT_ROOM:-$ROOM}"
LIVEKIT_PUBLISHERS="${LIVEKIT_PUBLISHERS:-2}"
LIVEKIT_SUBSCRIBERS="${LIVEKIT_SUBSCRIBERS:-5000}"
LIVEKIT_LOAD_DURATION="${LIVEKIT_LOAD_DURATION:-${SRS_BENCH_DURATION}s}"

DRY_RUN="${DRY_RUN:-0}"

log() {
  printf '[srs-livekit-bench] %s\n' "$*"
}

require_positive_int() {
  local name="$1" value="$2"
  case "$value" in
    ''|*[!0-9]*)
      printf 'invalid %s: %s (must be a positive integer)\n' "$name" "$value" >&2
      exit 2
      ;;
  esac
  if [ "$value" -le 0 ]; then
    printf 'invalid %s: %s (must be > 0)\n' "$name" "$value" >&2
    exit 2
  fi
}

run_for() {
  local duration="$1"
  shift
  if [ "$DRY_RUN" = "1" ]; then
    printf '[dry-run] duration=%ss cmd=' "$duration"
    printf '%q ' "$@"
    printf '\n'
    return 0
  fi
  "$@" &
  local pid=$!
  sleep "$duration"
  if kill -0 "$pid" 2>/dev/null; then
    kill -INT "$pid" 2>/dev/null || true
  fi
  wait "$pid" 2>/dev/null || true
}

build_srs_bench_cmd() {
  local binary="$1"
  shift
  if [ "$SRS_BENCH_MODE" = "docker" ]; then
    SRS_BENCH_CMD=(docker run --rm --network=host "$SRS_BENCH_IMAGE" "./objs/$binary" "$@")
  else
    SRS_BENCH_CMD=("$SRS_BENCH_BIN_DIR/$binary" "$@")
  fi
}

check_prerequisites() {
  if [ "$DRY_RUN" = "1" ]; then
    return 0
  fi
  case "$SRS_BENCH_MODE" in
    docker)
      command -v docker >/dev/null 2>&1 || {
        printf 'docker is required when SRS_BENCH_MODE=docker\n' >&2
        exit 127
      }
      ;;
    local)
      [ -x "$SRS_BENCH_BIN_DIR/sb_rtmp_publish" ] || {
        printf 'missing executable %s/sb_rtmp_publish (build ossrs/srs-bench first)\n' "$SRS_BENCH_BIN_DIR" >&2
        exit 127
      }
      [ -x "$SRS_BENCH_BIN_DIR/sb_http_load" ] || {
        printf 'missing executable %s/sb_http_load\n' "$SRS_BENCH_BIN_DIR" >&2
        exit 127
      }
      [ -x "$SRS_BENCH_BIN_DIR/sb_hls_load" ] || {
        printf 'missing executable %s/sb_hls_load\n' "$SRS_BENCH_BIN_DIR" >&2
        exit 127
      }
      ;;
    *)
      printf 'unsupported SRS_BENCH_MODE=%s (use docker or local)\n' "$SRS_BENCH_MODE" >&2
      exit 2
      ;;
  esac
  command -v "$LIVEKIT_CLI_BIN" >/dev/null 2>&1 || {
    printf '%s is required for LiveKit load-test\n' "$LIVEKIT_CLI_BIN" >&2
    exit 127
  }
}

main() {
  require_positive_int "PUBLISH_CONCURRENCY" "$PUBLISH_CONCURRENCY"
  require_positive_int "FLV_CONCURRENCY" "$FLV_CONCURRENCY"
  require_positive_int "HLS_CONCURRENCY" "$HLS_CONCURRENCY"
  require_positive_int "SRS_BENCH_DURATION" "$SRS_BENCH_DURATION"
  require_positive_int "LIVEKIT_SUBSCRIBERS" "$LIVEKIT_SUBSCRIBERS"
  require_positive_int "LIVEKIT_PUBLISHERS" "$LIVEKIT_PUBLISHERS"

  check_prerequisites

  local push_url="${SRS_PUSH_DOMAIN}/${SRS_APP}/${SRS_STREAM}?key=${SRS_STREAM_KEY}"
  local flv_url="${SRS_HTTP_DOMAIN}/${SRS_APP}/${SRS_STREAM}.flv"
  local hls_url="${SRS_HTTP_DOMAIN}/${SRS_APP}/${SRS_STREAM}.m3u8"

  log "room=${ROOM} stream=${SRS_APP}/${SRS_STREAM} publish=${PUBLISH_CONCURRENCY}"
  log "HTTP-FLV concurrency=${FLV_CONCURRENCY} HLS concurrency=${HLS_CONCURRENCY} duration=${SRS_BENCH_DURATION}s"

  log "stage 1/4: RTMP publish via ossrs/srs-bench sb_rtmp_publish"
  build_srs_bench_cmd sb_rtmp_publish -c "$PUBLISH_CONCURRENCY" -r "$push_url"
  run_for "$SRS_BENCH_DURATION" "${SRS_BENCH_CMD[@]}"

  log "stage 2/4: HTTP-FLV high-concurrency pull via ossrs/srs-bench sb_http_load"
  build_srs_bench_cmd sb_http_load -c "$FLV_CONCURRENCY" -r "$flv_url"
  run_for "$SRS_BENCH_DURATION" "${SRS_BENCH_CMD[@]}"

  log "stage 3/4: HLS high-concurrency pull via ossrs/srs-bench sb_hls_load"
  build_srs_bench_cmd sb_hls_load -c "$HLS_CONCURRENCY" -r "$hls_url"
  run_for "$SRS_BENCH_DURATION" "${SRS_BENCH_CMD[@]}"

  log "stage 4/4: LiveKit link-mic load via ${LIVEKIT_CLI_BIN} load-test"
  local livekit_cmd=(
    "$LIVEKIT_CLI_BIN" load-test
    --url "$LIVEKIT_URL"
    --api-key "$LIVEKIT_API_KEY"
    --api-secret "$LIVEKIT_API_SECRET"
    --room "$LIVEKIT_ROOM"
    --publishers "$LIVEKIT_PUBLISHERS"
    --subscribers "$LIVEKIT_SUBSCRIBERS"
    --duration "$LIVEKIT_LOAD_DURATION"
  )
  if [ -n "${LIVEKIT_LOAD_TEST_EXTRA_ARGS:-}" ]; then
    read -r -a extra_args <<< "$LIVEKIT_LOAD_TEST_EXTRA_ARGS"
    livekit_cmd+=("${extra_args[@]}")
  fi
  if [ "$DRY_RUN" = "1" ]; then
    printf '[dry-run] cmd='
    printf '%q ' "${livekit_cmd[@]}"
    printf '\n'
  else
    "${livekit_cmd[@]}"
  fi

  log "completed load test stages"
}

main "$@"
