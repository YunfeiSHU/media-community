# 19. 点播全链路核实、方案调研与阶段 8 优化加固规划

> **适用范围**：基于 2026-12-19 / 12-20 对点播链路（上传 → `media-vod` → `Temporal` → `transcode-worker` → `bff-web` → Web 播放器 → K8s/KEDA 部署）的两次全量评审结论（[11 技术债台账](11-design-tradeoffs-and-tech-debt.md)、[13 阶段 4 评审](13-stage-4-vod-pipeline-review.md)、[18 阶段 9 评审](18-stage-9-evolution-deploy-review.md) 与 [docs/bugs](bugs/README.md)），完成代码核实、工业界方案调研与分阶段可执行改造规划。  
> **执行模式**：由主控完成架构调研、契约规范、验收门禁与文档留痕，按“小切片单轮收工”原则分 4 个需求（`REQ-8.1`～`REQ-8.4`）委派本地 DeepSeek Harness（`dsh --profile acp`）编码实现并逐片验收、一需求一提交。

---

## 一、代码核实摘要（Verification Findings）

在制定方案前，逐项核实了当前 `main` 分支（`69f7169`）中点播相关的 6 个 Bug 与 9 个设计张力条目，补充确认了以下关键工程约束：

1. **安全绕过链确认（BUG-002 + BUG-005 + DT-004）**：
   - `api/vod/v1/vod.proto` 的 `CompleteUploadRequest` 确实缺少 `owner_uid`，`bff-web` 的 `CompleteVodUpload` 未注入 `callerUID`，`media-vod` 的 `CompleteUpload` 单片路径采信客户端 `raw_object_key`，`MarkUploadCompleted` 无 `status = UPLOADING` 守卫；
   - `bff-web` 的 `GetVodPlayback` 未检查 `video.GetStatus() == READY`，对 `BLOCKED` / `TRANSCODING` 视频仍触发 GSLB 与 DRM PlayToken 签发；
   - `transcode-worker` 的 `reportSuccess` 硬编码调用 `ApplyModerationResult(APPROVED)`，`pkg/moderation.RuleContentAuditor` 与 `VodUsecase.SubmitForModeration` 在生产链路零调用；
   - `app/media-vod/internal/biz/multipart.go` 四处归属检查均为 `ownerUID != "" && ...`（fail-open）。
2. **秒传指纹与表结构约束核实（BUG-006）**：
   - `web/apps/portal/src/utils/fileFingerprint.ts` 对 `> 16 MiB` 文件计算采样摘要时已拼入 `file.size` 等元信息，但**服务端 `FindReadyBySHA256` 仍未比对 `size_bytes`**，且前端 `VodUploadStudioPage.tsx:299` 异常兜底路径（`sha256Hex(name:size:lastModified)`）与采样指纹均直接填入 `sha256` 字段，服务端无法区分全量哈希、采样指纹与兜底指纹；
   - **关键约束**：`migrations/postgres/000002_vod_tables.up.sql:6` 中 `vod.videos.sha256` 为 `VARCHAR(64)`，且 `vod.videos` 自身缺少 `size_bytes` 列。若引入带类型前缀的指纹（如 `s1:<hex>`、`fb:<hex>`），必须新增 `000008_vod_hardening` 迁移将 `sha256` 放宽至 `VARCHAR(96)` 并补充 `size_bytes BIGINT NOT NULL DEFAULT 0`。
3. **配置 Fail-Open 核实（DT-010 + DT-021）**：
   - `app/media-vod/internal/data/minio_pipeline.go:50-51` 与 `app/transcode-worker/internal/data/minio_s3.go:137-138` 均在环境变量缺失时静默回退 `minioadmin/minioadmin`；
   - `app/media-vod/cmd/media-vod/factory.go:42-57` 在 `DATABASE_URL` 非空而 `TEMPORAL_ADDR` 为空时静默创建未 attach repo 的 `LocalTemporalClient`，导致所有上传永久停在 `TRANSCODING`。
4. **状态机悬挂与竞态核实（DT-008 + BUG-007 + BUG-008）**：
   - `vod_transcode_activity.go` 在非磁盘压力错误下先调用 `reportFailure`（吞掉回调错误）再返回给 Temporal 重试（`MaximumAttempts: 3` 且无 `NonRetryableErrorTypes`）；
   - `heat_escalation.go` 仅对派发失败做 `ReleaseHQUpgradeClaim`，Activity 永久失败（如 raw 7 天过期）后 `HQ_QUEUED` 永久卡死；
   - `pg_vod_repo.go:562-599` 的 `UpdateTranscodeResult` 通用分支无状态前置守卫，非 `READY` 视频（如已被审核置 `BLOCKED`）收到 HQ 回调会被覆写为 `AUDITING` 并清空重建 profiles。
