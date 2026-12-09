# video-service-go · 点播服务

视频上传（小文件一次上传 / 大文件**分片断点续传 + S3 Presign 直传**）→ 异步转码（支持内嵌 Worker 与独立 `cmd/transcode-worker`，单解码 ABR 多码率 4s HLS，默认 `mock` / 部署默认 `real`）→ `imgproxy` 边缘缩放与防盗链签名 → 发布 → 播放与 QoS 采集。
点播域的唯一写入口，对外只有 HTTP（`:9001`），可选通过 `pkg/discovery` 向 Nacos 注册（`NACOS_REGISTER_ENABLED=true`）；跨服务协作走 RabbitMQ 事件（交换机 `go.media.video`）。

| 项 | 值 |
| --- | --- |
| 端口 | **9001**（API `/api/v1`，探针 `/healthz`、`/readyz`，Prometheus `/metrics`）；独立 Worker 探针 **9011** |
| 库表 | 与 Java **共库** `auth_service`（或 `MEDIA_MYSQL_*` 独立库）：`media_video` / `media_video_category` / `media_video_tag` / `media_transcode_task` / `media_upload_session` / `media_video_like` / `media_video_favorite` |
| 依赖 | MySQL（3306）· Redis（6379 db 0，key 前缀 `video:`）· RabbitMQ（5672）· MinIO（9000，bucket `media`）· FFmpeg / `imgproxy`（可选） |

## 快速开始

```powershell
# 中间件：MySQL / Redis 直接用 Java 那套；RabbitMQ + MinIO 用 compose 起（编排见 ../deploy/README.md）
docker compose -f ..\deploy\compose.yml up -d

# 启动（默认内嵌转码 Worker，连上述默认地址）
go run ./cmd/video -config configs/video.yaml

# 可选：拆分独立转码 Worker（video-service 置 VIDEO_SEPARATE_WORKER=true）
go run ./cmd/transcode-worker -config configs/video.yaml -probe-port 9011

# 探针与指标
curl.exe http://localhost:9001/healthz
curl.exe http://localhost:9001/readyz
curl.exe http://localhost:9001/metrics
```

配置项、`VIDEO_*` 环境变量与默认值见 [设计文档 §11](设计文档.md)。

## 目录结构

```text

├── cmd/
│   ├── video/main.go            点播 API 进程入口（装配 + 优雅退出）
│   └── transcode-worker/main.go 独立 FFmpeg 转码 Worker 入口（:9011 /healthz /readyz /metrics）
├── configs/video.yaml           默认配置（支持 ${ENV:-default}，含 separate_worker/media_sign/image_edge/nacos）
├── internal/video/
│   ├── dto/                     对外请求 / 响应契约（含 PresignPartsRequest/Result）
│   ├── handler/  service/  repository/  model/  config/  migrate/
│   ├── errcode/                 本服务错误码（40401–40409 / 60001–60099）
│   └── infra/                   cache / media / storage / router
├── pkg/                         跨服务共享（auth / configx / discovery / errs / events / httpx / identity / logx / mediasign / metrics / middleware / response / store / trace）
├── docs/go/video/               设计文档 / 接口文档
├── tools/go/video/              端到端验收脚本（video-smoke / upload-chunk-smoke）
└── Dockerfile.video
```

## 文档

| 文档 | 内容 |
| --- | --- |
| [设计文档](设计文档.md) | 系统定位、分层、数据模型与状态机、核心时序、对象存储、缓存、事件、转码适配器、配置、验收标准 |
| [接口文档](接口文档.md) | 全部 HTTP 接口（方法 / 路径 / 鉴权 / 请求字段 / 成功与失败要点）、分片上传与断点续传、验收脚本 |

> 服务一览、端口总表、快速开始与错误码总表见 [`../../../README.md`](../../../README.md)；项目整体定位与部署见该文档 §1–§4。
