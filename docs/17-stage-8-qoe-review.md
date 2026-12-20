# 17. 阶段评审：QoE 闭环与容灾（播放器打点 → Kafka → ClickHouse → 健康评估 → GSLB 降权 → 热度升档）

> **文档定位**：[12 路线图](12-code-reading-roadmap-and-stage-review.md)**阶段 8** 的执行记录与设计评审，条目形式同 [11](11-design-tradeoffs-and-tech-debt.md)。本阶段 `DT-006` 正文在此；跨副本状态问题汇总于 [DT-015](15-stage-6-interact-review.md)。
>
> - **阶段目标**：读通「播放器 10s 心跳 → `qoe-ingest` 批写 Kafka → ClickHouse 物化视图 → 健康评估 → GSLB 自动降权」与「播放热度 → 二阶段 HQ 转码升档」，并核对**文档描述的容灾闭环与代码真实链路是否一致**。
> - **状态**：已执行（2026-12-19）。

---

## 本阶段台账总表

| 编号 | 标题 | 类别 | 建议处置 | 状态 |
| :--- | :--- | :--- | :--- | :--- |
| **DT-006** | 服务端 Prometheus / OTel 实现缺失，部署侧抓取与告警规则悬空；文档描述的「告警触发切流」与代码真实链路不一致 | 实现缺口 + 文档偏差 | Plan | 待评审 |
| 观察 O-11 | 真实切流链路为 `qoe-ingest` 内 `QoeHealthEvaluator` → gRPC `UpdateCdnHealth`，**不经过 Prometheus 告警** | 架构事实澄清 | 记录（已并入 DT-006） | 记录 |
| 观察 O-12 | 热度升档用 PG CAS 抢占（`ClaimHQUpgrade`），避免多调度器重复升档 | 正确模式，与 DT-011 形成对照 | Accept | 记录 |
| 观察 O-13 | ClickHouse 消费为至少一次（`CommitInterval: 0`，先处理后提交），热度查询以 `uniqExactIf(session_id)` 去重 | 设计确认 | Accept | 记录 |
| 关联 | [DT-015](15-stage-6-interact-review.md) QoE 评估器进程内滑窗 | 多副本语义 | Plan | 待评审 |
| 关联 | [DT-017](16-stage-7-drm-gslb-review.md) GSLB 降级无滞回 | 降级策略 | Plan | 待评审 |

---

## DT-006：服务端可观测性实现缺失，告警配置与切流链路脱节

### 1. 现象与证据

#### 1.1 文档与部署配置的承诺

| 来源 | 承诺 |
| :--- | :--- |
| [01 §5.1](01-architecture.md) | 「SRS、LiveKit、Centrifugo、APISIX 与**所有 Kratos 服务统一暴露 Prometheus 指标**」；核心盯防指标含接口 P99、BBR 拒绝率等 |
| [01 §5.3](01-architecture.md) | 「ClickHouse 聚合检测到某 CDN 连续 3 分钟卡顿率 > 5% … **告警触发**自动下调 Nacos 权重」 |
| [02 §1](02-tech-stack.md) | 可观测性选型「Prometheus + Grafana + Loki + OpenTelemetry」 |
| `deploy/k8s/.../biz-services.yaml:27-30`、`gpu-workers-keda.yaml:25 / 172` | Pod 注解 `prometheus.io/scrape: "true"`、`prometheus.io/port: "9090"`、`prometheus.io/path: /metrics` |
| `deploy/monitoring/alerts.yaml` | `PrometheusRule` 引用 `qoe_player_stall_seconds_total` / `qoe_player_play_seconds_total` / `qoe_player_errors_total` / `qoe_player_heartbeats_total`，阈值与 01 §5.3 一致 |

#### 1.2 代码侧的现实

- 全仓库 Go 代码**无** `prometheus` / `otel` / tracing / Kratos logging 或 metrics 中间件引用（`go.mod` 亦无相关依赖）；
- 任何服务都**未监听 9090、未注册 `/metrics`**；
- 代码中**不存在** `qoe_player_*` 指标名的任何导出；QoE 数据的实际路径是 Kafka → ClickHouse（`clickhouse_consumer.go`），与 Prometheus 无交集。

#### 1.3 真实的切流链路

```go
// app/qoe-ingest/cmd/qoe-ingest/factory.go（节选）
updater := data.NewGslbHealthUpdater()                    // gRPC 调 gslb-cdn.UpdateCdnHealth
evaluator := biz.NewQoeHealthEvaluator(updater)           // 3 分钟滑窗 + minSamples（qoe.go:66-72）
uc := biz.NewQoeUsecase(producer, evaluator)
```

```go
// test/integration/chaos_e2e_test.go
func TestChaos_QoeTriggersGslbFailoverEndToEnd(t *testing.T)   // 验证的即是这条 gRPC 链路
```

即：**切流由 `qoe-ingest` 进程内的评估器直接驱动 GSLB**，Prometheus 告警在这条链路上没有任何角色。

### 2. 设计意图分析

可观测性在阶段 4（REQ-4.1）以「部署配置 + 看板 + 告警规则」的形态交付，服务端埋点被留到「上线前」。同时，切流闭环选择了比「告警 → 自动化 → 改配置」更简单可靠的进程内 gRPC 路径——这在工程上是合理的简化，但导致 `01 §5.3` 与 `alerts.yaml` 描述的机制**并不存在**。两者叠加，形成「看板有图、告警有规则、但数据源为空」的悬空状态。

### 3. 风险与影响面