5. **转码产物对齐与能力割裂核实（BUG-001 + DT-020 + DT-009 + O-3）**：
   - `PlayerStage.tsx`（L534-535、L718-719）手动切换清晰度同时设置 `hls.currentLevel = targetIndex` 与 `hls.nextLevel = targetIndex`，触发立即丢缓冲重拉；
   - `vod_transcode_activity.go` 最高档走 `-c:v copy`（无 `-force_key_frames`、无首帧 PTS 归零），其余档走 `libx264`（`-g 48` + `expr:gte(t,n_forced*6)`），且无 Closed GOP（`-flags +cgop`）、无 BT.709 色彩标签、无独立音轨 group、无产物分片对齐校验；
   - 生产 Temporal 路径缺少 `ffprobe` JSON 探测（且失败时兜底 `durationMs = 60000` 假数据，见 O-3）、Shaka CMAF 双清单（`.mpd` + `.m3u8`）、CBCS 加密与暗水印滤镜，`DashManifestPath` 假填 `master.m3u8`；上述能力仅存在于遗留 `ExecMediaRunner` 路径，因此必须先迁移再退役 `biz.NewWorkerServer`。
6. **KEDA 与分布式 GOP 拼接核实（DT-018 + O-14 + DT-019）**：
   - `deploy/k8s/media-platform/templates/gpu-workers-keda.yaml` 仍引用 `transcode-gpu` / `vod-pipeline` 及不存在的 Kafka 主题 `vod.transcode.tasks`，且全仓 Go 代码未消费 `TEMPORAL_NAMESPACE`；
   - `distributed_activities.go` 的 `BuildConcatCMAFArgs` 仅做 `-f concat -c copy`，缺少时间戳归一化与 `< 20 ms` 边界连续性自动化验证。

---

## 二、核心方案调研与技术选型

### 2.1 上传/播放鉴权与秒传防碰撞方案（REQ-8.1）
| 决策点 | 备选方案 | 选型与理由 |
| :--- | :--- | :--- |
| **完成上传身份绑定** | A. 仅 BFF 查一次 `GetVideo` 比对 owner<br>B. `CompleteUploadRequest` 增 `owner_uid = 5`（向后兼容），BFF 注入 + `media-vod` 强制校验 | **选 B**：与 `SignUploadParts` / `ListUploadParts` / `AbortUpload` 保持同一信任边界范式，防止其他内部调用方绕过；同时将 `multipart.go` 四处检查统一改为 fail-closed helper。 |
| **秒传指纹隔离** | A. 要求前端对大文件也做全文件 SHA-256（WebWorker 分块）<br>B. 保留前端首尾 4MB 采样（防大内存占用），加类型前缀 `s1:`（兜底加 `fb:` 禁秒传）+ 服务端 `FindReadyBySHA256` 强制比对 `size_bytes` | **选 B（短期高性价比，兼容长期服务端全量回填）**：零 OOM 风险，彻底消除“不同大小误命中 / 采样与全量混配 / 兜底路径误命中”，且通过 `000008` 迁移为 `vod.videos` 增补 `size_bytes` 与 `VARCHAR(96)`。 |
| **配置 Fail-Fast** | A. 仅写文档提示<br>B. 显式开发开关 `MINIO_INSECURE_DEV_DEFAULTS=true` + `DATABASE_URL && !TEMPORAL_ADDR` 启动即返回错误 | **选 B**：阻断生产漏配静默降级，同时在 `local-infra/docker-compose.yml` 与测试中明确声明本地开发边界。 |

