# REQ-4.4：全链路 10万+ 并发压测套件、混沌演练与终验报告

- **所属阶段**：阶段 4（全链路 QoE、GPU 降本与 10万+ 并发压测上线）
- **关联主文档**：[01 架构设计](../../01-architecture.md) / [06 研发路线图](../../06-local-dev-and-roadmap.md)
- **状态**：已验收（`deepseek-harness` ACP `6e87cf36` 开发，Antigravity 审查终验）
- **Git Commit**：`feat(req-4.4): add loadtest scripts, chaos E2E suite and benchmarks via deepseek-harness`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
根据 `docs/06` 阶段 4 上线前最后一道门禁：必须沉淀标准压测与混沌演练工具集，同时在代码层用可重复运行的 Go Benchmark & 端到端混沌集成测试验证系统在极限并发、单家 CDN 故障、下游宕机等异常场景下的 SLA（API P99 `< 200ms`、礼物零丢失、单点故障无全局中断、CDN 异常 5s 内切流恢复）。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：新建 `scripts/loadtest/` 压测与混沌编排工具集：
  - `srs-livekit-bench.sh`：集成 `ossrs/srs-bench`（万人拉流与回源合并压测）与 `livekit-cli load-test`（连麦房压测）标准压测脚本；
  - `centrifugo-100k-plan.json` & `run-chaos-drill.ps1`：Centrifugo 10万在线广播压测配置及单区 SRS 宕机 / 单家 CDN 故障 / Kafka 堆积混沌演练脚本。
- [ ] **AC-2**：新建 Go 端到端集成/混沌测试与性能基准套件 `test/integration/chaos_e2e_test.go`：
  - **全链路闭环混沌 1（CDN 故障自动切流闭环）**：串联真实 `gslb-cdn` + `qoe-ingest` + `bff-web` 内存集成，注入主 CDN 卡顿率 `>5%` 的 QoE 事件，验证 `qoe-ingest` 自动触发 `gslb-cdn.UpdateCdnHealth` 摘除主 CDN，随后 `bff-web.EnterLiveRoom` 自动返回健康备用 CDN 线路；
  - **全链路闭环混沌 2（下游宕机降级 & P99 < 200ms）**：模拟 `interact` 超时宕机，并发 200 请求 `bff-web.EnterLiveRoom`，验证全部请求降级成功返回且 P99 耗时 `< 200ms`；
  - **高并发礼物压测**：2000 并发请求混合幂等重放与正常扣款，验证余额绝对精确、Kafka 流水零丢失；
  - **Benchmark**：提供 `BenchmarkEnterLiveRoom`、`BenchmarkSendGift`、`BenchmarkTrieModeration`、`BenchmarkGslbDispatch`。
- [ ] **AC-3**：运行真实 `go test -race -v ./test/integration/...` 与 `go test -bench=. -benchmem ./test/integration/...`，把真实测得的 P99 与吞吐基线写入本验收报告。

### 1.3 架构边界与红线约束
- **MUST DO**：所有压测脚本和集成测试不得依赖未启动的外网服务或硬编码真实生产域名/凭据；基准与混沌测试必须通过 `-race` 竞态检测。

---

## 2. 方案设计（Technical Design）

### 2.1 目录结构
```text
scripts/loadtest/
├── centrifugo-100k-plan.json
├── srs-livekit-bench.sh
└── run-chaos-drill.ps1
test/integration/
└── chaos_e2e_test.go
```

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单（由 `deepseek-harness` 会话 `6e87cf36-58f5-45ce-8713-162311ec186a` 交付）
- `scripts/loadtest/srs-livekit-bench.sh`：集成 `ossrs/srs-bench`（推流与万级 HTTP-FLV/HLS 拉流）及 `livekit-cli load-test` 压测脚本。
- `scripts/loadtest/centrifugo-100k-plan.json`：Centrifugo 单房间 10万并发连接 + 高频弹幕/礼物压测计划参数。
- `scripts/loadtest/run-chaos-drill.ps1`：支持 `-DryRun` 的混沌演练编排（单区 SRS Pod 驱逐、CDN 降权/置零切流、Kafka 积压与 BBR 保护验证）。
- `app/{bff-web,gslb-cdn,interact,live-ctrl,qoe-ingest}/export.go`：提供无侵入 loopback 服务端测试装配入口（遵循 Go `internal/` 可见性规范）。
- `test/integration/chaos_e2e_test.go`：跨 5 个真实微服务 gRPC/HTTP 闭环混沌集成测试与基准压测套件。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 混沌集成与基准测试实测数据
- **Dry-Run 混沌演练**（`run-chaos-drill.ps1 -DryRun`）：3 个场景（SRS 单区驱逐、CDN 降权切换、Kafka + BBR 校验）全部通过。
- **全链路混沌测试**（`go test -race -v ./test/integration/...`）：
  - `TestChaos_QoeTriggersGslbFailoverEndToEnd`：PASS（0.11s，`qoe-ingest` 触发 `gslb-cdn` 摘除故障主 CDN `aliyun -> tencent`，`bff-web` 秒级切至备用健康线路）；
  - `TestChaos_DownstreamOutageDegradesWithinSLA`：PASS（0.21s，模拟 `interact` 超时宕机，200/200 并发请求降级放行，实测 `P50=147.71ms`、`P99=161.40ms` < 200ms）；
  - `TestChaos_HighConcurrencyGift2000Requests`：PASS（0.74s，2000 并发请求含 1000 正常扣款 + 1000 幂等重放，耗时 `724.67ms`，最终余额 `0`，Kafka 账务流水 `1000` 条合计 `100000` 分，零超扣、零丢失）。
- **性能基准实测**（`go test -run '^$' '-bench=.' -benchmem ./test/integration`, Intel i7-12700H）：
  - `BenchmarkEnterLiveRoom-6`：`309,417 ns/op`（`~0.31 ms/op`，含完整 HTTP + BFF + Live + GSLB + Interact）
  - `BenchmarkSendGift-6`：`128,209 ns/op`（`~0.13 ms/op`，含完整 HTTP + BFF + 原子扣款 + Kafka + Centrifugo 广播）
  - `BenchmarkTrieModeration-6`：`536.7 ns/op`（`~1.86M ops/s`，`3 allocs/op`）
  - `BenchmarkGslbDispatch-6`：`81,393 ns/op`（`~0.08 ms/op`）

### 4.2 验收结论
AC-1 ~ AC-3 全部满足，4 阶段 17 个小需求全生命周期闭环终验通过。
