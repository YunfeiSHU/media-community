# 08. 工业界生产架构调研与后续阶段优化演进方案

> **适用范围**：本文档基于当前 `media-project` 已真实落地的技术底座（PostgreSQL + Redis + Kafka + Temporal + ClickHouse + MinIO CMAF 多码率 ABR + SRS + Centrifugo v5 + `transcode-worker` 方案 A/B 解耦），系统性对标 **TikTok / ByteDance、Bilibili、YouTube** 在生产环境的核心做法，输出**明确需求、技术选型对比、架构设计与分阶段落地路线图**。  
> **范围边界**：沿用当前项目约束——暂不包含 `livekit-client` 真人连麦推流、商业 DRM KMS（Widevine/FairPlay）与商业多云 CDN 实体接入，聚焦**存储治理、转码算力调度、分布式处理、成本优化与高可用稳定性**的后续演进。

---

## 第一部分：当前项目工程基线盘点（As-Is）

截至当前基线，项目已完成从纯内存/演示模式向真实中间件全链路的迁移，具备以下核心能力与已识别短板：

1. **存储与秒传去重**：
   - PostgreSQL `vod.videos`（见 [000002_vod_tables.up.sql](../migrations/postgres/000002_vod_tables.up.sql)）建立 `idx_vod_videos_sha256_ready` 唯一部分索引；
   - `media-vod` [vod.go](../app/media-vod/internal/biz/vod.go) 实现 `FindReadyBySHA256` 秒传复用与 `vod.upload_sessions` 记录；前端提供大文件首尾采样指纹 `computeFileFingerprint`。
   - **短板**：MinIO `raw-upload` 桶尚未配置对象存储 **Lifecycle TTL** 策略，中断上传分片与已转码完成后的冷源片不会自动过期或分级降冷；多剧集 VOD 当前仍以单 `video_id` 为主。
2. **转码调度与算力解耦**：
   - [workflow.go](../app/transcode-worker/internal/biz/workflow.go) 定义 Temporal `VodTranscodeWorkflow`（队列 `vod-transcode`，Activity 心跳保活 20s 周期，总超时 `60m`）；
   - 通过方案 A（宿主机原生 `ffmpeg`）与方案 B（独立容器 [Dockerfile](../app/transcode-worker/Dockerfile) + `/scratch` 临时卷 [docker-compose.yml](../local-infra/docker-compose.yml)）已彻底解除对 `srs` 流媒体容器的依赖，并补充 `cleanupDockerWorkdir` `defer` 与启动期 `ReapStaleScratchDirs`。
   - **短板**：[vod_transcode_activity.go](../app/transcode-worker/internal/data/vod_transcode_activity.go) 目前采用“整文件 `DownloadToFile` 落盘 → 单机串行循环 `encodeABRRung`（`1080p` / `720p` / `480p`）→ 递归上传 MinIO”；尚未实现单次解码多路缩放（MOT）或按 GOP 切片的多机并行（Map-Reduce），也尚未启用 GPU 硬件编码（虽然 [pipeline.go](../app/transcode-worker/internal/biz/pipeline.go) 已预留 `ProfileSpec.UseNVENC` 抽象）。
3. **自适应码率（ABR）与画质切换**：
   - MinIO `vod-media/<videoId>/` 已产出 RFC-8216 Multi-Variant `master.m3u8` 与分档目录 `<quality>/{index.m3u8, init.mp4, seg_*.m4s}`，PostgreSQL `vod.video_profiles` 落库全部分档 `playlist_path`；
   - 前端 [qualityControl.ts](../web/apps/portal/src/lib/qualityControl.ts)、[PlayerStage.tsx](../web/apps/portal/src/components/PlayerStage.tsx) 与 [VodPlayerPage.tsx](../web/apps/portal/src/pages/VodPlayerPage.tsx) 实现基于真实 `hls.js` `levels` 的 `自动 ABR` 与手动码率切换（不断流、不重置播放进度）。
   - **短板**：所有上传视频一旦触发 `CompleteUpload` 即一次性编码全部码率，未区分热门内容与长尾冷门内容；仅产出 H.264/源流复制，尚未引入高压缩比编码（如 HEVC / AV1）的热度分级下发。
