# REQ-2.1：`live-ctrl` 集成 LiveKit 连麦管理与 Egress 混流

- **所属阶段**：阶段 2（超低延迟连麦 + 高并发弹幕与礼物系统）
- **关联主文档**：[01 架构设计](../../01-architecture.md) / [03 微服务边界规范](../../03-service-boundaries-and-specs.md) / [06 研发路线图](../../06-local-dev-and-roadmap.md)
- **状态**：已验收（`deepseek-harness` ACP `8aac4de0` 开发，Antigravity 审查验收）
- **Git Commit**：`feat(req-2.1): integrate LiveKit link-mic management and Egress mixing into live-ctrl`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
为支撑 2~9 人超低延迟（`< 500ms`）连麦 / PK，同时让 10万+ 普通观众低成本通过 CDN 观看，`live-ctrl` 需集成 LiveKit 房间控制、RTC Access Token 签发、麦位人数限制/禁麦/踢人管控、LiveKit Webhook 同步，以及 **LiveKit Egress 云端合流转推 RTMP 至 SRS**。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：在 `pkg/media/livekit/` 实现 LiveKit 客户端封装（JWT Access Token HS256 签发、RoomComposite Egress 启动/停止参数构造、踢人/静音接口、LiveKit Webhook JWT 校验），支持注入真实 Twirp HTTP Endpoint 或内存测试桩。
- [ ] **AC-2**：`app/live-ctrl` 实现 `StartLinkMic`（校验主播/LIVE 状态、创建 LiveKit 房间、启动 Egress 混流推回 SRS RTMP 地址、签发主播 RTC Token、状态流转为 `ROOM_STATUS_LINK_MIC`）。
- [ ] **AC-3**：实现 `JoinLinkMic`（校验麦位人数上限 `max_mic_slots`、幂等防重复占坑、麦位满返回 `ERROR_REASON_MIC_SLOT_FULL`、签发嘉宾 RTC Token）与 `LeaveLinkMic`（支持主播踢人/静音、全部嘉宾下麦后自动停止 Egress 并恢复 `ROOM_STATUS_LIVE`）。
- [ ] **AC-4**：实现 `OnLiveKitWebhook`（处理 `participant_left` / `egress_ended` 同步麦位与混流状态）并在 `service/live.go` 完整暴露 4 个 RPC。
- [ ] **AC-5**：`pkg/media/livekit` 与 `app/live-ctrl` 单元测试覆盖正常流转、麦位满拒绝、权限越权拦截、Egress 启动/停止及 Webhook 同步，全库 `golangci-lint` 与 `go test -race ./...` 通过。

### 1.3 架构边界与红线约束
- **MUST DO**：普通观众不发 LiveKit Token；连麦最大人数受 `max_mic_slots`（默认 8，上限 9）严格保护；Egress 合流目标必须是 SRS 推流地址。
- **MUST NOT**：`live-ctrl` 严禁处理弹幕聊天广播；严禁在日志中明文打印 `api_secret` 或完整 RTC Token。

---

## 2. 方案设计（Technical Design）

### 2.1 接口与状态流转
```text
ROOM_STATUS_LIVE --(StartLinkMic: Egress -> SRS RTMP)--> ROOM_STATUS_LINK_MIC
  ├─ JoinLinkMic: len(active_mic_uids) < max_mic_slots -> append guest + issue RTC token
  ├─ LeaveLinkMic(mute_only=true): 通知 LiveKit MutePublishedTrack
  └─ LeaveLinkMic(mute_only=false): remove target_uid; 若无嘉宾且停播连麦 -> StopEgress -> ROOM_STATUS_LIVE
```

### 2.2 模块设计
- `pkg/media/livekit/client.go`：
  - `IssueAccessToken(apiKey, apiSecret, roomName, identity string, canPublish bool, ttl time.Duration) (string, error)`（标准 LiveKit JWT claims: `iss`, `sub`, `exp`, `video: { roomJoin: true, room: ..., canPublish: ..., canSubscribe: true }`）
  - `RoomController` 接口 + `HTTPClient` 实现（Twirp JSON POST `/twirp/livekit.RoomService/*` 与 `/twirp/livekit.Egress/*`）
- `app/live-ctrl/internal/biz/linkmic.go`（与 `live.go` 共用 `LiveUsecase`）：
  - 实现 `StartLinkMic`、`JoinLinkMic`、`LeaveLinkMic`、`OnLiveKitWebhook`
- `app/live-ctrl/cmd/live-ctrl/wire.go` 更新绑定 `LiveKitController`，重新生成 `wire_gen.go`。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单（由 `deepseek-harness` 会话 `8aac4de0-6ad7-48f9-9c7d-8ca986ded53d` 交付）
- `pkg/media/livekit/client.go` & `client_test.go`：实现 LiveKit HS256 JWT Access Token 签发/校验、Webhook Body SHA256 JWT 验签以及基于 Twirp HTTP API 的 `RTCController`（支持 `CreateRoom`、`StartRoomCompositeEgress`、`StopEgress`、`MuteParticipant`、`RemoveParticipant`）。
- `app/live-ctrl/internal/biz/linkmic.go` & `linkmic_test.go`：扩展 `LiveUsecase` 实现 `StartLinkMic`（Egress 推回 SRS RTMP）、`JoinLinkMic`（麦位上限 9 人与幂等占槽）、`LeaveLinkMic`（静音/踢人与自动停混流）及 `OnLiveKitWebhook`。
- `app/live-ctrl/internal/{biz/live.go,data/live_repo.go,service/live.go}` & `cmd/live-ctrl/{wire.go,wire_gen.go}`：补齐 Wire 依赖注入与 gRPC/Webhook 暴露。

### 3.2 代码审查结论
- 麦位上限与主播越权校验严密；Token 与 `api_secret` 零明文日志输出；`wire_gen.go` 与全库 Lint 零警告。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `pkg/media/livekit`：5 个测试套件（`TestIssueAndVerifyAccessToken`、`TestIssueAccessTokenValidationAndExpiry`、`TestVerifyWebhookToken`、`TestHTTPClientTwirpEndpoints`、`TestHTTPClientErrorsAndIssueToken`）全部 PASS。
- `app/live-ctrl/internal/biz`：7 个测试（含 `TestStartLinkMic`、`TestJoinLinkMicCapacityAndIdempotency`、`TestLeaveLinkMicMuteAndStopEgress`、`TestOnLiveKitWebhookSync` 及阶段 1 回归用例）全部 PASS。

### 4.2 回归测试结果
- `golangci-lint run ./...`：`0 issues.`。
- `go test -race ./...`：全库 10 个 Go 测试包全部 PASS。

### 4.3 验收结论
AC-1 ~ AC-5 全部满足，予以验收通过。
