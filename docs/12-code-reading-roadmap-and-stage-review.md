# 12. 代码精读路线图与阶段评审记录

> **文档定位**：本文档是对「系统性精读本仓库」这条学习/评审路线的**规划 + 审查**记录。它回答三个问题：
> 1. 按什么顺序读、每个阶段读什么、读到什么算过关（路线图）；
> 2. 已经走过的阶段，实际覆盖了什么、发现了什么、规划哪里写错了（已执行阶段评审）；
> 3. 尚未走的阶段，范围核对后需要补什么、前置依赖是否满足（未执行阶段预审）。
>
> 与其他治理文档的关系：精读中发现的**设计权衡**记入 [11 设计张力台账](11-design-tradeoffs-and-tech-debt.md)（`DT-XXX`）；**可复现缺陷**记入 [bugs](bugs/README.md)（`BUG-XXX`）；本文档只记录**路线与评审过程**，不重复收录问题正文，仅链接。

---

## 1. 路线图总原则

**契约优先 → 纵切一条链 → 横向铺开 → 最后看演进与运维。**

- **不按目录字母序读**，按请求/数据流向读。
- **`docs/08/09/10` 后置**：它们是演进增量，其中「现状短板」盘点是历史快照（已被 phase-5/6/7 大部分修复），先读会误判当前能力。
- **测试即规格**：每个 `biz/*_test.go` 先于实现文件阅读。
- **双模式渐进**：四个有状态服务的 `cmd/*/factory.go` 均为「环境变量驱动的内存/真实中间件双模式装配」，先内存模式读懂逻辑，再逐个接入真实依赖。

---

## 2. 审查维度

每个阶段按五个维度审查：

| 维度 | 审查问题 |
| :--- | :--- |
| **目标清晰度** | 阶段结束时「能回答什么问题」是否明确、可检验 |
| **范围覆盖度** | 规划列出的文件是否存在；对照仓库实际文件清单有无重要遗漏 |
| **可验证性** | 是否有可运行的验证手段（测试、UI、中间件观察） |
| **执行结论** | 已执行的：实际读了什么、发现了什么、哪些表述被证据修正 |
| **规划偏差与修订** | 规划本身的错误、范围过大/过小、顺序依赖问题，以及修订后的安排 |

---

## 3. 路线图总表

| 阶段 | 名称 | 核心目标 | 状态 | 主要产出 / 关联条目 |
| :--- | :--- | :--- | :--- | :--- |
| 0 | 环境拉起 | 建立活的系统直觉 | **已完成**（用户已跑通） | 端口对齐表（§4.0） |
| 1 | 设计文档 | 建立分层与边界心智模型 | **已讲解（概述级）** | 细读由读者自行完成 |
| 2 | 契约与工程骨架 | 前后端如何对齐 | **已执行** | DT-001 / DT-002 / DT-003 |
| 3 | `media-vod` 四层 | 吃透单服务内部结构 | **已执行** | [BUG-002](bugs/BUG-002-vod-complete-upload-missing-ownership-check.md) · DT-004 / 005 / 007（正文在 [11](11-design-tradeoffs-and-tech-debt.md)） |
| 4 | 点播全链路纵切 | 最长最完整的链路 | **已执行（含 12-20 复审）** | [13](13-stage-4-vod-pipeline-review.md) · DT-008 / 009 / 010 / 020 / 021 · [BUG-005~008](bugs/README.md) |
| 5 | 直播与连麦 | 媒体流与信令解耦 | **已执行** | [14](14-stage-5-live-review.md) · [BUG-003](bugs/BUG-003-live-webhook-missing-source-auth.md) · DT-011 / 012 |
| 6 | 互动与账务 | 强一致 vs 可降级分界 | **已执行** | [15](15-stage-6-interact-review.md) · [BUG-004](bugs/BUG-004-gift-unit-price-client-controlled.md) · DT-013 / 014 / 015 |
| 7 | 版权 / 调度 / 审核 | 信任与合规边界 | **已执行** | [16](16-stage-7-drm-gslb-review.md) · DT-016 / 017 |
| 8 | QoE 闭环与容灾 | 把前面所有阶段串起来 | **已执行** | [17](17-stage-8-qoe-review.md) · DT-006 |
| 9 | 演进史与生产部署 | 架构如何长成今天的样子 | **已执行** | [18](18-stage-9-evolution-deploy-review.md) · DT-018 / 019 · H2 对照完成 |

