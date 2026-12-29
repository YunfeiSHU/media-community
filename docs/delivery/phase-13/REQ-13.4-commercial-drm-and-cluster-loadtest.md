# REQ-13.4 商用 DRM KMS 适配与压测 / 混沌终验（收口 DT-016）

> **阶段**：Phase 13 · 生产多副本、可观测、部署对齐与压测闭环  
> **状态**：✅ 已验收（代码与本机终验闭环；外部商用凭据与真实多节点集群实测列为 Staging 签收项）  
> **收口技术债**：[DT-016](../../11-design-tradeoffs-and-tech-debt.md)（DRM 生产 KMS 适配器与非本地 Fail-Fast 闸门闭环）

---

## 1. 商用 Multi-DRM KMS 生产适配（`DRM_KMS_MODE=real`）

在早先版本中，即使设置了 `DRM_KMS_MODE=real`，`drm-license` 的 `factory.go` 仍回落到 `LocalKMSClient`，既缺少 API Key / Tenant / mTLS 认证，又在 `GetContentKey` 中使用本地确定性 SHA-256 推导密钥。本切片完成生产级 KMS 客户端替换与装配闭环：

| 改造文件 | 核心实现 |
| :--- | :--- |
| [kms_proxy.go](../../../app/drm-license/internal/data/kms_proxy.go) | 新增 `CommercialKMSClient`：`LoadCommercialKMSConfigFromEnv` / `ValidateCommercialKMSConfig` / `NewCommercialKMSClient`；支持 Widevine（`DRM_WIDEVINE_LICENSE_URL`）与 FairPlay（`DRM_FAIRPLAY_LICENSE_URL`）分路由或统一 `DRM_KMS_PROXY_URL`；强制 TLS 1.2+ 并支持 mTLS 客户端证书（`DRM_KMS_MTLS_CERT_FILE` / `DRM_KMS_MTLS_KEY_FILE`）与自定义根 CA（`DRM_KMS_CA_FILE`）；兼容原生二进制 License 与 JSON 信封（`license_base64` / `ckc` / `license`）；`GetContentKey` 远程请求 `/keys/{video_id}` 且绝不本地生成确定性密钥，任何报错均不回显密钥或 API Key |
| [factory.go](../../../app/drm-license/cmd/drm-license/factory.go) | 新增 `resolveDrmKMSMode()` 与 `buildKMSClientFromEnv()`：非本地环境默认 `DRM_KMS_MODE=real`，显式拒绝 `local`、半配 mTLS 证书、非法 URL 或缺失 `REDIS_ADDR`；`real` 模式装配 `CommercialKMSClient` + `RedisPlayTokenStore` |
| [kms_proxy_test.go](../../../app/drm-license/internal/data/kms_proxy_test.go)、[factory_test.go](../../../app/drm-license/cmd/drm-license/factory_test.go) | 内存自签 CA + 服务端证书 + 客户端证书起真实 `httptest` TLS 1.2+ `RequireAndVerifyClientCert` mTLS 服务端，端到端实测：Widevine 二进制 License、FairPlay JSON CKC、远程 ContentKey 校验、缺失客户端证书握手拒绝、错误路径零密钥/API Key 泄漏、以及 `factory.go` 全套生产 Fail-Fast 闸门 |

---

## 2. 本机真实回环混沌与并发基准压测实测数据

> **测试环境**：Windows 11 · `12th Gen Intel(R) Core(TM) i7-12700H` (`GOMAXPROCS=6`) · Go `1.26.0` · 本机回环 5 服务真实 Kratos gRPC/HTTP 联调栈（无外部 K8s 集群）

### 2.1 混沌与端到端回归（`go test -v -count=1 ./test/integration/...`）

