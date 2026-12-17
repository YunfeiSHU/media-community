# REQ-OPT-4：GOP 切片分布式并行转码（Map-Reduce）与 GPU/KEDA 双池部署

- **所属阶段**：阶段 5（生产演进优化 · Phase C）
- **关联主文档**：[08 工业界生产架构调研与演进方案](../../08-production-evolution-and-benchmarking.md) / [01 架构设计](../../01-architecture.md)
- **状态**：已验收（`deepseek-harness` ACP `99b4e3f3` 启步 + `7195fe95-69ae-4646-976a-cf9d8ac09786` 完稿，Antigravity 主控审查终验）
- **Git Commit**：`aced6d8`（`feat(opt-phase-c): add distributed GOP map-reduce transcoding, NVENC fallback and K8s KEDA tiered worker pools via deepseek-harness`）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
面对 90 分钟以上或数 GB 的长视频，单机下载整片并串行/单机转码仍存在耗时长、单节点故障重试代价高与本地临时盘峰值占用大等瓶颈。

本需求基于仓库已落地的 Temporal DAG 与 K8s/KEDA 架构，实现 **Split → Map Fan-Out（HTTP Range 流式拉片 + NVENC 硬件回退）→ Reduce AssembleCMAF** 分布式转码工作流，并在 K8s Helm 清单中落地 `worker-fast-cpu` 与 `worker-hq-gpu` 两类分级 Worker 池与 KEDA Temporal 自动扩缩容配置。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（Temporal 确定性 Map-Reduce Workflow）**：
  - 新增 `VodDistributedTranscodeWorkflow`，严格使用 Temporal 确定性并发原语（`workflow.Go` + `workflow.NewBufferedChannel` 信号量，默认并发度 `8`）扇出 `EncodeChunkActivity`；
  - 对未超长/大体积阈值（默认 `> 15 分钟` 或 `> 500 MiB`）的短片自动回退单机 `VodTranscodeActivity` / `VodHeatUpgradeActivity`，零切片额外开销。
- [x] **AC-2（Split / Map / Reduce Activity 与 NVENC 平滑回退）**：
  - **Split**：通过 `HeadObjectSize` + Presigned GET URL 轻量 `ffprobe` 提取关键帧表，按 `30~60s`（默认 `45s`）整数 GOP 边界输出连续无重叠的 `[]GOPChunkSpec`；
  - **Map**：通过 `-ss/-t -i <PresignedURL>` HTTP Range 流式按需拉片，支持 `h264_nvenc` / `hevc_nvenc`（`-preset p4`），硬件不可用或执行失败时 **100% 平滑回退软编**（`libx264` / `libx265`），中间分片写回 `tmp-chunks/<videoId>/<quality>/chunk_%04d.mp4`（配置 1 天自动过期生命周期）；
  - **Reduce**：按 `(Quality, Index)` 排序下载并 `concat` 封装全局唯一 CMAF `init.mp4` + `seg_*.m4s` + `index.m3u8` + `master.m3u8`，兼容 Phase B `hq` 无感补档与磁盘压力保护。
- [x] **AC-3（K8s 双池 Deployment 与 KEDA Temporal ScaledObject）**：
  - 在 `deploy/k8s/media-platform/` 保留原有 `transcode-worker`、`livekit-egress` 及其 ScaledObject 不变的前提下，新增 `worker-fast-cpu`（`cpu-general` 池、`vod-transcode` 队列、`/scratch` `emptyDir` 30Gi、磁盘水位环境变量、`min=1 max=16`）与 `worker-hq-gpu`（`gpu-nvenc` 池、L4/T4 GPU、`vod-transcode-hq` 队列、`VOD_USE_NVENC=true`、`/scratch` `emptyDir` 50Gi、`min=1 max=20`）；
  - 所有敏感凭据走 `secretKeyRef`，`pkg/deploy/manifest_test.go` 原有全部校验及新增 `TestTieredTranscodeWorkerPoolsAndKEDA` 全部通过。

### 1.3 架构边界与红线约束
- **MUST DO**：Temporal Workflow 内严禁使用原生 `go` / `sync.WaitGroup` / 非确定性时间或 map 遍历；K8s 清单严禁明文密钥且每个 Deployment 必须绑定合法节点池 `nodeSelector` + `nodeAffinity`。
- **MUST NOT**：不得破坏既有 `pkg/deploy/manifest_test.go` 任何断言；不得修改 `api/`、`migrations/`、`web/`、`go.mod`。

---

## 2. 方案设计（Technical Design）

