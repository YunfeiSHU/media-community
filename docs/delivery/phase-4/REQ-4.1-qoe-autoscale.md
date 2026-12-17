# REQ-4.1：`qoe-ingest` + ClickHouse QoE 采集与 CDN 自动降权闭环

- **所属阶段**：阶段 4（全链路 QoE、GPU 降本与 10万+ 并发压测上线）
- **关联主文档**：[01 架构设计](../../01-architecture.md) / [03 微服务边界规范](../../03-service-boundaries-and-specs.md) / [05 环境配置清单](../../05-provisioning-checklist.md)
- **状态**：已验收（`deepseek-harness` ACP `70af47f3` 开发，Antigravity 审查验收）
- **Git Commit**：`feat(req-4.1): implement qoe-ingest, ClickHouse DDL and Web QoeReporter auto-degrade loop`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
为实现“观测 → 分析 → 自动切流”的容灾闭环，需落地 `qoe-ingest` 高吞吐打点接入服务、ClickHouse 表结构与分钟级聚合视图 DDL，以及“3 分钟窗口内某 CDN 在某大区卡顿率 `> 5%` 或报错率 `> 2%` 时自动回调 `gslb-cdn.UpdateCdnHealth` 下调权重”的闭环分析器。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：新建 `migrations/clickhouse/001_qoe_metrics.sql`：定义 `qoe_player_metrics`（`MergeTree`、按天分区 `PARTITION BY toYYYYMMDD(event_time)`、`TTL event_time + INTERVAL 30 DAY`）及分钟级物化视图 `mv_qoe_cdn_1m`（聚合 TTFF、卡顿率、错误率）。
- [ ] **AC-2**：新建 `app/qoe-ingest/`（Kratos 四层架构 + `wire` 注入，暴露 gRPC 与 HTTP `/qoe/v1/report` 路由）：
  - `ReportQoeBatch` 对输入事件做合法性清洗（剔除缺失 `resource_id`/`cdn_provider`、负 `ttff_ms` 等脏数据，钳位异常字段），批量异步投递 `KafkaBatchProducer`（`qoe.player.metrics`），**严禁**同步写入 PostgreSQL 或阻塞主业务链路；
  - 内置 `QoeHealthEvaluator`（模拟 ClickHouse 3 分钟滑动窗口聚合）：按 `(cdn_provider, region)` 计算卡顿率与报错率，当样本达到最小阈值且 `stall_rate > 0.05` 或 `error_rate > 0.02` 时触发 `GslbHealthUpdater` 降权回调（`degraded=true`），恢复正常后自动解除降级。
- [ ] **AC-3**：在 `web/packages/player-sdk/src/qoe-reporter.ts` 实现前端 QoE 心跳采集器 `QoeReporter`（每 10 秒及异常/切线瞬间收集指标批量上报，支持 `destroy()` 清理定时器与刷出尾批），并导出至 `web/packages/player-sdk/src/index.ts`。
- [ ] **AC-4**：完成 Go 与 Web 单测，验证：打点清洗与批量投递、3 分钟窗口异常自动触发 `gslb-cdn` 降权闭环测试、ClickHouse DDL 结构审计、Web `QoeReporter` 10s 周期与异常瞬间上报测试。

### 1.3 架构边界与红线约束
- **MUST DO**：高吞吐异步写 Kafka；ClickHouse 表按天分区且带 30 天 TTL；异常恢复可自愈。
- **MUST NOT**：`qoe-ingest` 严禁同步连接 PostgreSQL；前端心跳采集严禁在失败时抛出未捕获异常影响播放。

---

## 2. 方案设计（Technical Design）

### 2.1 闭环数据流
```text
Web QoeReporter (10s心跳/异常/切线) --POST /qoe/v1/report--> qoe-ingest
  ├─ 清洗过滤 -> KafkaProducer (qoe.player.metrics) -> ClickHouse (MergeTree + MV)
  └─ QoeHealthEvaluator (3min 滑动窗口)
       ├── stall_rate > 0.05 || error_rate > 0.02 -> gslb.UpdateCdnHealth(degraded=true)
       └── 恢复健康 -> gslb.UpdateCdnHealth(degraded=false)
```

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单（由 `deepseek-harness` 会话 `70af47f3-c624-4e72-b954-fabc32fe0b87` 交付）
- `migrations/clickhouse/001_qoe_metrics.sql`：定义 `qoe_player_metrics`（`MergeTree`、按天分区、`TTL 30 DAY`）、`qoe_cdn_1m`（`AggregatingMergeTree`）、`mv_qoe_cdn_1m` 物化视图与 `v_qoe_cdn_1m_rates` 费率聚合视图。
- `app/qoe-ingest/`：新增 Kratos 四层结构微服务（含 `wire_gen.go`、gRPC 与 HTTP `/qoe/v1/report` 双协议 Server），实现脏事件清洗、批量异步写 Kafka `qoe.player.metrics` 及 `QoeHealthEvaluator`（3 分钟滑动窗口卡顿率 `>5%` / 错误率 `>2%` 自动回调 `gslb-cdn` 降权与自愈恢复）。
- `web/packages/player-sdk/src/qoe-reporter.ts`、`src/index.ts` & `test/qoe-reporter.test.ts`：实现每 10s 心跳上报 + 异常/卡顿/切线立即冲刷、`destroy()` 刷尾批且失败不中断播放。

### 3.2 代码审查结论
- 彻底隔离 PostgreSQL，高吞吐异步写 Kafka；前端与 `qoe.proto` 字段 snake_case 完全对齐；`QoeReporter` 失败静默隔离不干扰播放器主链路。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试与回归测试结果
- `golangci-lint run ./...`：`0 issues.`。
- `go test -race ./...`：全库 20 个 Go 测试包（含 `app/qoe-ingest/internal/{biz,server}`）全部 PASS。
- `cd web && npm run typecheck && npm test`：17 suites / 106 tests 全部 PASS。

### 4.2 验收结论
AC-1 ~ AC-4 全部满足，予以验收通过。
