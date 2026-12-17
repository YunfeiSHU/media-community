# REQ-OPT-3：两阶段热度分级转码（Fast + Heat Tier）与多编码无感下发

- **所属阶段**：阶段 5（生产演进优化 · Phase B）
- **关联主文档**：[08 工业界生产架构调研与演进方案](../../08-production-evolution-and-benchmarking.md) / [03 服务边界规范](../../03-service-boundaries-and-specs.md)
- **状态**：已验收（`deepseek-harness` ACP `1fc14125-82cc-453a-a74f-5a536b3036a3` 开发，Antigravity 主控审查终验）
- **Git Commit**：`7bb3488`（`feat(opt-phase-b): add two-stage heat-driven tiered transcoding, ClickHouse escalation scheduler and atomic master.m3u8 merge via deepseek-harness`）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
此前所有视频在 `CompleteUpload` 后都会无差别一次性转码全部码率，既拉长了普通视频从发布到首播可看的等待时间，又为大量冷尾视频浪费了高阶编码算力与存储带宽。

本需求对标 Bilibili / ByteDance “先快播、后热度升配”的分级转码机制：
- **Stage 1（Fast Publish）**：优先在 `vod-transcode` 快速生成封面、雪碧图与基础兼容档位（`480p` + `720p`）立即上架 `READY`；
- **Stage 2（Heat Upgrade）**：基于现有 ClickHouse `qoe_player_metrics` 异步统计单视频播放热度，达标后通过 PostgreSQL CAS 抢占并派发至低优先级队列 `vod-transcode-hq`，补齐 `1080p` / `1080p_hevc`（H.265 `hvc1`）并原子重建 `master.m3u8` 与增量更新 `vod.video_profiles`，线上观众播放全程零中断。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（PostgreSQL 分级转码状态扩展）**：
  - 新增配对迁移 `000005_vod_tiered_transcode.{up,down}.sql`，在 `vod.videos` 新增 `transcode_stage`（`1=FAST_ONLY` / `2=HQ_QUEUED` / `3=HQ_READY`）、`heat_score`、`hq_updated_at` 及部分索引 `idx_vod_videos_stage_ready`，通过 `pkg/db` 隔离性与配对校验。
- [x] **AC-2（ClickHouse 热度查询与 CAS 防重调度器）**：
  - 实现 `ClickHouseHeatProvider` 查询 `qoe_player_metrics` 窗口内独立 `session_id` / 采样数；
  - 实现 `HeatEscalationUsecase` 与 `HeatEscalationScheduler`（环境变量 `VOD_HQ_HEAT_THRESHOLD=50`、`VOD_HQ_HEAT_WINDOW=24h`、`VOD_HQ_SCAN_INTERVAL=1m`），通过 CAS `ClaimHQUpgrade` 保证并发幂等，派发失败自动 `ReleaseHQUpgradeClaim`。
- [x] **AC-3（Temporal 两阶段工作流与原子重建 `master.m3u8`）**：
  - 保留旧 `VodTranscodeWorkflow` 兼容，新增 `VodFastPublishWorkflow` 与 `VodHeatUpgradeWorkflow` / `VodHeatUpgradeActivity`（队列 `vod-transcode-hq`）；
  - HQ 升级仅编码高阶档位（`1080p`、`1080p_hevc`），支持 `libx265` + `-tag:v hvc1` 失败优雅降级，拉取线上现有 `master.m3u8` 合并去重并带 RFC-8216 `CODECS` 原子覆盖写回；
  - `media-vod` 在 `VIDEO_STATUS_READY` 下收到 HQ `UpdateTranscodeResult` 回调时保持 `READY` 不退回 `AUDITING`，增量 `upsert` 新档位并置 `transcode_stage = 3`。
- [x] **AC-4（前端多编码无感协同）**：
  - `web/apps/portal/src/lib/qualityControl.ts` 兼容同分辨率多编码档位（如 `1080p` 与 `1080p_hevc`），生成可区分的 `id` / `label`（`1080P` / `1080P HEVC`）且 `resolveHlsLevelIndex` / `resolveProfileForQuality` 精准切换不冲突。

### 1.3 架构边界与红线约束
- **MUST DO**：不得修改 `api/` proto 契约，保持 gRPC 协议与 `VOD_TIERED_TRANSCODE` 关闭时的默认路径 100% 向后兼容；Fast 阶段针对 `>=1080p` 源片不提前打 `transcoded=true` 加速 1 天删除标签，保留在 7 天窗口内供 Stage 2 升配使用。
- **MUST NOT**：HQ 升级失败不得将已 `READY` 视频标为 `FAILED`；严禁引入额外 Go/npm 依赖。

---

## 2. 方案设计（Technical Design）

