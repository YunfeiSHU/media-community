#!/bin/sh
set -eu

MINIO_ENDPOINT="${MINIO_ENDPOINT:-http://minio:9000}"
MINIO_ACCESS_KEY="${MINIO_ACCESS_KEY:-${MINIO_ROOT_USER:-minioadmin}}"
MINIO_SECRET_KEY="${MINIO_SECRET_KEY:-${MINIO_ROOT_PASSWORD:-minioadmin}}"
RAW_BUCKET="${MINIO_RAW_BUCKET:-raw-upload}"
VOD_BUCKET="${MINIO_VOD_BUCKET:-vod-media}"
TMP_BUCKET="${TMP_CHUNKS_BUCKET:-tmp-chunks}"
RAW_RETENTION_DAYS="${RAW_RETENTION_DAYS:-7}"
RAW_TRANSCODED_RETENTION_DAYS="${RAW_TRANSCODED_RETENTION_DAYS:-1}"
TMP_CHUNKS_RETENTION_DAYS="${TMP_CHUNKS_RETENTION_DAYS:-1}"

echo "[minio-init] waiting for MinIO at ${MINIO_ENDPOINT}..."
attempt=0
while ! mc alias set local "${MINIO_ENDPOINT}" "${MINIO_ACCESS_KEY}" "${MINIO_SECRET_KEY}" >/dev/null 2>&1; do
  attempt=$((attempt + 1))
  if [ "${attempt}" -ge 30 ]; then
    echo "[minio-init] ERROR: MinIO did not become ready after 30 attempts" >&2
    exit 1
  fi
  sleep 1
done

echo "[minio-init] ensuring buckets: ${RAW_BUCKET} ${VOD_BUCKET} ${TMP_BUCKET}"
for bucket in "${RAW_BUCKET}" "${VOD_BUCKET}" "${TMP_BUCKET}"; do
  mc mb --ignore-existing "local/${bucket}" >/dev/null
done

reset_bucket_rules() {
  bucket="$1"
  # Best-effort removal keeps repeated `docker compose up` runs idempotent.
  mc ilm rule rm --all --force "local/${bucket}" >/dev/null 2>&1 || true
}

echo "[minio-init] applying lifecycle rules on ${RAW_BUCKET}"
reset_bucket_rules "${RAW_BUCKET}"
mc ilm rule add \
  --expire-days "${RAW_RETENTION_DAYS}" \
  --prefix "raw/" \
  "local/${RAW_BUCKET}" >/dev/null
mc ilm rule add \
  --expire-days "${RAW_TRANSCODED_RETENTION_DAYS}" \
  --prefix "raw/" \
  --tags "transcoded=true" \
  "local/${RAW_BUCKET}" >/dev/null
# AbortIncompleteMultipartUpload is supported by S3/MinIO lifecycle APIs; some
# mc releases may not expose the flag, so keep this opt-in best effort.
mc ilm rule add \
  --prefix "raw/" \
  --abort-incomplete-days 1 \
  "local/${RAW_BUCKET}" >/dev/null 2>&1 || \
  echo "[minio-init] note: abort-incomplete multipart flag unavailable in this mc build (skipped)"

echo "[minio-init] applying lifecycle rules on ${TMP_BUCKET}"
reset_bucket_rules "${TMP_BUCKET}"
mc ilm rule add \
  --expire-days "${TMP_CHUNKS_RETENTION_DAYS}" \
  "local/${TMP_BUCKET}" >/dev/null

echo "[minio-init] lifecycle initialization complete"