### 2.2 审核接线、Temporal 重试语义与 HQ 对账方案（REQ-8.2）
| 决策点 | 备选方案 | 选型与理由 |
| :--- | :--- | :--- |
| **生产内容审核接入** | A. 在 `UpdateTranscodeResult` 内部同步调用审核<br>B. 在 `media-vod` 装配 `RuleContentAuditor` + 新增 `SubmitModeration` RPC（或在 Temporal DAG 中拆出独立 `VodModerationActivity` 调用该 RPC） | **选 B**：符合 Temporal 工作流解耦最佳实践——转码成功落 `AUDITING` 后由独立 Activity 送审，审核失败可独立重试而不重跑昂贵转码；审核引擎缺失/异常时 **fail-closed 停留在 `AUDITING`**。 |
| **一阶段失败上报语义** | A. 保留 Activity 内即时上报 `FAILED` + 新增 `RETRYING` 状态<br>B. Activity 仅返回错误（不可重试错误包装为 `NonRetryableApplicationError`），由 Workflow 捕获最终失败后调独立 `ReportTranscodeFailedActivity` 落 `FAILED` + `media-vod` 增加 `TRANSCODING` 超时 Reaper | **选 B**：彻底消除 `TRANSCODING → FAILED → AUDITING` 状态抖动，避免损坏源片浪费 3 次转码算力，并用 Reaper 兜底极端回调丢失。 |
| **HQ 升档状态机与竞态** | A. 仅靠人工 SQL 清理 `HQ_QUEUED`<br>B. `media-vod` 周期对账超时 `HQ_QUEUED` 回滚 `FAST_ONLY`（raw 不存在时标不可升档/跳过）；`UpdateTranscodeResultRequest` 增可选 `stage` 字段且通用分支加 `status IN (TRANSCODING, AUDITING)` 守卫 | **选 B**：彻底解决 `BUG-007`（7 天 raw 过期后晚爆热永久悬挂）与 `BUG-008`（BLOCKED 视频被 HQ 回调抹除审核状态）。 |

### 2.3 ABR 切档对齐与 Shaka/CBCS/暗水印生产迁移方案（REQ-8.3）
| 决策点 | 备选方案 | 选型与理由 |
| :--- | :--- | :--- |
| **BUG-001 切档卡顿与提前结束** | A. 仅改前端 `nextLevel`<br>B. **前后端协同**：后端关闭最高档 `-c:v copy` 捷径（改为统一重编码，确保所有档位统一 `-force_key_frames`、Closed GOP `-flags +cgop` / `open-gop=0`、BT.709 色彩标签、`-avoid_negative_ts make_zero`、统一音频规范）+ 产物分片对齐后置校验；前端点播手动切档改为仅设 `nextLevel`（平滑边界切换）并限定合理缓冲策略 | **选 B**：根除不同档位首 PTS 与 `#EXTINF` 分片网格错位导致的 `GAP_JUMP`/提前结束，同时避免强制丢缓冲造成明显卡顿。 |
| **DT-020 生产能力迁移** | A. 删掉 MOT，全量回退遗留 `ExecMediaRunner`<br>B. 保留生产 Temporal 路径的 MOT / 磁盘守卫 / 分层梯队，引入真实 `ffprobe` JSON 探测（含 `probe_degraded` 标记，不再假填 60s）+ 在转码滤镜链注入 `BuildBlindWatermarkFilter` + 打包阶段接入 `Shaka Packager`（可用时生成单份 CMAF `.m4s` + 真实 `.mpd` & `.m3u8`，`enable_drm=true` 启用 `cbcs` 加密；本地无 `packager` 二进制且非 DRM 时显式降级 HLS-only 且清空 `DashManifestPath` 绝不假填） | **选 B**：既兑现 `REQ-1.3 / 3.1 / 3.2` 生产能力，又保住 `REQ-OPT-2/3` 性能收益；`enable_drm=true` 且缺少 `packager` 时 **fail-closed 报错**，彻底杜绝“假 DRM”。迁移完成后按 `DT-009` 退役 `biz.NewWorkerServer` 默认装配。 |

### 2.4 KEDA 队列语义对齐与 GOP 拼接验证方案（REQ-8.4）
- 抽取/统一 Temporal 任务队列与命名空间读取（支持 `TEMPORAL_NAMESPACE`，默认 `default`）；
- 修正 `gpu-workers-keda.yaml` 中 GPU/CPU ScaledObject 的 `taskQueue`、`namespace` 与 Pod 环境变量，移除无效 Kafka 触发器；在 `pkg/deploy/manifest_test.go` 增加语义对齐断言；
- 分布式 Reduce `BuildConcatCMAFArgs` 增加 `-avoid_negative_ts make_zero` / 时间戳对齐参数，并实现可单测的拼接边界 PTS 连续性与音画偏差（`< 20 ms`）校验器。

---

## 三、阶段 8 交付切片与推进路线

