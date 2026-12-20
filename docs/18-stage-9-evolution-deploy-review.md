# 18. 阶段评审：架构演进与生产部署（分布式转码 → 磁盘守卫 → K8s 三节点池 → KEDA → 压测）

> **文档定位**：[12 路线图](12-code-reading-roadmap-and-stage-review.md)**阶段 9** 的执行记录与设计评审，条目形式同 [11](11-design-tradeoffs-and-tech-debt.md)。本阶段 `DT-018~019` 正文在此；同时完成 [12 H2](12-code-reading-roadmap-and-stage-review.md)「优雅停机 `transport.Server` 模式」四处实例的横向对照。
>
> - **阶段目标**：读通 phase-5 演进（存储自净、MOT、磁盘水位、GOP 分布式）与 K8s 部署（三类节点池、分级优雅停机、KEDA 弹性扩缩、压测与混沌脚本），并核对**部署配置与代码约定是否一致**。
> - **状态**：已执行（2026-12-19）。

---

## 本阶段台账总表

| 编号 | 标题 | 类别 | 建议处置 | 状态 |
| :--- | :--- | :--- | :--- | :--- |
| **DT-018** | KEDA 触发器引用的 Temporal 队列 / 命名空间与 Kafka 主题和代码不一致 | 部署与实现偏差 | Fix | 待评审 |
| **DT-019** | GOP 分片独立编码 + concat 流拷贝拼接，与「QP 连贯 / 边界 <20ms」NFR 的达成手段不匹配，且无边界验证 | 实现策略 vs NFR | Plan | 待评审 |
| 观察 O-14 | Temporal 任务队列常量在 `media-vod` 与 `transcode-worker` 两处重复定义 | 轻微重复（DT-018 的根因之一） | 随 DT-018 处置 | 记录 |
| 观察 O-15 | 优雅停机分三档：业务 30s / 媒体边缘 60s / 转码 Worker 300s（`values.yaml:39-43`），与 03 §4.1 一致 | 设计确认 | Accept | 记录 |
| 观察 O-16 | 磁盘守卫：接单前与运行期检查，阈值 `VOD_MIN_FREE_BYTES`（默认 4 GiB），压力错误不改派标记 FAILED（`minio_s3.go:59/149`、`disk_guard.go`） | 设计确认（与 DT-008 对照） | Accept | 记录 |

---

## DT-018：KEDA 触发器与代码的队列 / 命名空间 / 主题不一致

### 1. 现象与证据

Helm chart 为 GPU 工作池定义的弹性触发器：

```yaml
# deploy/k8s/media-platform/templates/gpu-workers-keda.yaml:294-322
kind: ScaledObject
metadata:
  name: transcode-worker-scaledobject
spec:
  scaleTargetRef:
    apiVersion: apps/v1
    kind: Deployment
    name: transcode-worker
  minReplicaCount: 1
  maxReplicaCount: 20
  pollingInterval: 15
  cooldownPeriod: 300
  triggers:
    - type: temporal
      metadata:
        endpoint: temporal-frontend.media-platform.svc.cluster.local:7233
        namespace: vod-pipeline
        taskQueue: transcode-gpu
        targetBacklog: "20"
    - type: kafka
      metadata:
        bootstrapServers: kafka-bootstrap.media-platform.svc.cluster.local:9092
        topic: vod.transcode.tasks
        consumerGroup: transcode-worker-gpu
        lagThreshold: "50"
```

代码侧的队列与命名空间约定：

```go
// app/transcode-worker/internal/biz/workflow.go:17 / :25
VodTranscodeTaskQueue   = "vod-transcode"
VodTranscodeHQTaskQueue = "vod-transcode-hq"

// app/transcode-worker/internal/biz/distributed_workflow.go:22 / :24
VodTranscodeCPUTaskQueue = "vod-transcode-cpu"
VodTranscodeGPUTaskQueue = "vod-transcode-gpu"

// app/media-vod/internal/data/temporal_client.go:186-189（工作流启动侧）
opts := client.StartWorkflowOptions{
    ID:        "wf-vod-" + videoID,
    TaskQueue: c.taskQueue,        // 未设置 Namespace → 使用 Temporal 默认命名空间
}
```

三点不一致：

| 维度 | chart | 代码 | 后果 |
| :--- | :--- | :--- | :--- |
| GPU 队列名 | `transcode-gpu` | `vod-transcode-gpu` | KEDA 监听一个永远为空的队列，**永不扩容** |
| Temporal 命名空间 | `vod-pipeline` | 默认命名空间（未配置） | 即使队列名对齐，命名空间不同也查不到 backlog |
| Kafka 触发器 | `vod.transcode.tasks` / `transcode-worker-gpu` | 仓库中不存在该主题与消费者（转码任务全部经 Temporal 派发） | 触发器永远为 0，属无效配置 |