4. **观测与 QoE 闭环**：
   - ClickHouse [001_qoe_metrics.sql](../migrations/clickhouse/001_qoe_metrics.sql) 通过 Kafka `qoe.player.metrics` 写入 `qoe_player_metrics`，并由 `mv_qoe_cdn_1m` 与 `v_qoe_cdn_1m_rates` 聚合分钟级卡顿率、错误率与 P95 TTFF。
   - **短板**：QoE 指标尚未反向驱动转码优先级或 CDN/清晰度默认策略闭环。

---

## 第二部分：TikTok / Bilibili / YouTube 生产环境对比调研

| 评估维度 | 头部平台生产环境典型做法 | 当前项目现状 | 核心差距识别 |
| :--- | :--- | :--- | :--- |
| **1. 算力与流媒体解耦 + 异构编码** | - **YouTube**：推拉流与转码完全隔离；自研 **Argos VCU（Video Coding Unit）** ASIC 加速卡，相比通用 CPU 方案在吞吐功耗比与 TCO 上提升 **20x~33x**，并采用 **MOT（Multi-Output Transcoding）** 单次解码、并行多分辨率缩放与编码。<br>- **ByteDance / Bilibili**：CPU（预处理/场景分析）+ GPU/ASIC（NVENC/VPU）异构调度，结合自研高压缩编码（字节 **ByteVC1/ByteVC2**）与终端解码能力协同降级。 | - 已落地方案 A/B，转码与 `srs` 完全解耦。<br>- 仍以 CPU 软编 `libx264`（`-preset superfast`）为主；`720p` 与 `480p` 各独立调用一次 `ffmpeg` 重复解码输入源。 | 1. 缺乏“一次解码、多路并行编码”以减少长片重复解码 CPU 开销；<br>2. 缺乏 GPU（NVENC）专用队列调度与设备能力感知回退实装。 |
| **2. 无状态临时盘与磁盘水位保护** | - 转码 Pod 运行于 K8s，临时目录挂载宿主机高速 NVMe `emptyDir`。<br>- Kubelet `DiskPressure` + 节点水位监控：磁盘使用率越线自动摘除节点不再接单；Pod 销毁时由底层自动回收 `emptyDir`；常驻 Worker 启动与运行期均带孤儿目录 Reaper。 | - 方案 B 已使用独立卷 `/scratch`；已实现启动期 `ReapStaleScratchDirs` 与 `defer` 清理。<br>- 未检查宿主机/卷剩余可用空间，高并发接单或超长 4K 原片同时落盘时无自我熔断。 | 1. 缺少**接单前空间预检**与**运行时周期性磁盘水位摘除**；<br>2. 缺少按任务维度的配额上限（单任务 Max Scratch Quota）。 |
| **3. GOP 切片并行转码与流式输入** | - 面对 GB 级长视频，**Splitter** 先解析关键帧（IDR / 场景切换点）索引，按 **2~10 秒 GOP 边界**逻辑切分为几十个 Chunk。<br>- 无状态 Worker 通过 **HTTP Range** 按字节区间流式拉取分配到的 Chunk，并行 **Map** 编码。<br>- **Reduce / Packager** 拼接切片并生成统一 **CMAF** 清单，保证跨切片 QP 连贯、无音画漂移或首尾帧撕裂。 | - 已落地标准 **CMAF fMP4** 封装；<br>- 但 [vod_transcode_activity.go](../app/transcode-worker/internal/data/vod_transcode_activity.go) 仍由单个 Worker 完整下载整文件（如 1.9 GB）到本地，再串行跑完全部码率，99 分钟电影耗时可达十余分钟，单节点故障重试代价高。 | 1. **整片落盘**：缺乏流式 HTTP Range 输入或分段预处理；<br>2. **单机串行**：未利用 Temporal Fan-Out 将长视频拆为 GOP 子任务并发执行。 |
| **4. 秒传去重与存储生命周期治理** | - 上传前通过客户端指纹秒传（Zero-Copy 对象引用复用）。<br>- **ByteDance ByteTier** 等冷热分层池架构将高性能 SSD 池与高密度 HDD 容量池解耦，新写入落性能池并在后台异步降冷/归档。<br>- 对中断上传分片、未过审草稿、中间缓存配置 S3 **Lifecycle TTL**（如 24~72h 自动物理删除）。 | - 已具备 `sha256` 秒传去重；<br>- 但 MinIO `raw-upload` 中已成功转码并上架的源片、已过期或中断的 `upload_sessions` 长期堆积，曾直接导致本地镜像盘与 MinIO 占用无序膨胀。 | 1. 缺乏 `raw-upload` 自动过期 **Lifecycle TTL**；<br>2. 缺乏未完成上传会话（`vod.upload_sessions`）的定时垃圾回收（GC）。 |
| **5. 热度/优先级驱动两阶段分级转码** | - **Fast-Publish（发布即播）**：上传后仅极速转码 `480p`/`720p` H.264 保证“秒过审秒开播”。<br>- **Heat-Driven Escalation（热度升配）**：根据单位时间播放量增速、完播率与推荐池得分，异步触发高压缩率的 **HEVC / AV1 / ByteVC2 / 4K** 档位编码；冷门长尾视频保留基础档位，节省极高的算力与 CDN 带宽成本。 | - `CompleteUpload` 后无差别一次性跑完 `1080p + 720p + 480p`。<br>- 虽已建立 ClickHouse `qoe_player_metrics`，但未统计单视频热度以驱动高阶编码或冷热迁移。 | 1. 缺乏“先基础快播、后高阶按需补齐”的两阶段 DAG；<br>2. 缺乏基于播放热度的二次触发器与低成本冷尾降档策略。 |