| 风险 | 说明 |
| :--- | :--- |
| **SLO 告警静默** | `PrometheusRule` 永远不会触发（无指标），生产 SLO 违约无人知晓 |
| **接口可观测性缺失** | P99、BBR 拒绝率、下游超时、Kafka 积压均无指标；`docs/03 §4.2` 的过载保护无法被验证与调参 |
| **容灾演练不可观测** | 混沌演练只能靠日志与断言，无法用指标验证「降级在 SLA 内生效」 |
| **文档误导** | 运维按 01/05 搭建 Prometheus 后会发现无数据，排障成本高 |

### 4. 处置选项

- **选项 A（推荐，分两层）**：
  1. **服务指标**：所有 Kratos 服务挂载 Kratos `metrics` 中间件 + `promhttp.Handler()`，监听 9090；至少导出请求量/时延/错误（按 service、method、code）、BBR 拒绝计数、gRPC 下游时延、Kafka 生产失败计数。
  2. **QoE SLO 指标**：在 `qoe-ingest` 内以 counter 记录 `stall_seconds / play_seconds / errors / heartbeats`（按 `cdn_provider, region` 标签），使 `alerts.yaml` 的表达式**原样生效**；或改写告警为 Grafana/ClickHouse 数据源。前者保留既有规则文件，推荐。
  3. **文档对齐**：修订 `01 §5.3`，明确「切流由 `qoe-ingest` 评估器直接驱动；Prometheus 告警用于人工值守与 SLO 记录，不参与自动切流」。
- **选项 B：仅补 QoE 指标。** 先让告警有数据，服务指标后续补。缩小第一步范围。
- **选项 C：Accept。** 本地/演示环境可接受，生产不可。

### 5. 验收标准（选项 A）

- [ ] **AC-1**：每个业务 Pod 的 `:9090/metrics` 可被抓取，含 `http_server_handled_total{service,method,code}` 等基础指标。
- [ ] **AC-2**：注入一批高卡顿 QoE 事件后，`qoe_player_stall_seconds_total` 与 `qoe_player_play_seconds_total` 增长，`CDNStallRateHigh` 规则在 3 分钟后进入 firing（可用 `promtool test rules` 验证）。
- [ ] **AC-3**：`01 §5` 与 `05` 配置清单中的可观测性表述与实现一致。
- [ ] **AC-4**：`pkg/deploy/manifest_test.go` 断言抓取注解与实际监听端口一致；`deploy/monitoring/` 新增对应 Grafana 面板或标注数据源。

### 6. 关联

[01 §5](01-architecture.md) · [02 §1](02-tech-stack.md) · [05 配置清单](05-provisioning-checklist.md) · [REQ-4.1](delivery/phase-4/REQ-4.1-qoe-autoscale.md) · [DT-001](11-design-tradeoffs-and-tech-debt.md)（同类：文档承诺未落地） · [DT-015](15-stage-6-interact-review.md)

---

## 附录 A：本阶段覆盖文件与结论

| 环节 | 文件 | 结论 |
| :--- | :--- | :--- |
| 播放器打点 | `web/packages/player-sdk/src/qoe-reporter.ts` | 10s 心跳 + 异常瞬时上报，字段与 `qoe.v1.QoeEvent` 对齐（snake_case，见 DT-002 边界说明） |
| 采集入口 | `app/qoe-ingest/internal/biz/qoe.go` `ReportQoeBatch` | 清洗后批量写 Kafka；同步评估健康度 |
| 健康评估 | `qoe.go:66-220` | 3 分钟滑窗、`minSamples` 门槛、仅在 healthy ↔ degraded **状态迁移**时通知 GSLB（避免每批事件都调用） |
| 降权执行 | `data/qoe_repo.go` `GslbHealthUpdater` | gRPC 调 `UpdateCdnHealth`，按 `cdn_provider + region` 维度 |
| 批写 Kafka | `data/real_kafka_producer.go` | `acks=all`、`MaxAttempts=3`、`BatchTimeout=10ms` |
| ClickHouse 消费 | `data/clickhouse_consumer.go` | 同步提交（至少一次）；写入 `qoe_player_metrics`；物化视图 `mv_qoe_cdn_1m` 做分钟聚合 |
| 热度升档 | `app/media-vod/internal/biz/heat_escalation.go` | 查 ClickHouse `uniqExactIf(session_id)` → CAS `ClaimHQUpgrade`（PG `UPDATE ... WHERE transcode_stage = 1`）→ 派发 `VodHeatUpgradeWorkflow` |
| 升档调度 | `app/media-vod/internal/server/heat_scheduler.go` | `transport.Server` 实现，随 `kratos.App` 启停（H2 对照） |
| 容灾验证 | `test/integration/chaos_e2e_test.go` | 三个混沌用例覆盖切流、下游降级、礼物并发 |

## 附录 B：本阶段沉淀的模式与自检

**模式**
1. **只在状态迁移时触发副作用**：评估器比对前后状态，避免对 GSLB 的放大调用（`qoe.go:157`）。
2. **CAS 抢占做幂等派发**：`ClaimHQUpgrade` 保证多调度器实例不重复升档——与 DT-011（麦位无 CAS）互为正反例。
3. **查询侧去重**：至少一次投递交给 `uniqExactIf(session_id)` 吸收，而非在消费端去重。

**自检问题**
1. `CDNStallRateHigh` 告警为什么永远不会 firing？需要补哪些指标才能让它生效？
2. 自动切流实际由哪个进程、通过什么协议驱动？与 `01 §5.3` 的描述差在哪里？
3. 两个 `media-vod` 副本同时运行热度调度器时，为什么不会重复触发升档？

## 关联

[11 设计张力台账](11-design-tradeoffs-and-tech-debt.md) · [12 路线图与评审](12-code-reading-roadmap-and-stage-review.md) · [08 §三 选型 C 热度触发源](08-production-evolution-and-benchmarking.md) · [docs/delivery/phase-4](delivery/README.md) · [docs/delivery/phase-5](delivery/README.md)