此外 `transcode-worker` 启动时按 `TEMPORAL_TASK_QUEUE` 选择队列，缺省为 `VodTranscodeTaskQueue`（`cmd/transcode-worker/main.go:50-54`）；chart 中 Pod 的 `TEMPORAL_TASK_QUEUE` 值（`transcode-gpu`，`:76`）同样与代码常量不符。chart 还为每个 Worker Pod 注入了 `TEMPORAL_NAMESPACE`（`gpu-workers-keda.yaml:73 / 406 / 618`），但**全仓库 Go 代码没有任何位置读取该变量或设置 Temporal `client.Namespace`**——Worker 与 `media-vod` 的工作流启动侧一样，始终连接默认命名空间。

### 2. 设计意图分析

chart 在 REQ-4.2（K8s 三节点池 + KEDA）交付时先于 phase-5 的分布式队列拆分（REQ-OPT-4）落地；后者引入 `vod-transcode-cpu/gpu` 队列时没有回改 chart。Kafka 触发器可能是对「任务队列」的早期设想（Kafka 派发转码任务），最终实现选择了 Temporal，触发器被遗留。`pkg/deploy/manifest_test.go`（34 KB）只断言 chart 结构（存在 ScaledObject、触发器数量等），**不校验触发器元数据与代码常量一致**，因此 CI 无法发现。

### 3. 风险与影响面

| 风险 | 说明 |
| :--- | :--- |
| **GPU 池永不扩容** | 流量高峰时 GPU Worker 维持 `minReplicaCount=1`，转码排队时间随上传量线性增长 |
| **假阳性扩容** | 若有人把 Kafka 触发器指向一个真实存在的高流量主题，会与转码负载无关地扩容 GPU 池 |
| **文档与实现脱节** | 02 / 08 / REQ-OPT-4 描述的「KEDA 按队列深度弹性扩缩」在生产并不成立 |
| **CI 盲区** | manifest 测试只验形状不验语义 |

### 4. 处置选项

- **选项 A（推荐）：以代码为准修正 chart，并让测试守住语义。**
  1. 触发器改为 `taskQueue: vod-transcode-gpu`（CPU 池对应 `vod-transcode-cpu`），`namespace` 与 `TEMPORAL_NAMESPACE` 环境变量对齐（若坚持默认命名空间则删除该字段）；
  2. 删除 Kafka 触发器，或在 chart 中注释并标注「预留，待任务派发引入 Kafka 后启用」；
  3. Pod 环境变量 `TEMPORAL_TASK_QUEUE` 同步为代码常量；
  4. `pkg/deploy/manifest_test.go` 新增断言：chart 中的队列名 ∈ 代码导出的任务队列常量集合（可通过 `go:embed` 或在测试中 import `biz` 包读取常量）。
- **选项 B：以 chart 为准改代码常量。** 改动面更大（涉及 Temporal 历史中的既有工作流），不推荐。
- **选项 C：Accept。** GPU 弹性能力形同虚设，与「GPU 降本」目标冲突，不建议。

### 5. 验收标准（选项 A）

- [ ] **AC-1**：`pkg/deploy/manifest_test.go` 断言 GPU/CPU ScaledObject 的 `taskQueue` 分别等于 `biz.VodTranscodeGPUTaskQueue` / `biz.VodTranscodeCPUTaskQueue`；Worker 与 `media-vod` 均读取 `TEMPORAL_NAMESPACE` 并设置 Temporal `client.Namespace`（或 chart 删除该变量）。
- [ ] **AC-2**：chart 中不存在指向仓库内不存在主题的 Kafka 触发器（或该触发器被显式禁用并有注释）。
- [ ] **AC-3**：本地 `temporal server start-dev` 下，向 `vod-transcode-gpu` 投递 25 个任务，`kubectl` 可观察到 `targetBacklog=20` 对应的期望副本数增长（可用 `keda` dry-run 或 `manifest_test` 模拟）。
- [ ] **AC-4**：常量只在 `transcode-worker/internal/biz` 定义一次，`media-vod` 侧改为引用或由同一脚本生成（消除 O-14）。

### 6. 关联

