# 13. 阶段评审：点播全链路（直传 → Temporal DAG → CMAF → 播放）

> **文档定位**：本文档是 [12 代码精读路线图](12-code-reading-roadmap-and-stage-review.md) 中**阶段 4** 的执行记录与设计评审，采用 [11 设计张力台账](11-design-tradeoffs-and-tech-debt.md) 的条目形式。本阶段发现的 `DT-008~010` 与复审增补的 `DT-020~021` 正文在此，总表索引与状态在 [11](11-design-tradeoffs-and-tech-debt.md)；可复现缺陷已单独登记为 [BUG-002](bugs/BUG-002-vod-complete-upload-missing-ownership-check.md) 与复审增补的 [BUG-005](bugs/BUG-005-vod-auto-approve-moderation-bypass.md)~[BUG-008](bugs/BUG-008-vod-hq-callback-overwrites-non-ready-status.md)。
>
> - **阶段目标**：沿数据流读通「前端分片直传 → media-vod 会话 → Temporal 工作流 → transcode-worker 编码/打包 → 回写上架 → BFF 播放聚合 → hls.js 切换」。
> - **执行方式**：2026-12-19 初审按 [12 §5.4](12-code-reading-roadmap-and-stage-review.md) 精读入口、失败路径与回调路径；2026-12-20 复审补通读 `vod_transcode_activity.go` 全文与分布式转码路径。
> - **状态**：已执行（2026-12-19）；复审增补（2026-12-20，通读 Activity 全文与分布式路径，修正 DT-009 特性表述，新增 DT-020/021、观察 O-3 与 BUG-005~008）。

---

## 本阶段台账总表

| 编号 | 标题 | 类别 | 建议处置 | 状态 |
| :--- | :--- | :--- | :--- | :--- |
| **DT-008** | 转码失败上报与 Temporal 重试语义冲突 | 状态机 / 重试语义 | Plan | 待评审 |
| **DT-009** | 转码编排三套实现并存，遗留 `WorkerServer` 仍默认启动 | 历史实现累积 | Plan（前置依赖 DT-020） | 待评审 |
| **DT-010** | MinIO 凭据缺省值为可用的管理员账号 | 配置 fail-open | Fix | 待评审 |
| **DT-020** | 生产 Temporal 路径缺 Shaka 双清单 / CBCS 加密 / 暗水印，`DashManifestPath` 以 HLS 充数；DT-009 原表格与 16 附录表述失真 | 实现缺口 / 文档漂移 | Plan（先迁移能力再退役①） | 待评审（2026-12-20 增补） |
| **DT-021** | media-vod 配置 `DATABASE_URL` 但缺 `TEMPORAL_ADDR` 时静默回落本地客户端，上传永久卡 TRANSCODING | 配置 fail-open | Fix | 待评审（2026-12-20 增补） |
| 观察 O-1 | Workflow 输入 JSON 双拼法反序列化（Go 侧 DT-002 同构） | 兼容冗余 | 随 DT-002 处置 | 记录 |
| 观察 O-2 | 前端分片上传默认并发 4 / 重试 3 次指数退避 / `localStorage` 检查点 | 设计确认 | Accept | 记录 |
| 观察 O-3 | 探测失败兜底假数据：`durationMs<=0` 统一填 60000（`vod_transcode_activity.go:357-364`），本地管道再兜底 1920×1080 / 3500kbps 假 profile（`minio_pipeline.go:293-316`）；另 `syncWrapper.lock` 懒初始化非原子（`minio_pipeline.go:191-200`，构造器均已初始化，建议删懒分支） | 元数据准确性 / nit | Plan（随 DT-020 迁移时加 `probe_degraded` 标记） | 记录（2026-12-20 增补） |
| 关联 | [BUG-002](bugs/BUG-002-vod-complete-upload-missing-ownership-check.md) 完成上传无归属校验 | 缺陷 | Fix | 待评审 |
| 关联 | [BUG-005](bugs/BUG-005-vod-auto-approve-moderation-bypass.md) 生产回调无条件自动过审 | 缺陷 | Fix | 待评审（2026-12-20） |
| 关联 | [BUG-006](bugs/BUG-006-vod-instant-hit-sampled-fingerprint-no-size-check.md) 秒传采样指纹不校验 size | 缺陷 | Fix | 待评审（2026-12-20） |
| 关联 | [BUG-007](bugs/BUG-007-vod-hq-queued-stuck-no-reconciliation.md) HQ_QUEUED 永久卡死无对账 | 缺陷 | Fix | 待评审（2026-12-20） |
| 关联 | [BUG-008](bugs/BUG-008-vod-hq-callback-overwrites-non-ready-status.md) HQ 回调覆写非 READY 状态 | 缺陷 | Fix | 待评审（2026-12-20） |