---

## 第三部分：后续阶段明确需求与技术选型决策

### 1. 明确需求清单（Requirements）

| 需求编号 | 需求名称 | 功能需求（FR） | 非功能与约束（NFR） |
| :--- | :--- | :--- | :--- |
| **REQ-OPT-1** | **存储生命周期与垃圾回收** | 1. MinIO `raw-upload` 桶对 `raw/` 前缀配置自动过期/转码后清理策略；<br>2. 定期清理已过期且未完成的 `vod.upload_sessions` 记录及孤儿临时对象。 | 1. `READY` 视频保留必要校验信息与可再生策略；<br>2. 清理过程幂等，不误删正在推流或转码中的活跃原片。 |
| **REQ-OPT-2** | **Worker 临时盘水位保护与 MOT 加速** | 1. 启动与定时 Reaper 结合接单前磁盘剩余空间检查（`VOD_MIN_FREE_BYTES`）；<br>2. 转码使用 `-filter_complex split` 单次解码同时输出多分辨率 H.264 档位。 | 1. 磁盘可用空间低于阈值（如 `< 5 GB` 或占用 `> 85%`）时主动退避 Temporal 接单，避免撑爆宿主机/Pod；<br>2. `720p+480p` 转码总 CPU 耗时较串行下降 `>= 30%`。 |
| **REQ-OPT-3** | **两阶段热度分级转码（Fast + Heat Tier）** | 1. 上传完成先走 **Fast 队列**（仅生成 `480p` + `720p` + 封面/雪碧图，快速变更为 `READY`）；<br>2. 当视频在 1 小时/24 小时内的播放采样数超过热度阈值时，自动下发 **HQ 队列**补齐高码率 `1080p` / `HEVC(hvc1)` / `AV1` 并动态合并 `master.m3u8` 与 `vod.video_profiles`。 | 1. 普通 20 分钟视频发布至首播可看等待时间降低 `>= 50%`；<br>2. 热门补档过程前端播放器无缝平滑过渡，不中断线上 `480p/720p` 播放。 |
| **REQ-OPT-4** | **GOP 切片分布式并行转码（长片加速）** | 对超出时长阈值（如 `> 15 分钟`）或体积阈值（`> 500 MB`）的视频，按关键帧边界切分为 N 个 GOP Chunk，通过 Temporal 并行扇出到多个无状态 Worker（CPU/NVENC）转码后再统一封装 CMAF。 | 1. 单 Worker 临时盘峰值占用控制在片源总大小的 `1/N`（通常 `< 300 MB`）；<br>2. 切片拼接边界音画同步误差 `< 20 ms`，PTS/DTS 连续。 |

