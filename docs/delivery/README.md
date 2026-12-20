# 研发交付追踪与工程治理看板

本目录严格遵循 **“需求评审 → 方案设计 → 开发实现 → 测试与验收 → Git 提交”** 的标准研发闭环，将 [06. 本地开发方案与研发路线图](../06-local-dev-and-roadmap.md) 中的 4 个阶段拆解为 **17 个基础小需求**，将 [08. 工业界生产架构调研与后续阶段优化演进方案](../08-production-evolution-and-benchmarking.md) 与追加演进需求拆解为阶段 5 的 **5 个小需求**，将 [09. 直播实时 ABR 架构调研、方案设计与优化评审](../09-live-abr-research-and-architecture.md) 拆解为阶段 6 的 **3 个小需求**，将 [10. 点播大文件分片并发直传、断点续传与架构优化评审](../10-vod-multipart-upload-and-architecture-review.md) 拆解为阶段 7 的 **3 个小需求**，并将 [19. 点播全链路核实、方案调研与阶段 8 优化加固规划](../19-vod-pipeline-hardening-and-optimization-plan.md) 拆解为阶段 8 的 **6 个加固小需求（共 34 个）**，确保全流程有文档可溯、有测试佐证、有 Git 记录可查。

---

## 文档结构规范

- [`TEMPLATE.md`](./TEMPLATE.md)：小需求全生命周期标准模板（需求评审 / 方案设计 / 开发实现 / 测试与验收）。
- `phase-1/`：阶段 1（工程骨架 + 点播与常规直播 MVP 闭环）需求文档。
- `phase-2/`：阶段 2（超低延迟连麦 + 高并发弹幕与礼物系统）需求文档。
- `phase-3/`：阶段 3（严格版权保护 + 多云 CDN 智能调度 + 审核合规）需求文档。
- `phase-4/`：阶段 4（全链路 QoE、GPU 降本与 10万+ 并发压测上线）需求文档。
- `phase-5/`：阶段 5（生产架构演进优化：存储治理、MOT 与磁盘水位保护、热度分级转码、GOP 分布式并行与 KEDA 双池）需求文档。
- `phase-6/`：阶段 6（本地直播实时 ABR 演进：按需拉流/推流预热双模转码、动态 `master.m3u8` 聚合、Web 双协议实时 ABR 播放）需求文档。
- `phase-7/`：阶段 7（点播大文件 S3/MinIO Multipart 分片并发直传、跨刷新断点续传与中止清理）需求文档。
- `phase-8/`：阶段 8（点播全链路安全加固、内容审核接线、状态机闭环、Shaka/CBCS/暗水印生产迁移与 KEDA 对齐）需求文档。

---

## 全阶段需求交付追踪总表

### 阶段 1：工程骨架 + 点播与常规直播 MVP 闭环

| 需求编号 | 小需求名称 | 状态 | 需求与设计文档 | 关键产物 | Git Commit |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **REQ-1.1** | Kratos Monorepo 骨架、Buf 契约与 CI 校验 | ✅ 已验收 | [REQ-1.1](phase-1/REQ-1.1-monorepo-ci.md) | `go.mod`、`buf.yaml`、`api/`、`pkg/`、`Makefile`、CI | `feat(req-1.1)` |
| **REQ-1.2** | PostgreSQL 核心 Schema 与版本化迁移 + sqlc | ✅ 已验收 | [REQ-1.2](phase-1/REQ-1.2-postgres-schema.md) | `migrations/`、`sqlc.yaml`、`pkg/db/` | `feat(req-1.2)` |
| **REQ-1.3** | 点播核心闭环（`media-vod` + `transcode-worker`） | ✅ 已验收（阶段 8 `REQ-8.1~8.3` 已收口） | [REQ-1.3](phase-1/REQ-1.3-vod-pipeline.md) | `app/media-vod`、`app/transcode-worker` | `feat(req-1.3)` |
| **REQ-1.4** | 常规直播与聚合层（`live-ctrl` + `bff-web`） | ✅ 已验收 | [REQ-1.4](phase-1/REQ-1.4-live-bff.md) | `app/live-ctrl`、`app/bff-web` | `feat(req-1.4)` |
| **REQ-1.5** | Web 统一播放器 SDK（Shaka / mpegts.js / hls.js） | ✅ 已验收 | [REQ-1.5](phase-1/REQ-1.5-web-player-sdk.md) | `web/packages/player-sdk` | `feat(req-1.5)` |

