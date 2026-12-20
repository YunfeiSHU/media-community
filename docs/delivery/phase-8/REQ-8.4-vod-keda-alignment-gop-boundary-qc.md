# REQ-8.4：KEDA 队列/命名空间语义对齐与分布式 GOP 拼接边界验证

- **所属阶段**：阶段 8（点播全链路安全加固、状态机修复与生产能力收口）
- **关联主文档**：[19 点播加固与优化规划](../../19-vod-pipeline-hardening-and-optimization-plan.md) / [18 阶段 9 评审](../../18-stage-9-evolution-deploy-review.md)
- **覆盖条目**：`DT-018`、`O-14`、`DT-019`
- **状态**：已验收（`deepseek-harness` ACP `4771b71d-4809-4add-9abc-e67dda582bc0` 编码实现，主控回归终验）
- **Git Commit**：`feat(req-8.4)`（见提交记录）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
`deploy/k8s/media-platform/templates/gpu-workers-keda.yaml` 中 KEDA 触发器引用的 Temporal 队列名、命名空间以及 Kafka 主题均与 Go 代码不一致，导致 GPU 弹性扩缩在生产中永不触发；同时分布式 GOP 切片转码的 Reduce 阶段采用 `-f concat -c copy`，缺少对 NFR「拼接边界音画同步误差 `< 20 ms`、PTS/DTS 连续」的自动化校验。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（DT-018 + O-14：任务队列常量统一与 KEDA/Namespace 对齐）**：
  - 统一 Temporal 任务队列常量定义（避免 `media-vod` 与 `transcode-worker` 各自漂移）；
  - `media-vod`（`temporal_client.go`）与 `transcode-worker`（`temporal_worker.go`）均读取 `TEMPORAL_NAMESPACE`（默认 `default`）并设置 `client.Options{Namespace: ...}`；
  - 修正 `deploy/k8s/media-platform/templates/gpu-workers-keda.yaml` 与 `values.yaml`：GPU ScaledObject 指向 `vod-transcode-gpu`、CPU 池指向 `vod-transcode-cpu`，`namespace` 对齐，移除指向不存在主题 `vod.transcode.tasks` 的 Kafka 触发器；
  - `pkg/deploy/manifest_test.go` 新增语义断言：校验 chart 中的 `taskQueue` / `TEMPORAL_TASK_QUEUE` 与代码常量一致，且不存在无效 Kafka 触发器。
- [x] **AC-2（DT-019：分布式 GOP 拼接时间戳归一化与 `< 20 ms` 边界校验）**：
  - `app/transcode-worker/internal/data/distributed_activities.go` 的 `BuildChunkEncodeArgs` / `BuildConcatCMAFArgs` 补充时间戳归零与 Closed GOP 约束（`-avoid_negative_ts make_zero`、`-flags +cgop`）；
  - 新增拼接边界校验逻辑（解析分片音视频首尾 PTS/时长序列，验证单调递增与音画漂移 `< 20 ms`），补充单元测试覆盖正常边界与超阈值漂移拦截。

---

## 2. 方案设计（Technical Design）
- 在 `pkg/media/temporalcfg`（或共享常量包）集中声明 `VodTranscodeTaskQueue`、`VodTranscodeHQTaskQueue`、`VodTranscodeCPUTaskQueue`、`VodTranscodeGPUTaskQueue` 及 `ResolveTemporalNamespace()`，`media-vod`、`transcode-worker`、`pkg/deploy/manifest_test.go` 统一引用；
- 在 `distributed_activities.go` 中增加 `ValidateConcatBoundarySync(segments []ChunkTiming, maxDriftMs float64) error`，供 Reduce 阶段与单测复用。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- `pkg/media/temporalcfg/{queues.go,queues_test.go}`：集中导出 4 个 VOD 任务队列常量、`DefaultTemporalNamespace`、`ResolveTemporalNamespace()` 与 `ValidVodTaskQueues()`。
- `app/transcode-worker/internal/{biz/workflow.go,biz/distributed_workflow.go,data/temporal_worker.go,data/temporal_namespace_test.go}` & `app/media-vod/internal/data/{temporal_client.go,temporal_namespace_test.go}`：统一引用 `temporalcfg` 常量并在 Temporal 客户端注入 `TEMPORAL_NAMESPACE`。
- `deploy/k8s/media-platform/{values.yaml,templates/gpu-workers-keda.yaml}` & `pkg/deploy/manifest_test.go`：GPU/CPU/HQ 队列与 `namespace` 全对齐，移除无效 `vod.transcode.tasks` Kafka 触发器并补齐语义一致性测试断言。
- `app/transcode-worker/internal/data/{distributed_activities.go,phase_c_test.go}`：分片编码与拼接补齐 Closed GOP 与 `-avoid_negative_ts make_zero`，新增 `ChunkBoundaryTiming`、`MaxConcatAVDriftMs = 20.0`、`ValidateConcatBoundarySync` 及边界漂移/单调性/重叠/空洞单测。

---

## 4. 测试与验收（Test & Acceptance）

- `go test ./pkg/media/temporalcfg/... ./pkg/deploy/... ./app/media-vod/... ./app/transcode-worker/...`：全部通过。
- **结论**：AC-1～AC-2 全部满足，`DT-018`、`O-14`、`DT-019` 验收闭环。
