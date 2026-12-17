# REQ-OPT-2：Worker 临时盘水位自保护（Admission Guard）与 MOT 同源多档加速

- **所属阶段**：阶段 5（生产演进优化 · Phase A）
- **关联主文档**：[08 工业界生产架构调研与演进方案](../../08-production-evolution-and-benchmarking.md) / [03 服务边界规范](../../03-service-boundaries-and-specs.md)
- **状态**：已验收（`deepseek-harness` ACP `9424c399-8067-4d1b-ab92-d88e347ed6b6` 开发，Antigravity 主控审查终验）
- **Git Commit**：`1d0ac7f`（`feat(opt-phase-a): add MinIO lifecycle TTL, upload session GC, scratch disk guard and MOT split transcode via deepseek-harness`，与 REQ-OPT-1 合并于 Phase A 提交）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
1. **防爆盘需求**：`transcode-worker` 虽然已在启动期具备 `ReapStaleScratchDirs` 与 `defer` 清理，但在接单前缺少对临时目录所在挂载点剩余可用空间与占用率的预检，高并发或 4K 超长原片同时落盘时存在撑爆宿主机/Pod 临时盘的风险。
2. **单机算力优化**：既有 ABR 转码循环对 `720p`、`480p` 分别独立启动 `ffmpeg` 进程，导致同一输入源被重复软件解码多次，造成不必要的 CPU 消耗。对标 YouTube MOT（Multi-Output Transcoding）思路，通过 `-filter_complex split` 实现单次解码并行缩放输出多档位 CMAF fMP4。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（跨平台磁盘水位探测与准入熔断）**：
  - 零新增依赖实现 Windows（`kernel32.dll` `GetDiskFreeSpaceExW`）与 Unix（`syscall.Statfs`）跨平台磁盘可用空间与总容量探测；
  - `ScratchAdmissionGuard` 在剩余空间 `< VOD_MIN_FREE_BYTES`（默认 `4 GiB`）或使用率 `> VOD_MAX_SCRATCH_USAGE_RATIO`（默认 `0.85`）时，先尝试触发 `ReapStaleScratchDirs` 回收空间并复测；仍不达标时返回可重试 Temporal `ApplicationError`（类型 `ScratchDiskPressure`，`NonRetryable=false`）。
- [x] **AC-2（熔断不误杀视频状态 + 周期孤儿回收）**：
  - `VodTranscodeActivity.runPipeline` 在下载源片前调用准入检查；`Execute` 遇到 `ScratchDiskPressure` 时**不调用** `reportFailure`，避免将视频误标为 `FAILED`，交由 Temporal 重新调度到其他健康 Worker；
  - 新增 `ScratchReaperServer` 周期（`VOD_SCRATCH_REAP_INTERVAL`，默认 `10m`）清理孤儿 `vod-worker-*` 目录并监测磁盘水位。
- [x] **AC-3（MOT `-filter_complex split` 同源多档转码与降级回退）**：
  - `buildMOTCMAFArgs` 将需要重编码的档位（`>= 2` 档，如 `720p` + `480p`）合并为单条 `ffmpeg` 命令，使用 `-filter_complex "[0:v]split=N[v0][v1]...;[v0]scale=-2:720[out0];[v1]scale=-2:480[out1]"` 与关键帧对齐参数输出各自独立的 CMAF fMP4 HLS；
  - `CopyVideo` 档位（如 `1080p` stream-copy）仍走快速透传；MOT 单命令异常时自动清理半成品目录并无缝回退逐档 `encodeABRRung`。

### 1.3 架构边界与红线约束
- **MUST DO**：跨平台构建标签（`//go:build windows` 与 `//go:build !windows`）必须在 Windows 与 Linux（`GOOS=linux GOARCH=amd64 CGO_ENABLED=0`）下均可无错编译；保留原 `buildRungCMAFArgs` / `encodeABRRung` 作为回退与单档路径。
- **MUST NOT**：不得将临时盘水位告警错误上报为视频永久转码失败；不得在 MOT 失败时残留脏切片文件。

---

## 2. 方案设计（Technical Design）