---

## 4. 已执行阶段评审

### 4.0 阶段 0：环境拉起

**目标**：不读代码，先把中间件 + 7 个 Go 服务 + 前端跑起来。

**评审结论**：目标达成（用户已跑通相关测试）。本阶段最有价值的产出不是「跑通」本身，而是启动过程中**核实出的端口默认值冲突**，这是文档里没有、只有实际启动才会暴露的事实：

| 服务 | 自身默认端口 | 上游期望 | 处理 |
| :--- | :--- | :--- | :--- |
| media-vod | `:9001` | bff 期望 `9001` | 一致；但 compose 中 worker 用 `19001`，需统一 |
| live-ctrl | gRPC `:9002` / hook `:8001` | `9002` / `srs.conf` 指向 `8001` | 一致 |
| **gslb-cdn** | **`:9005`** | bff 期望 **`9003`** | 冲突，需 `GSLB_GRPC_ADDR=:9003` |
| **interact** | **`:9003`** | bff 期望 **`9005`** | 冲突，需 `INTERACT_GRPC_ADDR=:9005` |
| drm-license | `:9004` / HTTP `:8002` | `9004` | 一致 |
| qoe-ingest | `:9006` / HTTP `:8003` | vite `/qoe` → `8003` | 一致 |
| **bff-web** | **`:8000`** | vite `/api` → **`18080`** | 冲突，需 `BFF_HTTP_ADDR=:18080` |

**规划偏差**：原规划把「端口对齐」当作注意事项，实际它是**本阶段的主体产出**。已记入 [11 附录 B](11-design-tradeoffs-and-tech-debt.md)（本地开发体验类），建议补统一 `.env` 样例。

---

### 4.1 阶段 1：设计文档

**目标**：读 `docs/01`（拓扑）、`docs/03`（边界矩阵）、`docs/02 §4`（禁止项），建立「为什么这样拆」的心智模型。

**评审结论**：三份文档的选择正确——`03` 的 MUST DO / MUST NOT 矩阵是后续所有阶段判断「这段代码是否越界」的依据，必须在读代码前建立。

**规划偏差与修订**：
- 规划遗漏了 `docs/11`（本路线执行过程中新增）。后续读者应在阶段 1 一并浏览 DT-001~003，因为它们直接修正了 `02` 文档中的两处不实表述。
- `docs/08` 的「As-Is 现状盘点」确认为历史快照：其中列为「短板」的 Lifecycle TTL、MOT、磁盘水位、GOP 分布式等均已在 phase-5 落地。**后置阅读的决策正确**，应在 `08` 文档头部加一句提示，避免新读者误判。

---

### 4.2 阶段 2：契约与工程骨架（已执行）

**实际覆盖**：

| 层 | 精读文件 | 结论 |
| :--- | :--- | :--- |
| 错误码 | `api/common/v1/error_reason.proto` | 状态码由 `errors.code` 注解生成；403 拆三个 reason、402/422 语义化，前端可精确分支 |
| 对外契约 | `api/bff/web/v1/bff.proto` | BFF 契约对内部契约做两件事：**削掉身份字段**（`owner_uid`）、**聚合多域响应**（含 `degraded_modules` 降级声明） |
| 生成链 | `buf.gen.yaml` → `*_http.pb.go` | 16 个 REST 端点自动注册；唯一手写路由是 `master.m3u8`（媒体产物，非 JSON） |
| 中间件 | `pkg/middleware/middleware.go` | 顺序 `recovery → BBR → TimeoutGuard → JWTAuth`；`TimeoutGuard` 尊重上游 deadline 只做兜底 |
| 前端契约 | `types.ts` / `adapters.ts` / `api.ts` | 三层隔离 Raw → adapters → Domain；Raw 层抹平 protojson 的 camelCase / int64-as-string / enum 符号名 |
| 存储契约 | `sqlc.yaml` / `migrations/` | 传输契约（proto）与存储契约（schema）分离，靠 biz/data 映射 |

**执行发现（已落档）**：DT-001（TS 类型手写、未生成）、DT-002（snake/camel 双写）、DT-003（region/isp/hevc 客户端声明）。详见 [11](11-design-tradeoffs-and-tech-debt.md)。

