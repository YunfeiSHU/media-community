# REQ-11.3：Web 端音视频连麦、PK 对战视图与 CDN ↔ RTC `< 1s` 平滑切麦

> **所属阶段**：阶段 11（多人连麦与 PK 完整业务闭环）  
> **状态**：✅ 已验收  
> **规划依据**：[docs/24 §三 REQ-11.3](../../24-platform-hardening-and-linkmic-optimization-plan.md#req-113web-端音视频连麦pk-对战视图与-cdn--rtc--1s-平滑切麦)

---

## 1. 背景与目标

在 `REQ-11.1` 与 `REQ-11.2` 完成连麦审批流、PK 状态机和 `<roomId>_mix` 无冲突混流底座后，Web 端仍存在三项体验缺口：

1. 主播控台（`LiveAnchorStudioPage.tsx`）缺少“开启/关闭连麦”、混流布局选择、待审批连麦申请队列与 PK 发起/接受/结束入口；
2. 直播间（`LiveRoomPage.tsx`）将 `<PlayerStage pk={undefined} />` 写死，未消费 `EnterLiveRoom.activePk` 与 `room_sys` 实时 PK 比分 / `stream_route_changed` 混流切线事件；
3. `linkMicRtc.ts` 仅支持纯音频连麦，且 `@media/player-sdk` 中的 `LiveRtcSessionController` 未在直播间接入真实的 `< 1s` CDN ↔ RTC 平滑切麦与失败自动回滚。

---

## 2. 核心变更

### 2.1 API 客户端、适配器与 Centrifugo 事件解析

- [web/apps/portal/src/lib/types.ts](../../../web/apps/portal/src/lib/types.ts)、[api.ts](../../../web/apps/portal/src/lib/api.ts)、[adapters.ts](../../../web/apps/portal/src/lib/adapters.ts)：补齐全部 10 个连麦审批与 PK REST 方法（`startLinkMic`、`stopLinkMic`、`applyLinkMic`、`listLinkMicApplications`、`approveLinkMic`、`rejectLinkMic`、`startPkBattle`、`acceptPkBattle`、`endPkBattle`、`getActivePkSession`），并同步水合 `LiveRoom.linkmicEnabled`/`mixSrsStream`/`linkmicLayout`、`LiveRoomSession.activePk` 与 `GiftResult.totalCents`；
- [web/apps/portal/src/lib/centrifugoClient.ts](../../../web/apps/portal/src/lib/centrifugoClient.ts)：新增 `parseStreamRouteChangedEvent`、`parsePkSystemEvent`（覆盖 `pk_invited` / `pk_started` / `pk_score_update` / `pk_settled` / `pk_cancelled`）与 `parseLinkMicSystemEvent`（覆盖 `linkmic_started` / `linkmic_stopped` / `linkmic_application_created` / `linkmic_application_decided`）。

### 2.2 音视频连麦与 `< 1s` CDN ↔ RTC 平滑切麦状态机

- [web/apps/portal/src/lib/linkMicRtc.ts](../../../web/apps/portal/src/lib/linkMicRtc.ts)：
  - 新增摄像头视频轨采集与释放（`setCameraEnabled`、`stopCamera`、`attachLocalVideo`、`attachRemoteVideo`），订阅并管理远端视频轨；下麦/关闭摄像头/断连时同时调用 `track.stop()` 与底层 `mediaStreamTrack.stop()` 彻底释放硬件；
  - 新增 `asLiveKitDriver()`，将 `LinkMicRtcController` 直接适配到 `@media/player-sdk` 的 `LiveKitDriver` 契约；
- [web/apps/portal/src/lib/liveRtcBridge.ts](../../../web/apps/portal/src/lib/liveRtcBridge.ts)：基于 `@media/player-sdk` 的 `LiveRtcSessionController`（默认超时 `1000ms`）封装 `createLiveRoomRtcBridge`，确保切麦前先静音并暂停/卸载 CDN 播放器（杜绝跨链路回声）、连接超时或失败自动回滚恢复 CDN 播放，并提供 `toLivePkOverlay`、`applyPkSystemEvent`、`applyStreamRouteToSession`；
- [pkg/media/livekit/client.go](../../../pkg/media/livekit/client.go)：`MuteParticipant` 大小写不敏感匹配 `MICROPHONE` 轨道，保证仅静音麦克风而不影响摄像头轨道与远端观测。

### 2.3 主播控台与直播间 UI 闭环

- [web/apps/portal/src/pages/LiveAnchorStudioPage.tsx](../../../web/apps/portal/src/pages/LiveAnchorStudioPage.tsx)：新增“连麦与 PK 控制”面板，支持布局选择（`grid` / `speaker` / `pk-split`）、一键开启/关闭连麦与混流地址展示、待审批申请队列（同意/拒绝）以及 PK 发起/接受/结束控台；
- [web/apps/portal/src/pages/LiveRoomPage.tsx](../../../web/apps/portal/src/pages/LiveRoomPage.tsx) & [operations.css](../../../web/apps/portal/src/styles/operations.css)：
  - 接入真实 `activePk` 倒计时与 Centrifugo 实时比分驱动 `<PlayerStage pk={livePkOverlay} />`（`z-40` 层 PK 能量条，支持 `prefers-reduced-motion`）；
  - 监听 `stream_route_changed` 无感切换普通观众 FLV/HLS 线路（`<roomId>` ↔ `<roomId>_mix`）；
  - 直播间内嵌连麦审批申请、`LiveRtcSessionController` `< 1s` 平滑切麦（自动抑制 CDN 拉流与回声、去重回滚提示）、音视频双轨画格与一键下麦恢复 CDN，同时完整保留 `/link-mic` 测试室入口。

---

## 3. 验收结果

| 检查项 | 命令 / 用例 | 结果 |
| :--- | :--- | :--- |
| Portal 新增单测 | `web/apps/portal/src/test/linkmicPkSwitch.test.ts`（10 路 API、适配器、Centrifugo 事件、`LiveRtcSessionController` 切麦/回滚、摄像头释放） | ✅ PASS（222/222） |
| Web SDK 与 `vod-edge` | `npm --prefix web run typecheck && test`、`node --test app/vod-edge/vod-fallback.test.cjs` | ✅ PASS（116/116、6/6） |
| Portal 生产构建 | `npm --prefix web/apps/portal run build` | ✅ PASS（零错误） |
| 真实服务 + Chromium Playwright 实机 E2E | [linkmic-pk-ui.spec.ts](../../../web/apps/portal/e2e/linkmic-pk-ui.spec.ts)（真实 `live-ctrl` + `interact` + `bff-web` + Vite + Chromium：建房开播 → PK 分屏开启 `_mix` 混流 → `egress_token` 403/200 → 未审批 403 → PK 邀请/接受/送礼 5200 分 → 直播间 `.pk-overlay` 实时渲染 → 观众申请与主播审批 → RTC 不可达 `< 1s` 自动回滚 CDN，0 页面异常） | ✅ PASS（1/1，9.5s） |
| 全仓 Go 与契约终验 | `buf lint`、`go vet ./...`、`go test -race -count=1 ./...`、`check-proto-ts-contract.mjs` | ✅ PASS |
