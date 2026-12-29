# 24. 全栈工程加固与多人连麦/PK 闭环分阶段优化规划（阶段 10～13）

> **文档定位**：基于 2026-12-29 对全仓库（9 个 Go 服务、Web SDK / Portal、`local-infra`、`deploy/k8s`、CI 与实测测试基线）的全面工程评审结论，在**明确保留并做实“多人连麦 / PK（LiveKit SFU + Egress）”核心能力**的前提下，系统收口安全资损、连麦断层、前后端契约漂移、多副本状态退化、可观测性缺位及 K8s 部署失配问题。  
> **基线状态**：Git HEAD `602c8ec` + 当前工作树（含 `docs/22~23` 直播控台/QoE 改造、`app/vod-edge` HTTP/3 网关、PG `000009~000010` 及 ClickHouse `002~003` 迁移）。  
> **执行原则**：延续 [19 阶段 8 加固规划](19-vod-pipeline-hardening-and-optimization-plan.md) 的**“小切片单轮收工、一需求一验收一提交”**治理规范；上一阶段未通过门禁，不进入下一阶段。

---

## 一、评审发现与目标边界总览

### 1.1 当前基线实测结果（2026-12-29）

| 检查项 | 实测结果 | 关键问题 |
| :--- | :--- | :--- |
| `go vet ./...`（Go 1.26.0） | ✅ PASS | 无静态报错 |
| `go test -count=1 ./...` | ❌ FAIL | [`TestLiveWebhookAuth_EndToEndRegression`](../test/integration/live_webhook_auth_test.go#L235) 回归失败（`signed unpublish status=ROOM_STATUS_LIVE, want IDLE`），原因：`docs/23` 改造要求 `client_id` 匹配，旧集成测试未同步且未跑全量回归 |
| `web/` SDK (`typecheck` + `test`) | ✅ PASS | 116 / 116 通过，但 `UnifiedMediaPlayer` / `LiveRtcSessionController` / `CdnFailoverController` / `QoeReporter` 在 Portal 中未被复用 |
| `web/apps/portal/` (`typecheck` + `test`) | ✅ PASS | 216 / 216 通过；存在巨型单文件（`PlayerStage.tsx` 2,391 行、`LiveRoomPage.tsx` 2,232 行、`linkMicRtc.ts` 2,070 行） |
| `app/vod-edge/` (Go + SW JS) | ✅ PASS | Go 测试与 `vod-fallback.test.cjs` 6 / 6 全部通过 |

### 1.2 核心架构决策：保留 LiveKit SFU 并打通“连麦/PK + Egress 混流”闭环

- **大盘看播与点播绝不走 WebRTC**：普通观众（10万+）继续走 HTTP-FLV（主力）+ LL-HLS（兜底）+ 商用 CDN；点播继续走 CMAF + HTTP/3 (`vod-edge`) + CDN。
- **麦上 2～9 人保留 LiveKit SFU**：Web 端 `< 500ms` 多人音视频互动与 PK 必须依赖 SFU，但**必须补齐 Egress 混流旁路无冲突推回 SRS、主播审批与 `StartLinkMic` 控制面、音视频/PK 完整 UI 与 CDN↔RTC 平滑切麦、以及公网 7880 WSS + TURN/TLS 入口**，终结当前“独立纯音频测试室”的半成品状态。

### 1.3 四阶段路线图总览

```mermaid
flowchart LR
    P10["阶段 10 · P0 止血与资损清零\nREQ-10.1 ~ 10.4\n回归修复 / 礼物价目表 / 鉴权闸门 / Outbox"]
    P11["阶段 11 · 多人连麦与 PK 闭环\nREQ-11.1 ~ 11.3\n审批与控制面 / Egress 无冲突混流 / 音视频 PK 与切麦"]
    P12["阶段 12 · 契约、前端与 CI 收敛\nREQ-12.1 ~ 12.4\nCI 门禁 / BFF Proto 真源 / SDK 收编 / DVR 与审核补全"]
    P13["阶段 13 · 生产多副本与部署验收\nREQ-13.1 ~ 13.4\nRedis 状态外置 / Prom+OTel / K8s 对齐 / 真集群压测"]

    P10 --> P11 --> P12 --> P13
```

| 阶段 | 目标定位 | 切片数 | 覆盖缺陷 / 技术债 | 出口门禁（Exit Gate） |
| :--- | :--- | :---: | :--- | :--- |
| **阶段 10** | **基线止血、安全与资损清零** | 4 (`REQ-10.1~10.4`) | 集成测试红灯、`BUG-004`、`DT-013`、`DT-014`、`DT-016`（部分） | 全库 `go test -race ./...` 100% 绿灯；当前工作树干净提交；零 P0/P1 安全与资损漏洞 |
| **阶段 11** | **多人连麦 / PK 端到端闭环** | 3 (`REQ-11.1~11.3`) | `REQ-2.1/2.2` 真实闭环、观察 `O-3`、`docs/22` 混流冲突 | 本地 Docker 实机跑通：主播开连麦/PK → 审批嘉宾上麦 → 音视频互通 + Egress 混流推 SRS → 普通观众在 FLV/HLS 实时看到/听到连麦画面与 PK 能量条 |
| **阶段 12** | **契约真源、前端收敛与 CI 治理** | 4 (`REQ-12.1~12.4`) | `DT-001`、`DT-002`、`DT-007`、`BUG-001`、SDK 双轨分裂、DVR/直播抽审 | CI 全绿且 `buf breaking` 硬拦截生效；BFF 零未入契约业务路由；Portal 复用统一内核；DVR 真文件入库可回放 |
| **阶段 13** | **多副本、K8s 对齐、可观测与生产验收** | 4 (`REQ-13.1~13.4`) | `DT-003`、`DT-006`、`DT-015`、`DT-016`、`DT-017`、`REQ-4.1/4.2/4.4` | K8s 集群无 CrashLoop 启动；跨 Pod DRM/GSLB/点赞语义正确；Prometheus 告警实测触发；真实多节点压测与混沌演练通过 |

---

## 二、阶段 10：基线止血、安全与资损清零（P0 阻断项）

> **阶段目标**：先让当前工作树回归全绿并干净入库，彻底消除生产环境下的未授权放行、客户端改价刷礼、扣款丢账与 ClearKey 误开启风险。

### REQ-10.1：当前工作树回归修复、本地配置对齐与基线收口

- **关联问题**：`TestLiveWebhookAuth_EndToEndRegression` 失败；`local-infra/configs/srs.conf` 与 `live-ctrl` 默认 fail-closed 鉴权不匹配；当前大量未提交修改散落工作树。
- **核心改动范围**：
  1. [`test/integration/live_webhook_auth_test.go`](../test/integration/live_webhook_auth_test.go)：在 `publish` / `unpublish` 测试载荷中显式携带一致的 `client_id`，并**新增反向断言**（`client_id` 缺失或为旧实例 ID 时，`unpublish` 保持 `ROOM_STATUS_LIVE` 不误关新推流），让新控制语义与老回归测试双达标。
  2. [`local-infra/configs/srs.conf`](../local-infra/configs/srs.conf)：与 `local-infra/docker-compose.yml` 统一本地开发 Webhook 密钥约定（在 `on_publish` / `on_unpublish` / `on_dvr` URL 明确标注 `?hook_secret=...` 样例，并在启动文档同步说明 `SRS_HOOK_SECRET` 与 `LIVE_WEBHOOK_INSECURE=true` 的切换边界）。
  3. 对当前未提交工作树按功能主题拆分干净提交（如 `feat(vod-edge)`、`feat(live,qoe,bff,portal): studio snapshot, publish version stop & interval qoe`），确保后续阶段基于干净 `main` 推进。
- **验收标准（AC）**：
  - [ ] `go vet ./...` 与 `go test -race -count=1 ./...`（不加 `-run` 过滤）全量通过，0 失败。
  - [ ] `web/`（116 项）、`web/apps/portal/`（216 项）、`app/vod-edge/`（Go + JS 6 项）及 Playwright Studio 专项（2/2）全绿。
  - [ ] `git status` 干净，工作树变更已结构化提交。

---

### REQ-10.2：服务端礼物价目表权威化与计价安全收口（修复 BUG-004）

- **关联问题**：[BUG-004](bugs/BUG-004-gift-unit-price-client-controlled.md)（P1 资损：客户端可传 `unit_price_cents=1` 购买高价礼物）。
- **技术方案**：
  1. **服务端目录唯一真源**：在 `app/interact/internal/biz/` 新增 `GiftCatalog`，默认内置与前端 [`catalog.ts`](../web/apps/portal/src/lib/catalog.ts#L498-L506) 一致的基准目录（`heart: 100`、`mic: 1000`、`coins: 2500`、`crown: 5200`、`rocket: 18800`、`diamond: 52000`、`car: 131400`），并接入 `pkg/config.HotConfigStore`（配置键 `interact.gift.catalog`）支持运行期热改价与上下架，携带单调递增 `catalog_version`。
  2. **兼容过渡与严格校验**：
     - `interact.v1.SendGiftRequest` 与 `bff.web.v1.SendGiftRequest` 暂时保留 `unit_price_cents` 字段号（满足 `buf breaking` 向后兼容），标注 `[deprecated = true]`；
     - `InteractUsecase.SendGift` 始终按 `catalog.Lookup(gift_id)` 计算权威单价；`gift_id` 不存在或已下架直接返回 `INVALID_ARGUMENT`；若请求中携带了非零 `unit_price_cents` 且不等于服务端目录价，返回 `INVALID_ARGUMENT("gift price mismatch")` 拒绝交易（防止改价瞬间静默扣错钱）。
  3. **账本与前端同步**：`GiftLedgerEvent` 与 `billing.gift_ledgers`（新增迁移 `000011_billing_gift_catalog_audit.up.sql` 增补 `unit_price_cents`、`catalog_version` 列）记录服务端权威计价；BFF 新增只读 `GET /api/v1/interact/gifts/catalog`（或随进房响应下发），前端 `api.ts` 不再强制依赖硬编码单价计费。
- **验收标准（AC）**：
  - [ ] 篡改 `unit_price_cents=1` 发送 `rocket` 被服务端拒绝（400），钱包余额不变、无广播、无账本。
  - [ ] 不传 `unit_price_cents` 发送 `rocket × 2` 按服务端目录价准确扣减 `37600` 分。
  - [ ] `HotConfigStore` 热更新价格后新请求立即可用新价，既有 `idempotency_key` 重放仍返回原账本结果。
  - [ ] `TestChaos_HighConcurrencyGift2000Requests` 与全量前后端测试通过；关闭 `BUG-004`。

---

### REQ-10.3：生产认证、DRM 与启动配置 Fail-Fast 闸门

- **关联问题**：`bff-web/cmd/bff-web/main.go` 硬编码 `optionalAuth=true` 与默认 `"local_dev_jwt_secret"`；`drm-license` 默认开启 ClearKey 且无 KMS 模式闸门、靠 `video_id` 子串判 VIP；`live-ctrl` 非本地未强校验 `LIVEKIT_API_SECRET`；`media-vod` 本地 FFmpeg 边界残留。
- **技术方案**：
  1. **`bff-web` 认证 Fail-Fast**（[`app/bff-web/cmd/bff-web/main.go`](../app/bff-web/cmd/bff-web/main.go)）：
     - 识别 `APP_ENV=production|prod|staging` 或 `BFF_REQUIRE_AUTH=true`：非本地模式下强制要求非空且非弱默认值的 `JWT_SECRET`（长度 `>= 32`），并将 `optionalAuth` 设为 `false`，拒绝匿名 `"guest"` 写操作（同时关闭 `X-LinkMic-Guest-ID` 匿名头兜底）；
     - 仅在 `APP_ENV=local`（或未设置且显式开启 `BFF_ALLOW_OPTIONAL_AUTH=true`）允许开发免登模式，并在启动日志打印显式警告。
  2. **`drm-license` 生产闸门与 VIP 数据化**（[`app/drm-license/internal/biz/drm.go`](../app/drm-license/internal/biz/drm.go)、[`kms_repo.go`](../app/drm-license/internal/data/kms_repo.go)）：
     - 新增 `DRM_KMS_MODE=local|real`：非本地环境默认 `real`，未配置 `DRM_KMS_PROXY_URL`（及凭据）直接启动失败；`DRM_CLEARKEY_ENABLED` 在非本地环境**强制默认 `false`**，仅本地开发或显式 `DRM_INSECURE_CLEARKEY_LOCAL=true` 才允许开启；
     - `vod.videos`（迁移 `000012_vod_vip_flag.up.sql`）与 `vod.v1.VideoAsset` 新增 `bool vip_required`，`drm-license` 或 `bff-web` 改按资产元数据判定 VIP，移除 `strings.Contains(videoID, "vip")` 字符串匹配。
  3. **`live-ctrl` 与 `media-vod` 边界清理**：
     - `live-ctrl` 非本地模式开启连麦时启动强校验 `LIVEKIT_API_KEY` + `LIVEKIT_API_SECRET`（长度 `>= 32`）；
     - `media-vod` 中 [`minio_pipeline.go`](../app/media-vod/internal/data/minio_pipeline.go) 的 `docker exec ffmpeg` 路径标记为废弃并在非本地模式硬禁止（防止无意间绕过 Temporal + `transcode-worker`）。
- **验收标准（AC）**：
  - [ ] `APP_ENV=production` 下：`bff-web` 缺 `JWT_SECRET` 或使用默认值启动失败，无 JWT 调用写接口返回 `401`；`drm-license` 未配 KMS 启动失败且 ClearKey 端点返回 `403`；`live-ctrl` 缺 `LIVEKIT_API_SECRET` 启动失败。
  - [ ] `requiresVIP` 不再依赖 `video_id` 子串，由 `vip_required` 字段驱动并通过单测。

---

### REQ-10.4：礼物账务 Redis Outbox 补偿与双钱包对账（闭环 DT-013 + DT-014）

- **关联问题**：[DT-013](15-stage-6-interact-review.md)（扣款成功但 Kafka/广播失败后重试被幂等键掩盖）；[DT-014](15-stage-6-interact-review.md)（PG 镜像钱包扣 0 行时收款方仍无条件入账）。
- **技术方案**：
  1. **Redis Stream 原子 Outbox**（`app/interact/internal/data/interact_repo.go`）：
     - 扩展 `DeductGiftLuaScript`：在 `DECRBY` + `SETEX idem_key` 同一段 Lua 内原子执行 `XADD interact:gift:outbox * ledger_id ... payload ...`，使“扣款 + 幂等 + 待发事件”具备单点原子性；
     - 新增 `GiftOutboxRelay`（实现 Kratos `transport.Server` 并注册进 `kratos.App`）：通过 Consumer Group (`XREADGROUP` + `XAUTOCLAIM` 兜底挂起消息) 异步投递 Kafka `interact.gift.ledger` 并补发 Centrifugo `room_gift` 广播，全部确认后 `XACK`；
     - `SendGift` 同步路径在扣款后做“尽力即时广播”，若 Kafka/广播瞬时抖动不再返回伪失败导致客户端困惑，而是由 Outbox 保证最终必达。
  2. **PG 消费严格模式与对账器**（`app/interact/internal/data/gift_ledger_consumer.go`）：
     - 发送方 `UPDATE billing.wallets ... WHERE balance_cents >= $2` 若 `RowsAffected() == 0`，**立即回滚事务**并将原始事件写入 `billing.ledger_dead_letters` 表（新增迁移 `000013_billing_dead_letters.up.sql`）并触发告警日志，绝不允许“发送方未扣、接收方凭空入账”；
     - 新增独立对账命令/任务 `WalletReconciler`：按周期或手工触发，对比 `Redis 钱包余额`、`PG wallets` 与 `SUM(billing.gift_ledgers)` 期望值，输出差异报告。
- **验收标准（AC）**：
  - [ ] 故障注入 Kafka 不可用期间发 50 笔礼物，随后恢复 Kafka：Outbox 自动补发，50 笔全部落入 `billing.gift_ledgers` 且零重复；同一 `idempotency_key` 重试返回 `deduplicated=true` 且账本必存在。
  - [ ] 构造 PG 镜像余额落后于 Redis 的异常事件：消费事务回滚并写入死信表，接收方余额不增加。
  - [ ] `go test -race ./app/interact/...` 与混沌测试扩展用例全绿；关闭 `DT-013`、`DT-014`。

---

## 三、阶段 11：多人连麦 / PK 端到端闭环（保留并做实 LiveKit SFU + Egress）

> **阶段目标**：彻底打通“主播开启连麦/PK → 嘉宾申请与主播审批 → LiveKit SFU 音视频低延迟互通 → LiveKit Egress 无冲突混流推回 SRS → 10万+ 普通观众无感知看播连麦画面与 PK 进度条”的完整业务闭环。

### 关键架构决策：如何根除 Egress 与主播 OBS 同名推流冲突？

当前 [`app/live-ctrl/internal/biz/linkmic.go`](../app/live-ctrl/internal/biz/linkmic.go#L63) 将 Egress `OutputURL` 写死为 `uc.buildPushURL(room)`，一旦主播正在用 OBS 推 `rtmp://srs/live/<roomId>`，Egress 再次推向同一路径会被 SRS 直接拒绝。对比两种工业界方案：

| 方案 | 链路拓扑 | 优缺点 | 结论 |
| :--- | :--- | :--- | :--- |
| **方案 A：独立混流流名 + 播放路由切换** | 主播正常开播推 `<roomId>`；开连麦时主播进 LiveKit 发布音视频，Egress 合流推独立路径 `<roomId>_mix`（携带独立 `egress_token`），房间播放列表与观众切流信号指向 `<roomId>_mix`；结束连麦切回 `<roomId>` | 零推流抢占风险，OBS 无需强断即可平滑过渡，支持“主播纯语音连麦（仍保留 OBS 主画面）”与“全员音视频合流”两种模式；代价是普通观众切连麦瞬间需重拉一次流（可借 Centrifugo `room_sys` 信令触发 `< 1s` 静默切线） | **推荐主方案（可控且零冲突）** |
| **方案 B：主播全全程 LiveKit 推流 / 开连麦停 OBS** | 开连麦前强制踢掉 OBS，主播切入 LiveKit 推流，由 Egress 独占 `<roomId>` 推回 SRS | 普通观众 URL 不变，但 OBS 强制重连体验割裂且存在 3～5s 黑屏窗口 | 仅作为纯 Web 主播模式（无 OBS）时的自然特例 |

本阶段采用 **方案 A 为主，兼容方案 B（纯 Web 主播连麦开播）**。

---

### REQ-11.1：连麦审批流、PK 状态机与 `StartLinkMic` 控制面闭环

- **关联问题**：`StartLinkMic` 未暴露给 BFF/前端；`TryOccupyMicSlot` 无审批前置（观察 `O-3`）；PK 仅有前端工具函数 `computePkProgress`，无后端状态与持久模型。
- **核心改动范围**：
  1. **数据库迁移**（`migrations/postgres/000014_live_linkmic_pk.up.sql`）：
     - `live.rooms` 新增 `linkmic_enabled BOOLEAN NOT NULL DEFAULT FALSE`、`mix_srs_stream VARCHAR(128) NOT NULL DEFAULT ''`、`linkmic_layout VARCHAR(32) NOT NULL DEFAULT 'grid'`；
     - 新增 `live.link_mic_applications` 表（`application_id`, `room_id`, `applicant_uid`, `status: PENDING/APPROVED/REJECTED/CANCELLED/EXPIRED`, `created_at`, `decided_at`），对 `(room_id, applicant_uid) WHERE status = 'PENDING'` 建唯一部分索引；
     - 新增 `live.pk_sessions` 表（`pk_id`, `home_room_id`, `away_room_id`, `home_anchor_uid`, `away_anchor_uid`, `status: INVITED/ACTIVE/SETTLED/CANCELLED`, `duration_sec`, `started_at`, `ends_at`, `home_score_cents`, `away_score_cents`）。
  2. **契约与领域逻辑**（`api/live/v1/live.proto`、`api/bff/web/v1/bff.proto`、`app/live-ctrl`、`app/bff-web`）：
     - BFF 正式暴露：`StartLinkMic`、`StopLinkMic`、`ApplyLinkMic`、`ListLinkMicApplications`、`ApproveLinkMic`、`RejectLinkMic`、`JoinLinkMic`、`LeaveLinkMic`、`StartPkBattle`、`AcceptPkBattle`、`EndPkBattle`；
     - **权限收口**：`JoinLinkMic` 必须在行锁事务内校验 `room.status == ROOM_STATUS_LINK_MIC && (uid == anchor_uid || exists APPROVED application)`，未获审批或主播未开启连麦一律返回 `FORBIDDEN`；
     - **PK 计分联动**：`interact` 送礼成功落账/广播时，若房间处于活跃 PK 会话，同步累加对应阵营得分并通过 Centrifugo `room_sys` 推送 `pk_score_update` 事件。
- **验收标准（AC）**：
  - [ ] 未开启连麦或未经审批的游客调用 `JoinLinkMic` 返回 `403 FORBIDDEN`。
  - [ ] 完整流转单测 & PG 集成测试覆盖：`StartLinkMic` → 并发 20 人 `ApplyLinkMic` → 主播审批 → 麦位满后拒绝 → 踢人/闭麦 → 最后一人离开或 `StopLinkMic` 回收状态。
  - [ ] PK 创建、接受、送礼实时加分、倒计时结算状态机测试全绿。

---

### REQ-11.2：LiveKit Egress 无冲突混流旁路、本地编排与公网入口打通

- **关联问题**：`local-infra/docker-compose.yml` 缺少 `livekit/egress`；`livekit.yaml` Webhook 被注释；`StartLinkMic` 混流目标与 OBS 冲突；K8s `media-edge.yaml` 与 `apisix/routes.yaml` 缺少 LiveKit 公网 WSS 入口。
- **核心改动范围**：
  1. **无冲突混流路由与 SRS 鉴权**（`app/live-ctrl/internal/biz/linkmic.go`、`live.go`、`pkg/media/srs/client.go`）：
     - `StartLinkMic` 生成独立混流流名 `<roomId>_mix` 与独立 `egress_token`，Egress 推流至 `rtmp://srs:1935/live/<roomId>_mix?egress_token=<token>`；
     - `OnSrsPublish` 校验 `egress_token`（常量时间比较）放行混流，不覆写主播原 `publish_id`，并通过 Centrifugo `room_sys` 广播 `stream_route_changed`（通知普通观众无缝切换拉取 `<roomId>_mix` 的 FLV/LL-HLS）；`StopLinkMic` / `egress_ended` 时广播切回 `<roomId>`；
     - 同步修复 `docs/22` P1：`StartLinkMic` 先在 PG 事务内占位操作版本再调用外部 Egress，失败或并发冲突时严格补偿停止多余任务。
  2. **本地与集群基础设施补全**：
     - [`local-infra/docker-compose.yml`](../local-infra/docker-compose.yml) 新增 `livekit-egress` 服务（`livekit/egress:latest`，配置 `EGRESS_CONFIG_BODY` 指向 `ws://livekit:7880` 与 `redis:6379`，使用 `profiles: ["egress"]` 或默认启用并文档注明资源要求）；
     - [`local-infra/configs/livekit.yaml`](../local-infra/configs/livekit.yaml) 补全可启用的 Webhook 配置指向 `live-ctrl:8001/v1/hooks/livekit`，与 `LIVEKIT_API_KEY/SECRET` 严格匹配；
     - [`deploy/apisix/routes.yaml`](../deploy/apisix/routes.yaml) 新增 LiveKit WSS 信令代理路由（`/rtc/*` 或独立域名 `rtc.example.com` → `livekit-sfu:7880`，开启 `enable_websocket: true`），同步在 [`deploy/k8s/media-platform/templates/media-edge.yaml`](../deploy/k8s/media-platform/templates/media-edge.yaml) 放行 APISIX 到 `livekit-sfu:7880` 的 `NetworkPolicy` 并补齐公网 TURN/TLS 端口说明。
- **验收标准（AC）**：
  - [ ] 本地 Docker 拉起 `srs + livekit + livekit-egress + live-ctrl + bff-web`：主播 OBS 推 `<roomId>` 期间点击开启连麦，Egress 成功将 `<roomId>_mix` 推入 SRS，**零流名冲突报错**。
  - [ ] Egress 启动失败或并发两次 `StartLinkMic` 时，仅保留 1 个有效 Egress 任务，多余任务被补偿终止。
  - [ ] LiveKit `participant_left` / `egress_ended` 真实 Webhook 验签通过并正确回写房间与麦位状态。

---

### REQ-11.3：Web 端音视频连麦、PK 对战视图与 CDN ↔ RTC `< 1s` 平滑切麦

- **关联问题**：Portal 连麦仅支持纯音频且拆分在独立页面，`LiveRoomPage.tsx` 写死 `pk={undefined}`，`LiveRtcSessionController` 仅在单测存在。
- **核心改动范围**：
  1. **主播控台与直播间联控**（[`LiveAnchorStudioPage.tsx`](../web/apps/portal/src/pages/LiveAnchorStudioPage.tsx)、[`LiveRoomPage.tsx`](../web/apps/portal/src/pages/LiveRoomPage.tsx)）：
     - 主播控台新增“开启/关闭连麦”、“待审批申请队列（同意/拒绝）”、“发起/结束 PK”、“选择布局（grid / speaker / pk-split）”与实时音视频分轨静音（修复 `MuteParticipant` 只静音麦克风轨道、保留远端观测状态）；
     - 直播间保留普通观众默认低成本 CDN（FLV/LL-HLS）观看，并在收到 `stream_route_changed` 时平滑切至混流线路，观众无需跳转页面即可直接观看连麦画面与 PK 双阵营能量条（接入 `computePkProgress` 与实时 Centrifugo 比分事件）。
  2. **音视频连麦与 CDN ↔ RTC 平滑切换**：
     - 扩展 [`linkMicRtc.ts`](../web/apps/portal/src/lib/linkMicRtc.ts) 支持可选摄像头视频轨采集/开关（`createLocalVideoTrack` + 音频模式/音视频模式切换）、远端视频轨渲染绑定与清晰资源释放（`track.stop()`）；
     - 在直播间观众被批准上麦时，通过 `LiveRtcSessionController` 状态机在 `< 1000ms` 内完成：**静音并释放 CDN 播放器（防跨链路回声） → 连接 LiveKit 房间发布本地音视频 → 失败/超时自动回滚恢复 CDN 播放（防黑屏死锁）**；下麦后彻底释放设备硬件并自动切回 CDN 直播流；
     - 保留 `/link-mic` 作为纯语音调试/多窗口测试入口，与直播间内嵌连麦共用同一底层 RTC 控制器。
- **验收标准（AC）**：
  - [ ] 实机/Playwright 验证完整流程：普通观众看 CDN 流 → 申请连麦 → 主播审批 → 观众 `< 1s` 内无黑屏切入 LiveKit 音视频互通（CDN 已停拉、无回声） → 下麦自动恢复 CDN 流且摄像头/麦克风硬件灯熄灭。
  - [ ] 注入 LiveKit 连接失败/超时，前端自动回滚至 CDN 播放并展示非致命提示。
  - [ ] 直播间 PK 能量条（`z-40` 层，支持 `prefers-reduced-motion`）随送礼事件实时更新并倒计时结算。

---

## 四、阶段 12：契约唯一真源、前端架构收敛与 CI 工程治理

> **阶段目标**：消除文档/契约/代码/测试四者漂移，修复已失效的 CI 门禁，收编 `@media/player-sdk` 与 Portal 双轨代码，并补齐 DVR 归档与直播合规抽审等历史未闭环项。

### REQ-12.1：CI 门禁升级与 Proto ↔ TS 契约一致性校验（闭环 DT-001）

- **关联问题**：[`.github/workflows/ci.yml`](../.github/workflows/ci.yml) Go 版本（1.24）滞后 `go.mod`（1.26.0）；`buf breaking ... || true` 吞错；CI 未测 `web/apps/portal` 和 `app/vod-edge`；[DT-001](11-design-tradeoffs-and-tech-debt.md) 前端 `Raw*` 类型手写易静默漂移。
- **核心改动范围**：
  1. 升级 `.github/workflows/ci.yml`：Go 版本对齐 `go.mod`（`go-version-file: go.mod`）；移除 `buf breaking` 后的 `|| true`（改为仅在存在基线分支时严格失败）；拆分并新增 `web-portal`（`typecheck` + `test` + `build`）与 `vod-edge-js`（`node --test app/vod-edge/vod-fallback.test.cjs`）作业；
  2. 新增 `scripts/check-proto-ts-contract.mjs`（纳入 CI）：解析 `api/bff/web/v1/bff.proto` 与 `api/qoe/v1/qoe.proto` 的消息字段，与 [`web/apps/portal/src/lib/types.ts`](../web/apps/portal/src/lib/types.ts) 对应 `Raw*` 接口比对，漏接字段即报错；
  3. 修订 [`docs/02-tech-stack.md`](02-tech-stack.md) 关于 Protobuf TS 生成的承诺表述，与“Go 用 buf 生成 + TS 由契约一致性校验守护”的真实策略对齐。
- **验收标准（AC）**：
  - [ ] 故意在 `bff.proto` 新增未同步字段，校验脚本失败并准确报出字段名；补齐后通过。
  - [ ] 故意破坏 `api/` 字段号，`buf breaking` 以非零退出码拦截。
  - [ ] CI 配置覆盖全仓 Go、Web SDK、Web Portal、`vod-edge` 四套检查。

---

### REQ-12.2：BFF 契约真源收口、Wire 统一与选型文档纠偏（闭环 DT-002 + DT-007）

- **关联问题**：[`app/bff-web/internal/server/http.go`](../app/bff-web/internal/server/http.go) 有 6 条手写路由未入 `bff.proto`；`bff-web` 未使用 `google/wire`；[DT-002](11-design-tradeoffs-and-tech-debt.md) 36 处冗余 snake_case；[DT-007](11-design-tradeoffs-and-tech-debt.md) `sqlc`/`gorm`/`franz-go` 文档与代码不符。
- **核心改动范围**：
  1. 将 `bff-web` 的 JSON 控制路由（`StudioSnapshot`、`StudioQuality`、`StopPublish`、`LeaveLinkMic`、`EnsureLiveABR`）正式定义进 `api/bff/web/v1/bff.proto` 并由 Kratos 自动注册；仅保留文本/二进制直出端点（`GET /api/v1/live/rooms/{room_id}/master.m3u8` 与 `/healthz`）手写并在文件头注明白名单理由；
  2. 为 `app/bff-web/cmd/bff-web/` 补齐 `wire.go` + `wire_gen.go`，使 8 个 Kratos 服务依赖注入范式 100% 一致；
  3. 在 `REQ-12.1` 契约校验落地后，清理 `types.ts` / `adapters.ts` 中已不再触发的 36 处 BFF 响应 `snake_case` 双写冗余（**严格保留** `QoeReportEvent` 请求体 `snake_case` 契约不变，见 `DT-002 §4`）；
  4. 修订 [`docs/02-tech-stack.md`](02-tech-stack.md) 与 [`sqlc.yaml`](../sqlc.yaml) 注释：诚实记录当前选用 `pgx/v5`（`sqlc` 仅用于 schema 形状校验）、`segmentio/kafka-go` 与内存/配置中心抽象，消除文档误导。
- **验收标准（AC）**：
  - [ ] `bff-web/internal/server/http.go` 不再存在未入 `bff.proto` 的 JSON 业务路由；`buf lint` 与 `buf breaking` 通过。
  - [ ] 8 个业务微服务全部存在 `wire.go`/`wire_gen.go` 且编译通过。
  - [ ] 前端测试与契约校验全绿；关闭 `DT-001`、`DT-002`、`DT-007`。

---

### REQ-12.3：前端 `@media/player-sdk` 与 Portal 双轨收敛及巨型文件重构

- **关联问题**：`web/packages/player-sdk` 与 `web/apps/portal` 两套并行实现；单文件膨胀超过 2,000 行（`PlayerStage.tsx` 2,391 行、`LiveRoomPage.tsx` 2,232 行、`linkMicRtc.ts` 2,070 行）。
- **技术方案**（明确边界：**SDK 承载无 UI 协议与状态机内核，Portal 仅作 React 视图薄壳**）：
  1. **QoE 单一实现**：统一收口为支持 10s 增量间隔 + 暂停/拖动排除的新采集器（`playbackQoe.ts` 能力上移至 `@media/player-sdk` 替代旧 `QoeReporter`），消灭两套口径混算；
  2. **播放器与切线收敛**：将 `PlayerStage.tsx` 中 Shaka/hls.js/mpegts.js 初始化、清晰度平滑切换（`hlsQualitySwitch.ts`）、直播边缘追帧（`livePlaybackControl.ts`）与 CDN 故障切流下沉至 `@media/player-sdk` 适配层，Portal 的 `PlayerStage` 拆分为 `PlayerViewport`、`PlayerControls`、`PlayerOverlays` 子组件（单文件控制在 `<= 500` 行）；
  3. **RTC 控制器收敛**：将 `linkMicRtc.ts` 的设备 3A/耳返/RTP 统计与 `player-sdk` 的 `LiveRtcSessionController` 合并为唯一导出实现，移除重复胶水代码；拆分 `LiveRoomPage.tsx` 为 `LiveVideoSection`、`LiveInteractSidebar`、`LiveGiftTray`、`LiveLinkMicBar`。
- **验收标准（AC）**：
  - [ ] `@media/player-sdk` 的核心能力（播放器适配、CDN 切流、RTC 切麦、QoE 增量采集、动态明水印、HEVC 探测、PK 进度）全部被 Portal 实际调用，零“只活在单测里的幽灵模块”。
  - [ ] Portal 无单文件超过 800 行；`web/` 与 `web/apps/portal/` 类型检查、单测、生产构建及 Playwright E2E 全绿。

---

### REQ-12.4：直播 DVR 真文件归档、定时抽帧审核与 BUG-001 实机结案

- **关联问题**：`srs.conf` 未开 `dvr`/`srt_server` 且 `live-ctrl` DVR 仅建空会话未传文件（`docs/22` P1）；直播侧缺少定时抽帧送审任务（`REQ-3.4` 仅测了 `ForceCutoff` 口）；`BUG-001` 仍待实机素材复验。
- **核心改动范围**：
  1. **DVR 真实入库闭环**：在 `srs.conf` 增加按需可开启的 `dvr` 与 `srt_server` 片段；`live-ctrl` 的 `OnSrsDvr` 改为将本地/共享卷 DVR 文件按场次去重上传至 MinIO `raw-upload` 桶并核验大小，再调 `media-vod` `CreateUploadSession` + `CompleteUpload` 触发正常 Temporal 转码审核流程，待视频 `READY` 后在主播控台/回放列表展示；
  2. **直播抽帧送审定时巡检**：新增 `LiveModerationScanner`（实现 `transport.Server`，配置周期如 10s，新房 5s）：对活跃流抽帧送入 `pkg/moderation.ContentAuditor`（预留外部云内容安全 HTTP 客户端接口），命中高危即在 3s 内触发 `ForceCutoff` 并记录审计表；
  3. **BUG-001 实机验收**：使用真实 1080p 测试视频经过 Temporal + Shaka Packager 产出多档位后，在 Chrome/Edge 实机多次切换清晰度并留存 Playwright/DevTools 证据，正式关闭 `BUG-001`。
- **验收标准（AC）**：
  - [ ] 本地推流结束后自动生成 DVR 文件 → 导入 MinIO → 触发转码 → 在 VOD 列表可正常播放回放。
  - [ ] 直播抽帧命中高危标签后 `<= 3s` 内触发 `ForceCutoff`，SRS 推流被踢断、Egress 停止且房间进入 `BANNED`。
  - [ ] [BUG-001](bugs/BUG-001-vod-quality-switch-stall-early-end.md) 补齐实机验收记录并标记关闭。

---

## 五、阶段 13：多副本状态外置、K8s 部署语义对齐、可观测性与生产验收

> **阶段目标**：补齐“10万+ 并发多副本生产运行”所需的全部分布式基建、可观测性指标、K8s 可部署性与真实压测闭环。

### REQ-13.1：多副本状态外置 Redis、GSLB 滞回状态机与可信地域注入（闭环 DT-015 + DT-017 + DT-003）

- **关联问题**：[DT-015](15-stage-6-interact-review.md)（4 处进程内状态在多副本下失效）；[DT-017](16-stage-7-drm-gslb-review.md)（GSLB 单样本翻转且空 region 误杀全局）；[DT-003](11-design-tradeoffs-and-tech-debt.md)（客户端自报 `region/isp`）；`docs/23` 中 QoE 自动摘线因风险被暂停。
- **技术方案**：
  1. **四处状态外置 Redis / ClickHouse**：
     - `drm-license`：新增 `RedisPlayTokenStore`（`SET key video_id EX ttl` + Lua 原子校验并 `DEL` 消费），非本地模式强制启用；
     - `gslb-cdn`：新增 `RedisGslbHealthStore`（Hash + 版本号 + Pub/Sub 通知本地缓存刷新），所有副本共享同一健康快照；
     - `interact`：多副本模式下点赞聚合支持 Redis `INCRBY` + 周期 `GETDEL` 窗口聚合（或网关按 `room_id` 一致性哈希）；
     - `qoe-ingest`：评估器脱离单 Pod 内存滑窗，改为周期查询 ClickHouse `003_qoe_shadow.sql` 聚合视图（单选主锁/Lease 执行器，按区域与厂商输出带版本号的决策）。
  2. **GSLB 滞回与防全局误杀**（`app/gslb-cdn/internal/biz/gslb.go`）：
     - 拒绝空 `region` 自动回落全局（必须显式传 `scope=global`，否则返回 `INVALID_ARGUMENT`）；
     - 引入滞回状态机：连续 `M=3` 个异常窗口才摘线、连续 `K=3` 个健康窗口或冷却 TTL 到期才小流量恢复，且**保护最后一条可用线路绝不全摘**；
     - `UpdateCdnHealth` 增加内部服务调用鉴权（仅允许 `qoe-ingest` 或运维人工覆盖角色调用）。
  3. **权威地域与播放票据绑定**：
     - [`deploy/apisix/routes.yaml`](../deploy/apisix/routes.yaml) 增加边缘 IP 归属地插件/header 重写规则，强制覆写 `X-Geo-Region` / `X-Geo-Isp`（防客户端伪造）；BFF 优先采信网关头并签发绑定 `(session_id, resource_id, cdn_provider, region)` 的短时 QoE 上报签名，先以“影子模式”对比校验通过后，再通过热配置开关灰度启用自动切流。
- **验收标准（AC）**：
  - [ ] 3 副本集成测试：Pod A 签发 DRM PlayToken → Pod B 消费成功且重放被拒；Pod A 写入 GSLB 降级 → Pod B 调度立即可见。
  - [ ] GSLB 单次超阈值不摘线、连续 3 次摘线、连续 3 次恢复；空 `region` 请求被拒；剩最后一条线路时保留兜底不断服。
  - [ ] 影子观测在真实 ClickHouse 中正确产出区域/线路状态，灰度开关打开后自动切流闭环安全生效；关闭 `DT-003`、`DT-015`、`DT-017`。

---

### REQ-13.2：全服务 Prometheus + OpenTelemetry 可观测性落地（闭环 DT-006）

- **关联问题**：[DT-006](17-stage-8-qoe-review.md)（全仓零 Prometheus/OTel 依赖与埋点，`:9090/metrics` 与 `alerts.yaml` 全部悬空）。
- **核心改动范围**：
  1. 在 `pkg/middleware/` 新增统一可观测性装配包（接入 `prometheus/client_golang` + OpenTelemetry SDK + Kratos `metrics`/`tracing` 中间件），统一启动独立运维端口（默认 `:9090`，提供 `/metrics`、`/healthz`、`/livez`）；
  2. 全量 8 个 Go 服务 + `vod-edge` 暴露标准 RED 指标（请求量、P99 时延、错误码）、BBR 指标（`kratos_bbr_requests_total`、`kratos_bbr_rejected_total`）、gRPC 下游时延、Kafka 生产/消费失败与积压、`transcode_gpu_queue_backlog`；
  3. `qoe-ingest` 按 `(cdn_provider, region)` 导出 [`alerts.yaml`](../deploy/monitoring/alerts.yaml) 引用的四组核心指标：`qoe_player_stall_seconds_total`、`qoe_player_play_seconds_total`、`qoe_player_errors_total`、`qoe_player_heartbeats_total`；
  4. 同步修订 [`docs/01-architecture.md`](01-architecture.md) §5.3，明确“Prometheus 告警用于 SLO 值守与审计，自动切流由 ClickHouse 影子/决策引擎驱动”。
- **验收标准（AC）**：
  - [ ] 所有服务 `:9090/metrics` 可正常抓取并包含上述全部指标名称。
  - [ ] 使用 `promtool test rules` 验证 `deploy/monitoring/alerts.yaml` 全部 5 条告警规则（`CDNStallRateHigh`、`QoEErrorRateHigh`、`KratosBBRRejectRateHigh`、`TranscodeGPUQueueBacklogHigh`、`LiveKitEgressQueueBacklogHigh`）均能在模拟指标下正确触发。
  - [ ] 关闭 `DT-006`。

---

### REQ-13.3：K8s Helm 清单与 Go 服务契约全量对齐与防漂移校验

- **关联问题**：`biz-services.yaml`、`gpu-workers-keda.yaml`、`media-edge.yaml` 与真实 Go 服务存在多处上线即崩溃失配。
- **逐项修复清单**：
  1. **`bff-web`**（[`biz-services.yaml`](../deploy/k8s/media-platform/templates/biz-services.yaml)）：补齐 `/livez` 路由（或对齐探针至 `/healthz`），补全全部下游地址环境变量（`VOD_GRPC_ADDR`、`LIVE_GRPC_ADDR`、`GSLB_GRPC_ADDR`、`DRM_GRPC_ADDR`、`INTERACT_GRPC_ADDR`、`QOE_GRPC_ADDR`、`SRS_API_URL`）及 `APP_ENV=production`；
  2. **`transcode-worker`**（[`gpu-workers-keda.yaml`](../deploy/k8s/media-platform/templates/gpu-workers-keda.yaml)）：环境变量 `TEMPORAL_ADDRESS` 统一修正为代码读取的 `TEMPORAL_ADDR`、`OSS_*` 修正/兼容为 `MINIO_ENDPOINT` + `MINIO_ACCESS_KEY` + `MINIO_SECRET_KEY`，补齐 `VOD_GRPC_ADDR`；探针指向 `REQ-13.2` 真实监听的 `:9090/healthz`；
  3. **其余业务服务**（`media-vod`、`live-ctrl`、`gslb-cdn`、`drm-license`、`interact`、`qoe-ingest`）：逐一核对并显式注入监听地址、DSN/Redis/Kafka/ClickHouse/LiveKit/SRS 密钥引用、`APP_ENV=production` 与统一探针端口，确保本地默认端口与 K8s Service 端口零错配；
  4. **`media-edge.yaml`**（[`media-edge.yaml`](../deploy/k8s/media-platform/templates/media-edge.yaml)）：`srs-origin` Deployment/Service/NetworkPolicy 显式暴露 `8080`（HTTP-FLV/HLS），与 [`apisix/routes.yaml`](../deploy/apisix/routes.yaml) 一致；确认 `livekit-sfu` 7880/7881/50000-60000 与 `livekit-egress` 网络策略互通；
  5. **防漂移测试**（[`pkg/deploy/manifest_test.go`](../pkg/deploy/manifest_test.go)）：新增语义一致性断言，从 Helm 渲染结果校验：每个 Deployment 的环境变量名 ∈ 对应服务真实消费的 Env 白名单、容器端口与 Service `targetPort` 及 APISIX `upstream` 完全匹配、探针路径与服务路由匹配。
- **验收标准（AC）**：
  - [ ] `helm template deploy/k8s/media-platform` 零错误渲染；`go test ./pkg/deploy/...` 语义断言全部通过。
  - [ ] 在本地 K8s（如 kind / k3s / minikube）实际部署业务面与媒体面 Pod，全部容器达到 `Ready 1/1` 且无 `CrashLoopBackOff`。

---

### REQ-13.4：商用 DRM KMS 适配与真实多节点压测 / 混沌终验

- **关联问题**：`REQ-3.1` 停留在本地模拟 KMS（[DT-016](16-stage-7-drm-gslb-review.md)）；`REQ-4.4` 仅有单机 loopback 基准与 `-DryRun` 混沌脚本。
- **核心改动范围**：
  1. **商用 KMS 适配**（`app/drm-license/internal/data/`）：完善 `DRM_KMS_MODE=real` 下的标准 Widevine / FairPlay License Proxy 适配器（含鉴权头、证书加载、失败审计与密钥零明文日志），预发环境完成 Chrome（Widevine）+ Safari（FairPlay）真机加解密播放验收，关闭 `DT-016`；
  2. **真实集群压测与混沌验收**：基于 `scripts/loadtest/` 在多副本 K8s 预发环境执行：
     - `srs-bench` + 多 CDN 模拟压测（验证 Origin Shield 回源合并与策略 C ABR 扩缩）；
     - `livekit-cli load-test` + `livekit-egress` 压测（验证多房间 9 人连麦 + Egress GPU 负载与 KEDA 扩容）；
     - `centrifugo-100k-plan.json` 真实多节点连接与弹幕/礼物压测（验证 Outbox 吞吐、P99 `< 200ms`、零超扣零丢账）；
     - 实装混沌演练（杀单区 SRS、断主 CDN、注入 Kafka 抖动、驱逐业务 Pod），以真实 Prometheus/Grafana 曲线与 ClickHouse 报表归档终验报告。
- **验收标准（AC）**：
  - [ ] 预发集群留存真实多节点压测报告、Prometheus SLO 截图与混沌恢复耗时记录（CDN 故障切流、高危直播 `< 3s` 断流、礼物零资损）。
  - [ ] 同步更新 [交付总表](delivery/README.md)、[技术债台账](11-design-tradeoffs-and-tech-debt.md) 与 [缺陷清单](bugs/README.md) 全部条目状态。

---

## 六、执行切片与依赖矩阵

| 阶段 | 切片 | 预估粒度 | 前置依赖 | 建议执行方式 | 对应交付文档（执行时创建） |
| :--- | :--- | :---: | :--- | :--- | :--- |
| **10** | `REQ-10.1` 回归修复与基线收口 | S | 无 | 主控或单轮 DSH | `docs/delivery/phase-10/REQ-10.1-baseline-regression-fix.md` |
| **10** | `REQ-10.2` 服务端礼物价目表（BUG-004） | M | `REQ-10.1` | DSH + 主控验收 | `docs/delivery/phase-10/REQ-10.2-server-gift-catalog.md` |
| **10** | `REQ-10.3` 认证/DRM/配置 Fail-Fast 闸门 | M | `REQ-10.1` | DSH + 主控验收 | `docs/delivery/phase-10/REQ-10.3-auth-drm-failfast-gates.md` |
| **10** | `REQ-10.4` 礼物 Outbox 与双钱包对账 | L | `REQ-10.2` | DSH + 真实 Redis/PG/Kafka 验收 | `docs/delivery/phase-10/REQ-10.4-gift-outbox-reconcile.md` |
| **11** | `REQ-11.1` 连麦审批流与 PK 控制面 | L | `REQ-10.3` | DSH + PG 集成验收 | `docs/delivery/phase-11/REQ-11.1-linkmic-approval-and-pk-ctrl.md` |
| **11** | `REQ-11.2` LiveKit Egress 无冲突混流与底座 | L | `REQ-11.1` | DSH + Docker 实机流媒体验收 | `docs/delivery/phase-11/REQ-11.2-livekit-egress-mix-pipeline.md` |
| **11** | `REQ-11.3` Web 音视频连麦/PK 与 `<1s` 切麦 | L | `REQ-11.2` | DSH + Playwright 实机验收 | `docs/delivery/phase-11/REQ-11.3-web-av-linkmic-pk-switch.md` |
| **12** | `REQ-12.1` CI 门禁升级与 Proto-TS 校验 | S | `REQ-10.1` | DSH + 主控验收 | `docs/delivery/phase-12/REQ-12.1-ci-hardening-and-contract-check.md` |
| **12** | `REQ-12.2` BFF 契约收口、Wire 与文档纠偏 | M | `REQ-11.1`, `REQ-12.1` | DSH + `buf breaking` 验收 | `docs/delivery/phase-12/REQ-12.2-bff-proto-wire-and-doc-sync.md` |
| **12** | `REQ-12.3` 前端 SDK 收编与巨型文件重构 | L | `REQ-11.3`, `REQ-12.2` | DSH + Playwright 全量回归 | `docs/delivery/phase-12/REQ-12.3-web-sdk-consolidation.md` |
| **12** | `REQ-12.4` DVR 真归档、直播抽审与 BUG-001 结案 | M | `REQ-11.2` | DSH + 实机素材验收 | `docs/delivery/phase-12/REQ-12.4-dvr-moderation-and-bug001.md` |
| **13** | `REQ-13.1` 多副本 Redis 外置与 GSLB 滞回 | L | `REQ-12.2` | DSH + 多实例集成验收 | `docs/delivery/phase-13/REQ-13.1-multi-replica-redis-and-gslb.md` |
| **13** | `REQ-13.2` 全服务 Prometheus + OTel 埋点 | M | `REQ-12.2` | DSH + `promtool` 验收 | `docs/delivery/phase-13/REQ-13.2-prometheus-otel-observability.md` |
| **13** | `REQ-13.3` K8s 清单对齐与语义防漂移 | M | `REQ-11.2`, `REQ-13.1`, `REQ-13.2` | DSH + 本地集群部署验收 | `docs/delivery/phase-13/REQ-13.3-k8s-manifest-parity.md` |
| **13** | `REQ-13.4` 商用 DRM KMS 与集群压测终验 | XL | `REQ-13.3` | 预发集群实测 + 终验报告 | `docs/delivery/phase-13/REQ-13.4-commercial-drm-and-cluster-loadtest.md` |

> **并行提示**：阶段 10 完成后，`REQ-12.1`（CI 门禁）可与阶段 11 并行提前落地，越早把 CI 卡口立起来，阶段 11～13 的回归保护越稳。

---

## 七、每切片统一验收与留痕红线

1. **禁止“仅定向跑单测”替代全量回归**：每个切片验收必须执行完整 `go vet ./...`、`go test -race -count=1 ./...`、`web/` 与 `web/apps/portal/` 类型检查与单测，以及 `app/vod-edge` 测试；涉及 UI / 流媒体链路的切片必须补充 Playwright 实机回归证据。
2. **禁止隐性假实现**：任何未接入真实外部中间件/商用服务的模块，必须在文档与启动参数中显式声明 `local` 边界，非本地环境必须 fail-closed。
3. **四表同步留痕**：每完成一个切片，提交代码的同时必须同步更新对应 `docs/delivery/phase-X/REQ-X.Y-*.md`、[交付总表](delivery/README.md)、[技术债台账](11-design-tradeoffs-and-tech-debt.md) 与 [缺陷清单](bugs/README.md)。
