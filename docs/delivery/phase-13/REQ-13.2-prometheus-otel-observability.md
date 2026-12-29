# REQ-13.2 全服务 Prometheus + OpenTelemetry 可观测性落地（闭环 DT-006）

> **阶段**：Phase 13 · 生产多副本、可观测、部署对齐与压测闭环  
> **状态**：✅ 已验收  
> **关闭技术债**：[DT-006](../../11-design-tradeoffs-and-tech-debt.md)（服务端 Prometheus / OTel 实现缺失，部署侧抓取与告警悬空）

---

## 1. 背景与目标

在早期部署清单中，`deploy/k8s/media-platform/templates/` 与 `deploy/monitoring/alerts.yaml` 已预留 `:9090/metrics` 抓取注解与 5 条核心 SLO 告警规则，但 8 个 Go 微服务及 `vod-edge` 进程均未接入 `prometheus/client_golang` 与 OpenTelemetry，导致生产监控抓取与告警完全悬空（`DT-006`）。

本切片要求：
1. 引入 `github.com/prometheus/client_golang` 与 `go.opentelemetry.io/otel` SDK；
2. 统一在所有 Go 服务与 `vod-edge` 注册 OpenTelemetry TracerProvider（W3C TraceContext）并暴露独立运维端口（`/metrics`、`/healthz`、`/livez`）；
3. 输出与 `deploy/monitoring/alerts.yaml` 完全对齐的指标序列，并在中间件与核心链路（BBR、QoE 上报、Kafka 投递、GPU 转码、LiveKit Egress）中实时埋点；
4. 明确 `docs/01-architecture.md` §5.3 中 Prometheus/Alertmanager 告警与 ClickHouse 自动切流的分工边界。

---

## 2. 核心改造清单

| 模块 | 改造文件 | 关键实现 |
| :--- | :--- | :--- |
| 统一可观测中间件与运维端口 | [observability.go](../../../pkg/middleware/observability.go)、[middleware.go](../../../pkg/middleware/middleware.go) | 新增 `InitObservability`（OTel TracerProvider + W3C TraceContext）、`OpsServer`（`/metrics`、`/healthz`、`/livez`）、`ResolveOpsAddrFromEnv`（生产默认 `:9090`，本地分端口避免同机冲突）；在 `BBRRateLimit()` 中统一采集 RED（`media_requests_total`、`media_request_duration_seconds`）与 BBR（`kratos_bbr_requests_total`、`kratos_bbr_rejected_total`）指标并记录请求 Span |
| 全量 Go 服务接入 | [bff-web/main.go](../../../app/bff-web/cmd/bff-web/main.go)、[media-vod/main.go](../../../app/media-vod/cmd/media-vod/main.go)、[live-ctrl/main.go](../../../app/live-ctrl/cmd/live-ctrl/main.go)、[interact/main.go](../../../app/interact/cmd/interact/main.go)、[drm-license/main.go](../../../app/drm-license/cmd/drm-license/main.go)、[gslb-cdn/main.go](../../../app/gslb-cdn/cmd/gslb-cdn/main.go)、[qoe-ingest/main.go](../../../app/qoe-ingest/cmd/qoe-ingest/main.go)、[transcode-worker/main.go](../../../app/transcode-worker/cmd/transcode-worker/main.go) | 全部 8 个 Kratos 服务在启动时初始化 OTel 并挂载 `OpsServer`（生产 `:9090`，本地 `:19090`～`:19097` 防端口冲突）；`bff-web` 业务 HTTP 端口同时开放 `/livez` 探针与 K8s 对齐 |
| 边缘代理接入 | [vod-edge/main.go](../../../app/vod-edge/main.go) | 新增 `-metrics-addr`（回退 `METRICS_ADDR`）启动 `OpsServer`，并对主代理与 TCP 兜底链路通过 `RecordHTTPRequest` 记录请求计数与耗时 |
| 业务与队列埋点 | [qoe.go](../../../app/qoe-ingest/internal/biz/qoe.go)、[kafka_producer.go](../../../app/interact/internal/data/kafka_producer.go)、[temporal_worker.go](../../../app/transcode-worker/internal/data/temporal_worker.go)、[linkmic.go](../../../app/live-ctrl/internal/biz/linkmic.go) | 分别接入 `qoe_player_*` 四项计数、`kafka_publish_errors_total`、`transcode_gpu_queue_backlog`、`livekit_egress_queue_backlog` 实时埋点 |
| 告警规则与文档同步 | [alerts.yaml](../../../deploy/monitoring/alerts.yaml)、[01-architecture.md](../../01-architecture.md)、[11-design-tradeoffs-and-tech-debt.md](../../11-design-tradeoffs-and-tech-debt.md) | 补齐 `LiveKitEgressQueueBacklogHigh` 对 `livekit_egress_queue_backlog` 的直接匹配；明确 Prometheus（告警审计）与 ClickHouse（自动切流）分工并关闭 `DT-006` |
| 端到端单测 | [observability_test.go](../../../pkg/middleware/observability_test.go) | 实启本地 `OpsServer` 抓取 `/healthz`、`/livez`、`/metrics`，核验 11 项导出指标、OTel `traceparent` 传播以及 `alerts.yaml` 全部 5 条规则的健康不触发 / 越阈必触发逻辑 |

---

## 3. 验证记录

### 3.1 本地已验证项（全部通过）

| 校验项 | 命令 | 结果 |
| :--- | :--- | :--- |
| 依赖整理与静态检查 | `go mod tidy; go vet ./...` | PASS |
| Go 全仓库竞态单测 | `go test -race -count=1 ./...` | PASS（全部微服务、`pkg/middleware`、`pkg/deploy`、`app/vod-edge`、`test/integration` 通过） |
| 边缘代理单测 | `node --test app/vod-edge/vod-fallback.test.cjs` | PASS（6/6） |
| Web SDK 与 Portal 单测 | `npm --prefix web test; npm --prefix web/apps/portal test` | PASS（119/119 + 225/225） |
| Proto ↔ TS 契约校验 | `node scripts/check-proto-ts-contract.mjs` | PASS（53 messages / 238 fields） |

### 3.2 Staging / 集群环境前置验证项（未在本机伪造）

- 本机 Windows 开发环境未安装 `promtool` 二进制及 Prometheus / Alertmanager 集群实例；`alerts.yaml` 的 YAML 结构、指标名一致性及 5 条规则阈值的健康/越阈判定已在 [observability_test.go](../../../pkg/middleware/observability_test.go) 与 [manifest_test.go](../../../pkg/deploy/manifest_test.go) 中完成代码级实测。
- 上线前需在具备 `promtool` 与 Prometheus Operator 的 Staging 集群执行 `promtool check rules deploy/monitoring/alerts.yaml` 并校验 Prometheus ServiceMonitor / Pod 注解实采。