### 2. 关键技术选型对比与决策

#### 选型 A：单机解码优化 vs 分布式切片框架
- **方案 1（独立消息队列自研分片调度器）**：引入 Kafka/RabbitMQ + 自研状态机表管理 Split/Map/Reduce 重试与心跳。
  - 缺点：重复制造确定性编排与长任务恢复轮子，复杂度高。
- **方案 2（基于现有 Temporal Workflow 扇出扇入，推荐）**：复用仓库已运行的 Temporal（`127.0.0.1:7233`），通过 `workflow.Go` 并发扇出多个 `TranscodeChunkActivity` 到 `vod-transcode-cpu` / `vod-transcode-gpu` 队列，最终由 `MergeCMAFActivity` 汇总封装。
  - **结论**：**选择方案 2**。项目已具备完整 Temporal SDK 与 20s 心跳机制，零额外中间件运维成本，原生具备重试、超时隔离与可视化 DAG 追踪（`:8233`）。

#### 选型 B：对象存储清理策略（纯代码定时扫表 vs MinIO 原生 Lifecycle）
- **方案 1（纯应用定时遍历删桶）**：由 Go 定时任务列举 S3 对象逐一比较日期。
  - 缺点：海量对象下 `ListObjectsV2` 成本高、易漏删未入库对象。
- **方案 2（S3/MinIO Bucket Lifecycle 原生规则 + 数据库会话表 Reaper 结合，推荐）**：在 MinIO 初始化脚本中为 `raw-upload` 设置 S3 Lifecycle（如 `raw/` 下对象 7 天到期自动过期，或转码完成后打 Tag `lifecycle=transcoded` 加速 24 小时过期）；同时 `media-vod` 仅维护过期 `vod.upload_sessions` 状态清理。
  - **结论**：**选择方案 2**。符合云原生标准（平滑迁移阿里云 OSS / AWS S3 / 字节 TOS），零轮询压力。

#### 选型 C：热度触发源（PostgreSQL 强写计数 vs ClickHouse + Redis 异步聚合）
- **方案 1（每次播放 `UPDATE vod.videos SET view_count = view_count + 1`）**：高并发下 PostgreSQL 行锁争抢严重。
- **方案 2（复用 ClickHouse `qoe_player_metrics` + Redis 去重计数窗口，推荐）**：前端播放器每次起播上报 `qoe.player.metrics`，由定时热度评估任务按分钟查询 ClickHouse（按 `resource_id` 统计最近 1h/24h 独立 `session_id` 或采样量），达到阈值且未生成高级档位时，调用 `media-vod` 内部 RPC/Temporal 触发补充转码（以 PostgreSQL `hq_status` 做幂等锁）。
  - **结论**：**选择方案 2**。零侵入播放器热路径，天然复用现有 QoE Kafka → ClickHouse 链路。

---

## 第四部分：分阶段方案落地与架构演进设计

### 总体目标架构（Target Evolution Architecture）

