# REQ-13.1：多副本状态外置 Redis、GSLB 滞回状态机与可信地域注入（闭环 DT-003 / DT-015 / DT-017）

- **所属阶段**：阶段 13（多副本状态外置、K8s 部署语义对齐、可观测性与生产验收）
- **规划锚点**：[docs/24 §五 REQ-13.1](../../24-platform-hardening-and-linkmic-optimization-plan.md)
- **闭环技术债**：`DT-003`、`DT-015`、`DT-017`
- **当前状态**：✅ 已验收

---

## 一、改动清单

### 1. 四处进程内状态外置（闭环 `DT-015`）
- **`drm-license`**：新增 `app/drm-license/internal/data/redis_token_store.go`（`RedisPlayTokenStore`），通过 `SET key video_id PX ttl` 与 Lua 原子脚本（`GET == videoID` 且 `DEL`）实现跨 Pod 一次性 PlayToken 消费与防重放；`app/drm-license/cmd/drm-license/factory.go` 在非本地模式强制校验 `REDIS_ADDR`（fail-fast），配置后自动切换 Redis 存储。
- **`gslb-cdn`**：新增 `app/gslb-cdn/internal/data/redis_health_store.go`（`RedisGslbHealthStore`），通过 Redis Hash（`gslb:health:states`）+ 单调版本号（`gslb:health:version`）+ Pub/Sub 频道（`gslb:health:invalidate`）实现多副本健康态即时同步；`app/gslb-cdn/cmd/gslb-cdn/factory.go` 非本地模式强制要求 `REDIS_ADDR`。
- **`interact`**：扩展 `app/interact/internal/biz/aggregator.go`（`LikeWindowStore`）并新增 `app/interact/internal/data/redis_like_store.go`（`RedisLikeWindowStore`，`HINCRBY` + Lua 原子 `HGET`/`HDEL` 排空），多副本合并点赞零双计；在 `app/interact/cmd/interact/factory.go` 接通 Redis 客户端。
- **`qoe-ingest`**：新增 `app/qoe-ingest/internal/data/shadow_evaluator.go`（`ClickHouseShadowEvaluator` + `RedisLeaderLease` 单选主锁 `SET NX PX`），周期查询 `003_qoe_shadow.sql` 的 `v_qoe_shadow_3m` 视图，默认影子观测，支持经 `QOE_AUTO_DEGRADE_ENABLED` 灰度开启自动切流并在 `app/qoe-ingest/internal/data/qoe_repo.go` 附加内部鉴权元数据头。

### 2. GSLB 滞回状态机与防误杀保护（闭环 `DT-017`）
- `app/gslb-cdn/internal/biz/gslb.go`：
  - 拒绝空 `region`（返回 `INVALID_ARGUMENT`），全局降级必须显式传入 `region="global"` / `scope=global` 或元数据 `x-gslb-scope: global`；
  - 滞回状态机：连续 `M=3` 个异常窗口才摘线，连续 `K=3` 个健康窗口或冷却 TTL（默认 `5m`）到期后自动恢复；
  - **最后一条可用线路兜底保护**：动态降级绝不将所有已启用 CDN 全部摘空（硬禁用 `Disabled=true` 仍返回 `503`），避免级联雪崩；
  - `UpdateCdnHealth` 支持基于 `GSLB_INTERNAL_AUTH_TOKEN` 的内部调用鉴权（校验 `x-internal-token` 与 `x-caller-role ∈ {qoe-ingest, ops-override}`）。

### 3. 可信边缘地域注入与 QoE 上报票据签名（闭环 `DT-003`）
- `deploy/apisix/routes.yaml`：在 `bff-web-api` 与 `qoe-ingest` 路由增加 `proxy-rewrite`，强制覆写 `X-Geo-Region` / `X-Geo-Isp`（阻断客户端伪造）。
- `pkg/middleware/geo.go`：新增 `TrustedGeoMiddleware()`（注入可信网关地域到上下文）及 `SignQoeReportToken` / `VerifyQoeReportToken`（HMAC-SHA256 绑定 `(session_id, resource_id, cdn_provider, region)`）。
- `app/bff-web/internal/server/http.go` & `app/bff-web/internal/biz/bff.go`：挂载 `TrustedGeoMiddleware`，`GetVodPlayback` 与 `EnterLiveRoom` 优先采信网关注入的 `X-Geo-Region`/`X-Geo-Isp`。

---

## 二、验证结果

- **3 副本多 Pod 集成单测**：
  - `TestRedisPlayTokenStore_MultiReplicaCrossPodConsumeAndReplayBlock`（Pod A 签发 → Pod C 错 video_id 拒且不烧毁 → Pod B 一次性消费 → Pod A/C 重放全部被拒）；
  - `TestRedisGslbHealthStore_ThreeReplicaCrossPodPropagation`（Pod A 连续 3 次异常摘线 → Pod B/C 经 Pub/Sub 立即摘除故障线路）；
  - `TestLikeAggregator_MultiReplicaSharedStoreDoesNotDoubleCount`（Pod A/B 合并点赞准确等于 12，零双计）；
  - `TestClickHouseShadowEvaluator_SingleLeaderAndShadowToCanaryToggle`（单选主锁防重复评估、影子模式 0 切流、灰度开关打开后正确推送）。
- **GSLB 滞回与安全单测**：`TestUpdateCdnHealth_AutoRemovalThresholdsAndRecovery`（覆盖空 region 拒绝、`M=3` 滞回、`K=3` 恢复、冷却 TTL 自动恢复、最后一条线路保护、显式 `global` 作用域与内部鉴权）+ `TestChaos_QoeTriggersGslbFailoverEndToEnd`（端到端滞回切流）。
- **可信地域与签名单测**：`TestQoeReportToken_SignVerifyAndExpiry`、`TestGetVodPlayback_TrustedGatewayGeoOverridesClientQuery`。
- **全库回归**：`go vet ./...`、`go test -race -count=1 ./...`、Web/Portal 单测与契约检查全部绿灯通过。
