# 15. 阶段评审：互动与账务（礼物强一致链路 → 弹幕/点赞削峰 → Centrifugo 广播）

> **文档定位**：[12 路线图](12-code-reading-roadmap-and-stage-review.md)**阶段 6** 的执行记录与设计评审，条目形式同 [11](11-design-tradeoffs-and-tech-debt.md)。本阶段 `DT-013~015` 正文在此；单价信任问题已登记为 [BUG-004](bugs/BUG-004-gift-unit-price-client-controlled.md)。
>
> - **阶段目标**：读通「礼物 Redis Lua 原子扣款 → Kafka 落账 → PG 账本 → Centrifugo 必达广播」与「点赞/弹幕时间窗聚合限流」两条链路，并厘清强一致与可降级的边界。
> - **状态**：已执行（2026-12-19）。

---

## 本阶段台账总表

| 编号 | 标题 | 类别 | 建议处置 | 状态 |
| :--- | :--- | :--- | :--- | :--- |
| **DT-013** | 扣款成功后 Kafka / 广播失败无补偿，且重试被幂等键掩盖 | 分布式事务边界 | Fix | 待评审 |
| **DT-014** | Redis 主账与 PG 镜像账双写的不一致路径 | 双存储一致性 | Plan | 待评审 |
| **DT-015** | 进程内状态在多副本下语义退化（聚合器 / QoE 评估器 / GSLB 健康表 / DRM Token 表） | 水平扩展假设 | Plan | 待评审 |
| 观察 O-6 | 点赞批量广播失败被丢弃（`aggregator.go:218`） | 可降级设计，符合 01 §3.3 | Accept | 记录 |
| 观察 O-7 | Kafka 生产者 `acks=all`、`MaxAttempts=3`、按 `ledger_id` 分区；消费者 `ON CONFLICT DO NOTHING` 去重 | 设计确认 | Accept | 记录 |
| 关联 | [BUG-004](bugs/BUG-004-gift-unit-price-client-controlled.md) 礼物单价由客户端声明 | 缺陷 | Fix | 待评审 |

---

## DT-013：扣款成功后 Kafka / 广播失败无补偿，且重试被幂等键掩盖

### 1. 现象与证据

礼物链路的顺序是「先扣款、再做副作用」，副作用失败时既不回滚也不补偿：

```go
// app/interact/internal/biz/wallet.go:101-118
result, err := uc.wallet.DeductGift(ctx, senderUID, idempotencyKey, totalCents, ledgerID)
...
case DeductStatusSuccess:
    // Continue to the side-effect pipeline below.
```

```go
// wallet.go:136-162
sideCtx, cancel := sideEffectContext(ctx)      // 脱离调用方取消，2s 超时
if err := uc.kafka.ProduceGiftLedger(sideCtx, event); err != nil {
    sideErrs = append(sideErrs, fmt.Errorf("produce gift ledger: %w", err))
}
...
if len(sideErrs) > 0 {
    return nil, commonv1.ErrorErrorReasonOverloaded("gift side effects failed: %v", errors.Join(sideErrs...))
}
```

而幂等键在扣款的同一个 Lua 脚本内已经写入（`data/interact_repo.go:37-50`）：

```lua
local new_balance = redis.call('DECRBY', wallet_key, total_cents)
redis.call('SETEX', idem_key, ttl_sec, ledger_id)
return {1, new_balance, ledger_id}
```

客户端收到 `OVERLOADED` 后按正常逻辑用**同一 `idempotency_key`** 重试，命中幂等分支：

```go
// wallet.go:108-113
case DeductStatusDuplicate:
    return &interactv1.SendGiftResponse{
        LedgerId:     result.LedgerID,
        RemainingBalanceCents: result.BalanceCents,
        Deduplicated:          true,
    }, nil
```

### 2. 设计意图分析

注释表明作者考虑过「调用方断连导致副作用丢失」（`:134-135`），因此用 `WithoutCancel` 把副作用与请求生命周期解耦；对 Kafka 也选择了 `acks=all`（`kafka_producer.go:78`）保证 broker 侧持久。遗漏的是「副作用本身失败」这一分支：没有回滚 Redis 扣款，也没有把 ledger 标记为待补发。

### 3. 风险与影响面

| 风险 | 触发 | 后果 |
| :--- | :--- | :--- |
| **资金已扣、账未落** | Kafka 短暂不可用（`ProduceGiftLedger` 返回错误） | Redis 余额减少；`interact.gift.ledger` 无事件；`billing.gift_ledgers` 无记录；房间未收到礼物广播 |
| **重试掩盖丢单** | 客户端对上一步重试 | 返回 `deduplicated: true` 与一个**从未进入账本的 `ledger_id`**，用户与客服据此认为交易成功；账务对账时该 `ledger_id` 不存在 |
| **审计缺口** | 同上 | 资金变动只存在于 Redis（无持久账本），不满足 [03 §4.4](03-service-boundaries-and-specs.md)「礼物扣款必须记录结构化审计日志」的完整语义 |

