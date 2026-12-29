# REQ-10.2：服务端礼物价目表权威化与计价安全收口（修复 BUG-004）

- **所属阶段**：阶段 10（基线止血、安全与资损清零）
- **关联主文档**：[24 全栈工程加固与多人连麦/PK 闭环分阶段优化规划](../../24-platform-hardening-and-linkmic-optimization-plan.md) / [BUG-004](../../bugs/BUG-004-gift-unit-price-client-controlled.md)
- **状态**：✅ 已验收
- **Git Commit**：`fix(req-10.2): enforce server-authoritative gift catalog pricing and close BUG-004`

---

## 1. 需求与设计摘要

### 1.1 问题根因
`SendGift` 直接采信客户端提交的 `unit_price_cents`，攻击者可传 `unit_price_cents=1` 低价刷取高价值礼物（`BUG-004`，P1 资损）。

### 1.2 核心改造
1. **服务端权威价目表**：新增 [`app/interact/internal/biz/gift_catalog.go`](../../../app/interact/internal/biz/gift_catalog.go)（`GiftCatalogSnapshot` + `DefaultGiftCatalog()`），涵盖 `heart`/`mic`/`coins`/`crown`/`rocket`/`diamond`/`car` 七档目录，接入 `HotConfigStore`（配置键 `interact.gift.catalog`）支持运行期热改价、版本单调校验与非法更新原子回滚。
2. **计价安全收口**：[`app/interact/internal/biz/wallet.go`](../../../app/interact/internal/biz/wallet.go) 中 `SendGift` 强制按服务端目录计价；未知或下架 `gift_id` 直接返回 `INVALID_ARGUMENT`；若请求携带非零 `unit_price_cents` 且与目录价不一致，返回 `INVALID_ARGUMENT` 拒绝扣款；省略 `unit_price_cents` 时直接按目录权威价扣款并记录 `catalog_version`。
3. **账本审计与契约兼容**：
   - 新增迁移 [`000011_billing_gift_catalog_audit.{up,down}.sql`](../../../migrations/postgres/000011_billing_gift_catalog_audit.up.sql)，为 `billing.gift_ledgers` 增补 `unit_price_cents` 与 `catalog_version`，同步更新 [`gift_ledger_consumer.go`](../../../app/interact/internal/data/gift_ledger_consumer.go)；
   - [`api/bff/web/v1/bff.proto`](../../../api/bff/web/v1/bff.proto) 与 [`api/interact/v1/interact.proto`](../../../api/interact/v1/interact.proto) 保留字段号并将 `unit_price_cents` 标为 `[deprecated = true]`（通过 `buf breaking`）；
   - 前端 [`api.ts`](../../../web/apps/portal/src/lib/api.ts) 与 [`LiveRoomPage.tsx`](../../../web/apps/portal/src/pages/LiveRoomPage.tsx) 不再向服务端提交 `unitPriceCents`。

---

## 2. 测试与验收结果

- [x] **AC-1**：客户端篡改 `unit_price_cents=1` 购买 `rocket` 返回 `INVALID_ARGUMENT`，余额、Kafka、广播零变动（`TestSendGift_ServerAuthoritativeCatalogRejectsTampering`）。
- [x] **AC-2**：省略 `unit_price_cents` 发送 `rocket × 2` 按目录价准确扣减 `37600` 分，账本写入 `unit_price_cents=18800, catalog_version=1`。
- [x] **AC-3**：`HotConfigStore.UpdateJSON("interact.gift.catalog", ...)` 热改价立即生效、下架 SKU 被拒、版本回退自动回滚，既有幂等键重放不受影响。
- [x] **AC-4**：`buf lint`、`buf breaking --against .git#ref=HEAD`、`go vet ./...`、`go test -race ./app/interact/... ./app/bff-web/... ./pkg/db/... ./test/integration/...`（含 `TestChaos_HighConcurrencyGift2000Requests`）与 Portal `typecheck` + `216/216` 全绿。
