# 14. 阶段评审：直播与连麦（推流鉴权 → Webhook → 麦位 → Egress → 实时 ABR）

> **文档定位**：[12 路线图](12-code-reading-roadmap-and-stage-review.md)**阶段 5** 的执行记录与设计评审，条目形式同 [11](11-design-tradeoffs-and-tech-debt.md)。本阶段 `DT-011~012` 正文在此；来源鉴权缺失已登记为 [BUG-003](bugs/BUG-003-live-webhook-missing-source-auth.md)。
>
> - **阶段目标**：读通「SRS `on_publish` 鉴权 → 房间状态 → 连麦麦位与 LiveKit Egress → 按需拉流实时 ABR → BFF 动态 master playlist → 前端 CDN/RTC 切换」。
> - **执行方式**：`rtc-switcher.ts`（76 KB）与 `abr.go`（21 KB）只读状态迁移与进程生命周期段；前端 `LiveRoomPage.tsx` 仅核对数据流入口。
> - **状态**：已执行（2026-12-19）。

---

## 本阶段台账总表

| 编号 | 标题 | 类别 | 建议处置 | 状态 |
| :--- | :--- | :--- | :--- | :--- |
| **DT-011** | 连麦麦位 check-then-act 无原子性，`SaveRoom` 全量覆盖 | 并发竞态 | Fix | 已关闭(Closed) |
| **DT-012** | Webhook 处理器「永远成功」，持久化失败被忽略 | 容错取舍 | Accept + 补偿 | 已关闭(Closed) |
| 观察 O-3 | `JoinLinkMic` 无主播审批环节，有空位即可上麦 | 范围简化（与 01 文档「申请上麦通过」不一致） | 记录，待产品确认 | 记录 |
| 观察 O-4 | ABR 空闲回收为裸 goroutine（`factory.go:45-70`），未按 `transport.Server` 模式装配 | 与 H2 模式不一致 | Plan（收敛） | 已关闭（`LiveABRReaper` 实现 `transport.Server` 并接入 `kratos.App`） |
| 观察 O-5 | 派生流 `abr_token` 用 `!=` 比较（`live.go:135-137`） | 内部令牌、非敏感；常量时间比较更稳妥 | 记录 | 已关闭（常量时间比较） |
| 关联 | [BUG-003](bugs/BUG-003-live-webhook-missing-source-auth.md) Webhook 来源鉴权缺失 | 缺陷 | Fix | ✅ 已修复 |

---

## DT-011：连麦麦位 check-then-act 无原子性，`SaveRoom` 全量覆盖

### 1. 现象与证据

麦位占用是一段典型的 read-modify-write：

```go
// app/live-ctrl/internal/biz/linkmic.go:82-129
room, err := uc.repo.GetRoom(ctx, req.GetRoomId())          // ① 读
...
active := room.GetActiveMicUids()                           // ② 检查
if !alreadyActive {
    maxSlots := int(room.GetMaxMicSlots())
    ...
    if len(active) >= maxSlots {
        return nil, commonv1.ErrorErrorReasonMicSlotFull("mic slots are full")
    }
    active = append(active, uid)                            // ③ 本地追加
    room.ActiveMicUids = active
}
token, err := uc.rtc.IssueToken(lkRoomName, uid, true)      // ④ 先签 RTC token
if changed {
    if err := uc.repo.SaveRoom(ctx, room); err != nil {     // ⑤ 全量覆盖写
```

`SaveRoom` 是一个事务内的**全量 upsert**，没有版本号、没有 `FOR UPDATE`、没有条件更新（`pg_live_repo.go:177-201` 起）：

```go
// app/live-ctrl/internal/data/pg_live_repo.go:197-201
tx, err := r.pool.Begin(ctx)
...
defer func() { _ = tx.Rollback(ctx) }()
```

内存实现 `MemoryLiveRepo` 的读写都在 `r.mu` 下进行，纯内存互斥锁本身不会暴露竞态；单测通过 `racyLiveRepo` 在 `GetRoom`/`SaveRoom` 注入延迟窗口模拟非原子路径，真实 PG 行锁行为由 `TestPostgresLiveRepo_Integration`（需 `RUN_INTEGRATION_TESTS=1`）覆盖。