| 需求编号 | 切片名称 | 覆盖缺陷 / 技术债 | 核心修改范围 | 验收文档 |
| :--- | :--- | :--- | :--- | :--- |
| **REQ-8.1** | 点播上传/播放鉴权安全门禁、秒传防误命中与配置 Fail-Fast | `BUG-002`, `DT-004`, `BUG-006`, `DT-010`, `DT-021` | `api/vod/v1`, `migrations/postgres/000008_*`, `app/media-vod`, `app/bff-web`, `app/transcode-worker`, `web/apps/portal`, `local-infra`, `pkg/deploy` | [REQ-8.1](delivery/phase-8/REQ-8.1-vod-auth-fingerprint-failfast.md) |
| **REQ-8.2** | 内容审核生产接线、Temporal 终态重试语义与 HQ 状态机闭环 | `BUG-005`, `DT-008`, `BUG-007`, `BUG-008` | `api/vod/v1`, `app/media-vod`, `app/transcode-worker` | [REQ-8.2](delivery/phase-8/REQ-8.2-vod-moderation-retry-hq-reconcile.md) |
| **REQ-8.3** | ABR 切档对齐修复、Shaka/CBCS/暗水印/ffprobe 生产迁移与遗留退役 | `BUG-001`, `DT-020`, `DT-009`, `O-3` | `app/transcode-worker`, `web/apps/portal`, `docs/06` | [REQ-8.3](delivery/phase-8/REQ-8.3-vod-abr-align-shaka-drm-watermark.md) |
| **REQ-8.4** | KEDA 队列/命名空间语义对齐与分布式 GOP 拼接边界验证 | `DT-018`, `O-14`, `DT-019` | `deploy/k8s/`, `pkg/deploy`, `app/media-vod`, `app/transcode-worker` | [REQ-8.4](delivery/phase-8/REQ-8.4-vod-keda-alignment-gop-boundary-qc.md) |

---

## 四、治理与留痕约定

1. 每完成一个切片，主控必须独立运行 `buf lint`（若改 proto）、`go test`、`npm test` / `npm run typecheck`（若改前端）并人工核查 `git diff`；
2. 验收通过后由主控执行单需求 `git commit`，同步更新对应 `REQ-8.x` 的“开发实现记录 / 测试与验收”、更新 [docs/bugs/README.md](bugs/README.md)、[11 技术债台账](11-design-tradeoffs-and-tech-debt.md) 与 [docs/delivery/README.md](delivery/README.md) 状态。

---

## 五、执行留痕与验收总表（2026-12-20）

| 切片 | DS Harness 会话 ID | 主控提交 | 覆盖缺陷 / 技术债 | 验收结果 |
| :--- | :--- | :--- | :--- | :--- |
| 基线留痕 | — | `09c8944` | 阶段评审、`BUG-002~008`、阶段 8 规划 | 文档基线落库 |
| **REQ-8.1** | `94e2a492-6e88-47c9-a2ac-91eca1943aab` | `8f33c09` | `BUG-002`, `DT-004`, `BUG-006`, `DT-010`, `DT-021` | ✅ `buf lint` + 全量 Go 回归（含主控补齐 `live-ctrl` DVR `OwnerUid`）+ 前端 117/117 + `tsc --noEmit` |
| **REQ-8.2** | `0da18a64-e3ad-4617-adc2-99ec017ddafa` | `0b23425` | `BUG-005`, `DT-008`, `BUG-007`, `BUG-008` | ✅ `buf lint` + `go test ./...` 全仓通过 |
| **REQ-8.3** | `e6a0819a-7371-4f36-a2c2-908458c31746` | `6b804a4` | `BUG-001`, `DT-020`, `DT-009`, `O-3` | ✅ `go test` 全通过 + 前端 122/122 + `tsc --noEmit`（`BUG-001` 代码根因已修，待实机素材切换复验） |
| **REQ-8.4** | `4771b71d-4809-4add-9abc-e67dda582bc0` | `c7cdb9b` | `DT-018`, `O-14`, `DT-019` | ✅ `go test ./...` 全仓通过（含 KEDA 语义一致性与 `<20ms` GOP 边界漂移单测） |
| **REQ-8.5** | `ac61ea0a-d2ea-4c03-b917-b2d33921ccc4` | `15793ae` | 实机联调 4 项性能/体验问题（NVENC+线程限流、Shaka 6s+并发上传、孤儿回滚、前端非DRM文案） | ✅ Go 回归全通过 + 前端 126/126 + `tsc --noEmit` |
| **REQ-8.6** | `6bb8ba08-7a92-430f-a0be-df787797ddce` | `feat(req-8.6)` | 本地 W3C EME ClearKey 真加密真解密闭环（Shaka Common PSSH + `drm-license` ClearKey JWK + Token 绑定 `video_id` + `hls.js` EME） | ✅ Go 回归全通过 + 前端 130/130 + `tsc --noEmit` |