[REQ-4.2](delivery/phase-4/REQ-4.2-k8s-gpu-deploy.md) · [REQ-OPT-4](delivery/phase-5/REQ-OPT-4-distributed-gop-keda.md) · [05 配置清单](05-provisioning-checklist.md) · [12 §6.1](12-code-reading-roadmap-and-stage-review.md)

---

## DT-019：GOP 分片独立编码 + concat 流拷贝拼接与 NFR 的差距

### 1. 现象与证据

分布式转码的 Reduce 阶段用 concat demuxer 对各分片的中间 MP4 做**流拷贝**拼接并重新切片：

```go
// app/transcode-worker/internal/data/distributed_activities.go:241-263
func BuildConcatCMAFArgs(concatListPath string, rung biz.DistributedRungSpec) []string {
    args := []string{
        "-y", "-hide_banner", "-loglevel", "error",
        "-f", "concat", "-safe", "0", "-i", concatListPath,
        "-c", "copy",                                   // 不重编码
    }
    args = append(args,
        "-f", "hls",
        "-hls_time", "6",
        "-hls_list_size", "0",
        "-hls_segment_type", "fmp4",
        "-hls_fmp4_init_filename", "init.mp4",
        "-hls_flags", "independent_segments",
        "-hls_segment_filename", path.Join(rung.Quality, "seg_%03d.m4s"),
    )
    ...
}
```

Map 阶段每个分片**独立**编码（`BuildChunkEncodeArgs`，`:192`，按 `-ss/-t` 从源 URL 流式拉取）。分片切分保证起点落在关键帧（`phase_c_test.go:87` 有断言）。

NFR 的要求（[08 REQ-OPT-4](08-production-evolution-and-benchmarking.md) / [REQ-OPT-4 交付文档](delivery/phase-5/REQ-OPT-4-distributed-gop-keda.md)）：

> 切片拼接边界音画同步误差 `< 20 ms`，PTS/DTS 连续；跨切片 QP 连贯、无音画漂移或首尾帧撕裂。

测试侧检索 `boundary` / `sync` / `20 ms`：仅有分片**切分点**为关键帧的断言，**未发现**针对拼接后边界同步误差或 PTS 连续性的自动化断言。

### 2. 设计意图分析

选择「独立编码 + 流拷贝拼接」是为了让 Map 阶段真正无状态、可并行、可重试（单个分片失败只重跑该片），这是 Map-Reduce 的核心收益。代价是分片之间没有信息交换：编码器看不到相邻分片的帧，码率控制（QP）无法跨片连贯；concat demuxer 只能按容器时长做时间戳偏移，对音频/视频轨长度不一致的分片会产生累积漂移。

### 3. 风险与影响面

| 风险 | 说明 |
| :--- | :--- |
| **边界漂移** | 每个分片的音频与视频时长通常有毫秒级差异，concat 按时长偏移会把差异累加到后续分片；长片（几十个分片）可能超出 20ms |
| **画质跳变** | 独立编码的分片在相同目标码率下 QP 分布不同，拼接处可能出现可感知的清晰度突变 |
| **参数集不一致** | 若某些分片因场景复杂触发了不同的 SPS/PPS（如自适应 B 帧或分辨率对齐差异），流拷贝拼接后播放器可能解码失败 |
| **NFR 未被验证** | 「< 20ms」写进了交付文档的验收标准，但没有任何测试或压测结果证明 |

### 4. 处置选项

- **选项 A（推荐）：先验证，再决定是否改策略。**
  1. 新增集成测试：对合成的 N 分片源（含音频轨）执行 Split → Map → Reduce，用 `ffprobe` 读取拼接产物在分片边界处的音频/视频 PTS，断言差值 `< 20ms` 且 PTS 单调；把结果写入 REQ-OPT-4 的验收记录。
  2. 若不达标，Reduce 阶段改为**分段级拼接**：各分片直接产出 fMP4 分片（`-hls_time` 对齐统一 GOP），Reduce 只合并 `init.mp4` 与播放列表而不重封装，消除时长偏移累加。
  3. 「QP 连贯」在独立编码模型下不可达，建议把 NFR 修订为「拼接处无明显画质跳变（主观评估）」或引入分段码率协商（成本高，不建议当前阶段）。
- **选项 B：放弃分片独立编码，回到单 Activity MOT。** 丢失并行收益，不推荐。
- **选项 C：Accept 并降级 NFR。** 若验证结果达标则无需改动；不达标则必须选择 A.2。

### 5. 验收标准