注意单次失败概率虽低，但在 10 万并发房间场景下 Kafka 抖动是常态，且每次抖动都会产生一笔不可追溯的资金变动。

### 4. 处置选项

- **选项 A（推荐）：Redis 侧原子 outbox。** 在 `DeductGiftLuaScript` 内追加 `XADD gift_outbox <event>`，使「扣款 + 幂等键 + 待发账本」在 Redis 内原子完成；新增 outbox 消费者（实现 `transport.Server`）把事件转发到 Kafka 并 `XACK`。Kafka 不可用时事件滞留在 Redis Stream 而非丢失；广播失败可按 outbox 重放。`SendGift` 的同步路径只负责扣款与「尽力广播」，Kafka 投递改由 outbox 负责。
- **选项 B：补偿退款。** `ProduceGiftLedger` 失败时调用 `RefundGift` Lua（回加余额并删除幂等键）并返回错误。风险：若 Kafka 实际已写入而客户端超时，退款会造成「有账无钱」的反向不一致。
- **选项 C：标记待补发 + 对账器。** 扣款后在 Redis 记录 `ledger_pending:<id>`，由定时任务补发 Kafka。比 A 多一个中间状态，但改动更小。

### 5. 验收标准（选项 A）

- [ ] **AC-1**：注入 Kafka 不可用，`SendGift` 返回成功或明确的 `PENDING` 语义；Redis outbox 中存在该 ledger；Kafka 恢复后事件被投递且 `XACK`。
- [ ] **AC-2**：同一 `idempotency_key` 重试在 outbox 路径下返回 `deduplicated: true`，且该 `ledger_id` 最终一定出现在 `billing.gift_ledgers`。
- [ ] **AC-3**：outbox 消费者重启后不丢事件、不重复入账（PG `ON CONFLICT` 兜底）。
- [ ] **AC-4**：`TestChaos_HighConcurrencyGift2000Requests` 扩展为「注入 Kafka 抖动后账实一致」，`go test -race ./app/interact/...` 全绿。

### 6. 关联