---

## DT-008：转码失败上报与 Temporal 重试语义冲突

### 1. 现象与证据

转码 Activity 的执行入口在**每一次失败**时都先把视频标记为 `FAILED`，然后把错误返回给 Temporal 触发重试：

```go
// app/transcode-worker/internal/data/vod_transcode_activity.go:72-83
result, err := a.runPipeline(ctx, input)
if err != nil {
    if IsScratchDiskPressureError(err) {
        // 磁盘压力：不标 FAILED，交给 Temporal 改派 —— 这是正确的瞬时错误处理
        return err
    }
    a.reportFailure(ctx, input.VideoID, err)   // 其余任何错误：先标 FAILED
    return err                                  // 再返回 err → Temporal 重试
}
```

而重试策略允许最多 3 次尝试：

```go
// app/transcode-worker/internal/biz/workflow.go:126-138
func transcodeActivityOptions(taskQueue string) workflow.ActivityOptions {
    return workflow.ActivityOptions{
        StartToCloseTimeout: 60 * time.Minute,
        HeartbeatTimeout:    3 * time.Minute,
        RetryPolicy: &temporal.RetryPolicy{
            InitialInterval: 5 * time.Second, BackoffCoefficient: 2.0,
            MaximumInterval: 2 * time.Minute, MaximumAttempts:    3,
        },   // 没有 NonRetryableErrorTypes
    }
}
```

`reportFailure` 把回调错误吞掉：

```go
// vod_transcode_activity.go:574-591
callCtx, cancel := context.WithTimeout(base, 10*time.Second)
_, _ = vodClient.UpdateTranscodeResult(callCtx, &vodv1.UpdateTranscodeResultRequest{
    VideoId: videoID, Success: false, ErrorMessage: cause.Error(),
})
```

落库侧 `Success=false` 无条件置 `FAILED`，成功路径无条件置 `AUDITING`，两者都没有「当前状态」守卫（`pg_vod_repo.go:515-532` / `:562-583`）。本地回落的 `biz/pipeline.go` 同一模式（`:111 / :117 / :152 / :158` 均为 `_ = p.reportFailure(...)`）。

### 2. 设计意图分析

作者的意图是**尽快把失败反馈给业务层**（UI 能立刻显示「转码失败」），同时把 Temporal 当作纯执行器。磁盘压力被单独识别为「可改派的瞬时错误」说明团队已经区分了错误类别——但只做了一半：其余错误（ffmpeg 被杀、MinIO 5xx、网络抖动）同样可能是瞬时的，却都被当作终态处理。

### 3. 风险与影响面

| 风险 | 触发条件 | 后果 |
| :--- | :--- | :--- |
| **状态抖动** | 第 1 次尝试失败、第 2/3 次成功 | 用户看到视频 `TRANSCODING → FAILED → AUDITING → READY`，前端「转码失败」提示闪现后自愈 |
| **永久卡死** | 3 次均失败 **且** 最后一次 `reportFailure` 回调本身失败（网络/vod 不可用） | 回调错误被 `_, _ =` 吞掉，视频停留在 `TRANSCODING`；系统**没有针对 TRANSCODING 超时的回收器**（Reaper 只清理上传会话） |
| **算力浪费** | 输入文件损坏等永久性错误 | 无 `NonRetryableErrorTypes`，同一损坏文件被完整下载并编码 3 次（每次最长 60 分钟） |
| **重试粒度过粗** | 最后一个档位或打包阶段失败 | Activity 整体重跑，之前已完成的编码产物全部作废 |

对照：分布式分片路径已经使用了 `temporal.NewNonRetryableApplicationError`（`distributed_activities.go`，`phase_c_test.go:1317` 有覆盖），说明模式在仓库中存在，只是未应用到单 Activity 路径。

### 4. 处置选项