**被证据修正的表述**（记录在此以免重犯）：
1. 初判 DT-002 为「技术债」，核实 `adapters.test.ts:350/456/551` 后修正为「被测试锁定的兼容契约」，清理须先改测试。
2. 初判「后端已统一 camelCase」，核实 `api.ts:138` QoE 上报请求体后修正为「仅 BFF 响应成立，QoE 入参合法使用 snake_case」。

**范围遗漏（留待后续阶段）**：`gslb` / `drm` / `interact` / `live` 四份领域 proto 未逐一精读，分别在阶段 5~7 结合实现阅读；`common.v1.PageRequest` 嵌套查询参数绑定（前端传 `page.page`）未深入，属 Kratos HTTP 绑定细节，优先级低。

---

### 4.3 阶段 3：`media-vod` 四层（已执行）

**实际覆盖**：

| 层 | 精读文件 | 关键结论 |
| :--- | :--- | :--- |
| cmd | `main.go` / `factory.go` | `transportServers` 把 GRPC / Reaper / HeatScheduler 摊平为 `kratos.Server`；factory 按 `DATABASE_URL` / `TEMPORAL_ADDR` / `CLICKHOUSE_HTTP_URL` 渐进装配，热度调度需 `TieredTranscodeStore` ∧ `HQWorkflowClient` 双能力断言 |
| server | `grpc.go` / `reaper.go` | 500ms 超时、无 JWT（内网信任调用方）；Reaper 是 `transport.Server` 优雅停机的范本实现 |
| service | `vod.go` | 13 个方法两种形态（纯转发 / 解包重组），零业务分支 |
| biz | `vod.go` | 3 个必需接口 + 4 个可选扩展接口（运行时断言）；零外部依赖；不信任客户端分片清单（缺 etag 回源 MinIO） |
| data | `vod_repo.go` / `pg_vod_repo.go` / `temporal_client.go` | 内存实现用 `proto.Clone` 消除别名；部分唯一索引与秒传查询对齐；`UpdateTranscodeResult` 三分支状态机 + `FOR UPDATE`；workflow ID 做幂等键 |
| 测试 | `vod_gc_test.go` | 5 个视频只删 1 个 + 幂等 + 能力缺失安全 + 零值安全 |

**执行发现**（深挖归属校验后定性，**待落档**，见 §7）：

| 编号 | 发现 | 定性 | 证据 |
| :--- | :--- | :--- | :--- |
| A | `CompleteUpload` 全链路无归属校验 | **缺陷（P1）** | `vod.proto:61-66` 无 owner 字段；`bff.go:116-127` 不取 `callerUID`；`vod.go:294-302` 采信客户端 rawKey；`pg_vod_repo.go:441-444` 无状态守卫 |
| B | multipart 归属检查 `ownerUID != "" &&` 为 fail-open | 设计瑕疵（P3，当前不可利用） | `multipart.go:356/430/471/485` |
| C | 秒传跨 owner 复用 | 权衡（READY 视频为公开内容） | `vod.go:132-139`；播放侧 `bff.go:323-424` 不校验 owner |
| D | sqlc 生成物零服务引用 | 文档偏差 | 全仓库无 `pkg/db/sqlc` / gorm import；仅 `pkg/db/schema_test.go:84` 断言 |
| E | `GetVodPlayback` 不检查 `video.Status` | 关联观察 | 对 BLOCKED 视频也签发 DRM play token，仅靠前端 `onlyReady` 过滤 |

**规划偏差与修订（重要）**：
- **阶段 3 范围过大**。`media-vod` 实际含四个子域：四层骨架、multipart（`multipart.go` 17 KB + `s3_multipart.go` 15 KB）、热度升档（`heat_escalation.go`）、观看历史（`watch_history.go`）。本次只精读了骨架 + `vod.go`。
- **修订**：拆为 3a 四层骨架（**已完成**）、3b multipart（**并入阶段 4**，它是点播链路的上游）、3c 热度升档（**并入阶段 8**，它是 QoE 闭环的下游）、3d 观看历史（低优先级，阶段 4 结束后选读）。
- 原规划「换存储实现要改几个文件」的自检问题，被 `UpdateTranscodeResult` 的 READY-merge 分支证明比预期复杂：换 repo 不只是换 SQL，还要复现「已上架视频补档位不回退状态」的语义。

---

## 5. 未执行阶段预审

