# REQ-2.3：`interact` 互动服务（礼物 Lua 扣款 + 弹幕聚合 + Centrifugo gRPC）

- **所属阶段**：阶段 2（超低延迟连麦 + 高并发弹幕与礼物系统）
- **关联主文档**：[01 架构设计](../../01-architecture.md) / [03 微服务边界规范](../../03-service-boundaries-and-specs.md) / [05 环境配置清单](../../05-provisioning-checklist.md)
- **状态**：已验收（`deepseek-harness` ACP `1c845639` 开发，Antigravity 审查验收）
- **Git Commit**：`feat(req-2.3): implement interact service with atomic gift deduction, danmaku throttling and Centrifugo`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
10万+ 同时在线的直播间极易因高频点赞、进房提示与刷屏弹幕引发写放大与客户端卡死，而礼物打赏则要求资金账务 **100% 强一致、防重复扣款**。需实现 `interact` 微服务与 Centrifugo gRPC 广播客户端，将消息严格分层为**强一致链路（礼物/系统信令）**与**高吞吐可降级聚合链路（弹幕/点赞）**。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：在 `pkg/media/centrifugo/` 实现 Centrifugo Client：HS256 WSS 连接/订阅 Token 签发（绑定 `room_chat:<id>`、`room_gift:<id>`、`room_sys:<id>` 三个隔离 Namespace）、以及内部广播推送接口（支持 gRPC/HTTP-API 客户端及内存测试桩）。
- [ ] **AC-2**：`app/interact` 遵循 Kratos 四层架构（含 `wire` 注入），实现 `IssueWsToken`、`SendGift`、`SendDanmaku`、`SendLike`、`BroadcastSystemEvent`。
- [ ] **AC-3**：**礼物强一致链路**：提供标准化 Redis Lua 原子扣款与幂等去重脚本（`DeductGiftLuaScript` 常量 + 可嵌入执行的内存/Redis 原子引擎 `WalletEngine`），扣款成功后投递 Kafka 账务流水事件并立即广播至 `room_gift:<room_id>`（必达，不丢弃）；重复 `idempotency_key` 返回 `deduplicated=true` 不重复扣款；余额不足返回 `ERROR_REASON_INSUFFICIENT_BALANCE` (402)。
- [ ] **AC-4**：**弹幕/点赞时间窗聚合与热更新限流**：
  - 点赞在内存中按时间窗口（默认 `300ms`，支持通过 `pkg/config.HotConfigStore` 热更新为 200~500ms）合并计数后批量广播至 `room_chat:<room_id>`；
  - 普通弹幕按单房每秒配额（默认 `30` 条/秒，支持 Nacos/HotConfigStore 热更新及紧急降级开关）限流，超限直接采样丢弃并返回 `throttled=true`；
  - 集成优雅停机（实现 Kratos `transport.Server` flush 窗口内残留点赞）。
- [ ] **AC-5**：编写全面单测与并发竞争测试（100 并发送礼零超扣/零重复入账、弹幕限流与热更新、点赞聚合窗口 Flush），并通过全库 `golangci-lint` 与 `go test -race ./...`。

### 1.3 架构边界与红线约束
- **MUST DO**：严禁未聚合直接广播高频点赞；礼物必须幂等且余额校验原子化；禁止明文日志打印 WSS Secret 或密钥。
- **MUST NOT**：`interact` 严禁在进程内直接维护前端 WebSocket 长连接（统一交给 Centrifugo）。

---

## 2. 方案设计（Technical Design）

### 2.1 分层目录
```text
pkg/media/centrifugo/
├── client.go       # Centrifugo Token 签发 + Publisher 接口与 HTTP/gRPC 实现
└── client_test.go
app/interact/
├── cmd/interact/{main,wire,wire_gen}.go
├── internal/
│   ├── server/grpc.go
│   ├── service/interact.go
│   ├── biz/{interact,wallet,aggregator}.go
│   ├── biz/interact_test.go
│   └── data/interact_repo.go   # 含 Redis Lua 脚本定义与原子执行器 + Kafka 生产者接口
```

### 2.2 Redis Lua 原子扣款契约
- `KEYS[1]` = `wallet:<uid>`，`KEYS[2]` = `gift_idem:<idempotency_key>`
- `ARGV[1]` = `total_cents`，`ARGV[2]` = `ledger_id`，`ARGV[3]` = `ttl_sec`
- 逻辑：若 `EXISTS KEYS[2]` 返回 `{0, balance, existing_ledger_id}`；若 `balance < total_cents` 返回 `{-1, balance, ""}`；否则 `DECRBY` + `SETEX KEYS[2]` 返回 `{1, new_balance, ledger_id}`。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单（由 `deepseek-harness` 会话 `1c845639-5281-4cf9-be32-0f9f2561d526` 交付）
- `pkg/media/centrifugo/client.go` & `client_test.go`：Centrifugo v5 HS256 WSS 连接 Token 签发/校验（绑定 `room_chat:<id>`/`room_gift:<id>`/`room_sys:<id>`）及 `Publisher` 接口与 `HTTPAPIPublisher` / `MemoryPublisher`。
- `app/interact/internal/biz/{interact,wallet,aggregator}.go`：实现礼物强一致链路（原子扣款 + Kafka 流水 + `room_gift` 广播）、点赞 300ms 内存时间窗聚合（实现 Kratos `transport.Server` 优雅停机 Flush）、弹幕房间限流与 `HotConfigStore` 热更新。
- `app/interact/internal/data/interact_repo.go`：内置标准 `DeductGiftLuaScript` 常量及原子语义一致的 `MemoryWalletEngine`、`MemoryKafkaProducer`。
- `app/interact/internal/{server/grpc,service/interact}.go` & `cmd/interact/{main,wire,wire_gen}.go`：Kratos 服务装配与 Wire 注入。

### 3.2 代码审查结论
- 扣款使用 `sideEffectContext` 避免客户端超时断连丢单；`math.MaxInt64` 防溢出校验完整；100 并发竞争下零超扣、零重复入账。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `pkg/media/centrifugo`：4 个测试套件全部 PASS。
- `app/interact/internal/biz`：7 个测试（含 `TestSendGift_Concurrent100ZeroOverdraft`、`TestSendGift_IdempotentReplayConcurrent100`、`TestLikeAggregator_300msWindowBatchBroadcast`、`TestLikeAggregator_GracefulStopFlushesResidualLikes`、`TestDanmakuThrottleAndHotPolicy`）全部 PASS。

### 4.2 回归测试结果
- `golangci-lint run ./...`：`0 issues.`。
- `go test -race ./...`：全库 12 个 Go 测试包全部 PASS。

### 4.3 验收结论
AC-1 ~ AC-5 全部满足，予以验收通过。
