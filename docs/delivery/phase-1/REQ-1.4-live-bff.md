# REQ-1.4：常规直播与聚合层（`live-ctrl` + `bff-web`）

- **所属阶段**：阶段 1（工程骨架 + 点播与常规直播 MVP 闭环）
- **关联主文档**：[01 架构设计](../../01-architecture.md) / [03 微服务边界规范](../../03-service-boundaries-and-specs.md) / [06 研发路线图](../../06-local-dev-and-roadmap.md)
- **状态**：已验收
- **Git Commit**：`feat(req-1.4): implement live-ctrl SRS webhook and bff-web concurrent aggregation`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
完成直播开播控制面（`live-ctrl`）与面向 Web/H5 的 HTTP 聚合网关（`bff-web`）。主播推流至 SRS 时通过内网 Webhook 鉴权与状态流转，关播后 DVR 录制自动转为 VOD 点播；观众进房与点播起播通过 `bff-web` 并发聚合多个下游 gRPC 服务，并在非核心依赖异常时按 `docs/03` 红线优雅降级。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：实现 `pkg/media/srs` 客户端（推流密钥校验、SRS 踢流 API 封装、Webhook 签名验证）。
- [ ] **AC-2**：`app/live-ctrl` 遵循 Kratos 四层架构（含 `wire` 注入），实现 `CreateRoom`、`GetRoom`、`OnSrsPublish`（鉴权失败返回非 0 拒绝推流）、`OnSrsUnpublish`、`OnSrsDvr`（触发 `media-vod` 自动转点播回放）。
- [ ] **AC-3**：`app/bff-web` 对外暴露标准 Kratos HTTP/JSON 路由，挂载 JWT 认证、BBR 过载保护与 `<= 1.5s` 超时控制。
- [ ] **AC-4**：`bff-web` `EnterLiveRoom` 与 `GetVodPlayback` 使用 `errgroup` 并发聚合下游服务，并在互动/GSLB 等非核心下游故障时降级放行且标记 `degraded_modules`。
- [ ] **AC-5**：为 `live-ctrl`（推流鉴权、DVR 转点播）与 `bff-web`（并发聚合、降级容错、HTTP 路由集成）编写全面单测并通过全库回归测试。

### 1.3 架构边界与红线约束
- **MUST DO**：`bff-web` 严禁直连任何数据库；所有下游 gRPC 调用必须有明确超时 Context；非核心依赖失败不得拖垮进房接口。
- **MUST NOT**：严禁将 SRS Webhook HTTP 端口直接暴露到公网（默认仅监听内网端口并校验共享 Secret）。

---

## 2. 方案设计（Technical Design）

### 2.1 `live-ctrl` Webhook 状态机与 DVR 闭环
```text
IDLE --(OnSrsPublish + 校验 stream_key 成功)--> LIVE
LIVE --(OnSrsUnpublish)--> IDLE
LIVE/IDLE --(OnSrsDvr)--> 调用 VodCreator.CreateFromDVR -> 生成 vod_video_id 绑定房间
```

### 2.2 `bff-web` 并发聚合与降级策略
- `EnterLiveRoom`:
  - 必选依赖：`live-ctrl.GetRoom`（房间不存在或被封禁直接返回错误）；
  - 并发可降级依赖：`gslb-cdn.DispatchStream(LIVE_FLV)`、`gslb-cdn.DispatchStream(LIVE_HLS)`、`interact.IssueWsToken`；若 GSLB 失败，降级返回兜底源站拉流地址并将 `"gslb-cdn"` 写入 `degraded_modules`；若互动失败，返回空 WS Token 并写入 `"interact"`。

