# BUG-008：HQ 升档回调对非 READY 视频走通用分支，覆写审核状态并清空重建 profiles

- **状态**：✅ 已修复（`0b23425` / [REQ-8.2](../delivery/phase-8/REQ-8.2-vod-moderation-retry-hq-reconcile.md)）
- **严重级别**：P3（边缘竞态：认领后、完成前视频被置 BLOCKED 时，审核结论被转码回调抹掉）
- **模块**：`media-vod`（`PostgresVodRepo.UpdateTranscodeResult`）、`transcode-worker`（`reportHeatUpgradeSuccess`）
- **发现日期**：2026-12-20
- **关联需求**：REQ-OPT-3 两级热度转码
- **关联设计条目**：[DT-008](../13-stage-4-vod-pipeline-review.md)（回调无状态守卫的一般问题，本条是二阶段的具体回归路径）、[BUG-005](BUG-005-vod-auto-approve-moderation-bypass.md)（审核接线后本竞态才有实际触发面）

---

## 1. 现象

`UpdateTranscodeResult` 的成功路径按**当前状态**分流：

- `currentStatus == READY`：走二阶段无损合并分支（保持 READY、合并 profiles、推进 `transcode_stage=HQ_READY`）——正确；
- **其余任何状态**：走一阶段通用分支——状态被覆写为 `AUDITING`，`DELETE FROM vod.video_profiles` 后全量重建。

HQ 升档从认领（要求 READY）到完成之间存在时间窗。若窗口内视频被审核置为 `BLOCKED`（BUG-005 修复后审核成为真实流程，此窗口有了实际触发面），升档成功回调会落入通用分支：

1. `BLOCKED` 被改写为 `AUDITING`——审核结论被转码回调抹掉；
2. 已 BLOCKED 视频的 profiles 被清空重建为升档产物；
3. `reportHeatUpgradeSuccess` 刻意不再调 `ApplyModerationResult`（视频「本应已过审」），于是视频停留 `AUDITING`，既非 BLOCKED 也无人再推进。

不会回到 READY（无直接安全暴露），但审核状态机被破坏，且视频从管理视角「失踪」在 AUDITING。

## 2. 预期行为

- 一阶段通用分支只应在 `TRANSCODING` / `AUDITING` 状态生效；
- HQ 回调对非 READY 视频应为**无操作**（记日志），不得改写审核状态与 profiles；
- 审核结论（BLOCKED）只能由审核流程变更，转码回调无权覆盖。

## 3. 复现路径

1. 视频 fast 档 READY，认领 HQ 升档（`HQ_QUEUED`）；
2. 在升档 Activity 运行期间调用 `ApplyModerationResult(REJECTED)` 将视频置 BLOCKED；
3. 等待升档成功回调；
4. 观察 PG：`status` 从 BLOCKED 变为 AUDITING，`video_profiles` 被替换为 HQ 产物，且无后续审核推进。

## 4. 代码线索与根因

```go
// app/media-vod/internal/data/pg_vod_repo.go:537-560（READY 合并分支，正确）
if currentStatus == int16(vodv1.VideoStatus_VIDEO_STATUS_READY) { ... }

// :562-599（通用分支，无状态前置校验）
UPDATE vod.videos SET status = $AUDITING, ... WHERE video_id = $1
DELETE FROM vod.video_profiles WHERE video_id = $1
```

`reportHeatUpgradeSuccess`（`vod_transcode_activity.go:593-630`）与一阶段共用 `UpdateTranscodeResult` 入口，服务端无法区分调用来源，只能靠当前状态分流——分流条件不完备。

## 5. 排查建议

- 巡检 `status = AUDITING` 且 `transcode_stage = HQ_QUEUED` 且长时间无推进的记录；
- 在审核接线（BUG-005）后的集成测试中显式构造 §3 的时序。

## 6. 修复方向

1. 通用分支加状态守卫：`WHERE video_id = $1 AND status IN (TRANSCODING, AUDITING)`，影响行数为 0 时按当前状态返回语义化错误（READY→提示走合并分支；BLOCKED/FAILED→拒绝）。
2. 或在契约上区分来源：`UpdateTranscodeResultRequest` 增加 `stage` 字段，HQ 回调显式声明二阶段语义，非 READY 直接 no-op。
3. `MemoryVodRepo` 同步同等守卫。

## 7. 验收标准

- [ ] **AC-1**：BLOCKED 视频收到 HQ 回调后状态保持 BLOCKED，profiles 不变。
- [ ] **AC-2**：FAILED / UPLOADING 视频收到任何转码成功回调不被置 AUDITING。
- [ ] **AC-3**：READY 视频的 HQ 合并行为不回归（现有 `tiered_transcode_test.go` 全绿）。
- [ ] **AC-4**：新增单测覆盖 §3 时序；`go test ./app/media-vod/...` 全绿。

## 8. 处理记录

| 日期 | 事项 |
| :--- | :--- |
| 2026-12-20 | 点播链路复审发现并登记 |
| 2026-12-20 | 已随 [REQ-8.2](../delivery/phase-8/REQ-8.2-vod-moderation-retry-hq-reconcile.md)（`0b23425`）修复：`UpdateTranscodeResultRequest` 增 `stage` 字段，HQ 回调对非 `READY` 视频 no-op，一阶段成功通用分支加 `status IN (TRANSCODING, AUDITING)` 守卫 |