> 注：以上代码摘录为修复前证据。当前实现已保留 `CreateRoom`/`SaveRoom` 向后兼容，并新增字段级原子方法：`TryOccupyMicSlot`、`ReleaseMicSlot`、`SyncEgressEnded`、`TransitionRoomLive`、`TransitionRoomIdle`、`SetRoomLinkMic`、`BanRoom`、`SetRoomDVRVideo`、`CompleteLinkMicStopIfEmpty`。`MemoryLiveRepo` 在 `r.mu.Lock` 内完成，`PostgresLiveRepo` 在事务内 `SELECT ... FOR UPDATE` 后只更新目标列，不再覆盖并发麦位或状态。

### 2. 设计意图分析

麦位状态放在 `LiveRoom` 消息里随房间一起持久化，实现最简单，且与 `OnLiveKitWebhook` 同步麦位的逻辑（`linkmic.go:193+`）共用同一份房间快照。团队对「有上限的资源」在礼物场景用了 Redis Lua 原子扣减（`interact`），但麦位没有沿用同一思路——很可能因为麦位上限只有 2~9、并发冲突概率低。

### 3. 风险与影响面

| 风险 | 触发 | 后果 |
| :--- | :--- | :--- |
| **麦位超卖** | 两个嘉宾同时抢最后一个空位 | 两者都通过 `len(active) >= maxSlots` 检查，均拿到 token；`ActiveMicUids` 最终只保留后写者，但 LiveKit 房间里实际有 `maxSlots + 1` 人 |
| **丢失更新** | 任意两个并发 `SaveRoom`（上麦 × 下麦、上麦 × Webhook 同步） | 先写者的变更被后写者覆盖：已下麦的人仍在列表 / 已上麦的人不在列表 |
| **状态分叉** | 上述任一情况 | `ActiveMicUids` 与 LiveKit 实际参与者不一致；`LeaveLinkMic` 的「最后一人离开时停 Egress」（`:174-182`）可能提前或延迟触发 |

### 4. 处置选项

- **选项 A（推荐）：把占位判定下沉到 PG 条件更新。** 新增 repo 方法 `TryOccupyMicSlot(ctx, roomID, uid, maxSlots) (bool, error)`，在一条 SQL 内完成 `SELECT ... FOR UPDATE` + 容量检查 + 追加 + 提交，返回是否成功；biz 据此决定签发 token。改动集中在 data 层，内存实现用同一把锁模拟即可。
- **选项 B：乐观锁。** `live.rooms` 增加 `version` 列，`SaveRoom` 带 `WHERE version = $n`，冲突时 biz 重读重试。覆盖面更广（同时修复其他 `SaveRoom` 调用点的丢失更新），但需要迁移与重试逻辑。
- **选项 C：Redis Lua 计数。** 与礼物钱包同模式，`SADD room_mic:<id>` + `SCARD` 原子判定。引入第二个真相源，需要与 PG 对账，不推荐。
- **选项 D：Accept。** 以「麦位少、冲突低」为由接受。在 10 万观众房间的场景下上麦请求可能在同一秒内集中到达，不建议。

### 5. 验收标准（选项 A）

