# REQ-12.3：前端 `@media/player-sdk` 单一真相源收敛与巨型文件模块化重构

- **所属阶段**：阶段 12（契约收敛、工程整洁度与质量债闭环）
- **规划锚点**：[docs/24 §五 REQ-12.3](../../24-platform-hardening-and-linkmic-optimization-plan.md)
- **当前状态**：✅ 已验收

---

## 一、需求评审与问题定位

此前 `web/apps/portal` 与 `web/packages/player-sdk` 存在显著的“双份内核”与巨型单文件技术债：

1. **SDK 与 Portal 逻辑割裂**：`web/apps/portal` 未复用 `@media/player-sdk` 的内核路由矩阵（`detectBrowserPlatform` / `selectPlayerKernel`）、CDN 故障切换控制器（`CdnFailoverController`）、统一 QoE 观测（`observePlayback`）、HLS 切档（`applyHlsQualitySwitch`）及直播暂停追帧（`pauseLivePlayback` / `resumeLivePlayback`），反而在 Portal 中维护了平行实现。
2. **巨型单文件难以维护**：`LiveRoomPage.tsx`（2,610 行）、`PlayerStage.tsx`（1,800+ 行）、`linkMicRtc.ts`（1,500+ 行）、`qualityControl.ts`（1,100+ 行）、`VodPlayerPage.tsx`（1,100+ 行）、`VodUploadStudioPage.tsx`（1,200+ 行）、`LinkMicStudioPage.tsx`（1,300+ 行）、`adapters.ts` / `api.ts` / `canvasScenes.ts` 均严重超过 800 行工程红线。

---

## 二、方案设计与实现清单

### 1. `@media/player-sdk` 单一真相源收敛

- `web/packages/player-sdk/src/qoe-reporter.ts`：扩展 `QoeWireEvent` 支持增量上报字段（`kind` / `event_id` / `play_ms`），收敛 `observePlayback(...)` 与 `PlaybackQoeVideoLike` 作为唯一 QoE 播放观测器。
- `web/packages/player-sdk/src/hls-quality.ts`：收敛 `applyHlsQualitySwitch`、`buildHlsPlayerConfig`、`buildClearKeyLicenseUrl` 等 HLS 切档与 ClearKey DRM 配置函数。
- `web/packages/player-sdk/src/live-edge.ts`：收敛 `pauseLivePlayback`、`resumeLivePlayback`、`resyncLiveHlsToEdge`、`isLiveHlsPlaybackStale` 等直播追帧逻辑。
- `web/packages/player-sdk/src/index.ts`：统一导出上述模块。
- `web/apps/portal/src/lib/playerSdkBridge.ts`：接入 `@media/player-sdk` 的 `detectBrowserPlatform`、`selectPlayerKernel` 与 `CdnFailoverController`，并在 `PlayerStage.tsx` 中统一消费；同时将 `playbackQoe.ts`、`hlsQualitySwitch.ts`、`livePlaybackControl.ts` 收敛为薄适配层，并保持 `node --test` 相对路径兼容。

### 2. Portal 巨型文件模块化拆分（全量 `<= 800` 行）

| 原巨型文件 | 拆分后主文件行数 | 拆出的高内聚子模块 |
| :--- | :---: | :--- |
| `LiveRoomPage.tsx`（2,610 行） | **797** | `components/live/{liveRoomHelpers.ts, LiveRoomHeader.tsx, LiveLinkMicBar.tsx, LiveGiftTray.tsx, LiveInteractSidebar.tsx, useLiveRoomAbr.ts, useLiveRoomRealtime.ts, useLiveRoomLinkMic.ts}` |
| `PlayerStage.tsx` | **779** | `components/player/{playerStageTypes.ts, shakaDashEngine.ts, hlsFlvEngines.ts, usePlayerPlaybackEffects.ts, PlayerViewport.tsx, PlayerOverlays.tsx, PlayerControls.tsx}` |
| `linkMicRtc.ts` | **762** | `lib/linkmic/{helpers.ts, remoteMediaOps.ts, captureOps.ts}`（完整保留单测依赖的内部契约） |
| `adapters.ts` / `api.ts` | **710 / 709** | `lib/fallbackSessions.ts`、`lib/apiTypes.ts`（保留 `QoeReportEvent` / `RoomQuality` 于 `api.ts` 以兼容契约脚本） |
| `VodPlayerPage.tsx` | **692** | `components/vod/{VodPlayerPanels.tsx, vodPlayerHelpers.ts}` |
| `VodUploadStudioPage.tsx` | **689** | `components/upload/{VodUploadFormPanels.tsx, VodUploadLibrarySidebar.tsx, vodUploadHelpers.ts}` |
| `LinkMicStudioPage.tsx` | **639** | `components/linkmic/{LinkMicStudioPanels.tsx, linkMicStudioHelpers.ts}` |
| `canvasScenes.ts` | **620** | `components/canvasLiveScene.ts` |
| `qualityControl.ts` | **50** | `lib/quality/{common.ts, vodQuality.ts, liveQuality.ts}` |

---

## 三、测试与验收结果

1. **行数红线扫描**：PowerShell 全量遍历 `web/apps/portal/src/**/*.{ts,tsx}`（排除 `test/` 与 `*.test.*`），**超过 800 行的文件数为 `0`**（最高为 `LiveRoomPage.tsx` 797 行）。
2. **新增单测**：
   - `web/packages/player-sdk/test/portal-kernel-exports.test.ts`：覆盖 `observePlayback`（TTFF、暂停/Seek 剔除、周期/结束刷写）、`hls-quality`（ClearKey URL 与切档）和 `live-edge`（延迟判定与暂停恢复）。
   - `web/apps/portal/src/test/playerSdkBridge.test.ts`：覆盖 PC Chromium / Safari VOD / Safari Live 路由矩阵与 `CdnFailoverController` 403 自动切线。
3. **全栈回归验证**：
   - `npm --prefix web run typecheck && npm --prefix web test`：**119/119 PASS**
   - `npm --prefix web/apps/portal run typecheck && npm --prefix web/apps/portal test`：**225/225 PASS**
   - `node scripts/check-proto-ts-contract.mjs`：**PASSED（53 messages, 238 fields verified）**
   - `npm --prefix web/apps/portal run build`（`tsc --noEmit && vite build`）：**构建成功（18.67s）**
   - `go vet ./... && go test -race -count=1 ./...`：**全库 100% PASS（含 `app/vod-edge` 与 `test/integration`）**
   - 真实 Go 服务 + Vite + Chromium Playwright E2E（`e2e/linkmic-pk-ui.spec.ts`）：**1 passed（12.1s）**，验证拆分后的直播间连麦/PK 渲染与 CDN↔RTC 切麦回滚链路零回归。
