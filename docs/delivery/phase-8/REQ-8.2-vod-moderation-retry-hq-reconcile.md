# REQ-8.2：内容审核生产接线、Temporal 终态重试语义与 HQ 状态机闭环

- **所属阶段**：阶段 8（点播全链路安全加固、状态机修复与生产能力收口）
- **关联主文档**：[19 点播加固与优化规划](../../19-vod-pipeline-hardening-and-optimization-plan.md) / [13 阶段 4 评审](../../13-stage-4-vod-pipeline-review.md)
- **覆盖条目**：`BUG-005`、`DT-008`、`BUG-007`、`BUG-008`
- **状态**：已验收（`deepseek-harness` ACP `0da18a64-e3ad-4617-adc2-99ec017ddafa` 编码实现，主控全仓回归终验）
- **Git Commit**：`feat(req-8.2)`（见提交记录）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
当前生产点播状态机存在四处结构性缺陷：转码成功回调硬编码 `APPROVED` 绕过内容审核引擎；单次转码失败即先标 `FAILED` 再返回 Temporal 重试导致状态抖动与无超时回收；HQ 升档 Activity 永久失败后 `HQ_QUEUED` 永久卡死（尤其在 raw 7 天过期后的晚爆热场景）；HQ 回调对非 `READY` 视频落入一阶段通用分支并覆写审核状态。本需求一次性理顺转码、审核、失败上报与 HQ 升档四条状态流转路径。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（BUG-005：去除硬编码自动过审，接入真实规则审核引擎）**：
  - 删除 `vod_transcode_activity.go` 中 `reportSuccess` 硬编码调用 `ApplyModerationResult(APPROVED)`；
  - `api/vod/v1/vod.proto` 新增 `SubmitModeration(SubmitModerationRequest) returns (SubmitModerationResponse)` RPC（或在 `media-vod` 暴露审核入口），并在 `app/media-vod/cmd/media-vod/factory.go` 默认装配 `moderation.NewRuleContentAuditor`；
  - Temporal `VodTranscodeWorkflow` / `VodFastPublishWorkflow` 在转码成功后执行独立 `VodModerationActivity`，调用 `SubmitModeration` 审核视频标题/简介与抽取的帧标签；
  - 命中风险规则置 `BLOCKED`；干净样本置 `READY` 且 `Reason` 不再出现 `auto-approved after transcode`；审核组件缺失或异常时 **fail-closed** 停留在 `AUDITING` 并输出告警日志。
- [x] **AC-2（DT-008：终态失败上报交给 Temporal + NonRetryable + TRANSCODING 超时 Reaper）**：
  - `VodTranscodeActivity` 失败时不再直接调用 `reportFailure`，仅返回错误（对输入损坏、无效参数等永久性错误包装 `temporal.NewNonRetryableApplicationError`）；
  - `VodTranscodeWorkflow` / `VodFastPublishWorkflow` 捕获转码 Activity 最终失败后，调用独立 `ReportTranscodeFailedActivity` 一次性将视频标为 `FAILED`；
  - `media-vod` 增加针对 `TRANSCODING` 超时（默认 90 分钟，可配）的周期回收任务（Reaper），兜底回调/Workflow 丢失导致的永久卡死。
- [x] **AC-3（BUG-007：HQ_QUEUED 失败回滚、超时对账与 raw 缺失处理）**：
  - `VodHeatUpgradeWorkflow` 捕获 `VodHeatUpgradeActivity` 最终失败后调用 `ReportHeatUpgradeFailedActivity`（或通过 `media-vod` 对账接口）：若错误为 raw 对象不存在，标记为不可升档（或跳过不再认领并记录审计）；否则回滚 `transcode_stage` 至 `FAST_ONLY`；
  - `media-vod` 增加周期对账任务，将超过阈值（默认 2 小时）仍停留在 `HQ_QUEUED` 的记录幂等回滚至 `FAST_ONLY`。
- [x] **AC-4（BUG-008：UpdateTranscodeResult 状态守卫与阶段隔离）**：
  - `UpdateTranscodeResultRequest` 新增可选 `string stage = 12;`（如 `"fast"` / `"hq"`）；
  - `PostgresVodRepo` 与 `MemoryVodRepo` 的 `UpdateTranscodeResult`：
    - 当 `stage == "hq"` 且当前状态非 `READY` 时直接 no-op 并记录日志，绝不改写 `BLOCKED` / `FAILED` 状态，也不清空重建 `video_profiles`；
    - 一阶段通用成功分支增加前置状态守卫 `status IN (TRANSCODING, AUDITING)`，对 `BLOCKED` / `FAILED` / `UPLOADING` 拒绝覆写。

### 1.3 架构边界与红线约束
- 保持二阶段 HQ 升档失败**绝不把已 READY 视频标为 FAILED**；
- `SubmitModeration` 必须 fail-closed，严禁在审核报错时降级放行。

---

## 2. 方案设计（Technical Design）
- 新增 `SubmitModeration` RPC（含 `video_id`、`frame_labels`、`audio_transcript`）与 `ReleaseHQUpgrade` / 内部对账方法；
- Workflow 拓扑：`TranscodeActivity` →（失败则 `ReportTranscodeFailedActivity`）→ `ModerationActivity`；
- `media-vod` Reaper 统一扩展：除 `CleanupExpiredUploadSessions` 外，并列支持 `ReapStuckTranscodingVideos`（`DT-008`）与 `ReconcileStuckHQUpgrades`（`BUG-007`）。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- `api/vod/v1/{vod.proto,vod.pb.go,vod_grpc.pb.go}`：扩展 `UpdateTranscodeResultRequest.stage = 12`，新增 `SubmitModeration` 与 `ReleaseHQUpgrade` RPC。
- `app/media-vod/cmd/media-vod/{factory.go,factory_test.go}`：默认注入 `moderation.NewRuleContentAuditor`。
- `app/media-vod/internal/{biz,data,service,server}`：实现 `SubmitModeration`（缺文本结合标题/描述送审、异常 fail-closed）、`ReleaseHQUpgrade`（`permanent=false` 回滚 `FAST_ONLY`，`permanent=true` 置 `TranscodeStageHQUnavailable=4`）、`UpdateTranscodeResult` 状态守卫与 `hq` 非 `READY` no-op、Reaper 新增 `ReapStuckTranscodingVideos`（默认 90m）与 `ReconcileStuckHQUpgrades`（默认 2h）。
- `app/transcode-worker/internal/{biz/workflow.go,data/temporal_worker.go,data/vod_transcode_activity.go,data/minio_s3.go}`：移除 `reportSuccess` 自动过审硬编码；拆分注册 `VodModerationActivity`、`ReportTranscodeFailedActivity`、`ReportHeatUpgradeFailedActivity`；增加 `NonRetryableTranscodeError` 分类与 `ErrMinioObjectNotFound` 包装。

---

## 4. 测试与验收（Test & Acceptance）

- `buf lint`：通过。
- `go test ./...`：全仓全部包通过（含 Temporal workflow 重试恢复/耗尽/NonRetryable、审核三分支、Reaper 回收/对账、HQ 状态守卫单测）。
- **结论**：AC-1～AC-4 全部满足，`BUG-005`、`DT-008`、`BUG-007`、`BUG-008` 验收闭环。