```mermaid
flowchart TD
  Client["Portal / 上传端"] -->|"1. SHA-256 指纹秒传检查"| VodAPI["media-vod (PostgreSQL vod.videos)"]
  VodAPI -->|"未命中: 签发直传"| MinioRaw["MinIO raw-upload (S3 Lifecycle TTL)"]
  Client -->|"2. 直传完成 /complete"| Temporal["Temporal DAG 编排器"]

  Temporal -->|"Fast 队列 (必选极速)"| FastWorker["Fast Worker (单次解码 Split 480p/720p + 雪碧图)"]
  FastWorker -->|"立即上架 READY"| MinioVod["MinIO vod-media (CMAF master.m3u8)"]

  MinioVod -->|"3. 播放 QoE 上报"| KafkaQoe["Kafka qoe.player.metrics → ClickHouse"]
  KafkaQoe -->|"4. 热度评估达到阈值"| HeatTrigger["Heat Escalation Scheduler"]
  HeatTrigger -->|"触发二阶段 HQ Workflow"| SplitAct["Split Activity (按 GOP/时间窗口切分)"]

  SplitAct -->|"Fan-out 并行 Map (HTTP Range)"| MapCPU["CPU Worker 池 (/scratch + 水位保护)"]
  SplitAct -->|"Fan-out 并行 Map (GPU 加速)"| MapGPU["NVENC / AV1 Worker 池"]
  MapCPU --> MergeAct["Reduce Packager (CMAF 分片汇总 + 更新 master.m3u8 & PG)"]
  MapGPU --> MergeAct
  MergeAct --> MinioVod
```

---

### Phase A：存储自净与单机算力压榨（P0 · 1~2 周）

**核心目标**：在不新增集群机器和 GPU 的前提下，根治本地与测试环境磁盘占用，并将 CPU 多码率编码效率提升 30%~40%。

1. **MinIO `raw-upload` Lifecycle TTL 规则固化**：
   - 在 `local-infra` 初始化逻辑中，使用 MinIO `mc ilm rule add`（或 S3 `PutBucketLifecycleConfiguration` API）为 `raw-upload` 挂载默认生命周期规则（例如：普通 `raw/` 原片超过 `7 天`自动清理；转码成功后由 `transcode-worker` 或 `media-vod` 标记标签 `transcoded=true`，规则 `24 小时`后清理原片，或按环境变量 `RAW_RETENTION_DAYS` 控制，兼顾直播/测试复推源保留策略）。
2. **单机多路同源缩放（MOT 轻量版 `-filter_complex split`）**：
   - 改造 [vod_transcode_activity.go](../app/transcode-worker/internal/data/vod_transcode_activity.go) 中的串行 `for i := range rungs`：
   - 若存在多个需要重编码的向下兼容档位（如 `720p` + `480p`），使用单条 `ffmpeg` 命令配合 `-filter_complex "[0:v]split=2[v720][v480];[v720]scale=-2:720[out720];[v480]scale=-2:480[out480]"`，一次性完成解码、缩放与两个 HLS/fMP4 输出目录写入，节省整整一倍源视频软件解码 CPU。
3. **Worker 磁盘水位自保护（Admission Guard）**：
   - 在 `transcode-worker` `VODPipelineConfig` 中新增 `MinFreeScratchBytes`（默认 `4 GiB`）；
   - 在活动执行前及周期性 Ticker 中检查 `WorkDir` 所在挂载点可用空间（Windows `GetDiskFreeSpaceEx` / Linux `syscall.Statfs`），空间不足时立即清理 stale 目录并拒绝/延后非高优任务重试（返回可重试 `temporal.NewApplicationError` 交由其它健康节点接单）。

---

### Phase B：两阶段热度分级转码与多编码下发（P1 · 2~3 周）

**核心目标**：实现“上传秒开播”与“热门视频自动升级高压缩编码”。

1. **PostgreSQL 表结构扩展（新增迁移 `000005_vod_tiered_transcode.up.sql`）**：
   - 在 `vod.videos` 新增字段：
     - `transcode_stage SMALLINT NOT NULL DEFAULT 1`（`1=FAST_ONLY`, `2=HQ_QUEUED`, `3=HQ_READY`）；
     - `heat_score BIGINT NOT NULL DEFAULT 0`；
     - `hq_updated_at TIMESTAMPTZ`。