[BUG-004](bugs/BUG-004-gift-unit-price-client-controlled.md) · [DT-014](#dt-014redis-主账与-pg-镜像账双写的不一致路径) · [REQ-2.3](delivery/phase-2/REQ-2.3-interact-service.md) · [03 §4.4](03-service-boundaries-and-specs.md)

---

## DT-014：Redis 主账与 PG 镜像账双写的不一致路径

### 1. 现象与证据

账本消费者在一个事务里写账本行并同步 PG 钱包，但扣减与入账的严格程度不同：

```go
// app/interact/internal/data/gift_ledger_consumer.go:117-135
if tag.RowsAffected() > 0 && event.TotalCents > 0 {
    if _, err := tx.Exec(ctx, `
        UPDATE billing.wallets
        SET balance_cents = balance_cents - $2, updated_at = NOW()
        WHERE user_uid = $1 AND balance_cents >= $2`,          // 余额不足时静默 0 行
        event.SenderUID, event.TotalCents,
    ); err != nil { ... }
    if _, err := tx.Exec(ctx, `
        INSERT INTO billing.wallets (user_uid, balance_cents)
        VALUES ($1, $2)
        ON CONFLICT (user_uid) DO UPDATE
        SET balance_cents = billing.wallets.balance_cents + EXCLUDED.balance_cents, ...`,   // 入账无条件
        event.ReceiverUID, event.TotalCents,
    ); err != nil { ... }
}
```

发送方扣减带 `balance_cents >= $2` 守卫但**不检查影响行数**，接收方入账无条件执行——PG 钱包可能在接收方凭空增加。

幂等窗口两侧不对称：Redis 幂等键默认 24 小时（`interact_repo.go:61` `DefaultIdempotencyTTL = 24 * time.Hour`），PG 以 `idempotency_key` 唯一约束永久去重（`gift_ledger_consumer.go:104`）。

### 2. 设计意图分析

Redis 是热路径的唯一真相（`docs/03` 要求账务库 `noeviction`），PG 账本承担审计与查询。PG 钱包表是为「按用户查询余额」提供的镜像。守卫 `>= $2` 的意图是防止 PG 余额为负；但在镜像语义下，镜像余额落后于 Redis 时守卫会把一次合法扣款变成静默跳过。

### 3. 风险与影响面

| 路径 | 后果 |
| :--- | :--- |
| PG 钱包未按 Redis 初始化（新用户、`INTERACT_SEED_BALANCES` 与 PG 不同步） | 发送方扣减 0 行，接收方入账成功 → PG 侧货币总量增加 |
| 同一 `idempotency_key` 在 24 小时后重放 | Redis 幂等键过期 → 再次扣款；PG `ON CONFLICT` 去重 → 不再落账 → Redis 多扣一笔且账本无记录 |
| Redis 持久化丢失 / 故障切换 | Redis 余额回退，PG 账本完整；无工具可按账本重建 Redis 钱包 |

### 4. 处置选项

- **选项 A（推荐）：明确 PG 账本为对账基准，补两件事。**
  1. **严格模式**：扣减影响行数为 0 时事务回滚并把事件写入死信（而非静默提交），由对账任务处理；
  2. **对账任务**：周期性比对 `SUM(billing.wallets)` 与 Redis 钱包总和、以及按账本重放得到的期望余额，差异写审计并告警。
- **选项 B：延长或持久化幂等键。** 把幂等记录改为「Redis + PG 双查」（扣款前查 PG 是否已有该 `idempotency_key`），代价是热路径多一次 PG 查询。
- **选项 C：去掉 PG 钱包镜像，只保留账本。** 余额查询改走 Redis；PG 用账本聚合。减少一个双写面，但失去 SQL 侧的余额可查性。

### 5. 验收标准（选项 A）

- [ ] **AC-1**：构造「PG 镜像余额低于 Redis」的场景，消费后事件进入死信而非静默提交，对账任务输出差异报告。
- [ ] **AC-2**：对账任务在 Redis 与 PG 一致时输出零差异；注入一笔偏差后能定位到具体 `ledger_id`。
- [ ] **AC-3**：24 小时后重放同一幂等键的用例被单测覆盖，并明确记录预期行为（拒绝或补账）。

### 6. 关联

[DT-013](#dt-013扣款成功后-kafka--广播失败无补偿且重试被幂等键掩盖) · [REQ-2.3](delivery/phase-2/REQ-2.3-interact-service.md) · [03 §4.3 Redis 隔离](03-service-boundaries-and-specs.md)

---

## DT-015：进程内状态在多副本下语义退化

> 本条为**跨阶段汇总条目**：四个实例分别在阶段 6、7、8 的精读中发现，因根因相同合并于此。

### 1. 现象与证据

四处状态保存在进程内存中，且**没有跨副本共享的实现**：

| 实例 | 位置 | 状态 | 多副本下的行为 |
| :--- | :--- | :--- | :--- |
| 点赞聚合器 | `app/interact/internal/biz/aggregator.go:140-195` | `rooms map[string]*roomLikeState` + `time.AfterFunc` | 每个 Pod 独立开窗：N 个 Pod → 每房间每窗口最多 N 条 `like_batch`，削峰效果随扩容线性稀释 |
| QoE 健康评估器 | `app/qoe-ingest/internal/biz/qoe.go:66-72` | 3 分钟滑窗样本 + `minSamples` 门槛 | 每个 Pod 只看到 1/N 样本，低流量区域可能**永远达不到 `minSamples`**，自动降权失效 |
| GSLB 健康表 | `app/gslb-cdn/internal/data/gslb_store.go:197-210` | `MemoryGslbStore`（唯一实现，`NewGslbStore` 固定返回） | Pod A 判定某 CDN 降级，Pod B 仍正常签名下发；用户重连可能回到故障线路 |
| DRM 一次性 Token 表 | `app/drm-license/internal/data/kms_repo.go:25`（`wire.go:16-18` 固定绑定） | 内存 token → 过期时间 | Token 在 Pod A 签发、在 Pod B 消费 → `invalid_or_replayed_play_token`，许可证获取失败 |

`docs/01` 的目标规模是 10 万并发，所有服务必然多副本；上述状态在该前提下语义不成立。

### 2. 设计意图分析

四处都源于「先单进程跑通」的阶段 1~4 策略，接口（`HealthStateStore`、`PlayTokenStore`、`LikeAggregator`）已为替换实现预留，但真实实现未落地。内存实现本身的并发安全做得很好（锁、`-race` 测试），**单进程语义是正确的**，问题只在横向扩展。

### 3. 风险与影响面

- 正确性：DRM Token 跨 Pod 失败（用户可感知）；GSLB 切流不一致（容灾闭环失效）。
- 效果：点赞削峰与 QoE 降权随副本数退化，但不会产生错误数据。
- 隐蔽性：本地与单副本环境完全正常，只在生产扩容后出现，难以复现。

### 4. 处置选项

- **选项 A（推荐，分两步）**：
  1. **短期——网关一致性哈希**：APISIX 对 `SendLike` 按 `room_id`、对 `ReportQoeBatch` 按 `cdn_provider + region`（或 `resource_id`）做 consistent-hash，使同一聚合键落到同一 Pod；DRM 的 `IssuePlayToken` 与 `AcquireLicense` 按 `play_token` 或会话粘滞。零代码改动，但 Pod 缩容时窗口内状态丢失。
  2. **长期——状态外置**：GSLB 健康表与 DRM Token 表改 Redis（接口已就绪，只缺实现）；点赞聚合改 `INCRBY` + 周期 `GETDEL`；QoE 评估改 ClickHouse 物化视图或 Redis 滑窗。
- **选项 B：仅做状态外置。** 一次到位，工作量较大。
- **选项 C：Accept 并声明「单副本假设」。** 与 10 万并发目标冲突，不建议。

### 5. 验收标准

- [ ] **AC-1**：以 3 副本运行 `interact`，同一房间 300ms 内的 300 次点赞产生的 `like_batch` 消息数 ≤ 3（选项 A1）或恒为 1（选项 A2）。
- [ ] **AC-2**：`HealthStateStore` / `PlayTokenStore` 存在 Redis 实现，并在非本地装配下被选用；跨 Pod 的 token 签发与消费集成测试通过。
- [ ] **AC-3**：`pkg/deploy/manifest_test.go` 断言网关一致性哈希路由存在（选项 A1）。
- [ ] **AC-4**：[12 H2 横切对照](12-code-reading-roadmap-and-stage-review.md)中记录四处状态的外置进度。

### 6. 关联

[DT-016](16-stage-7-drm-gslb-review.md)（DRM 模拟实现） · [DT-017](16-stage-7-drm-gslb-review.md)（GSLB 降级策略） · [DT-006](17-stage-8-qoe-review.md)（可观测性） · [01 §3.3 削峰设计](01-architecture.md)

---

## 附录 A：本阶段覆盖文件与结论

| 环节 | 文件 | 结论 |
| :--- | :--- | :--- |
| 扣款脚本 | `app/interact/internal/data/interact_repo.go:30-51` | `EXISTS` 幂等 → 余额校验 → `DECRBY` → `SETEX`，单脚本原子；内存实现语义一致（`:69-83`） |
| 礼物用例 | `app/interact/internal/biz/wallet.go:78-169` | 参数校验含溢出检查（`:95`）；副作用脱离调用方取消（`:291-295`） |
| Kafka 生产 | `data/kafka_producer.go:74-86` | `acks=all`、`MaxAttempts=3`、`LeastBytes`、按 topic 复用 writer |
| 落账消费 | `data/gift_ledger_consumer.go:84-141` | 单事务：账本 `ON CONFLICT DO NOTHING` + PG 钱包同步；`CommitInterval=0`（同步提交，至少一次） |
| 点赞聚合 | `biz/aggregator.go:165-244` | 窗口 200~500ms 热更新（`SetWindow` 加锁）；广播失败丢弃（可降级） |
| 弹幕限流 | `biz/interact.go` `SendDanmaku` | 房间配额限流，超出采样丢弃 |
| 装配 | `cmd/interact/factory.go` | Redis / Kafka / PG 任一配置即切换真实实现；`GiftLedgerConsumer` 仅在 PG + Kafka 同时存在时启动 |

## 附录 B：本阶段沉淀的模式与自检

**模式**
1. **强一致靠单点原子性**：把「校验 + 变更 + 幂等」收进一段 Lua，而不是多步命令。
2. **可降级靠丢弃**：点赞/弹幕允许丢，礼物/付费弹幕不允许丢——边界由「是否涉及资金」决定。
3. **副作用解耦请求生命周期**：`context.WithoutCancel` + 独立超时（但需配合 DT-013 的 outbox 才完整）。

**自检问题**
1. Kafka 不可用期间发送的礼物，用户余额、PG 账本、房间广播三者分别处于什么状态？
2. 为什么 `MemoryWalletEngine` 与 Redis 实现要保持完全一致的原子语义？哪一段测试在保证这一点？
3. 点赞聚合器从 1 副本扩到 4 副本，房间收到的 `like_batch` 数量会怎样变化？

## 关联

[11 设计张力台账](11-design-tradeoffs-and-tech-debt.md) · [12 路线图与评审](12-code-reading-roadmap-and-stage-review.md) · [03 §4.3](03-service-boundaries-and-specs.md) · [docs/delivery/phase-2](delivery/README.md)
