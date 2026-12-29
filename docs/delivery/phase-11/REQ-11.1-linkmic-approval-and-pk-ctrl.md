# REQ-11.1：连麦审批流、PK 状态机与 `StartLinkMic` 控制面闭环

> **所属阶段**：阶段 11（多人连麦与 PK 完整业务闭环）  
> **状态**：✅ 已验收  
> **规划依据**：[docs/24 §三 REQ-11.1](../../24-platform-hardening-and-linkmic-optimization-plan.md#req-111连麦审批流pk-状态机与-startlinkmic-控制面闭环)

---

## 1. 背景与目标

在阶段 11 之前，多人连麦与 PK 存在三项控制面缺口：

1. `live-ctrl` 已实现 `StartLinkMic`，但 `bff-web` 未向 Web 端暴露启动/关闭连麦、审批申请队列和 PK 开关接口；
2. `TryOccupyMicSlot` 在 `ROOM_STATUS_LIVE` 状态下允许任意游客未经主播开启连麦、未经主播审批直接占麦并领取 LiveKit 发布 Token（风险项 `O-3`）；
3. PK 对战仅在 `@media/player-sdk` 留有前端进度计算函数 `computePkProgress`，缺少后端持久模型、状态机、防重约束以及与送礼的实时联动计分。

本切片打通数据库迁移、Proto 契约、双存储（Memory / PostgreSQL）领域实现、BFF 聚合与送礼实时加分闭环。

---

## 2. 核心变更

### 2.1 数据库迁移（`migrations/postgres/000014_live_linkmic_pk.{up,down}.sql`）

- `live.rooms` 新增 `linkmic_enabled`、`mix_srs_stream`、`linkmic_layout` 三列；
- 新增 `live.link_mic_applications` 表与部分唯一索引 `idx_live_linkmic_app_pending (room_id, applicant_uid) WHERE status = 'PENDING'`，确保同一房间同一游客并发申请幂等且不重复入队；
- 新增 `live.pk_sessions` 表（`INVITED` / `ACTIVE` / `SETTLED` / `CANCELLED`），记录双方房间、主播、时长、起止时间与双阵营实扣金额分值。

### 2.2 Proto 契约与 BFF 路由

- [api/live/v1/live.proto](../../../api/live/v1/live.proto)：扩展 `LiveRoom`、`StartLinkMicResponse`，新增 `StopLinkMic`、`ApplyLinkMic`、`ListLinkMicApplications`、`DecideLinkMicApplication`、`StartPkBattle`、`AcceptPkBattle`、`EndPkBattle`、`GetActivePkSession`、`AddPkScore`；
- [api/interact/v1/interact.proto](../../../api/interact/v1/interact.proto)：`SendGiftResponse` 新增 `total_cents` 权威实扣金额；
- [api/bff/web/v1/bff.proto](../../../api/bff/web/v1/bff.proto)：`EnterLiveRoomResponse` 新增 `active_pk`，`SendGiftResponse` 透传 `total_cents`，并正式暴露 10 条连麦与 PK HTTP/JSON 路由；
- 同步更新 [web/apps/portal/src/lib/types.ts](../../../web/apps/portal/src/lib/types.ts) 与 [scripts/check-proto-ts-contract.mjs](../../../scripts/check-proto-ts-contract.mjs)，将契约守卫扩展至 46 条消息 / 194 个字段。

### 2.3 连麦审批安全闸门与 PK 状态机

- **审批权限收口**（[app/live-ctrl/internal/data/live_repo.go](../../../app/live-ctrl/internal/data/live_repo.go)、[pg_live_repo.go](../../../app/live-ctrl/internal/data/pg_live_repo.go)、[pg_linkmic_pk.go](../../../app/live-ctrl/internal/data/pg_linkmic_pk.go)）：
  - `TryOccupyMicSlot` 在行锁（`FOR UPDATE`）/ 写锁内强制校验 `status == ROOM_STATUS_LINK_MIC && linkmic_enabled == true`，且仅放行主播本人、已占麦重连或拥有 `APPROVED` 审批记录的嘉宾；未开连麦或未获审批一律返回 `403 FORBIDDEN`；
  - `LeaveLinkMic` 踢出/下麦时同步过期对应嘉宾的 `APPROVED` 记录，防止被踢嘉宾绕过审批再次上麦；
  - `StopLinkMic` / 最后一人离开 / `egress_ended` / `TransitionRoomIdle` 统一回收 `linkmic_enabled=false`、`mix_srs_stream=""` 并过期残留申请；
- **PK 状态机与送礼联动**（[app/live-ctrl/internal/biz/pk.go](../../../app/live-ctrl/internal/biz/pk.go)、[app/bff-web/internal/biz/bff.go](../../../app/bff-web/internal/biz/bff.go)）：
  - `StartPkBattle` 校验双房在线与主播身份并按排序行锁防重叠创建；`AcceptPkBattle` 仅允许客场主播接受并启动倒计时；`EndPkBattle` 支持结算/取消；
  - `GetActivePkSession` 读路径采用无锁读（`RLock` / 非阻塞 `SELECT`），仅在倒计时到期自动结算时升级写更新，防止 10万+ 并发进房引发数据库行锁争用；
  - `bff-web` `SendGift` 仅在 `!resp.Deduplicated && resp.TotalCents > 0` 时调用 `AddPkScore` 累加对应阵营得分并向双方 `room_sys:<room_id>` 广播 `pk_score_update` 事件。

---

## 3. 验收结果

| 检查项 | 命令 | 结果 |
| :--- | :--- | :--- |
| Proto Lint & Breaking | `buf lint && buf breaking --against ".git#ref=HEAD"` | ✅ PASS |
| 静态检查 | `go vet ./...` | ✅ PASS |
| 全仓 Go 竞态单测 & 集成测试 | `go test -race -count=1 ./...`（含新增 `linkmic_approval_pk_test.go`、`app/bff-web/internal/biz/linkmic_pk_test.go` 与 `test/integration`） | ✅ PASS（P99 < 200ms） |
| Proto ↔ TS 契约守卫 | `node scripts/check-proto-ts-contract.mjs` & `node --test scripts/check-proto-ts-contract.test.mjs` | ✅ PASS（46 messages / 194 fields，4/4） |
| 前端与边缘测试 | `web/`（116/116）、`web/apps/portal/`（216/216）、`vod-edge`（6/6） | ✅ PASS |
