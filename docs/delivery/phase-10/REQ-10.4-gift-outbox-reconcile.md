# REQ-10.4：礼物账务 Redis Outbox 补偿与双钱包对账（闭环 DT-013 + DT-014）

- **所属阶段**：阶段 10（基线止血、安全与资损清零）
- **关联主文档**：[24 全栈工程加固与多人连麦/PK 闭环分阶段优化规划](../../24-platform-hardening-and-linkmic-optimization-plan.md) / [15 阶段 6 评审（DT-013/014）](../../15-stage-6-interact-review.md)
- **状态**：✅ 已验收
- **Git Commit**：`feat(req-10.4): add atomic gift Redis outbox relay, strict PG dead-letter isolation and wallet reconciler`

---

## 1. 变更摘要

1. **Redis Stream 原子 Outbox 与优雅转发器（关闭 DT-013）**：
   - [`app/interact/internal/data/interact_repo.go`](../../../app/interact/internal/data/interact_repo.go)：新增 `DeductGiftOutboxLuaScript`，在同一段原子 Lua 中完成幂等校验、`DECRBY`、`SETEX` 与 `XADD interact:gift:outbox`；`MemoryWalletEngine` 同步实现原子 Outbox 语义。
   - [`app/interact/internal/data/redis_outbox.go`](../../../app/interact/internal/data/redis_outbox.go)：实现 `RedisWalletEngine.DeductGiftWithOutbox` 与基于 `XGROUP`/`XREADGROUP`/`XAUTOCLAIM`/`XACK` 的 `RedisGiftOutboxStore`。
   - [`app/interact/internal/biz/outbox.go`](../../../app/interact/internal/biz/outbox.go) & [`wallet.go`](../../../app/interact/internal/biz/wallet.go)：`GiftOutboxRelay` 实现 Kratos `transport.Server` 并接入 `interact/cmd/interact/{factory,main}.go`；`SendGift` 扣款与写 Outbox 原子完成后走快速同步直发 + 立即 `Ack`，若 Kafka 抖动则由 Outbox Relay 持续重试直至持久化投递，杜绝“已扣款但重试被幂等键掩盖丢账”。
2. **PG 消费严格模式、死信表与双钱包对账器（关闭 DT-014）**：
   - 新增迁移 [`000013_billing_dead_letters.{up,down}.sql`](../../../migrations/postgres/000013_billing_dead_letters.up.sql)。
   - [`app/interact/internal/data/gift_ledger_consumer.go`](../../../app/interact/internal/data/gift_ledger_consumer.go)：发送方 `UPDATE billing.wallets ... WHERE balance_cents >= $2` 影响 0 行时强制回滚整个事务（绝不给接收方凭空入账），并将事件写入 `billing.ledger_dead_letters` 后记录错误审计并推进位点。
   - [`app/interact/internal/biz/reconciler.go`](../../../app/interact/internal/biz/reconciler.go)：新增 `ReconcileWallets`，按初始种子 + 账本重放比对 Redis 与 PG 钱包，精确定位偏差 UID、差额与关联 `ledger_id`。

---

## 2. 测试与验收结果

- [x] **DT-013 AC**：`TestGiftOutbox_KafkaOutageRecoversWithZeroLossAndIdempotentReplay`（Kafka 宕机发 50 笔 + 幂等重试 → 恢复后 Relay 100% 投递、零丢账零重复）与 `TestGiftOutbox_HighConcurrencyWithKafkaJitterConservesMoney`（400 并发 + 50% Kafka 抖动下账实严格守恒）在 `-race` 下全绿。
- [x] **DT-014 AC**：`TestApplyGiftLedgerWithDeadLetter_StrictRollbackOnInsufficientMirror`、`TestWalletReconciler_ZeroDiffAndDriftDetection`、`TestIdempotencyKeyExpiryAfter24hBehaviorDocumented` 全绿。
- [x] **阶段 10 出口门禁**：全仓 `go vet ./...`、`go test -race -count=1 ./...`、Web SDK（116/116）、Portal（216/216）、`vod-edge` JS（6/6）全绿。