| 场景 | 实测结果 | 关键指标 |
| :--- | :--- | :--- |
| `TestChaos_QoeTriggersGslbFailoverEndToEnd` | PASS（`0.06s`） | 单窗抖动由 `M=3` 滞回吸收；连续 3 窗触发 `aliyun → tencent` 自动切流 |
| `TestChaos_DownstreamOutageDegradesWithinSLA` | PASS（`0.07s`） | `interact` 宕机/超时下 `200/200` 进房降级成功，`P50=42.89ms`、`P99=48.08ms`、`Max=48.62ms`（`< 200ms` SLA） |
| `TestChaos_HighConcurrencyGift2000Requests` | PASS（`0.22s`） | 2000 并发请求（1000 有效 + 1000 重放）耗时 `210.56ms`，余额精确归零、Kafka 账务流水 1000 条总额 100000 分零资损 |
| `TestLiveWebhookAuth_EndToEndRegression` | PASS（`0.56s`） | SRS/LiveKit Webhook 签名鉴权回归通过 |
| `TestVodCompleteUploadOwnershipAndPlaybackGateIntegration` | PASS（`0.04s`） | VOD 归属校验与播放状态门禁集成回归通过 |
| `scripts/loadtest/run-chaos-drill.ps1 -DryRun` | PASS | 校验单 AZ SRS 驱逐、单 CDN 权重归零切流、Kafka 积压 + BBR 保护三项集群演练编排 |

### 2.2 Go 并发基准压测（`go test -run=NONE -bench=Benchmark -benchmem -benchtime=2s ./test/integration/...`）

| 基准项 | 样本数 | 平均耗时 | 吞吐估算 | 内存分配 |
| :--- | ---: | ---: | ---: | ---: |
| `BenchmarkEnterLiveRoom-6`（全链路 5 服务聚合进房） | `6,196` | `407.7 µs/op` | `~2,453 QPS` | `87,824 B/op` · `1,238 allocs/op` |
| `BenchmarkSendGift-6`（BFF→Interact 原子扣款+账务+广播） | `8,366` | `282.8 µs/op` | `~3,536 QPS` | `41,577 B/op` · `582 allocs/op` |
| `BenchmarkTrieModeration-6`（敏感词 Trie 并发审核） | `3,285,435` | `789.8 ns/op` | `~1.27M checks/s` | `537 B/op` · `3 allocs/op` |
| `BenchmarkGslbDispatch-6`（GSLB 多云选路与防盗链签发） | `29,416` | `84.0 µs/op` | `~11,906 QPS` | `16,032 B/op` · `233 allocs/op` |

---

## 3. 全仓库终验回归矩阵

| 校验项 | 命令 | 结果 |
| :--- | :--- | :--- |
| Go 静态检查 | `go vet ./...` | PASS |
| Go 全仓库竞态单测 | `go test -race -count=1 ./...` | PASS |
| 边缘代理单测 | `node --test app/vod-edge/vod-fallback.test.cjs` | PASS（6/6） |
| Web SDK 类型检查与单测 | `npm --prefix web run typecheck; npm --prefix web test` | PASS（119/119） |
| Portal 类型检查、单测与生产构建 | `npm --prefix web/apps/portal run typecheck; npm --prefix web/apps/portal test; vite build` | PASS（225/225 + 产物构建成功） |
| Proto ↔ TS 契约一致性 | `node scripts/check-proto-ts-contract.mjs` | PASS（53 messages / 238 fields） |

---

## 4. 外部 Staging / 生产上线前签收项（诚实边界说明）

以下项目依赖本机无法提供的外部商业凭据或真实多节点集群基础设施，**未在本机伪造数据**，需在 Staging 上线签收流程中由运维与 QA 按既有清单逐项放行：

1. **商用 Multi-DRM 厂商真机签收**：在 Staging 注入真实 Widevine / FairPlay KMS 代理地址、mTLS 证书、API Key 与 Apple FPS 证书，使用 Android Chrome（Widevine L1/L3）与 iOS Safari（FairPlay）实测加密片源起播、黑屏防录屏与一次 PlayToken 重放拒绝（验证 `ClearKey` 在生产自动关闭）。
2. **多节点 K8s 集群压测与混沌演练**：在真实多可用区 K8s 集群执行 `helm lint deploy/k8s/media-platform`、`promtool check rules deploy/monitoring/alerts.yaml`、`scripts/loadtest/srs-livekit-bench.sh`、`scripts/loadtest/centrifugo-100k-plan.json`（10 万级长连接压测）及非 DryRun 的 `scripts/loadtest/run-chaos-drill.ps1`（真实 SRS Pod 驱逐、CDN 摘除、Kafka 积压与 KEDA GPU 扩缩容）。