### 2.1 模块与拓扑设计
```text
migrations/postgres/
└── 000005_vod_tiered_transcode.{up,down}.sql

app/media-vod/
├── cmd/media-vod/{factory.go,main.go}        # CLICKHOUSE_HTTP_URL 存在时挂载 HeatEscalationScheduler
└── internal/
    ├── biz/heat_escalation.go                # 阶段常量、TieredTranscodeStore、HeatEscalationUsecase
    ├── data/heat_clickhouse.go               # ClickHouse HTTP JSONEachRow 热度聚合查询
    ├── data/{pg_vod_repo.go,vod_repo.go}     # CAS 抢占/释放 + READY 状态无感增量 upsert
    ├── data/{temporal_client.go,minio_pipeline.go} # Fast/HQ Workflow 派发路由
    └── server/heat_scheduler.go              # Kratos transport.Server 定时热度扫描器

app/transcode-worker/
├── internal/biz/workflow.go                  # VodFastPublishWorkflow & VodHeatUpgradeWorkflow
└── internal/data/
    ├── minio_s3.go                           # DownloadBytes / UploadBytes + HQEnableHEVC
    ├── vod_transcode_activity.go             # buildABRLadderForTier、master.m3u8 解析合并、ExecuteHeatUpgrade
    └── temporal_worker.go                    # 注册双阶段工作流与带 20s 心跳的 HQ Activity

web/apps/portal/src/
├── lib/qualityControl.ts                     # 多编码同分辨率档位区分与精准匹配
└── test/qualityControl.test.ts               # 多编码单测补充
```

### 2.2 关键接口与数据结构
- 阶段常量：`TranscodeStageFastOnly = 1`、`TranscodeStageHQQueued = 2`、`TranscodeStageHQReady = 3`
- `biz.TieredTranscodeStore`：`ClaimHQUpgrade` / `ReleaseHQUpgradeClaim` / `MarkHQReady`
- `biz.HeatMetricProvider`：`QueryHotVideos(ctx, window, minSessions) ([]VideoHeatSample, error)`
- `biz.HQWorkflowClient`：`StartVodHeatUpgradeDAG(ctx, videoID, rawObjectKey, enableDRM, heatScore) (string, error)`
- `VodTranscodeInput` 向后兼容新增：`Tier`、`HeatScore`、`EnableHEVC`

### 2.3 容错、降级与测试策略
- **容错降级**：HEVC 编码失败时跳过 `1080p_hevc` 保障 `1080p` H.264 正常上架；Temporal 派发失败自动释放 CAS 锁；ClickHouse 未配置时不启动调度器，离线单机不受影响。
- **测试覆盖**：覆盖迁移配对校验、CAS 并发幂等与失败回滚、ClickHouse HTTP SQL/JSONEachRow 解析、Temporal `WorkflowTestSuite` 双工作流测试、`master.m3u8` 解析合并与前端多编码切换。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- 新增：`migrations/postgres/000005_vod_tiered_transcode.{up,down}.sql`、`app/media-vod/internal/biz/heat_escalation{,_test}.go`、`app/media-vod/internal/data/heat_clickhouse{,_test}.go`、`app/media-vod/internal/data/tiered_transcode_test.go`、`app/media-vod/internal/server/heat_scheduler{,_test}.go`、`app/transcode-worker/internal/data/phase_b_test.go`、`app/transcode-worker/internal/data/workflow_test.go`。
- 修改：`app/media-vod/internal/data/{pg_vod_repo.go,vod_repo.go,temporal_client.go,minio_pipeline.go}`、`app/media-vod/internal/server/grpc.go`、`app/media-vod/cmd/media-vod/{factory.go,main.go}`、`app/transcode-worker/internal/biz/workflow.go`、`app/transcode-worker/internal/data/{minio_s3.go,vod_transcode_activity.go,vod_transcode_activity_test.go,temporal_worker.go}`、`web/apps/portal/src/lib/qualityControl.ts`、`web/apps/portal/src/test/qualityControl.test.ts`。

### 3.2 关键实现细节与偏离说明
- `renderMasterPlaylist` 为 H.264/H.265 档位补充 RFC-8216 `CODECS` 属性（如 `avc1.640028`、`hvc1.1.6.L120.90`），同步更新 `vod_transcode_activity_test.go` 中的清单断言。
- 未改动 `api/vod/v1/vod.proto`，通过既有 `UpdateTranscodeResult` 回调结合视频当前状态（`READY` vs 非 `READY`）实现零侵入升级。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `go test -race -count=1 ./pkg/db/... ./app/media-vod/... ./app/transcode-worker/...`：全部通过。
- `web/apps/portal`：`node --test --test-isolation=none "src/test/*.test.ts"`：`86/86` 通过（含多编码 `qualityControl` 新增用例）。

### 4.2 回归测试结果
- 全仓库 `go vet ./...`、`go test -race ./...`：全部包通过。
- `golangci-lint run ./pkg/db/... ./app/media-vod/... ./app/transcode-worker/internal/biz/...`：0 issues；`transcode-worker/internal/data` 本次改动 0 新增告警。
- `web` 根工作区：`npm run typecheck` 通过，`npm test` SDK `116/116` 全部通过。

### 4.3 验收结论
AC-1 ~ AC-4 全部满足，验收通过。