### 2.1 模块与拓扑设计
```text
app/transcode-worker/
├── cmd/transcode-worker/main.go         # 挂载 ScratchReaperServer 到 Kratos Server 列表
└── internal/data/
    ├── disk_space_windows.go            # //go:build windows: GetDiskFreeSpaceExW
    ├── disk_space_unix.go               # //go:build !windows: syscall.Statfs
    ├── disk_guard.go                    # DiskSpaceStats、ScratchAdmissionGuard、IsScratchDiskPressureError
    ├── scratch_reaper.go                # ScratchReaperServer (Kratos transport.Server)
    ├── vod_transcode_activity.go        # 准入拦截 + buildMOTCMAFArgs / encodeMOTRungs + 自动回退
    └── phase_a_test.go                  # 水位熔断、真实目录探测、MOT 命令与回退单测
```

### 2.2 关键接口与数据结构
- `DiskSpaceStats{FreeBytes, TotalBytes uint64}` + `UsageRatio() float64`
- `ScratchAdmissionGuard`：
  - `CheckAdmission(ctx context.Context) error`
  - `WithStatFn(...)` / `WithReapFn(...)` / `WithNowFn(...)`（依赖注入支持确定性单测）
- `IsScratchDiskPressureError(err error) bool`
- `buildMOTCMAFArgs(inputPath string, rungs []abrRung, preset string) []string`
- `encodeMOTRungs(ctx, runner, cmafDir, ffmpegInput, meta, rungs, preset) error`

### 2.3 容错、降级与测试策略
- **容错降级**：若底层文件系统不支持空间查询则 fail-open 记告警不阻断本地离线开发；MOT 失败自动清理部分输出并回退逐档编码。
- **测试覆盖**：覆盖空间充足直通、低空间经 reap 恢复、持续低空间与使用率 `>85%` 触发可重试错误、`Execute` 磁盘压力不调 `reportFailure`、真实目录 `CheckDiskSpace`、MOT 参数校验与失败回退。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- `app/transcode-worker/internal/data/disk_space_windows.go`：Win32 `GetDiskFreeSpaceExW` 实现。
- `app/transcode-worker/internal/data/disk_space_unix.go`：POSIX `syscall.Statfs` 实现。
- `app/transcode-worker/internal/data/disk_guard.go`：`ScratchAdmissionGuard` 准入熔断逻辑与 Temporal 可重试错误封装。
- `app/transcode-worker/internal/data/scratch_reaper.go`：`ScratchReaperServer` 周期清理与水位巡检服务。
- `app/transcode-worker/internal/data/vod_transcode_activity.go`：集成 `checkScratchAdmission`、保护 `Execute` 不误报失败、实现 `buildMOTCMAFArgs` / `encodeMOTRungs`。
- `app/transcode-worker/cmd/transcode-worker/main.go`：挂载 `ScratchReaperServer`。
- `app/transcode-worker/internal/data/phase_a_test.go`：Phase A 单元测试套件。

### 3.2 关键实现细节与偏离说明
- 主控在审查 `disk_guard.go` 时修正了压力错误日志中 `max_usage` 的百分比显示（`g.maxUsageRatio * 100`），使告警信息清晰直观。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `go test -race ./app/transcode-worker/...`：全部通过，涵盖：
  - `TestScratchAdmissionGuard_CheckAdmission`（5 个子场景：空间充足、reap 恢复、持续不足可重试、`>85%` 熔断、恰好 `85%` 通过）
  - `TestCheckDiskSpace_RealDirectory`
  - `TestScratchReaperServer_GracefulLifecycle`
  - `TestExecute_ScratchDiskPressureDoesNotReportFailure`
  - `TestBuildMOTCMAFArgs_TwoTranscodedRungs`
  - `TestEncodeMOTRungs_MOTFailureFallsBackToPerRung`

### 4.2 回归测试结果
- 全仓库 `go vet ./...` 与 `go test -race ./...`：全部通过。
- Linux 交叉编译 `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./app/transcode-worker/...`：通过，确认 Unix 磁盘探测实现可正常编译。

### 4.3 验收结论
AC-1 ~ AC-3 全部满足，验收通过。