2. **Temporal 两阶段工作流拆分**：
   - **Stage 1（`VodFastPublishWorkflow`）**：仅提取 `cover.jpg`、`sprite.jpg` 与基础兼容档位（`480p` + `720p` H.264，若原片 `<=720p` 则一步到位），回调 `UpdateTranscodeResult` 立即上架 `READY`。
   - **Stage 2（`VodHeatUpgradeWorkflow`）**：由热度评估调度器定期扫描 ClickHouse `qoe_player_metrics` 中最近 `1h/24h` 播放会话数 `>= VOD_HQ_HEAT_THRESHOLD` 且 PostgreSQL `transcode_stage = 1` 的视频，CAS 抢占置为 `HQ_QUEUED` 后派发至低优先级队列 `vod-transcode-hq`：
     - 生成更高画质或高压缩比档位（`1080p`、`1080p_hevc` 或 `av1`）；
     - 上传新增档位目录 `<videoId>/1080p_hevc/` 后，**原子重建并覆盖写入 `<videoId>/master.m3u8`**，同时通过 `UpdateTranscodeResult` 追加 `vod.video_profiles`。
3. **前端无感协同**：
   - [qualityControl.ts](../web/apps/portal/src/lib/qualityControl.ts) 与 `PlayerStage` 无需大改——新进入播放页的观众自动读取最新 `master.m3u8` 与 `profiles`（可选 `1080P HEVC`），正在播放旧 `master.m3u8` 的观众继续流畅消费已缓存的 `480p/720p` 分片，零中断。

---

### Phase C：GOP 分布式切片并行转码与 GPU 异构队列（P2 · 3~4 周）

**核心目标**：突破单机转码长达数十分钟的瓶颈，打通长片分布式并行加速与硬件 NVENC 降本。

1. **Temporal 分布式 Map-Reduce Workflow（针对超长/大体积视频）**：
   - **Split 阶段（`SplitGOPActivity`）**：使用轻量 `ffprobe -select_streams v:0 -show_packets -show_entries packet=pts_time,pos,flags` 仅读取索引头与包位置（无需下载完整 2 GB 原片，结合 HTTP `Range` 请求只读 MOOV box 与关键帧表），按约 `30~60 秒` 整数 GOP 边界输出切片清单 `[]GOPChunkSpec{Index, StartSec, DurationSec}`。
   - **Map 阶段（`EncodeChunkActivity`，Temporal 并行 `workflow.Go` Fan-Out，限流并发度如 `MaxConcurrent=8`）**：
     - 各无状态 Worker 使用 `ffmpeg -ss <StartSec> -t <DurationSec> -i <PresignedMinIOURL>` 通过 HTTP Range 按需流式拉取该时间窗字节范围，本地只落盘几十 MB 临时片段并输出分段 MPEG-TS/fMP4 中间片段写回 MinIO `tmp-chunks/<videoId>/<quality>/chunk_<idx>.mp4`（设置 Lifecycle `1 天` 自动删除）。
     - 若 Worker 注册于 GPU 节点队列 `vod-transcode-gpu`（运行参数 `VOD_USE_NVENC=true`），自动启用 `h264_nvenc` / `hevc_nvenc`，失败时自动回落软编（复用 [ffmpeg_packager.go](../app/transcode-worker/internal/data/ffmpeg_packager.go) 既有回退模式）。
   - **Reduce 阶段（`AssembleCMAFActivity`）**：拉取轻量中间分片（或使用字节/时间连续重封装）切片生成全局唯一 `init.mp4`、`seg_%03d.m4s`、`index.m3u8` 与 `master.m3u8`，确保 DTS 单调递增与无缝播放。
2. **K8s 生产部署与 KEDA 弹性扩缩**：
   - 将 `transcode-worker` 部署为两类 Deployment：`worker-fast-cpu`（监听 `vod-transcode`，高优先级）与 `worker-hq-gpu`（监听 `vod-transcode-hq`，挂载 NVIDIA L4/T4 GPU）；
   - 接入 KEDA Temporal Scaler，根据队列积压任务数自动在 `1~N` 副本间弹性扩容，`emptyDir` 配合启动 `ReapStaleScratchDirs` 与磁盘水位驱逐，彻底杜绝雪崩与爆盘。