以下阶段尚未执行，审查内容为：**规划文件是否齐全（对照仓库实际清单）、前置依赖是否满足、需要补充的文件与关注点**。

### 5.4 阶段 4：点播全链路纵切

**前置依赖**：阶段 3a（`CompleteUpload` 已读）；建议先处理 §7 待决事项中的归属缺陷（A），否则精读时会在同一处反复撞到它。

**范围核对——原规划遗漏的文件**：

| 遗漏 | 为什么要补 |
| :--- | :--- |
| `app/media-vod/internal/biz/multipart.go` | `detectUploadMode`（单片/分片阈值）、`mergeMultipartParts`（权威合并算法）、`sortUploadedParts` |
| `app/media-vod/internal/data/minio_pipeline.go` | `NewMinioStorageSigner`：单片直传预签名与分片客户端是同一个对象（阶段 3 构造函数能力探测的来源） |
| `app/transcode-worker/internal/biz/pipeline.go` | `ProfileSpec` / `UseNVENC` 抽象，是 FFmpeg 命令行的配置源头 |
| `app/transcode-worker/internal/data/workflow_test.go` | DAG 结构的规格 |
| `web/.../lib/minioUpload.ts` | 单片 PUT 直传路径（与分片并列） |
| `web/.../utils/uploadStore.ts` | 断点续传的本地持久化（跨刷新恢复的来源） |
| `web/.../pages/VodUploadStudioPage.tsx`（48 KB） | 上传工作台，并发/重试/取消的 UI 编排 |

**关注点**：`vod_transcode_activity.go`（55 KB）是全仓最大单文件，预审建议**不要通读**，只读 `encodeABRRung` 与 MOT `split` 滤镜拼装两段；Shaka Packager 的 CMAF 产物结构对照 `minio_s3.go` 的上传目录布局一起看。

---

### 5.5 阶段 5：直播与连麦

**前置依赖**：阶段 2（`live.v1` 的 Webhook HTTP 注解）、阶段 3 的 `transport.Server` 模式（`abr_runner.go` 的进程生命周期同款）。

**范围核对——原规划遗漏的文件**：

| 遗漏 | 为什么要补 |
| :--- | :--- |
| `app/live-ctrl/internal/data/abr_runner.go` | 按需拉流的 ffmpeg 进程管理，`ReapIdle` 回收的对象 |
| `app/live-ctrl/internal/data/notifier.go` | Centrifugo 系统通知（连麦状态变更如何推给房间） |
| `app/live-ctrl/internal/data/pg_live_repo.go` | 房间状态持久化与连麦会话表 |
| `pkg/media/centrifugo/client.go` | 阶段 6 的前置，连麦状态先经它广播 |
| `web/.../lib/srsStreams.ts` / `streamUrl.ts` / `liveState.ts` | 前端如何把 `flvLines` / `hlsLines` / `abr_master_hls_url` 变成可播放 URL |
| `web/.../pages/LiveRoomPage.tsx`（68 KB） | 全仓最大页面，CDN ↔ RTC 切换的 UI 编排 |
| `local-infra/configs/srs.conf` / `livekit.yaml` | Webhook 回调的实际指向（`host.docker.internal:8001`） |

**关注点**：`rtc-switcher.ts`（76 KB）只读「上麦切入」「下麦切回」两个状态迁移；`abr.go` 注意它与 `media-vod` 的 `TemporalWorkflowClient` 在「本地 fallback vs 真实引擎」上的同构性。

---

### 5.6 阶段 6：互动与账务

**前置依赖**：阶段 5 已读 `centrifugo/client.go`。

**范围核对——原规划遗漏的文件**：

| 遗漏 | 为什么要补 |
| :--- | :--- |
| `app/interact/internal/server/grpc.go` | `LikeAggregator` 作为第 2 个 `transport.Server` 实例（`aggregator.go:148`），聚合窗口的生命周期 |
| `app/interact/internal/biz/moderation.go` + `data/pg_moderation_sink.go` | 弹幕审核事件落库路径 |
| `pkg/config/hot_config.go` | `interact.policy` 热更新的通用机制（阶段 7 的 `gslb` 权重、`bff.hevc.policy` 同源） |
| `web/.../lib/centrifugoClient.ts` / `sessions.ts` | WSS 连接、频道订阅、断线重连 |
| `web/.../components/DanmakuLayer.tsx` | Canvas 引擎与 React 的边界 |

