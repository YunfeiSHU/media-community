# BUG-005：生产转码回调无条件自动过审，内容审核引擎从未接入生产链路

- **状态**：✅ 已修复（`0b23425` / [REQ-8.2](../delivery/phase-8/REQ-8.2-vod-moderation-retry-hq-reconcile.md)）
- **严重级别**：P1（内容安全闸门缺失；与 BUG-002 叠加后任何人可将任意内容自动上架）
- **模块**：`transcode-worker`（`reportSuccess`）、`media-vod`（`SubmitForModeration` / `ApplyModerationResult`）、`pkg/moderation`
- **发现日期**：2026-12-20
- **关联需求**：REQ-3.4 内容审核、REQ-1.3 点播核心闭环
- **关联设计条目**：[BUG-002](BUG-002-vod-complete-upload-missing-ownership-check.md)（无归属校验 + 播放无状态门禁，与本条组合成完整绕过链）、[16 观察 O-8](../16-stage-7-drm-gslb-review.md)（审核为本地规则引擎，未记录「引擎未接线」）

---

## 1. 现象

生产 Temporal 转码 Activity 成功回调时，先置 `AUDITING`，随即**无条件**调用 `ApplyModerationResult(APPROVED)` 把视频置为 READY：

1. `pkg/moderation` 的 Trie 敏感词 + 帧标签规则引擎（`RuleContentAuditor`）与 `VodUsecase.SubmitForModeration` **只有单元测试在调用**，生产 DAG 的任何路径都不经过它；
2. 状态机中的 `AUDITING` 只是两次 gRPC 调用之间的瞬时状态，`BLOCKED` 在生产路径上**永远不会出现**；
3. 文档失真：[16 附录](../16-stage-7-drm-gslb-review.md)写「审核失败 fail-closed（视频停留 AUDITING）」，该描述仅对未接线的 `SubmitForModeration` 成立，对生产路径不成立（本次已同步修正该表述）。

与 BUG-002 组合：任意调用者可把任意对象转码成他人（或自己）的视频并**自动过审上架**，全链路没有任何内容闸门。

## 2. 预期行为

- 转码成功后视频进入 `AUDITING`，由真实审核流程（抽帧标签 + ASR 文本，或最低限度的规则引擎）给出结论后才允许 READY；
- 审核未通过的视频置 `BLOCKED`，不下发播放凭证（依赖 BUG-002 的播放门禁修复）；
- 审核组件不可用时 fail-closed：视频停留 `AUDITING` 并告警，而不是默认放行。

## 3. 复现路径

1. 准备一个帧标签/文本可命中 `pkg/moderation` 风险词表的视频（如标题/内容含涉黄关键词的素材，或以 `SubmitForModeration` 单测中的 `nsfw` 标签样本构造）；
2. 走正常上传 → CompleteUpload → Temporal 转码；
3. 观察转码完成后视频直接 READY 可播放；PG 中 `audit_status` 为 APPROVED，`Reason` 为 `auto-approved after transcode`；
4. 对照：直接调用 `SubmitForModeration` 传入相同风险标签会返回 BLOCKED——证明引擎存在但未被生产路径使用。

## 4. 代码线索与根因

### 4.1 回调硬编码 APPROVED

```go
// app/transcode-worker/internal/data/vod_transcode_activity.go:558-564
if _, err := vodClient.ApplyModerationResult(callCtx, &vodv1.ApplyModerationResultRequest{
    VideoId:     input.VideoID,
    AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED,
    Reason:      "auto-approved after transcode",
}); err != nil {
```

### 4.2 审核引擎与入口均已实现但零生产调用

- `pkg/moderation/auditor.go`：`RuleContentAuditor`（帧标签关键词 + ASR 文本 Trie）；
- `app/media-vod/internal/biz/vod.go:98` `SubmitForModeration`：汇总审核结论并调用 `ApplyModerationResult`；
- 全仓库检索 `SubmitForModeration` 的调用方仅有 `moderation_test.go`。

### 4.3 AUDITING 只是过渡态

`pg_vod_repo.go:562-583` 成功回调置 `AUDITING`，紧接的 4.1 调用立即置 READY；两步之间没有审核决策点。

## 5. 排查建议

- 检索生产日志中 `auto-approved after transcode` 的出现频率（应为每个转码成功视频一次）；
- 确认 `WithContentAuditor` 在生产装配（`factory.go`）中从未被调用；
- 评估把审核作为独立 Temporal Activity 插入 DAG 的位置（转码回调之后、READY 之前）。

## 6. 修复方向

1. **最小修复**：`reportSuccess` 删除硬编码 `ApplyModerationResult(APPROVED)`，视频停留 `AUDITING`；media-vod 侧新增审核触发（回调后异步调用 `SubmitForModeration`，输入先用封面/雪碧图帧标签 + 标题/简介文本占位，ASR 后补）。
2. **结构化修复**：在 `VodTranscodeWorkflow` 中把「送审」拆为独立 Activity（审核失败可独立重试，不与转码重试耦合），审核结论经 `ApplyModerationResult` 落库。
3. **fail-closed**：审核组件缺失/调用失败时不默认放行；为 `AUDITING` 超时增加告警与对账。
4. 与 BUG-002 的播放状态门禁同批修复，否则 BLOCKED 仍可拿到播放凭证。

## 7. 验收标准

- [ ] **AC-1**：转码成功后视频状态为 `AUDITING`，未经审核决策不进入 READY。
- [ ] **AC-2**：命中风险规则的样本最终为 `BLOCKED`，且播放接口拒绝下发（联动 BUG-002 AC-5）。
- [ ] **AC-3**：干净样本经审核流程后 READY，`Reason` 不再出现 `auto-approved after transcode`。
- [ ] **AC-4**：审核组件不可用时视频停留 `AUDITING` 并产生告警日志，不自动放行。
- [ ] **AC-5**：新增单测覆盖通过/拒绝/组件缺失三分支；`go test ./app/transcode-worker/... ./app/media-vod/...` 全绿。

## 8. 处理记录

| 日期 | 事项 |
| :--- | :--- |
| 2026-12-20 | 点播链路复审发现并登记；同步修正 16 附录中「fail-closed」的失真表述 |
| 2026-12-20 | 已随 [REQ-8.2](../delivery/phase-8/REQ-8.2-vod-moderation-retry-hq-reconcile.md)（`0b23425`）修复：删除 `reportSuccess` 自动过审硬编码，`media-vod` 默认装配 `RuleContentAuditor` 并暴露 `SubmitModeration` RPC，Temporal 拆出独立 `VodModerationActivity`，异常 fail-closed 停留在 `AUDITING` |