---

## 第五部分：分阶段落地路线与量化验收指标

| 阶段 | 核心交付 | 目标验收指标（KPI / SLO） | 验证方式 |
| :--- | :--- | :--- | :--- |
| **Phase A（短期 P0）** | MinIO `raw-upload` Lifecycle TTL + `-filter_complex split` 同源多档 + 磁盘水位熔断 | 1. 测试/生产原片残留 `>24h` 零手工干预自动释放；<br>2. `720p+480p` 单机转码总耗时降低 `>= 30%`；<br>3. 磁盘可用 `< 4 GiB` 时 Worker 安全拒绝接单且不写满宿主机 | Go 单元测试 + MinIO `mc ilm ls` + 压测模拟低磁盘空间拒绝接单日志 |
| **Phase B（中期 P1）** | 两阶段转码（Fast 480p/720p + ClickHouse 热度触发 HQ 1080p/HEVC） | 1. 上传完成至 `READY` 可播等待耗时缩短 `>= 50%`；<br>2. 低热度视频不触发高阶编码，计算与存储开销下降 `>= 40%`；<br>3. 热度达标后自动追加高阶 profile，前端刷新即可切换新码率 | Temporal 双 Workflow 执行记录 + ClickHouse 模拟采样注入自动触发 `HQ_READY` |
| **Phase C（远期 P2）** | GOP 切片 Temporal Fan-Out/Fan-In + HTTP Range 拉片 + GPU NVENC 队列 | 1. 90 分钟 1080P 长片分布式转码耗时 `< 2 分钟`；<br>2. 单 Worker 本地临时盘峰值 `< 300 MB`；<br>3. NVENC 硬件不可用时 100% 平滑回退软编、零切片音画错位 | Temporal 并行子任务截图 + `ffprobe` 检查最终 CMAF 连续 PTS + 浏览器跨片端播放无卡顿 |

---

## 参考与依据

- **仓库内现有源码**：
  - 数据库与物化视图：[migrations/postgres/000002_vod_tables.up.sql](../migrations/postgres/000002_vod_tables.up.sql)、[migrations/clickhouse/001_qoe_metrics.sql](../migrations/clickhouse/001_qoe_metrics.sql)
  - 转码与工作流：[app/transcode-worker/internal/biz/workflow.go](../app/transcode-worker/internal/biz/workflow.go)、[app/transcode-worker/internal/biz/pipeline.go](../app/transcode-worker/internal/biz/pipeline.go)、[app/transcode-worker/internal/data/vod_transcode_activity.go](../app/transcode-worker/internal/data/vod_transcode_activity.go)、[app/transcode-worker/internal/data/ffmpeg_packager.go](../app/transcode-worker/internal/data/ffmpeg_packager.go)、[app/transcode-worker/Dockerfile](../app/transcode-worker/Dockerfile)
  - 媒资与播放切换：[app/media-vod/internal/biz/vod.go](../app/media-vod/internal/biz/vod.go)、[web/apps/portal/src/lib/qualityControl.ts](../web/apps/portal/src/lib/qualityControl.ts)、[web/apps/portal/src/components/PlayerStage.tsx](../web/apps/portal/src/components/PlayerStage.tsx)
- **工业界公开技术架构参考**：
  - YouTube：Argos Video Coding Unit（VCU）自研视频编码 ASIC 芯片与 Multi-Output Transcoding（MOT）并行输出架构（吞吐功耗/成本效率相比纯 CPU 提升 20x~33x）。
  - ByteDance / TikTok：ByteVC1 / ByteVC2 编码体系、User-Item 终端感知降级、基于热度与预测的动态分级编码，以及 ByteTier 冷热存储分离与两阶段写入生命周期治理。
  - Bilibili：基于播放热度阈值的冷/温/热分级编码路由（AVC → HEVC → AV1）、CPU+GPU/ASIC 异构转码调度及基于场景与 IDR 边界的 GOP 切片并行转码与无缝拼接方案。