- [x] **AC-1**：并发 20 个嘉宾抢 1 个空位，恰有 1 人成功，其余返回 `MIC_SLOT_FULL`；`ActiveMicUids` 长度 ≤ `max_mic_slots`（`linkmic_concurrency_test.go`；PG 实现在 `RUN_INTEGRATION_TESTS=1` 时由 `pg_live_repo_test.go` 覆盖）。
- [x] **AC-2**：并发上麦与下麦交错执行 100 轮后，`ActiveMicUids` 与操作日志重放结果一致（`linkmic_concurrency_test.go`）；另覆盖 `StartLinkMic` 与并发 `JoinLinkMic` 交错（`SetRoomLinkMic` 不覆盖新上麦嘉宾）以及 `OnSrsPublish` 与 `LeaveLinkMic`/`SyncEgressEnded` 交错（不回写陈旧 `egress_id` 或麦位）。
- [x] **AC-3**：单测使用能暴露竞态的并发桩（`racyLiveRepo` 在 `GetRoom`/`SaveRoom` 注入读写窗口，原子方法委托 `MemoryLiveRepo` 锁内实现）；PG 集成测试 `TestPostgresLiveRepo_Integration` 在 `RUN_INTEGRATION_TESTS=1` 时覆盖 `TryOccupyMicSlot`（20 并发抢 1 麦位）、`ReleaseMicSlot`、`SetRoomLinkMic`、`TransitionRoomLive`、`TransitionRoomIdle`、`SyncEgressEnded` 与 `ListLiveRooms`。
- [x] **AC-4**：`go test -race ./app/live-ctrl/...` 全绿。

### 6. 关联

[01 §3.2 连麦切换](01-architecture.md) · [REQ-2.1](delivery/phase-2/REQ-2.1-livekit-egress.md) · [REQ-2.3 Lua 原子扣款](delivery/phase-2/REQ-2.3-interact-service.md)（同类问题的已验证解法）

---

## DT-012：Webhook 处理器「永远成功」，持久化失败被忽略

### 1. 现象与证据

```go
// app/live-ctrl/internal/biz/live.go:181-198
func (uc *LiveUsecase) OnSrsUnpublish(ctx context.Context, req *livev1.OnSrsUnpublishRequest) (*livev1.OnSrsUnpublishResponse, error) {
    ...
    if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_BANNED {
        room.Status = livev1.RoomStatus_ROOM_STATUS_IDLE
    }
    _ = uc.repo.SaveRoom(ctx, room)                       // 持久化失败被忽略
    return &livev1.OnSrsUnpublishResponse{Code: 0, Message: "ok"}, nil   // 永远返回成功
}
```

同一文件里对持久化失败的处理并不一致：`OnSrsPublish` 返回 `code=500` 让 SRS 拒绝推流（`:165-167`，fail-closed），`OnSrsDvr` 在触发点播失败时返回 `code=500`（`:214-217`），只有 `unpublish` 选择「吞掉错误并成功」。

### 2. 设计意图分析

`on_unpublish` 是 SRS 在**已经停止推流之后**的通知；此时无论 `live-ctrl` 返回什么，流都已经不存在。返回非零码只会让 SRS 记一条错误日志，不能改变事实，所以作者选择「永远成功」避免噪声。这是一个合理的局部决策。

### 3. 风险与影响面

| 风险 | 说明 |
| :--- | :--- |
| **状态漂移** | PG 不可用时房间停留在 `LIVE`，但 SRS 侧已无流；观众进房拿到的是失效的拉流地址 |
| **无补偿** | 没有任何定时任务会比对「房间状态 = LIVE」与「SRS 实际在线流」；漂移会持续到主播下一次开播 |
| **ABR 衍生任务** | `unpublish` 中 `_ = uc.abr.StopRoomABR` / `PopDerivedClients`（`:189-192`）同样忽略错误，转码进程依赖 `ReapIdle` 兜底回收 |

### 4. 处置选项

- **选项 A（推荐）：保留「永远成功」，补一个对账器。** 新增 `RoomStateReconciler`（实现 `transport.Server`，与 `UploadSessionReaper` 同模式），周期性用 `pkg/media/srs.Client` 查询在线流，把「PG 为 LIVE 但 SRS 无流」的房间置为 IDLE，并记录审计日志。
- **选项 B：失败时返回非零并依赖 SRS 重试。** SRS 对 `on_unpublish` 不会重试，此路不通。
- **选项 C：把状态变更写入 outbox / Kafka 由消费者重试。** 引入新组件，当前规模不必要。

### 5. 验收标准（选项 A）

