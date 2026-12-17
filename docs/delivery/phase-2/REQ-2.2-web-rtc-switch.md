# REQ-2.2：Web 端 CDN ↔ LiveKit 连麦平滑切换

- **所属阶段**：阶段 2（超低延迟连麦 + 高并发弹幕与礼物系统）
- **关联主文档**：[01 架构设计](../../01-architecture.md) / [06 研发路线图](../../06-local-dev-and-roadmap.md) / [07 UI 设计规范](../../07-ui-design-spec.md)
- **状态**：已验收（`deepseek-harness` ACP `7ab672dc` 开发，Antigravity 审查验收）
- **Git Commit**：`feat(req-2.2): add Web CDN-to-LiveKit RTC switcher and PK helpers via deepseek-harness`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
普通观众进入直播间默认通过低成本 CDN 拉流（HTTP-FLV / LL-HLS，2~6s 延迟）。当观众申请上麦通过时，Web 端需在 **1 秒内**无缝销毁/静音 CDN 拉流实例并接入 LiveKit WebRTC 房间（`< 500ms` 双向互动）；下麦或被主播踢出时，自动断开 WebRTC 释放麦克风/摄像头轨道并平滑回切至 CDN 拉流。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：在 `web/packages/player-sdk/src/` 新增 `rtc-switcher.ts`（`LiveRtcSessionController`），管理 `cdn` ↔ `switching-to-rtc` ↔ `rtc` ↔ `switching-to-cdn` 状态机与 `< 1000ms` 切换耗时统计/超时保护。
- [ ] **AC-2**：封装抽象 `LiveKitRoomDriver`（可注入真实 `livekit-client` Room 实例或无 DOM 测试桩），支持 `connect(url, token)`、本地音视频轨发布/静音 `setMicrophoneEnabled`、远端参与者轨道管理与 `disconnect()` 彻底释放轨道资源。
- [ ] **AC-3**：结合 `docs/07-ui-design-spec.md` 第 1、3 节设计连麦 PK 视图状态模型（`z-40` 层）：双阵营 PK 能量进度条比例计算（主方 `#E11D48` vs 客方 `#06B6D4`）、倒计时、连麦席位列表（最多 9 位）与 `prefers-reduced-motion` 动效降级标记。
- [ ] **AC-4**：若加入 LiveKit 失败或超时，自动回滚恢复 CDN 播放并触发清晰 Error 事件（不造成黑屏死锁）。
- [ ] **AC-5**：编写完整单元测试并保持 `REQ-1.5` 全量测试回归通过。

### 1.3 架构边界与红线约束
- **MUST DO**：上麦切换期间暂停并释放 CDN `UnifiedMediaPlayer` 实例避免双路音频啸叫/回声；下麦必须停止本地媒体轨道（`track.stop()`）并销毁 RTC Room。
- **MUST NOT**：普通观众未上麦时绝不允许提前建连 LiveKit WebSocket。

---

## 2. 方案设计（Technical Design）

### 2.1 状态流转设计
```text
mode: 'cdn' (UnifiedMediaPlayer 播放 CDN 流)
  │
  ▼ switchToRtc({ wsUrl, token, roomName })
mode: 'switching-to-rtc'
  ├── 1. 暂停/卸载 CDN 播放器 (保留 StreamSource 以便下麦秒回)
  ├── 2. LiveKitDriver.connect(wsUrl, token) + 发布本地麦克风/摄像头
  ├── 成功 -> mode: 'rtc' (记录 switchDurationMs)
  └── 失败/超时 -> 自动回滚至 CDN 恢复播放 + 派发非致命切麦失败事件
  │
  ▼ switchToCdn()
mode: 'switching-to-cdn'
  ├── 1. 停止本地轨道 & LiveKitDriver.disconnect()
  └── 2. 重新加载并 play() CDN StreamSource -> mode: 'cdn'
```

### 2.2 文件规划
- `web/packages/player-sdk/src/rtc-switcher.ts`：`LiveRtcSessionController`、`LiveKitDriver` 抽象、PK 能量条状态计算 `computePkProgress`。
- `web/packages/player-sdk/src/index.ts`：导出 `rtc-switcher` 全部 API 与类型。
- `web/packages/player-sdk/test/rtc-switcher.test.ts`：全面覆盖正反路径、回滚防黑屏、轨道清理与 PK 能量条计算。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单（由 `deepseek-harness` 会话 `7ab672dc-9803-44af-a9f5-0e16489ced46` 交付）
- `web/packages/player-sdk/src/rtc-switcher.ts`：实现 `LiveKitRoomDriver` 无 DOM 适配器、`LiveRtcSessionController`（CDN ↔ RTC 切换状态机、1000ms 超时与失败自动回滚 CDN 防黑屏、下麦停止本地轨道释放资源）及 PK 能量条计算 `computePkProgress`（主方 `#E11D48` / 客方 `#06B6D4`、`z-40` 层、9 席位上限）。
- `web/packages/player-sdk/src/player.ts` & `src/index.ts`：扩展播放器衔接导出与完整类型导出。
- `web/package.json`：更新 `test` 脚本以批量运行 `packages/*/test/*.test.ts`。
- `web/packages/player-sdk/test/rtc-switcher.test.ts`：新增 3 个测试套件 20 个测试用例。

### 3.2 代码审查结论
- 切换过程先暂停/卸载 CDN 播放器防止双路回声，失败/超时自动回滚恢复 CDN；下麦彻底停止本地轨道；`prefers-reduced-motion` 标记完整。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `cd web && npm run typecheck`：`tsc -p tsconfig.json --noEmit` 通过（0 错误）。
- `cd web && npm test`：9 suites / 68 tests 全部 PASS（含 REQ-1.5 48 用例 + REQ-2.2 20 用例）。

### 4.2 回归测试结果
- `go test -race ./...`：Go 全库 10 个测试包全部 PASS。

### 4.3 验收结论
AC-1 ~ AC-5 全部满足，予以验收通过。
