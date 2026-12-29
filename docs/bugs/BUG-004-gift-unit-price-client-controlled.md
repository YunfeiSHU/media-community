# BUG-004：礼物单价 `unit_price_cents` 由客户端声明，服务端无价目表校验

- **状态**：✅ 已修复（`REQ-10.2`，见 [REQ-10.2](../delivery/phase-10/REQ-10.2-server-gift-catalog.md)）
- **严重级别**：P1（账务完整性：任意用户可以任意低价完成送礼与余额扣减）
- **模块**：`bff-web`（`SendGift`）、`interact`（`SendGift` 计价）、`api/bff/web/v1/bff.proto`、`api/interact/v1/interact.proto`
- **发现日期**：2026-12-19
- **关联需求**：REQ-2.3 互动服务（礼物 Redis Lua 扣款）、REQ-2.4 弹幕礼物 UI
- **关联设计条目**：[DT-013](../15-stage-6-interact-review.md)（扣款后副作用失败无补偿）、[DT-014](../15-stage-6-interact-review.md)（双钱包账本一致性）

---

## 1. 现象

送礼请求的**单价**由前端提交，服务端直接以 `quantity × unit_price_cents` 计算扣款金额，没有任何服务端价目表或礼物目录校验：

```http
POST /api/v1/interact/rooms/{room_id}/gifts
Content-Type: application/json

{"receiver_uid": "anchor", "gift_id": "rocket", "quantity": 1, "unit_price_cents": 1, "idempotency_key": "..."}
```

一个「火箭」礼物以 1 分钱完成扣款并广播，账本与余额均按 1 分钱记录。

## 2. 预期行为

- 服务端持有礼物目录（`gift_id → unit_price_cents`，可热更新），请求只携带 `gift_id` 与 `quantity`；
- 若契约暂保留 `unit_price_cents`，服务端必须与目录比对，不一致即拒绝；
- 账本金额永远由服务端计算，客户端只能声明意图。

## 3. 复现路径

1. 以任意有余额的用户登录（内存模式默认种子余额见 `INTERACT_SEED_BALANCES`）；
2. 记录当前余额（`GET` 播放页余额展示或 `SendGift` 返回的 `remaining_balance_cents`）；
3. 发送 `unit_price_cents: 1, quantity: 1, gift_id: "rocket"`，观察 `remaining_balance_cents` 仅减少 1；
4. 查询 `billing.gift_ledgers`（或内存账本），`total_cents = 1`。

## 4. 代码线索与根因

### 4.1 对外契约暴露单价字段

```protobuf
// api/bff/web/v1/bff.proto:199-206
message SendGiftRequest {
    string room_id = 1;
    string receiver_uid = 2;
    string gift_id = 3;
    int32 quantity = 4;
    int64 unit_price_cents = 5;   // ← 前端提交
    string idempotency_key = 6;
}
```

### 4.2 BFF 原样透传

```go
// app/bff-web/internal/biz/bff.go:624-634
resp, err := uc.clients.Interact.SendGift(ctx, &interactv1.SendGiftRequest{
    RoomId:         req.GetRoomId(),
    SenderUid:      uid,                         // 身份：服务端注入（正确）
    ReceiverUid:    req.GetReceiverUid(),
    GiftId:         req.GetGiftId(),
    Quantity:       req.GetQuantity(),
    UnitPriceCents: req.GetUnitPriceCents(),      // 价格：客户端说了算
    IdempotencyKey: req.GetIdempotencyKey(),
})
```

注意对比：同一函数里 `sender_uid` 由 JWT 派生（`callerUID`），而**与金额直接相关的单价却信任客户端**——信任边界划分在「身份」上正确、在「计价」上缺失。

### 4.3 interact 直接用客户端单价扣款

```go
// app/interact/internal/biz/wallet.go:90-101
unitPrice := req.GetUnitPriceCents()
if quantity <= 0 || unitPrice <= 0 {
    return nil, commonv1.ErrorErrorReasonInvalidArgument("quantity and unit_price_cents must be positive")
}
...
totalCents := quantity * unitPrice
ledgerID := "ledger_" + randHex(10)
result, err := uc.wallet.DeductGift(ctx, senderUID, idempotencyKey, totalCents, ledgerID)
```

全仓库检索 `GiftCatalog` / `giftPrices` / 价目表常量：**无服务端价目表**；唯一的价格数据在前端 `web/apps/portal/src/components/giftIcons.ts` 与测试夹具中，属展示层。

### 4.4 Lua 脚本只保证原子性，不保证金额正确

`interact_repo.go:30-51` 的 `DeductGiftLuaScript` 原子完成「查余额 → 扣减 → 写幂等键」，但它接收的 `ARGV[1] = total_cents` 已是客户端控制的数值，原子性无法弥补计价来源不可信。

## 5. 排查建议

- 抽样 `billing.gift_ledgers` 中同一 `gift_id` 的 `total_cents / quantity` 分布，确认是否出现异常低价记录；
- 核对前端 `VodPlayerPage` / `LiveRoomPage` 送礼调用处传入的 `unitPriceCents` 来源（预期来自本地 `giftIcons.ts`），确认改造前端时的影响面；
- 检查 `idempotency_key` 生成是否服务端可去重（与 DT-013 一并评估）。

## 6. 修复方向

1. **服务端价目表（首选）**：
   - 在 `interact` 新增 `GiftCatalog`（可用 `pkg/config/hot_config.go` 承载，键如 `interact.gift.catalog`，支持热更新与运营改价）；
   - `SendGift` 以 `catalog.Price(gift_id)` 计算 `totalCents`；`gift_id` 不存在 → `INVALID_ARGUMENT`；
   - 请求中若仍携带 `unit_price_cents` 且与目录不一致 → 拒绝（避免旧客户端静默多扣/少扣）。
2. **契约收敛**：对外 `bff.proto` 移除 `unit_price_cents`（字段号保留不复用，按 `buf breaking` 规范）；前端只传 `gift_id` 与 `quantity`。
3. **审计**：账本事件增加 `catalog_version` 或 `unit_price_cents`（服务端值），便于对账与运营复盘。

## 7. 验收标准

- [x] **AC-1**：客户端传入与目录不一致的 `unit_price_cents` 时请求被拒绝，余额不变。
- [x] **AC-2**：不传 `unit_price_cents` 的请求按目录价扣款，账本金额 = 目录价 × 数量。
- [x] **AC-3**：目录热更新后新价格立即生效（无需重启），且已有幂等键的重放请求返回原账本结果不受影响。
- [x] **AC-4**：`TestChaos_HighConcurrencyGift2000Requests` 仍通过；新增「改价前后账本金额正确」单测。
- [x] **AC-5**：`buf breaking` 通过；前端 `api.ts` / `LiveRoomPage.tsx` 同步更新，`npm test` 全绿。
