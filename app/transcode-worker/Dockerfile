# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS builder
WORKDIR /src

RUN apk add --no-cache ca-certificates git

COPY go.mod go.sum ./
RUN go mod download

COPY api ./api
COPY pkg ./pkg
COPY app/transcode-worker ./app/transcode-worker

RUN CGO_ENABLED=0 GOOS=linux go build -o /out/transcode-worker ./app/transcode-worker/cmd/transcode-worker

FROM alpine:3.21
RUN apk add --no-cache ffmpeg ca-certificates tzdata \
 && adduser -D -u 10001 worker \
 && mkdir -p /scratch \
 && chown -R worker:worker /scratch

COPY --from=builder /out/transcode-worker /usr/local/bin/transcode-worker

USER worker
WORKDIR /scratch

ENV VOD_FFMPEG_MODE=host \
    VOD_FFMPEG_BIN=ffmpeg \
    VOD_WORK_DIR=/scratch \
    VOD_SCRATCH_TTL=2h \
    VOD_FFMPEG_PRESET=superfast \
    MINIO_ENDPOINT=http://minio:9000 \
    MINIO_ACCESS_KEY=minioadmin \
    MINIO_SECRET_KEY=minioadmin

ENTRYPOINT ["/usr/local/bin/transcode-worker"]