- [ ] **AC-1**：存在自动化测试覆盖「N 分片拼接后边界 PTS 差值 < 20ms」，并在 CI 中运行（可用小尺寸合成源）。
- [ ] **AC-2**：REQ-OPT-4 验收记录补充实测数据（分片数、边界数、最大偏差）。
- [ ] **AC-3**：若采用 A.2，`BuildConcatCMAFArgs` 的流拷贝重封装被移除，单测与 `phase_c_test.go` 相应更新。
- [ ] **AC-4**：NFR 文本与实现能力一致（「QP 连贯」要么有手段要么删除）。

### 6. 关联

[08 REQ-OPT-4](08-production-evolution-and-benchmarking.md) · [REQ-OPT-4 交付文档](delivery/phase-5/REQ-OPT-4-distributed-gop-keda.md) · [REQ-1.3](delivery/phase-1/REQ-1.3-vod-pipeline.md)

---

## 附录 A：H2 横切对照——`transport.Server` 四处实例

| 实例 | 位置 | Start 语义 | Stop 语义 | 时钟注入 | 备注 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `UploadSessionReaper` | `app/media-vod/internal/server/reaper.go` | 幂等；启动即清理一次；阻塞到 ctx/done | `cancel` + 等待 `done` 或 ctx 超时 | `WithNowFn` | 范本实现 |
| `HeatEscalationScheduler` | `app/media-vod/internal/server/heat_scheduler.go:72` | 周期扫描 ClickHouse | 同上模式 | 有 | 需 `TieredTranscodeStore ∧ HQWorkflowClient` |
| `LikeAggregator` | `app/interact/internal/biz/aggregator.go:148` | 聚合窗口定时器 | 刷出未发送批次 | — | 位于 biz 层（其余在 server 层），分层归属略不一致 |
| `ScratchReaperServer` | `app/transcode-worker/internal/data/scratch_reaper.go:13` | 回收孤儿临时目录 | 同上模式 | 有 | 位于 data 层 |

**结论**：四处的启停契约一致，符合 [03 §4.1](03-service-boundaries-and-specs.md)；分层归属不统一（server / biz / data 各一），建议后续统一放在 `internal/server`。阶段 5 观察到的 ABR 回收器（`live-ctrl/cmd/live-ctrl/factory.go:45-70`）仍是裸 goroutine，是第五个应收敛的实例。

## 附录 B：本阶段覆盖文件与结论

| 环节 | 文件 | 结论 |
| :--- | :--- | :--- |
| 分布式 DAG | `app/transcode-worker/internal/biz/distributed_workflow.go` | Split → 并行 Map（`workflow.Go`）→ Reduce 封装；CPU/GPU 队列分流 |
| Split / Map / Reduce | `data/distributed_activities.go` | 关键帧切分、HTTP Range 流式拉取、`tmp-chunks` 桶中转、concat 拼接（DT-019） |
| 磁盘守卫 | `data/disk_guard.go`、`minio_s3.go:59/149` | 接单前与周期检查；压力错误以 `ApplicationError` 返回供 Temporal 改派（与 DT-008 的正确分支） |
| 临时盘回收 | `data/scratch_reaper.go` | `transport.Server`，孤儿目录按 TTL 清理 |
| 封装 | `data/ffmpeg_packager.go` | Shaka Packager 命令行与 CMAF 产物约定 |
| Helm | `deploy/k8s/media-platform/values.yaml`、`templates/*.yaml` | 三类节点池、分级优雅停机、KEDA（DT-018）、抓取注解（DT-006） |
| Chart 测试 | `pkg/deploy/manifest_test.go` | 结构断言完备，语义断言缺失 |
| 压测 / 混沌 | `scripts/loadtest/*`、`test/integration/chaos_e2e_test.go` | Centrifugo 10 万连接计划、SRS/LiveKit bench、混沌演练脚本 |

## 附录 C：自检问题

1. 向 `vod-transcode-gpu` 投递 100 个任务，生产 GPU 池会扩容吗？为什么？
2. 为什么 `pkg/deploy/manifest_test.go` 通过了，DT-018 仍然发生？
3. 分片独立编码时，编码器能否参考相邻分片的帧？这决定了哪条 NFR 无法达成？
4. 四个 `transport.Server` 实例分别位于哪一层？应统一到哪一层？

## 关联

[11 设计张力台账](11-design-tradeoffs-and-tech-debt.md) · [12 路线图与评审](12-code-reading-roadmap-and-stage-review.md) · [08 生产演进](08-production-evolution-and-benchmarking.md) · [05 配置清单](05-provisioning-checklist.md) · [docs/delivery/phase-5](delivery/README.md)