### 阶段 2：超低延迟连麦 + 高并发弹幕与礼物系统

| 需求编号 | 小需求名称 | 状态 | 需求与设计文档 | 关键产物 | Git Commit |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **REQ-2.1** | `live-ctrl` 集成 LiveKit 连麦管理与 Egress 混流 | ✅ 已验收 | [REQ-2.1](phase-2/REQ-2.1-livekit-egress.md) | `pkg/media/livekit`、`app/live-ctrl` | `feat(req-2.1)` |
| **REQ-2.2** | Web 端 CDN ↔ LiveKit 连麦平滑切换 | ✅ 已验收 | [REQ-2.2](phase-2/REQ-2.2-web-rtc-switch.md) | `web/packages/player-sdk` | `feat(req-2.2)` |
| **REQ-2.3** | `interact` 互动服务（礼物 Lua 扣款 + 弹幕聚合 + Centrifugo） | ✅ 已验收 | [REQ-2.3](phase-2/REQ-2.3-interact-service.md) | `app/interact`、`pkg/media/centrifugo` | `feat(req-2.3)` |
| **REQ-2.4** | Web 前端 Canvas 高性能弹幕引擎与礼物特效队列 | ✅ 已验收 | [REQ-2.4](phase-2/REQ-2.4-danmaku-gift-ui.md) | `web/packages/danmaku-engine` | `feat(req-2.4)` |

### 阶段 3：严格版权保护 + 多云 CDN 智能调度 + 审核合规

| 需求编号 | 小需求名称 | 状态 | 需求与设计文档 | 关键产物 | Git Commit |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **REQ-3.1** | `drm-license` Multi-DRM 代理与 CMAF+CBCS 统一加密 | ✅ 已验收（生产路径已于 `REQ-8.3` 收口） | [REQ-3.1](phase-3/REQ-3.1-drm-cbcs.md) | `app/drm-license`、`app/transcode-worker` | `feat(req-3.1)` |
| **REQ-3.2** | 服务端暗水印注入与前端 `MutationObserver` 动态明水印 | ✅ 已验收（生产路径已于 `REQ-8.3` 收口） | [REQ-3.2](phase-3/REQ-3.2-dual-watermark.md) | `app/transcode-worker`、`web/packages/player-sdk` | `feat(req-3.2)` |
| **REQ-3.3** | `gslb-cdn` 多云 CDN 签名、Nacos 热权重与前端自动切流 | ✅ 已验收 | [REQ-3.3](phase-3/REQ-3.3-gslb-cdn.md) | `pkg/cdn`、`app/gslb-cdn`、`web/packages/player-sdk` | `feat(req-3.3)` |
| **REQ-3.4** | 音视频/弹幕内容审核与高危直播 3s 强制断流 | ✅ 已验收（生产点播已于 `REQ-8.2` 接线） | [REQ-3.4](phase-3/REQ-3.4-content-moderation.md) | `pkg/moderation`、`app/media-vod`、`app/live-ctrl`、`app/interact` | `feat(req-3.4)` |

### 阶段 4：全链路 QoE、GPU 降本与 10万+ 并发压测上线