- [x] **AC-1**：人为让 `TransitionRoomIdle` 失败后触发 `unpublish`，SRS 侧收到 `code=0` 且清理 active client id；随后对账器调用 `TransitionRoomIdle` 将房间置为 IDLE（`live_test.go` `failOnceSaveRepo` 包装器用例）。
- [x] **AC-2**：正常关播路径行为不变（`test/integration` 回归通过）。
- [x] **AC-3**：对账器实现 `Start/Stop` 并在 `SIGTERM` 时随 `kratos.App` 优雅退出（`RoomStateReconciler` / `LiveABRReaper` 实现 `transport.Server`，`reconciler_test.go` 验证 Start/Stop 优雅退出）。

### 6. 关联

[BUG-003](bugs/BUG-003-live-webhook-missing-source-auth.md) · [03 §3.1 Webhook 规范](03-service-boundaries-and-specs.md) · [REQ-1.4](delivery/phase-1/REQ-1.4-live-bff.md)

---

## 附录 A：本阶段覆盖文件与结论

| 环节 | 文件 | 结论 |
| :--- | :--- | :--- |
| 推流鉴权 | `app/live-ctrl/internal/biz/live.go:130-178` | 主播流校验 `stream_key`（`!=` 比较），房间 BANNED 拒绝；派生 ABR 流校验 `abr_token` |
| 关播 / DVR | `live.go` | `unpublish` 忽略持久化错误并通过 `TransitionRoomIdle` 落库；DVR 触发 `media-vod` 生成回放并通过 `SetRoomDVRVideo` 只更新 `dvr_video_id` |
| 连麦 | `linkmic.go` | `StartLinkMic` / `JoinLinkMic` / `LeaveLinkMic`；麦位与 Egress 通过字段级原子方法更新，`LeaveLinkMic` 授权仅主播或本人 |
| LiveKit Webhook | `linkmic.go` | 从 LiveKit 事件反向同步麦位与 Egress；空 `egress_id` 不误清活跃 Egress |
| 强制断流 | `linkmic.go` | `ForceCutoff` 通过 `BanRoom` 置 BANNED 后并发断推流、停 Egress（审核 3s 断流链路） |
| 实时 ABR | `biz/abr.go`、`data/abr_runner.go` | 按需拉流 / 推流预热双模；ffmpeg 子进程 `exec.Command` + `cmd.Wait`，`ReapIdle` 每 5s 回收空闲任务 |
| 装配 | `cmd/live-ctrl/factory.go` | PG/内存双模式；ABR 回收器已收敛为 `LiveABRReaper`（实现 `transport.Server`） |
| SRS 客户端 | `pkg/media/srs/client.go` | 流名解析、stream key 提取、API 调用 |
| 前端 | `web/.../lib/srsStreams.ts` / `streamUrl.ts` / `LiveRoomPage.tsx` | `flvLines` / `hlsLines` / `abr_master_hls_url` 的 URL 归一化与播放编排 |

## 附录 B：本阶段沉淀的模式与自检

**模式**
1. **Webhook 返回码即控制面**：SRS 以 `code != 0` 拒绝推流，`OnSrsPublish` 借此实现 fail-closed（`live.go:163-167`）。
2. **反向同步**：LiveKit 事件回写麦位，避免双写不一致——但也放大了 DT-011 的丢失更新面。
3. **进程生命周期 = 任务生命周期**：ABR 任务持有 ffmpeg 子进程句柄，`ReapIdle` 超时回收（`factory.go:45-70`）。

**自检问题**
1. 两位嘉宾同时抢最后一个麦位，最终 `ActiveMicUids` 里是谁？LiveKit 房间里有几个人？
2. 为什么内存实现下测不出 DT-011？应如何构造能暴露竞态的测试？
3. `unpublish` 返回成功但 PG 写失败，房间会在什么情况下恢复正确状态？

## 关联

[11 设计张力台账](11-design-tradeoffs-and-tech-debt.md) · [12 路线图与评审](12-code-reading-roadmap-and-stage-review.md) · [09 直播实时 ABR](09-live-abr-research-and-architecture.md) · [docs/delivery/phase-6](delivery/README.md)