**关注点**：`wallet.go` 的 Lua 脚本是全系统唯一「强一致」实现，重点看幂等键与余额扣减是否在同一脚本内原子完成；`gift_ledger_consumer.go` 看消费幂等（重复投递不重复落账）。

---

### 5.7 阶段 7：版权 / 调度 / 审核

**前置依赖**：阶段 2 的 DT-003（`region`/`isp` 信任边界）——本阶段要读 `scoreProvider` 与 `isDegraded`，正是 DT-003 风险的落点。

**范围核对——原规划遗漏的文件**：

| 遗漏 | 为什么要补 |
| :--- | :--- |
| `app/drm-license/internal/server/server.go` | HTTP（给播放器）与 gRPC（给 BFF）双端口装配 |
| `app/gslb-cdn/internal/data/gslb_store.go` | 热配置 + 健康状态的存储，`config.Watch` 热生效的落点 |
| `app/gslb-cdn/internal/biz/gslb.go` 的 `scoreProvider` / `isDegraded` | 阶段 2 只读了 `DispatchStream` 主干，打分与降级判定未读 |
| `web/packages/player-sdk/src/cdn-failover.ts` / `hevc-probe.ts` | 前端侧的切流与能力探测（DT-003 的另一半） |
| `web/.../components/WatermarkLayer.tsx` | 明水印 UI 层（暗水印在阶段 9 的 `watermark.go`） |

**关注点**：`pkg/cdn/signer.go` 的签名器抽象是「严禁硬编码单家 CDN」红线的实现；`pkg/moderation/trie.go` 的敏感词匹配与 `interact/moderation.go` 的关系。

---

### 5.8 阶段 8：QoE 闭环与容灾

**前置依赖**：阶段 3c（热度升档并入此处）、阶段 6（Kafka 生产者模式）。

**范围核对——原规划遗漏的文件**：

| 遗漏 | 为什么要补 |
| :--- | :--- |
| `app/qoe-ingest/internal/data/qoe_repo.go` | `GslbHealthUpdater`：**实际的自动切流链路**（gRPC 调 `UpdateCdnHealth`），与文档描述的「Prometheus 告警触发」不同，见 §6.1 |
| `app/qoe-ingest/internal/biz/qoe.go` 的 `QoeHealthEvaluator` | 阈值（3 分钟 / 卡顿 5% / 错误 2%）在代码里的真实实现 |
| `app/media-vod/internal/biz/heat_escalation.go` + `data/heat_clickhouse.go` | 从阶段 3 拆出的 3c：热度如何从 ClickHouse 反哺转码 |
| `app/media-vod/internal/server/heat_scheduler.go` | 第 3 个 `transport.Server` 实例 |
| `web/.../pages/QoeMonitorPage.tsx` | QoE 可视化，验证聚合口径 |

**预审发现（重要）**：见 §6.1 可观测性实现缺口。

---

### 5.9 阶段 9：演进史与生产部署

**前置依赖**：阶段 4（转码 Activity 已读）、阶段 8（KEDA 扩缩的队列深度信号来源已读）。

**范围核对——原规划遗漏的文件**：

| 遗漏 | 为什么要补 |
| :--- | :--- |
| `app/transcode-worker/internal/data/scratch_reaper.go` | 第 4 个 `transport.Server` 实例（`scratch_reaper.go:13`），临时盘孤儿目录回收 |
| `app/transcode-worker/internal/biz/distributed_workflow.go` | GOP fan-out / merge 的 DAG 定义（Activity 实现在 `distributed_activities.go`） |
| `app/transcode-worker/internal/data/ffmpeg_packager.go` | Shaka Packager 命令行与 CMAF 产物约定 |
| `pkg/deploy/manifest_test.go`（34 KB） | **Helm chart 的测试**，比读 `values.yaml` 更快理解三类节点池与 KEDA 的约束 |
| `docs/08` §三「选型对比」 | 此时读才有上下文：为什么选 Temporal fan-out 而非自研调度器、为什么选 S3 Lifecycle 而非应用扫桶 |

**关注点**：`git log --oneline` 的 `feat(opt-phase-a/b/c)` → `req-6.x` → `req-7.x` 序列与 `docs/delivery/phase-5~7` 一一对应，可交叉验证。

---

## 6. 规划本身的问题与修订

### 6.1 遗漏的横切主题：可观测性（预审阶段 8 时发现）