### 2.3 测试策略
- `app/live-ctrl/internal/biz/live_test.go`：验证推流鉴权拒绝非法 Key、合法 Key 推流上线、关播下线、DVR 自动转点播。
- `app/bff-web/internal/biz/bff_test.go` & `internal/server/http_test.go`：验证 `EnterLiveRoom` 并发聚合、`interact` 故障优雅降级、真实 Kratos HTTP JSON 端到端路由解析。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- `pkg/media/srs/client.go` & `client_test.go`：封装 SRS HTTP API 踢流客户端、推流 `stream_key` 提取与 Webhook HMAC 签名校验。
- `app/live-ctrl/`：Kratos 四层结构（含 `wire_gen.go`），暴露 gRPC 与内网 Webhook HTTP 双端口，实现开播鉴权、上线/下线状态流转及 DVR 自动转点播触发。
- `app/bff-web/`：无数据库状态 HTTP 聚合层，通过 `errgroup` 在 `<= 1.5s` 内并发聚合 `live-ctrl`/`media-vod`/`gslb-cdn`/`drm-license`/`interact`，实现非核心依赖故障降级与 JWT 透传。

### 3.2 关键实现细节与偏离说明
- `bff-web` HTTP 测试验证使用 `protojson.Unmarshal` 解析 Kratos protobuf 枚举字符串输出。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试与集成测试结果
- `pkg/media/srs`：`TestSRSClient_ExtractKeyWebhookHMACAndKick` PASS。
- `app/live-ctrl/internal/biz`：`TestLiveUsecase_PublishAuthUnpublishAndDVR` PASS。
- `app/bff-web/internal/biz`：`TestBffUsecase_EnterLiveRoomDegradesGracefully`、`TestBffUsecase_GetVodPlaybackAndHEVCGray` PASS。
- `app/bff-web/internal/server`：`TestBffHTTPServer_EnterRoomRouteAndJWT`（真实 Kratos HTTP 路由 + 401 JWT 拦截 + 200 聚合响应）PASS。

### 4.2 回归测试结果
- `golangci-lint run ./...`：`0 issues.`。
- `go test -race ./...`：全库 9 个测试包全部 PASS。

### 4.3 验收结论
AC-1 ~ AC-5 全部满足，予以验收通过。

### 4.4 审计闭环补充（BUG-003 / DT-011 / DT-012）

