# REQ-8.3：ABR 切档对齐修复、Shaka/CBCS/暗水印/ffprobe 生产迁移与遗留退役

- **所属阶段**：阶段 8（点播全链路安全加固、状态机修复与生产能力收口）
- **关联主文档**：[19 点播加固与优化规划](../../19-vod-pipeline-hardening-and-optimization-plan.md) / [13 阶段 4 评审](../../13-stage-4-vod-pipeline-review.md)
- **覆盖条目**：`BUG-001`、`DT-020`、`DT-009`、`O-3`
- **状态**：设计中
- **Git Commit**：待提交

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
解决 `BUG-001`（切画质卡顿、时间轴漂移、提前结束）与 `DT-020`（生产 Temporal 路径缺少 ffprobe JSON 探测、Shaka 双清单 `.mpd`/`.m3u8`、CBCS 加密、暗水印滤镜且 `DashManifestPath` 假填 HLS），并在能力迁移完成后按 `DT-009` 退役遗留的进程内 `WorkerServer`（128 常驻 goroutine）。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1（BUG-001 后端：ABR 全档位统一 GOP/PTS 对齐与后置校验）**：
  - 生产转码梯队取消最高档 `-c:v copy` 破坏对齐的默认路径，所有档位统一采用相同 `-force_key_frames`、Closed GOP（`-flags +cgop` / `open-gop=0`）、`-pix_fmt yuv420p`、BT.709 色彩标签、`-avoid_negative_ts make_zero` 及统一音频规格（`aac 128k -ar 48000 -ac 2`）；
  - 新增多档位产物一致性后置校验函数（校验各档位 playlist 分片数、首分片时间差与 `#EXTINF` 时长对齐），纳入单元测试。
- [ ] **AC-2（BUG-001 前端：PlayerStage 平滑切档与缓冲期间时间轴保护）**：
  - `web/apps/portal/src/components/PlayerStage.tsx` 点播模式下手动切清晰度仅设 `hls.nextLevel = targetIndex`（不再设置 `hls.currentLevel = targetIndex` 强制丢缓冲重拉），配置合理 `maxBufferLength` / `maxMaxBufferLength`，并保证 `waiting`/`stalled` 期间不伪造时间轴推进；
  - 补充前端对应单测覆盖切档调用行为。
- [ ] **AC-3（DT-020 + O-3：ffprobe JSON 探测、暗水印与 Shaka CMAF/CBCS 生产迁移）**：
  - 生产 Temporal 路径优先使用 `ffprobe -v quiet -print_format json -show_format -show_streams` 解析真实时长/分辨率/帧率/编码；探测降级时显式标记 `probe_degraded` 而非静默伪造 `60000ms`；
  - 在生产转码 `-vf` / `-filter_complex` 中注入 `biz.BuildBlindWatermarkFilter(tag)` 与 `-metadata comment=wm:<tag>`（可由 `VerifyForensicTag` 校验）；
  - 打包阶段支持 Shaka Packager 输出单份 CMAF（`.m4s`）+ 双清单（`manifest.mpd` + `master.m3u8`），`enable_drm=true` 时启用 `cbcs` 加密（`Widevine,FairPlay`）；
  - 当 `enable_drm=true` 且缺少 `packager` 二进制时 **fail-closed 报错**（杜绝假 DRM）；非 DRM 降级为纯 HLS 时 `DashManifestPath` 置空，不再以 `master.m3u8` 假填。
- [ ] **AC-4（DT-009：退役遗留 WorkerServer 默认装配）**：
  - `app/transcode-worker/cmd/transcode-worker/main.go` 删除 `biz.NewWorkerServer(pipeline, 128)` 的默认装配；
  - 未配置 `TEMPORAL_ADDR` 时启动失败并给出明确配置指引；`NewWorkerServer` 仅保留在 `_test.go` 引用。

---

## 2. 方案设计（Technical Design）
- 在 `app/transcode-worker/internal/data/` 提取可测试的构建器函数：
  - `BuildProbeArgs` + `ParseFFprobeJSON`（含 `ProbeDegraded` 标记与 stderr 回退）；
  - `BuildAlignedABRRungArgs` / `BuildAlignedMOTArgs`（含 Closed GOP、BT.709、暗水印滤镜）；
  - `ValidateABRRenditionAlignment`（校验多档 `.m3u8` 分片网格与时长偏差）；
  - `BuildProductionPackagerArgs`（接入 `Shaka Packager` 双清单 + `cbcs`）。
- 保留 `PipelineUsecase` 类型供既有单测验证，但从 `cmd/transcode-worker/main.go` 摘除默认工作池装配。

---

## 3. 开发实现记录（Implementation Record）
> 待 `REQ-8.3` 验收后回填。

---

## 4. 测试与验收（Test & Acceptance）
> 待 `REQ-8.3` 验收后回填。