原路线图把「可观测性」隐含在阶段 8 的 QoE 闭环里，**没有单独审查服务端指标/链路的实现**。本次预审补查发现：

| 层 | 声明（文档/部署配置） | 实现（代码） |
| :--- | :--- | :--- |
| 服务端指标 | `docs/01 §5`「SRS / LiveKit / Centrifugo / APISIX 与所有 Kratos 服务统一暴露 Prometheus 指标」；`docs/02` 选型「Prometheus + Grafana + Loki + OpenTelemetry」 | **无**。全仓库 Go 代码无 `prometheus` / `otel` / tracing / logging 中间件引用 |
| 抓取配置 | `deploy/k8s/.../biz-services.yaml:27-30` 标注 `prometheus.io/scrape: "true"`、端口 `9090`、路径 `/metrics` | 服务未监听 9090，无 `/metrics` handler |
| 告警规则 | `deploy/monitoring/alerts.yaml` 引用 `qoe_player_stall_seconds_total` / `qoe_player_errors_total` / `qoe_player_heartbeats_total` | 代码中无这些指标名的导出；QoE 数据实际走 Kafka → ClickHouse，而非 Prometheus |
| 自动切流 | `docs/01 §5.3`「告警触发自动下调 Nacos 权重」 | 实际链路是 `qoe-ingest` 内 `QoeHealthEvaluator` → `GslbHealthUpdater`（gRPC `UpdateCdnHealth`），**与 Prometheus 告警无关** |

**审查结论**：可观测性目前是「部署配置 + 文档」层面的设计，服务端实现缺口需要作为独立事项跟踪。它与 DT-001（文档与实现偏差）同类但影响面更大（生产 SLO 告警实际不会触发）。建议：
1. 立 `DT-006`：服务端 Prometheus/OTel 实现缺失，部署侧抓取与告警配置为「悬空」状态；
2. 阶段 8 精读时把「真实切流链路」与「文档描述链路」的差异作为核心关注点；
3. 在路线图中新增**横切主题 H1：可观测性**，阶段 8 之后统一审查。

### 6.2 其他横切主题（建议补入路线图）

| 编号 | 主题 | 为什么是横切 | 建议审查时机 |
| :--- | :--- | :--- | :--- |
| H1 | 可观测性 | 见 §6.1 | 阶段 8 后 |
| H2 | 优雅停机 `transport.Server` 模式 | 已识别 4 处实例（`reaper.go` / `heat_scheduler.go` / `aggregator.go` / `scratch_reaper.go`），应在各阶段读完后横向对照一次实现差异 | 阶段 9 |
| H3 | 测试策略 | `app/*/export.go` 的 loopback 装配模式（5 个服务）+ `test/integration/chaos_e2e_test.go`，是「无 Docker 也能跑全链路测试」的关键 | 阶段 8 |
| H4 | 信任边界 | 已有 [11 附录 A](11-design-tradeoffs-and-tech-debt.md) 字段级总表；阶段 3 深挖后应补充「资源归属类」字段（`video_id` / `room_id` 的归属校验） | 持续，每阶段末更新 |
| H5 | 配置热更新 | `pkg/config/hot_config.go` 被 `bff.hevc.policy` / `interact.policy` / gslb 权重三处复用，应统一看一次 | 阶段 6 |

### 6.3 顺序依赖的问题

- 阶段 4 对阶段 3 的依赖成立，但**阶段 3 遗留的归属缺陷（A）会在阶段 4 的 `CompleteVodUpload` 处再次出现**，建议先处理或至少先落档，避免精读被打断。
- 阶段 8 依赖阶段 3c（热度升档），拆分后需确保 3c 不被遗忘。
- 阶段 5 的 `pkg/media/centrifugo/client.go` 是阶段 6 的前置，原规划放在阶段 6 才读，建议提前到阶段 5。

### 6.4 对 `docs/08` 的阅读提示

建议在 `docs/08` 头部增加一行：「本文第一部分为撰写时的历史快照，所列短板多数已由 phase-5（REQ-OPT-1~4）落地，当前能力以 `docs/delivery/phase-5` 与代码为准。」避免新读者按「As-Is」判断现状。

---

## 7. 待决事项

以下事项在已执行阶段中识别，尚未落档或尚未决策（精读过程中曾提出，待确认）：