- **`docs/03 §3.1` 协议分层红线闭环**：对照 [03 微服务边界规范 §3.1](../../03-service-boundaries-and-specs.md)，SRS/LiveKit → `live-ctrl` 的 Webhook 仅走内网 HTTP POST，由 Kratos `http.Filter(WebhookAuthFilter(...))` 在读取/绑定请求体前完成共享 Secret/HMAC（兼容 `sha256=` 前缀与 query token）或 LiveKit JWT（签名、body SHA-256 与 issuer）校验；失败返回 401、请求体超过 1 MiB 返回明确 413（`{"code":413,"message":"webhook body too large"}`，不静默截断），均不放行进入 handler 且不改变房间状态；非本地模式缺失 `SRS_HOOK_SECRET` 启动 fail-closed，K8s `live-ctrl-webhook-ingress` NetworkPolicy 仅放行 `srs-origin` / `livekit-sfu` 访问 `8090`（放行 `9001`/`9090`）。回归证据：`pkg/media/srs/client_test.go`、`pkg/media/livekit/client_test.go`、`app/live-ctrl/internal/server/webhook_auth_test.go`、`app/live-ctrl/cmd/live-ctrl/factory_test.go`、`pkg/deploy/manifest_test.go`、`test/integration/live_webhook_auth_test.go`（含 loopback `LiveKitAPIKey` 错误 issuer 401 / 正确 issuer 200 端到端断言），详见 [BUG-003](../../bugs/BUG-003-live-webhook-missing-source-auth.md)。
- **DT-011（连麦麦位并发竞态）**：`biz.LiveRepo` 保留 `CreateRoom` / `SaveRoom` 向后兼容，并实现全量字段级原子更新方法：`TryOccupyMicSlot`、`ReleaseMicSlot`、`SyncEgressEnded`、`TransitionRoomLive`、`TransitionRoomIdle`、`SetRoomLinkMic`、`BanRoom`、`SetRoomDVRVideo`、`CompleteLinkMicStopIfEmpty`；`MemoryLiveRepo` 在 `r.mu.Lock` 内完成，`PostgresLiveRepo`（`pg_live_repo_test.go` 集成测试在 `RUN_INTEGRATION_TESTS=1` 时覆盖）在事务内 `SELECT ... FOR UPDATE` 后仅更新目标列，绝不覆盖并发 `link_mic_sessions` / 麦位 / 状态。`OnSrsPublish` / `OnSrsUnpublish` / `OnSrsDvr` / `ReconcileLiveRooms` / `StartLinkMic` / `LeaveLinkMic` / `OnLiveKitWebhook` / `ForceCutoff` 均改用对应方法，不再使用全量 `SaveRoom` 覆盖路径；`LeaveLinkMic` 在 `StopEgress` 失败时保留 `egress_id` 与 `LINK_MIC` 避免失联孤儿 Egress，`OnLiveKitWebhook` 最后一人离开时停 Egress 并结束 `LINK_MIC`，`SyncEgressEnded` 对空 `egressID` 不误清活跃 Egress。回归证据：`app/live-ctrl/internal/data/live_repo_test.go`、`app/live-ctrl/internal/biz/linkmic_test.go`、`app/live-ctrl/internal/biz/linkmic_concurrency_test.go`（20 并发抢 1 麦位、100 轮上下麦交错重放、`StartLinkMic`×`JoinLinkMic`、`OnSrsPublish`×`LeaveLinkMic`/`SyncEgressEnded`、竞态读写窗口桩）、`app/live-ctrl/internal/data/pg_live_repo_test.go`（PG 集成覆盖），详见 [14-stage-5-live-review](../../14-stage-5-live-review.md)。
- **DT-012（Webhook 持久化失败与漂移对账）**：`OnSrsUnpublish` 保留 `code=0` 但记录 `TransitionRoomIdle` 持久化失败并清理 active client ID；新增 `LiveUsecase.ReconcileLiveRooms`（调用 `TransitionRoomIdle`）与实现 Kratos `transport.Server` 的 `RoomStateReconciler`（`LIVE_RECONCILE_INTERVAL` 默认 30s、`LIVE_RECONCILE_GRACE_PERIOD` 默认 15s，支持 Stop 后安全重入）自动将无 SRS 流的漂移房间置为 IDLE；ABR 空闲回收收敛为 `LiveABRReaper`（默认 5s，支持 Stop 后安全重入）并随 `kratos.App` 统一优雅停机（观察 O-4 收敛）。回归证据：`app/live-ctrl/internal/biz/live_test.go`（`failOnceSaveRepo` 包装 `TransitionRoomIdle` 首次失败）、`app/live-ctrl/internal/server/reconciler_test.go`，详见 [14-stage-5-live-review](../../14-stage-5-live-review.md)。
- **同批源码审查修复**：`abr_token` / `stream_key` 比较改为 `subtle.ConstantTimeCompare`（O-5）；`NewSRSStreamController` 读取 `SRS_API_URL` 并提供 `WithURL`；`WithPushDomain` / `SRS_RTMP_URL` 生效；`OnSrsPublish` 保持 `LINK_MIC` 状态不被 Egress 回推覆写；`bff-web` 观众与匿名 `"guest"` 进房脱敏 `stream_key`、补齐下游 nil/超时守卫与 GSLB/Interact/DRM 降级标记，回归证据 `app/bff-web/internal/biz/bugfix_test.go`。
- **终验记录**：由 DS Harness 编码实施（`65f48be1` / `76f61a7b`）、独立 DS 白盒复验签字 PASS（`84f633ac` 初验打回 7 项后经 `3080c0c9` 复验全量 PASS），并经主控白盒实跑 `go test -race -count=1`、`go vet` 与 `golangci-lint`（`0 issues.`）终验通过。