### 2.1 模块与拓扑设计
```text
app/transcode-worker/
├── cmd/transcode-worker/main.go             # 启动期 best-effort EnsureTmpChunksLifecycle (1d)
└── internal/
    ├── biz/{workflow.go,distributed_workflow.go} # VodDistributedTranscodeWorkflow + Map-Reduce 契约
    └── data/
        ├── minio_s3.go                      # HeadObjectSize、EnsureTmpChunksLifecycle、Phase C env 配置
        ├── distributed_activities.go        # SplitGOP / EncodeChunk / AssembleCMAF 及纯算法函数
        ├── temporal_worker.go               # 注册分布式工作流与 3 个带 20s 心跳的 Activity
        └── phase_c_test.go                  # 纯算法、NVENC 回退、S3 与 Temporal WorkflowTestSuite 测试

app/media-vod/internal/data/
├── temporal_client.go                       # VOD_DISTRIBUTED_TRANSCODE=true 路由支持
└── temporal_client_phase_c_test.go          # 分布式路由单测

deploy/k8s/media-platform/
├── values.yaml                              # workerFastCpu / workerHqGpu KEDA 配置
└── templates/gpu-workers-keda.yaml          # 新增 worker-fast-cpu & worker-hq-gpu + ScaledObject
pkg/deploy/manifest_test.go                  # 新增 TestTieredTranscodeWorkerPoolsAndKEDA
```

### 2.2 关键接口与数据结构
- 工作流与队列常量：`VodDistributedTranscodeWorkflowName`、`SplitGOPActivityName`、`EncodeChunkActivityName`、`AssembleCMAFActivityName`、`VodTranscodeCPUTaskQueue`、`VodTranscodeGPUTaskQueue`
- 核心数据结构：`GOPChunkSpec`、`DistributedRungSpec`、`SplitGOPInput/Output`、`EncodeChunkInput/Output`、`AssembleCMAFInput`
- 纯函数：`ParseFFprobeKeyframePackets`、`BuildGOPChunks`、`ShouldUseDistributedTranscode`、`BuildChunkEncodeArgs`、`BuildConcatCMAFArgs`

### 2.3 容错、降级与测试策略
- **容错降级**：短片自动回退单机流水线；关键帧不足时降级为等时长切分；NVENC 失败 100% 自动切换软件编码；`EncodeChunk` / `AssembleCMAF` 前均执行 `ScratchAdmissionGuard` 准入检查。
- **测试覆盖**：覆盖 90 分钟长片 GOP 切分连续性、双阈值判断、NVENC 失败回退软编、`concat` 顺序拼接、Temporal `WorkflowTestSuite`（长片 Fan-Out/Fan-In、短片回退、单片失败传播）以及 K8s Manifest 全项安全/亲和性/KEDA 断言。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- 新增：`app/transcode-worker/internal/biz/distributed_workflow.go`、`app/transcode-worker/internal/data/distributed_activities.go`、`app/transcode-worker/internal/data/phase_c_test.go`、`app/media-vod/internal/data/temporal_client_phase_c_test.go`。
- 修改：`app/transcode-worker/internal/biz/workflow.go`、`app/transcode-worker/internal/data/minio_s3.go`、`app/transcode-worker/internal/data/temporal_worker.go`、`app/transcode-worker/cmd/transcode-worker/main.go`、`app/media-vod/internal/data/temporal_client.go`、`deploy/k8s/media-platform/values.yaml`、`deploy/k8s/media-platform/templates/gpu-workers-keda.yaml`、`pkg/deploy/manifest_test.go`。

### 3.2 关键实现细节与偏离说明
- 前序 DSH 会话 `99b4e3f3` 落盘基础结构后出现进程退出，主控遵循 SOP 模板 C 止损策略换窗新建会话 `7195fe95` 承接并修正 Temporal SDK v1.53 的 `info.TaskQueueName` 与 `sem.Send` 签名，一次完成剩余全部编码与测试。
- 主控验收阶段清理了 `phase_c_test.go` 中的 3 处 `staticcheck` 风格提示（`QF1001`、`S1003`），保证零新增 lint 告警。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `go test -race -count=1 ./app/transcode-worker/... ./app/media-vod/... ./pkg/deploy/...`：全部通过（含 `phase_c_test.go` 全部算法、NVENC 回退、S3 与 Temporal `WorkflowTestSuite` 用例，以及 `TestTieredTranscodeWorkerPoolsAndKEDA` 等全部部署清单断言）。

### 4.2 回归测试结果
- 全仓库 `go vet ./...`、`go test -race ./...`：全部包通过。
- `golangci-lint run ./pkg/deploy/... ./app/media-vod/... ./app/transcode-worker/internal/biz/...`：0 issues；`transcode-worker/internal/data` 本次改动 0 新增告警。
- Linux 交叉编译 `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./app/transcode-worker/... ./app/media-vod/...`：通过。

### 4.3 验收结论
AC-1 ~ AC-3 全部满足，阶段 5（生产演进优化 Phase A/B/C）4 个小需求全生命周期闭环终验通过。