| 需求编号 | 小需求名称 | 状态 | 需求与设计文档 | 关键产物 | Git Commit |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **REQ-4.1** | `qoe-ingest` + ClickHouse QoE 采集与 CDN 自动降权闭环 | ✅ 已验收 | [REQ-4.1](phase-4/REQ-4.1-qoe-autoscale.md) | `app/qoe-ingest`、`migrations/clickhouse/` | `feat(req-4.1)` |
| **REQ-4.2** | K8s 三类节点池、GPU NVENC + KEDA 弹性扩缩与监控配置 | ✅ 已验收（KEDA 队列已于 `REQ-8.4` 对齐） | [REQ-4.2](phase-4/REQ-4.2-k8s-gpu-deploy.md) | `deploy/` | `feat(req-4.2)` |
| **REQ-4.3** | Web 端 H.265/HEVC 硬解能力探测与灰度下发 | ✅ 已验收 | [REQ-4.3](phase-4/REQ-4.3-hevc-ab-rollout.md) | `app/bff-web`、`web/packages/player-sdk` | `feat(req-4.3)` |
| **REQ-4.4** | 全链路 10万+ 并发压测套件、混沌演练与终验报告 | ✅ 已验收 | [REQ-4.4](phase-4/REQ-4.4-loadtest-chaos.md) | `scripts/loadtest/`、`test/integration/` | `feat(req-4.4)` |

### 阶段 5：生产架构演进优化（对标 TikTok / Bilibili / YouTube）

| 需求编号 | 小需求名称 | 状态 | 需求与设计文档 | 关键产物 | Git Commit |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **REQ-OPT-1** | MinIO `raw-upload` Lifecycle TTL、对象打标与过期上传会话 GC | ✅ 已验收 | [REQ-OPT-1](phase-5/REQ-OPT-1-storage-lifecycle-gc.md) | `app/transcode-worker`、`app/media-vod`、`local-infra/` | `1d0ac7f` (`feat(opt-phase-a)`) |
| **REQ-OPT-2** | Worker 跨平台磁盘水位熔断（Admission Guard）与 MOT `-filter_complex split` 加速 | ✅ 已验收 | [REQ-OPT-2](phase-5/REQ-OPT-2-disk-guard-mot.md) | `app/transcode-worker/internal/data/` | `1d0ac7f` (`feat(opt-phase-a)`) |
| **REQ-OPT-3** | 两阶段热度分级转码（Fast + ClickHouse Heat HQ）与 `master.m3u8` 原子合并 | ✅ 已验收 | [REQ-OPT-3](phase-5/REQ-OPT-3-tiered-heat-transcode.md) | `migrations/postgres/000005_*`、`app/media-vod`、`app/transcode-worker`、`web/apps/portal` | `7bb3488` (`feat(opt-phase-b)`) |
| **REQ-OPT-4** | GOP 切片分布式 Map-Reduce 并行转码、NVENC 回退与 K8s/KEDA 双池部署 | ✅ 已验收 | [REQ-OPT-4](phase-5/REQ-OPT-4-distributed-gop-keda.md) | `app/transcode-worker`、`app/media-vod`、`deploy/k8s/`、`pkg/deploy/` | `aced6d8` (`feat(opt-phase-c)`) |
| **REQ-OPT-5** | 点播观看历史持久化、时间轴观看历史页（`/history`）与断点续播 | ✅ 已验收 | [REQ-OPT-5](phase-5/REQ-OPT-5-vod-watch-history.md) | `design/mockups/08-*`、`migrations/postgres/000006_*`、`api/`、`app/media-vod`、`app/bff-web`、`web/apps/portal` | `feat(req-opt-5)` |

### 阶段 6：本地直播实时 ABR 演进（按需拉流转码 + 推流预热双模 · 无商用 CDN）

| 需求编号 | 小需求名称 | 状态 | 需求与设计文档 | 关键产物 | Git Commit |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **REQ-6.1** | 直播实时 ABR 转码引擎与按需生命周期管理 | ✅ 已验收 | [REQ-6.1](phase-6/REQ-6.1-live-abr-transcoder.md) | `pkg/media/srs`、`api/live/v1`、`app/live-ctrl`、`local-infra/configs/srs.conf` | `e3713db` (`feat(req-6.1)`) |
| **REQ-6.2** | BFF 动态 Multi-Variant `master.m3u8` 聚合与本地无 CDN 契约 | ✅ 已验收 | [REQ-6.2](phase-6/REQ-6.2-live-abr-bff-master-manifest.md) | `api/bff/web/v1`、`app/bff-web` | `89a4805` (`feat(req-6.2)`) |
| **REQ-6.3** | Web 直播端实时 ABR 播放切换与画质控制 | ✅ 已验收 | [REQ-6.3](phase-6/REQ-6.3-web-live-abr-player.md) | `web/apps/portal` | `f86a673` (`feat(req-6.3)`) |