| 编号 | 事项 | 来源 | 建议归属 | 状态 |
| :--- | :--- | :--- | :--- | :--- |
| P-1 | `CompleteUpload` 无归属校验（缺陷 A）+ `GetVodPlayback` 无状态门禁（E） | 阶段 3 深挖 | [BUG-002](bugs/BUG-002-vod-complete-upload-missing-ownership-check.md) | **已落档** / 待修复 |
| P-2 | multipart 归属检查 fail-open（B） | 阶段 3 深挖 | [DT-004](11-design-tradeoffs-and-tech-debt.md) | **已落档** / 待评审 |
| P-3 | 秒传跨 owner 复用（C） | 阶段 3 深挖 | [DT-005](11-design-tradeoffs-and-tech-debt.md) | **已落档** / 待评审 |
| P-4 | sqlc 生成物零服务引用（D） | 阶段 3 | [DT-007](11-design-tradeoffs-and-tech-debt.md) | **已落档** / 待评审 |
| P-5 | 服务端 Prometheus/OTel 实现缺失 | §6.1 | [DT-006](17-stage-8-qoe-review.md) | **已落档** / 待评审 |
| P-6 | `docs/08` 历史快照提示 | §6.4 | 文档修订 | 待处理 |
| P-7 | README 导航 `07` 编号重复 | 阶段落档时发现 | 文档修订 | 待处理 |
| P-8 | DT-001~003 的处置决策（Accept / Plan / Fix） | 阶段 2 | [11](11-design-tradeoffs-and-tech-debt.md) | 待评审 |
| P-9 | 阶段 4~9 新增条目 DT-008~021 与 BUG-003~008 的处置决策（点播项已排入阶段 8 [19](19-vod-pipeline-hardening-and-optimization-plan.md)） | 阶段 4~9 & 12-20 复审 | [11 总表](11-design-tradeoffs-and-tech-debt.md) / [bugs](bugs/README.md) / [19](19-vod-pipeline-hardening-and-optimization-plan.md) | 排期中（点播项已立项） |
| P-10 | H2 优雅停机：`LikeAggregator`（biz 层）、`ScratchReaperServer`（data 层）与 ABR 回收裸 goroutine 的分层收敛 | 阶段 9 附录 A | [18 附录 A](18-stage-9-evolution-deploy-review.md) | 待评审 |

---

## 8. 修订后的路线图

在原 10 阶段基础上做如下调整（加粗为变更项）：

| 序 | 阶段 | 变更 |
| :--- | :--- | :--- |
| 0 | 环境拉起 | 产出改为「端口对齐 + `.env` 样例」 |
| 1 | 设计文档 | **并入 `docs/11` DT-001~003** |
| 2 | 契约与骨架 | 不变 |
| 3a | `media-vod` 四层骨架 | 不变（已完成） |
| — | **先处理 P-1** | **新增门禁：归属缺陷落档/修复后再进入 4** |
| 4 | 点播全链路 | **并入 3b multipart**；补 §5.4 遗漏文件；`vod_transcode_activity.go` 只读两段 |
| 5 | 直播与连麦 | **提前读 `centrifugo/client.go`**；补 §5.5 遗漏文件 |
| 6 | 互动与账务 | **补 H5 配置热更新**；补 §5.6 遗漏文件 |
| 7 | 版权 / 调度 / 审核 | 补 `scoreProvider` / `isDegraded`；与 DT-003 对照 |
| 8 | QoE 闭环 | **并入 3c 热度升档**；核心关注「真实切流链路 vs 文档链路」；补 §5.8 遗漏文件 |
| H1 | **可观测性横切审查** | **新增**，阶段 8 后 |
| 9 | 演进与部署 | 补 `pkg/deploy/manifest_test.go`；**H2 优雅停机横向对照** |
| — | H3 / H4 | 测试策略与信任边界，随各阶段末更新总表 |

---

## 维护约定

1. 每完成一个阶段，在 §4 追加该阶段的评审记录（覆盖文件、结论、被修正的表述、遗留），**不要只记成功**，被证据推翻的初判同样有价值。
2. 预审发现的范围遗漏直接写入对应阶段的「范围核对」表，执行时以该表为准。
3. 新发现的缺陷/权衡不在本文档展开正文，只写一行结论 + 指向 `BUG-XXX` / `DT-XXX`。
4. §7 待决事项处理完毕后移入对应台账并在本文标注关闭，保持单一来源。
