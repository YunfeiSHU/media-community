# BUG-007：HQ 升档 Activity 永久失败后 `HQ_QUEUED` 无对账回滚，视频永久失去升档资格

- **状态**：✅ 已修复（`0b23425` / [REQ-8.2](../delivery/phase-8/REQ-8.2-vod-moderation-retry-hq-reconcile.md)）
- **严重级别**：P2（状态机悬挂：热门视频永远停留在低清晰度梯队，且不会重试）
- **模块**：`media-vod`（`heat_escalation.go` / `ClaimHQUpgrade`）、`transcode-worker`（`ExecuteHeatUpgrade`）
- **发现日期**：2026-12-20
- **关联需求**：REQ-OPT-3 两级热度转码、REQ-OPT-1 存储生命周期 GC（raw 7 天过期是现实触发器）
- **关联设计条目**：[DT-008](../13-stage-4-vod-pipeline-review.md)（一阶段失败语义，本条是二阶段的对账缺口）

---

## 1. 现象

热度升档的状态机只有「派发失败」有回滚，「派发成功后执行失败」没有任何回收路径：

1. `ClaimHQUpgrade` 原子地把 `READY + FAST_ONLY` 视频置为 `HQ_QUEUED`，随后派发 `VodHeatUpgradeWorkflow`；
2. **派发失败**：`ReleaseHQUpgradeClaim` 回滚为 `FAST_ONLY`，下轮调度可重试——这条路径是完整的；
3. **派发成功后 Activity 永久失败**（Temporal 重试 3 次耗尽）：`ExecuteHeatUpgrade` 只打日志返回错误（设计上正确地不把 READY 标 FAILED），但 `transcode_stage` 停留在 `HQ_QUEUED`；
4. `ClaimHQUpgrade` 只认领 `FAST_ONLY`——`HQ_QUEUED` 的视频**既不会被重试，也不会被再次认领**，永久失去升档资格。

现实触发器：stage-1 fast 档对 ≥1080p 源刻意保留 raw 7 天供升档重读；**第 8 天才爆热的视频**，raw 已被生命周期规则回收，升档下载必然失败 → 永久卡死。这不是边缘情况，而是「晚爆热」这一正常业务场景的必然结果。

## 2. 预期行为

- `HQ_QUEUED` 是有时限的中间态：超过阈值（如 2× Activity `StartToCloseTimeout`）未被推进，应由对账任务回滚为 `FAST_ONLY` 或标记终态；
- raw 已过期的视频应被识别为「不可升档」，记录原因并退出候选集，而不是反复或永久悬挂；
- 升档失败不影响已 READY 的播放（现有行为，保持）。

## 3. 复现路径

1. 配置 `VOD_TIERED_TRANSCODE=1`，上传 ≥1080p 视频并等待 fast 档 READY（`transcode_stage=FAST_ONLY`）；
2. 手动删除 MinIO 中该视频的 raw 对象（模拟 7 天生命周期回收）；
3. 让热度调度器命中该视频（或直接向 `vod-transcode-hq` 队列派发 `VodHeatUpgradeWorkflow`）；
4. 观察：`transcode_stage` 变为 `HQ_QUEUED`；Activity 下载失败，Temporal 重试耗尽后 workflow FAILED；
5. 此后任意轮次的 `EvaluateOnce` 都不再认领该视频；`HQ_QUEUED` 永久保持。

## 4. 代码线索与根因

### 4.1 只有派发失败回滚

```go
// app/media-vod/internal/biz/heat_escalation.go:151-163
if _, dispatchErr := uc.workflow.StartVodHeatUpgradeDAG(...); dispatchErr != nil {
    ...
    if releaseErr := uc.store.ReleaseHQUpgradeClaim(ctx, videoID); releaseErr != nil { ... }
    continue
}
dispatched++   // 派发成功后，执行结果与状态机再无关联
```

### 4.2 Activity 失败只打日志，不回写任何状态

```go
// app/transcode-worker/internal/data/vod_transcode_activity.go:105-107
// Stage-2 errors must never mark an already-live READY video as FAILED.
log.Printf("vod heat upgrade: video %s failed without marking READY video failed: %v", input.VideoID, err)
return err
```

不标 FAILED 是正确的；缺的是失败后对 `transcode_stage` 的**回收信号**（回滚或标不可升档）。

### 4.3 认领条件排除 HQ_QUEUED

`pg_vod_repo.go:603+` `ClaimHQUpgrade` 的 `WHERE ... AND v.transcode_stage = $FAST_ONLY`；全仓库没有任何针对 `HQ_QUEUED` 超时的对账查询（Reaper 只清理上传会话与 scratch 目录）。

### 4.4 raw 保留窗口与升档时机错配

`vod_transcode_activity.go:567-569`：fast 档 ≥1080p 不打 `transcoded=true` 标签，raw 走默认 7 天保留；晚于 7 天的升档必然下载失败。

## 5. 排查建议

- SQL 巡检：`SELECT video_id, updated_at FROM vod.videos WHERE transcode_stage = 2 AND updated_at < NOW() - INTERVAL '2 hours'`；
- Temporal UI 检索 FAILED 的 `wf-vod-hq-*`，比对对应视频当前 `transcode_stage`；
- 确认 MinIO `raw-upload` 生命周期规则的实际保留天数与 `RAW_RETENTION_DAYS` 一致。

## 6. 修复方向

1. **对账任务**：在 media-vod 增加周期任务，`HQ_QUEUED` 超过阈值（建议 2×60 分钟）回滚 `FAST_ONLY`（复用 `ReleaseHQUpgradeClaim`）并记录审计；连续 N 次失败标记「不可升档」终态。
2. **失败信号**：`ExecuteHeatUpgrade` 在重试耗尽路径（或 workflow 侧捕获最终失败后）调用回滚接口；raw 不存在（`ErrMinioObjectNotFound`）时直接标不可升档，不消耗重试。
3. **窗口对齐**：对 ≥1080p 的 fast 档延长 raw 保留（或升档前检查 raw 存在性，不存在则不认领），把「晚爆热」显式化为产品决策而不是悬挂状态。

## 7. 验收标准

- [ ] **AC-1**：注入 Activity 永久失败后，视频在阈值时间内回到 `FAST_ONLY`（或标不可升档），后续热度轮次可重新处理或明确跳过。
- [ ] **AC-2**：raw 已删除的视频升档不产生无限重试，最终状态可解释、可查询。
- [ ] **AC-3**：对账任务幂等，多副本并发执行不产生重复回滚副作用。
- [ ] **AC-4**：新增单测覆盖「派发失败回滚」（已有）与「执行失败对账回滚」（新增）；`go test ./app/media-vod/... ./app/transcode-worker/...` 全绿。

## 8. 处理记录

| 日期 | 事项 |
| :--- | :--- |
| 2026-12-20 | 点播链路复审发现并登记 |
| 2026-12-20 | 已随 [REQ-8.2](../delivery/phase-8/REQ-8.2-vod-moderation-retry-hq-reconcile.md)（`0b23425`）修复：新增 `ReleaseHQUpgrade` RPC、`ReportHeatUpgradeFailedActivity`（raw 缺失标 `TranscodeStageHQUnavailable=4` 且 NonRetryable）及 `ReconcileStuckHQUpgrades` 周期对账任务 |