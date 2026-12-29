# REQ-11.2：LiveKit Egress 无冲突混流旁路、本地编排与公网入口打通

> **所属阶段**：阶段 11（多人连麦与 PK 完整业务闭环）  
> **状态**：✅ 已验收  
> **规划依据**：[docs/24 §三 REQ-11.2](../../24-platform-hardening-and-linkmic-optimization-plan.md#req-112livekit-egress-无冲突混流旁路本地编排与公网入口打通)

---

## 1. 背景与目标

在原实现中，LiveKit Egress 混流旁路存在四处阻断点：

1. `StartLinkMic` 将 Egress `OutputURL` 写死为 `uc.buildPushURL(room)`，与主播 OBS 推向 SRS `<roomId>` 发生同名流冲突；
2. `StartLinkMic` 未在 DB 事务内先占位操作版本，并发触发两次 `StartLinkMic` 或遇竞态封禁时可能遗留多余 Egress 任务（`docs/22` P1）；
3. `local-infra/docker-compose.yml` 缺少 `livekit-egress` 容器，且 `local-infra/configs/livekit.yaml` 的 Webhook 配置被注释；
4. `deploy/apisix/routes.yaml` 缺少 LiveKit WSS 信令公网代理路由，`deploy/k8s/media-platform/templates/media-edge.yaml` 的 `livekit-internal-control` 仅放行 `live-ctrl` 访问 7880 端口，未对 APISIX / Egress 开放，也未声明 TURN/TLS 端口。

---

## 2. 核心变更

### 2.1 无冲突 `<roomId>_mix` 混流路由与 SRS 独立鉴权

- [pkg/media/srs/client.go](../../../pkg/media/srs/client.go)：新增 `MixStreamSuffix = "_mix"`、`BuildMixStreamName` 与 `ParseMixStreamName`（单测见 [mix_test.go](../../../pkg/media/srs/mix_test.go)）；
- [app/live-ctrl/internal/biz/live.go](../../../app/live-ctrl/internal/biz/live.go) & [linkmic.go](../../../app/live-ctrl/internal/biz/linkmic.go)：
  - 为 `LiveUsecase` 增加独立 `egressToken`（支持 `LIVE_EGRESS_TOKEN` 配置，默认随机 16 字节十六进制）与可选 `SRS_EGRESS_RTMP_URL`；
  - `StartLinkMic` 将 Egress 推流目标改为 `rtmp://<domain>/<app>/<roomId>_mix?egress_token=<token>`，彻底与主播 OBS `<roomId>?key=<stream_key>` 解耦；
  - `OnSrsPublish` 识别 `<roomId>_mix` 后以常量时间校验 `egress_token` 与封禁状态，放行混流且**不覆写主播原 `publish_id` 与 `active_client_id`**，记录 `mix_srs_stream` 并通过 `room_sys:<room_id>` 广播 `stream_route_changed`（`mode: "mix"`）；同时登记混流 SRS 客户端 ID，确保 `ForceCutoff` 3 秒内同步踢断 OBS 与 Egress；
  - `OnSrsUnpublish` / `StopLinkMic` / 最后嘉宾下麦 / `egress_ended` 时不误杀主播房间，而是清理 `mix_srs_stream` 并广播 `stream_route_changed`（`mode: "origin"`）切回原流；
  - [app/bff-web/internal/biz/bff.go](../../../app/bff-web/internal/biz/bff.go)：`EnterLiveRoom` 在房间处于 `ROOM_STATUS_LINK_MIC` 且 `mix_srs_stream` 非空时自动将观众 FLV/HLS 线路路由至混流地址。

### 2.2 `StartLinkMic` 原子占位与补偿机制（修复 `docs/22` P1）

- [app/live-ctrl/internal/data/live_repo.go](../../../app/live-ctrl/internal/data/live_repo.go) & [pg_live_repo.go](../../../app/live-ctrl/internal/data/pg_live_repo.go)：新增 `ReserveLinkMicStart`、`FinalizeLinkMicEgress`、`CancelLinkMicReservation` 与 `SetRoomMixStream`；
- 发起外部 `CreateRoom` / `StartRoomCompositeEgress` 前先在行锁事务内写入 `pending:<id>` 占位符：
  - 并发第二路 `StartLinkMic` 命中占位后等待首路完成并复用唯一 `egress_id`（仅产生 1 个 Egress 任务）；
  - 外部调用失败自动调用 `CancelLinkMicReservation` 回滚房间状态至 `LIVE`；
  - 期间若房间被 `BanRoom` / `ForceCutoff` 抢占，`FinalizeLinkMicEgress` 拒绝提交并立即触发 `StopEgress` 补偿清理。

### 2.3 本地编排与集群公网入口

- [local-infra/docker-compose.yml](../../../local-infra/docker-compose.yml)：新增 `livekit-egress`（`profiles: ["egress"]`，接入 `ws://livekit:7880` 与 `redis:6379`）；
- [local-infra/configs/livekit.yaml](../../../local-infra/configs/livekit.yaml)：正式启用 `webhook` 指向 `http://host.docker.internal:8001/v1/hooks/livekit`（`api_key: devkey`）；
- [deploy/apisix/routes.yaml](../../../deploy/apisix/routes.yaml)：新增 `livekit-wss-signaling`（`/rtc/*`，`enable_websocket: true` → `livekit-sfu:7880`）；
- [deploy/k8s/media-platform/templates/media-edge.yaml](../../../deploy/k8s/media-platform/templates/media-edge.yaml)：为 `livekit-sfu` 补全 TURN/TLS 端口（`3478/UDP`、`5349/TCP`），并将 `livekit-internal-control` 7880 端口放行来源扩展至 `live-ctrl`、`livekit-egress`、`apisix-gateway` 与 `ingress-apisix` 命名空间。

---

## 3. 验收结果

| 检查项 | 命令 | 结果 |
| :--- | :--- | :--- |
| SRS 混流命名与鉴权单测 | `go test -race -count=1 ./pkg/media/srs/... ./app/live-ctrl/... ./app/bff-web/...`（含新增 [egress_mix_test.go](../../../app/live-ctrl/internal/biz/egress_mix_test.go)） | ✅ PASS |
| APISIX / K8s 部署清单断言 | `go test -race -count=1 ./pkg/deploy/...`（含新增 `TestLiveKitPublicWSSAndTURNPolicies`） | ✅ PASS |
| 全仓 Go 竞态单测 & 集成测试 | `go vet ./...` & `go test -race -count=1 ./...` & `go test -race -count=1 ./test/integration/...` | ✅ PASS |
| 契约守卫与全量前端测试 | `check-proto-ts-contract.mjs`、`vod-edge`（6/6）、Web SDK（116/116）、Portal（216/216） | ✅ PASS |