- **选项 A（推荐）：把「终态判定」交给 Temporal，而非单次尝试。**
  - Activity 失败时只返回错误，**不**直接上报 `FAILED`；
  - 新增 `ReportTranscodeFailed` Activity，仅在 `Attempts` 达到上限时执行（可用 Temporal 的 `ActivityInfo.Attempt` 或 `workflow.ExecuteActivity(...).Get` 失败后再调一次上报 Activity）；
  - 为永久性错误（ffprobe 失败、容器损坏）定义 `NonRetryableErrorTypes`，立即上报；
  - 增加针对 `TRANSCODING` 超过阈值（如 90 分钟）的 Reaper，作为回调丢失的兜底。
- **选项 B：保留即时上报，但把 `FAILED` 改为非终态语义。** 新增 `TRANSCODE_RETRYING` 状态，UI 区分「重试中」与「最终失败」。改动面大，不推荐。
- **选项 C：Accept。** 仅补 Reaper 兜底。最小成本，但状态抖动与重复编码仍在。

### 5. 验收标准（选项 A）

- [ ] **AC-1**：单次瞬时失败（注入 ffmpeg 退出码 1）后视频状态保持 `TRANSCODING`，重试成功后进入 `AUDITING`，全程不出现 `FAILED`。
- [ ] **AC-2**：3 次失败后状态为 `FAILED`，且 `error_message` 为最后一次尝试的错误。
- [ ] **AC-3**：损坏输入文件只执行 1 次尝试即 `FAILED`（`NonRetryableErrorTypes` 生效，Temporal 历史中 `attempt = 1`）。
- [ ] **AC-4**：人为让 `media-vod` 不可达后再让转码失败，Reaper 在阈值内把视频置为 `FAILED` 并记录审计日志。
- [ ] **AC-5**：`go test ./app/transcode-worker/... ./app/media-vod/...` 全绿；新增单测覆盖 AC-1~AC-3。

### 6. 关联

[REQ-1.3](delivery/phase-1/REQ-1.3-vod-pipeline.md) · [REQ-OPT-2 磁盘水位](delivery/phase-5/REQ-OPT-2-disk-guard-mot.md) · [08 §三](08-production-evolution-and-benchmarking.md)

---

## DT-009：转码编排三套实现并存，遗留 `WorkerServer` 仍默认启动

### 1. 现象与证据

同一个「探测 → 编码 → 封面/雪碧图 → CMAF 打包 → 回调」流程存在**三套**实现：

| 实现 | 位置 | 触发方式 | 特性完整度 |
| :--- | :--- | :--- | :--- |
| ① 遗留进程内流水线 | `app/transcode-worker/internal/biz/pipeline.go` `PipelineUsecase.Process` | `cmd/transcode-worker/main.go:44-47` **无条件**装配 `biz.NewWorkerServer(pipeline, 128)` | 无 MOT、无磁盘守卫、无临时盘 Reaper；`reportFailure` 结果被忽略 |
| ② Temporal Activity（生产路径） | `app/transcode-worker/internal/data/vod_transcode_activity.go` `runPipeline` | `TEMPORAL_ADDR` 配置后注册 | MOT split、`ScratchAdmissionGuard`、HEVC 失败跳过、copy 失败逐档软编回退；**无水印、无 Shaka Packager、无 CBCS 加密、无 .mpd**（2026-12-20 复审修正，原表述有误，详见 DT-020） |
| ③ media-vod 本地真实管道 | `app/media-vod/internal/data/minio_pipeline.go:215-269` `LocalTemporalClient.runRealMinioPipeline` | `MINIO_REAL_PIPELINE=true` 且无 `TEMPORAL_ADDR` | 通过 Docker 调 ffmpeg，15 分钟超时，仅用于本地联调 |

```go
// app/transcode-worker/cmd/transcode-worker/main.go:44-60
runner := data.NewExecMediaRunner()
reporter := &data.MemoryResultReporter{}                     // 结果丢弃
pipeline := biz.NewPipelineUsecase(runner, reporter)
workerSrv := biz.NewWorkerServer(pipeline, 128)              // ① 常驻 128 并发工作池
servers := []transport.Server{workerSrv, data.NewScratchReaperServer(cfg)}
if addr := strings.TrimSpace(os.Getenv("TEMPORAL_ADDR")); addr != "" {
    ...
    temporalWorker, err := data.NewTemporalWorkerServer(addr, taskQueue)   // ②
    servers = append(servers, temporalWorker)
}
```

### 2. 设计意图分析