### 阶段 7：点播大文件 S3/MinIO 分片并发直传与断点续传

| 需求编号 | 小需求名称 | 状态 | 需求与设计文档 | 关键产物 | Git Commit |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **REQ-7.1** | 点播 S3/MinIO Multipart 分片上传引擎与断点持久化 | ✅ 已验收 | [REQ-7.1](phase-7/REQ-7.1-vod-multipart-engine.md) | `migrations/postgres/000007_*`、`api/vod/v1`、`app/media-vod` | `9695692` (`feat(req-7.1)`) |
| **REQ-7.2** | BFF 点播分片上传 REST 聚合接口与鉴权透传 | ✅ 已验收 | [REQ-7.2](phase-7/REQ-7.2-vod-multipart-bff-api.md) | `api/bff/web/v1`、`app/bff-web` | `1a8eafc` (`feat(req-7.2)`) |
| **REQ-7.3** | Web 端大文件并发分片直传、重试与断点续传工作台 | ✅ 已验收 | [REQ-7.3](phase-7/REQ-7.3-web-vod-multipart-resumable-ui.md) | `web/apps/portal` | `feat(req-7.3)` |

### 阶段 8：点播全链路安全加固、状态机修复与生产能力收口

| 需求编号 | 小需求名称 | 状态 | 需求与设计文档 | 关键产物 | Git Commit |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **REQ-8.1** | 点播上传/播放鉴权安全门禁、秒传防误命中与配置 Fail-Fast | ✅ 已验收 | [REQ-8.1](phase-8/REQ-8.1-vod-auth-fingerprint-failfast.md) | `api/vod/v1`、`migrations/postgres/000008_*`、`app/media-vod`、`app/bff-web`、`app/live-ctrl`、`app/transcode-worker`、`web/apps/portal`、`local-infra`、`pkg/deploy` | `8f33c09` (`feat(req-8.1)`) |
| **REQ-8.2** | 内容审核生产接线、Temporal 终态重试语义与 HQ 状态机闭环 | ✅ 已验收 | [REQ-8.2](phase-8/REQ-8.2-vod-moderation-retry-hq-reconcile.md) | `api/vod/v1`、`app/media-vod`、`app/transcode-worker` | `0b23425` (`feat(req-8.2)`) |
| **REQ-8.3** | ABR 切档对齐修复、Shaka/CBCS/暗水印/ffprobe 生产迁移与遗留退役 | ✅ 已验收 | [REQ-8.3](phase-8/REQ-8.3-vod-abr-align-shaka-drm-watermark.md) | `app/transcode-worker`、`web/apps/portal` | `6b804a4` (`feat(req-8.3)`) |
| **REQ-8.4** | KEDA 队列/命名空间语义对齐与分布式 GOP 拼接边界验证 | ✅ 已验收 | [REQ-8.4](phase-8/REQ-8.4-vod-keda-alignment-gop-boundary-qc.md) | `pkg/media/temporalcfg`、`deploy/k8s/`、`pkg/deploy`、`app/media-vod`、`app/transcode-worker` | `c7cdb9b` (`feat(req-8.4)`) |
| **REQ-8.5** | 单机主路径 NVENC 硬编与线程限流、Shaka 6 秒切片并发上传、孤儿回滚与前端进度修正 | ✅ 已验收 | [REQ-8.5](phase-8/REQ-8.5-vod-nvenc-segment6s-upload-pool-and-ux.md) | `app/transcode-worker`、`app/media-vod`、`web/apps/portal` | `15793ae` (`feat(req-8.5)`) |
| **REQ-8.6** | 本地 W3C EME ClearKey 真加密真解密闭环（Shaka + `drm-license` + `PlayerStage`） | ✅ 已验收 | [REQ-8.6](phase-8/REQ-8.6-vod-clearkey-eme-drm-playback.md) | `app/transcode-worker`、`app/drm-license`、`web/apps/portal` | `feat(req-8.6)` |