① 是 REQ-1.3 的阶段 1 实现（先跑通再编排）；② 是接入 Temporal 后的重写；③ 是为了「media-vod 单进程本地联调」加的捷径。三者并存是迭代演进的正常副产物，问题在于**① 没有在 ② 落地后退役**，且仍然无条件启动。

### 3. 风险与影响面

- **行为漂移**：修复 bug 或新增策略（如 DT-008 的重试语义、HEVC 回退）时需要判断改哪一套，漏改不报错。
- **资源占用**：① 常驻 128 个 goroutine 的工作池，`MemoryResultReporter` 丢弃一切结果——若有任何路径向其投递任务，任务会被「成功执行但结果丢失」。
- **阅读成本**：新人难以判断哪条是生产路径（本阶段预审时亦需额外甄别）。

### 4. 处置选项

- **选项 A（推荐）：退役 ①。** 删除 `biz.NewWorkerServer` 的默认装配（保留 `PipelineUsecase` 供单测与 ③ 复用）；`main.go` 在未配置 `TEMPORAL_ADDR` 时**启动失败并提示**，而不是退化为丢弃结果的进程内池。**前置依赖（2026-12-20 复审补充）：先完成 [DT-020](#dt-020生产-temporal-转码路径缺-shaka-双清单cbcs-加密暗水印文档表述与代码不符) 的能力迁移——Shaka/CBCS/暗水印/ffprobe 的唯一实现都在 ①，直接退役等于删除这些能力。**
- **选项 B：保留 ① 但改为显式启用。** 增加 `VOD_LEGACY_INPROCESS_WORKER=true` 开关，默认关闭。
- **选项 C：Accept。** 在 03 文档标注「生产路径仅为 ②」。不解决资源与漂移问题。

### 5. 验收标准（选项 A）

- [ ] **AC-1**：`transcode-worker` 在无 `TEMPORAL_ADDR` 时启动失败，日志给出明确配置指引。
- [ ] **AC-2**：仓库中 `NewWorkerServer` 仅在 `_test.go` 中被引用。
- [ ] **AC-3**：`go build ./...`、`go test ./app/transcode-worker/...` 全绿；本地联调文档（06）更新为「必须启动 Temporal CLI」。

### 6. 关联

[REQ-1.3](delivery/phase-1/REQ-1.3-vod-pipeline.md) · [REQ-OPT-4 分布式并行](delivery/phase-5/REQ-OPT-4-distributed-gop-keda.md) · [06 本地开发](06-local-dev-and-roadmap.md)

---

## DT-010：MinIO 凭据缺省值为可用的管理员账号

### 1. 现象与证据

两个服务在环境变量缺失时**静默回退到可用的管理员凭据**：

```go
// app/media-vod/internal/data/minio_pipeline.go:50-51
AccessKey: envOr("MINIO_ACCESS_KEY", "minioadmin"),
SecretKey: envOr("MINIO_SECRET_KEY", "minioadmin"),

// app/transcode-worker/internal/data/minio_s3.go:137-138
AccessKey: envOrDefault("MINIO_ACCESS_KEY", "minioadmin"),
SecretKey: envOrDefault("MINIO_SECRET_KEY", "minioadmin"),
```

`local-infra/docker-compose.yml:22-23` 的 MinIO 正是这两个值，因此本地「零配置即可用」；但同一缺省也会在生产环境变量缺失时生效。

### 2. 设计意图分析

本地开发体验优先：`docs/06` 要求「15 分钟拉起全套联调环境」，缺省凭据免去了配置步骤。这是常见的便利性取舍，问题在于**没有把「本地」与「生产」的边界显式化**。

### 3. 风险与影响面

| 风险 | 说明 |
| :--- | :--- |
| 误连 | 生产若漏配 Secret，服务不会启动失败，而是用 `minioadmin` 去连接；若生产 MinIO 恰好保留默认账号（违规但常见），将以管理员权限读写 |
| 审计盲区 | 缺省凭据的访问在日志中与正常访问无异 |
| 红线 | [03 §4.4](03-service-boundaries-and-specs.md)「密钥严禁提交到 Git 仓库」——缺省值虽是公开的开发凭据，但其在生产装配路径中可达 |

### 4. 处置选项

- **选项 A（推荐）：显式开发开关。** 缺省凭据仅在 `MINIO_INSECURE_DEV_DEFAULTS=true` 时生效，否则缺失即 `log.Fatalf`；`local-infra/docker-compose.yml` 与 06 文档同步设置该开关。
- **选项 B：缺省改为空字符串 + 启动校验。** 效果等同 A，但本地需额外配置。
- **选项 C：Accept。** 记录为已知限制。

### 5. 验收标准（选项 A）

- [ ] **AC-1**：未设置开关且缺少 `MINIO_ACCESS_KEY` 时，`media-vod` 与 `transcode-worker` 启动失败并提示变量名。
- [ ] **AC-2**：设置开关后本地行为不变（06 冒烟步骤通过）。
- [ ] **AC-3**：`pkg/deploy/manifest_test.go` 断言 Helm chart 不为业务 Pod 注入该开关。

### 6. 关联

[03 §4.4](03-service-boundaries-and-specs.md) · [05 配置清单](05-provisioning-checklist.md) · [06 本地开发](06-local-dev-and-roadmap.md)

---

## DT-020：生产 Temporal 转码路径缺 Shaka 双清单/CBCS 加密/暗水印，文档表述与代码不符

> 来源：2026-12-20 复审（通读 `vod_transcode_activity.go` 全文与 `distributed_activities.go`，全文检索 `watermark/packager/cbcs/encrypt/key_id` 零命中）。

### 1. 现象与证据

四项「已实现」的能力只存在于**遗留路径 ①**（`ExecMediaRunner` + `PipelineUsecase`），生产 Temporal 路径（单机 ② 与分布式）全部缺席：

| 能力 | 路径 ①（遗留，未接 Temporal） | 路径 ②（生产 Temporal） |
| :--- | :--- | :--- |
| ffprobe JSON 探测 | ✅ `ffmpeg_packager.go:47-74` | ❌ 用 `ffmpeg -i` stderr 正则（`parseProbeMetadata`） |
| Shaka 单份 CMAF + `.mpd`/`.m3u8` 双清单 | ✅ `BuildPackagerArgs`（`ffmpeg_packager.go:170-207`） | ❌ 纯 FFmpeg fMP4 HLS，无 `.mpd` |
| CBCS 加密（Widevine/FairPlay，raw key） | ✅ `--enable_raw_key_encryption --protection_scheme cbcs` | ❌ `EnableDRM` 仅透传落库，产物明文 |
| 暗水印（forensic drawtext + MP4 metadata） | ✅ `BuildTranscodeArgs` + `watermark.go:194` | ❌ 转码 `-vf` 只有 scale |

派生失真：

- `DashManifestPath` 与 `HlsManifestPath` 回填**同一个** `master.m3u8`（`vod_transcode_activity.go:472-473`），BFF 却按 `STREAM_KIND_VOD_DASH` 为它签发「DASH 线路」（`bff.go:352-360`）——DASH 播放器拿到的是 HLS 清单；
- `enable_drm=true` 的视频播放时照常签发 PlayToken（`bff.go:396-412`），但流未加密：**比「无 DRM」更糟，是「假 DRM」**（播放器按加密流协商 EME 会失败，或明文内容徒有 DRM 标记）；
- **文档失真已修正**：DT-009 原表格把「水印、Shaka Packager」标在路径 ② 名下（本次已改正）；[16 附录](16-stage-7-drm-gslb-review.md)「审核失败 fail-closed」仅对未接线路径成立（已加注，另见 [BUG-005](bugs/BUG-005-vod-auto-approve-moderation-bypass.md)）。

验收影响：REQ-1.3 **AC-3**（ffprobe + Shaka CMAF 双清单）、REQ-3.1（CBCS）、REQ-3.2（服务端暗水印）在生产路径上**不成立**，目前仅由路径 ① 的测试证明「能力存在」。

### 2. 设计意图分析

② 重写时优先解决了生产化关切（MOT、磁盘守卫、copy 回退、HEVC 跳过、分布式），把「产物形态」简化为 HLS-only 以尽快闭环；Shaka/加密/水印留在 ① 未迁移。这是合理的迭代顺序，问题在于**迁移没有发生、文档却按迁移完成后的状态记载**，导致 DT-009 的「退役 ①」决策若按原文执行会删除唯一实现。

### 3. 风险与影响面

| 风险 | 说明 |
| :--- | :--- |
| 假 DRM | `drm_enabled` 落库 + PlayToken 签发，但内容明文；对版权方是虚假承诺 |
| DASH 不可用 | `.mpd` 不存在，DASH 端点实际返回 HLS；双协议承诺（REQ-1.3）落空 |
| 溯源缺失 | 生产产物无暗水印，泄露溯源（REQ-3.2 服务端半环）失效 |
| 决策误导 | DT-009 按原表述执行「退役 ①」= 删除 Shaka/CBCS/水印的全部实现 |

### 4. 处置选项

- **选项 A（推荐）：能力迁移后再退役 ①。** 把 ① 的 Shaka 打包（含 CBCS）、暗水印滤镜、ffprobe 探测迁移进 ②（打包步骤替换手写 master 渲染，或保留 HLS 快路径、DRM 视频走 Shaka 分支）；迁移完成后按 DT-009 选项 A 退役 ①。
- **选项 B：Accept 为演示边界 + 修正文档。** 在 03/08 与 REQ-1.3/3.1/3.2 标注「生产路径 HLS-only、无加密水印」，`EnableDRM` 在 ② 中显式拒绝或降级标记，`DashManifestPath` 不再假填。成本最低，但四项能力继续悬空。
- **选项 C：立即对齐。** ② 直接改为调 `PackageCMAF`。改动小但丢弃 ② 的 MOT/copy 快路径收益，需重测性能。

### 5. 验收标准（选项 A）

- [ ] **AC-1**：`enable_drm=true` 的视频产物经 `shaka packager` 加密（`ffprobe`/`mp4dump` 可见 `encv/enca` + cbcs），PlayToken 换 license 后可解密播放。
- [ ] **AC-2**：产物同时含 `.mpd` 与 `.m3u8`，指向同一份 `.m4s`；`DashManifestPath` 指向真实 `.mpd`。
- [ ] **AC-3**：生产产物可提取 forensic 水印标签（`VerifyForensicTag` 通过）。
- [ ] **AC-4**：`enable_drm=false` 视频保留现有 MOT/copy 快路径，性能不回归。
- [ ] **AC-5**：REQ-1.3 AC-3、REQ-3.1、REQ-3.2 的验收在生产路径（Temporal）上重跑通过；DT-009 退役 ① 的前置条件解除。

### 6. 关联

[DT-009](#dt-009转码编排三套实现并存遗留-workerserver-仍默认启动) · [DT-016](16-stage-7-drm-gslb-review.md)（license 侧模拟，与本条互补） · [REQ-1.3](delivery/phase-1/REQ-1.3-vod-pipeline.md) · [REQ-3.1](delivery/phase-3/REQ-3.1-drm-cbcs.md) · [REQ-3.2](delivery/phase-3/REQ-3.2-dual-watermark.md) · [BUG-001](bugs/BUG-001-vod-quality-switch-stall-early-end.md)（copy 档对齐问题迁移时需一并处理）

---

## DT-021：media-vod 半配置（有 DATABASE_URL、无 TEMPORAL_ADDR）静默回落，上传永久卡 TRANSCODING

> 来源：2026-12-20 复审。与 DT-009 建议的 worker 侧 fail-fast 配对的是 media-vod 侧的同类缺口。

### 1. 现象与证据

```go
// app/media-vod/cmd/media-vod/factory.go:42-57
if temporalAddr != "" {
    wf, err := data.NewTemporalWorkflowClient()
    ...
} else {
    local := data.NewLocalTemporalClient()
    if memoryRepo != nil {          // PG 模式下 memoryRepo == nil
        local.AttachRepo(memoryRepo)
    }
    workflow = local
}
```

`LocalTemporalClient.StartVodTranscodeDAG`（`minio_pipeline.go:215-225`）只在 `RealPipelineEnabled && repo != nil` 时才执行真实管道。组合 `DATABASE_URL` 有值 + `TEMPORAL_ADDR` 缺失时：repo 是 PG、local 客户端没有 attach 任何 repo——`CompleteUpload` 正常返回 `TRANSCODING` 与 workflowID，但**没有任何执行体**，视频永久停在 TRANSCODING，全程无报错日志。

### 2. 设计意图分析

本地零依赖联调（全内存 + 本地管道）与生产（PG + Temporal）各自成立；半配置是两者之间的无效组合，装配层没有把它识别为错误。

### 3. 风险与影响面

- 生产漏配 `TEMPORAL_ADDR` 时服务「看起来正常」：上传、秒传、查询全部可用，唯独转码静默不执行；
- 与 DT-008 的「TRANSCODING 无超时回收器」叠加，悬挂无任何兜底；
- 排查成本高：故障表现（卡状态）与根因（装配组合）相距两层。

### 4. 处置选项

- **选项 A（推荐）：装配 fail-fast。** `dsn != "" && temporalAddr == ""` 时启动失败，日志明示「PG 持久化必须搭配 Temporal」；全内存本地模式保持现状。与 DT-009 AC-1（worker 侧 fail-fast）成对落地。
- **选项 B：半配置降级可用。** 为 local 客户端补 PG repo 适配。成本高且鼓励无效拓扑，不推荐。
- **选项 C：Accept。** 仅记录。依赖部署清单保证，无代码闸门。

### 5. 验收标准（选项 A）

- [ ] **AC-1**：`DATABASE_URL` 有值且 `TEMPORAL_ADDR` 为空时 media-vod 启动失败，日志包含两个变量名与修复指引。
- [ ] **AC-2**：全内存本地模式（两者均空）行为不变，06 冒烟步骤通过。
- [ ] **AC-3**：正常组合（两者均有）行为不变；新增装配单测覆盖三种组合。

### 6. 关联

[DT-008](#dt-008转码失败上报与-temporal-重试语义冲突) · [DT-009](#dt-009转码编排三套实现并存遗留-workerserver-仍默认启动) · [05 配置清单](05-provisioning-checklist.md) · [06 本地开发](06-local-dev-and-roadmap.md)

---

## 附录 A：本阶段覆盖文件与结论

| 环节 | 文件 | 结论 |
| :--- | :--- | :--- |
| 前端分片 | `web/.../lib/multipartUpload.ts` | 默认并发 4、重试 3 次指数退避（`:403-405`），`localStorage` 检查点（`:90-91`）；失败分片从持久化检查点恢复 |
| 前端单片 | `web/.../lib/minioUpload.ts` / `utils/uploadStore.ts` | 单片 PUT 直传与分片并列；检查点含 `uploadId` / `rawObjectKey`，敏感度低 |
| 会话规划 | `app/media-vod/internal/biz/multipart.go` | `PlanMultipartUpload` 决定单片/分片；`mergeMultipartParts`（`:247-330`）以 MinIO `ListParts` 为权威，强制覆盖 1..N 并校验 etag |
| raw key | `multipart.go:217-219` | `raw/{owner}/{videoId}{ext}`——可预测，构成 [BUG-002](bugs/BUG-002-vod-complete-upload-missing-ownership-check.md) 的利用前提 |
| 直传签名 | `app/media-vod/internal/data/vod_repo.go:541+` / `s3_multipart.go` | `MinioStorageSigner` 同时实现 `StorageSigner` 与 `MultipartStorageClient`，构造函数据此能力探测 |
| DAG | `app/transcode-worker/internal/biz/workflow.go` | 三种工作流共享同一 Activity 选项；输入 JSON 双拼法反序列化（`:69-124`，Go 侧 DT-002 同构） |
| Activity | `vod_transcode_activity.go` | 入口区分磁盘压力（改派）与其他失败（标 FAILED）；二阶段升档失败**不**回退 READY（`:105-107`） |
| 回调 | `:574-600` | `reportFailure` 使用 `context.WithoutCancel` + 10s 超时，但结果被忽略 |

## 附录 B：本阶段沉淀的模式与自检

**模式**
1. **权威数据源回退**：客户端分片清单仅作提示，缺失/不完整时回源对象存储（`vod.go:342-362`）。
2. **工作流 ID 即幂等键**：`wf-vod-<videoId>` 使重复触发命中 Temporal 去重（`temporal_client.go:187`）。
3. **二阶段不回退**：热度升档失败不把已上架视频标失败（`vod_transcode_activity.go:105-107`，`pg_vod_repo.go:534-560`）——与 DT-008 的一阶段行为形成对照。

**自检问题**
1. 视频在第 2 次重试成功时，用户在 UI 上看到过哪些状态？
2. 为什么磁盘压力错误不会被标 FAILED，而其他瞬时错误会？
3. 三套转码实现中，哪一套会在生产 Pod 中常驻 128 个 goroutine？
4. 若生产漏配 `MINIO_SECRET_KEY`，服务的行为是什么？

## 关联

[11 设计张力台账](11-design-tradeoffs-and-tech-debt.md) · [12 路线图与评审](12-code-reading-roadmap-and-stage-review.md) · [10 分片直传架构评审](10-vod-multipart-upload-and-architecture-review.md) · [docs/delivery/phase-7](delivery/README.md)
