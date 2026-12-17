# REQ-3.2：服务端暗水印注入与前端 `MutationObserver` 动态明水印

- **所属阶段**：阶段 3（严格版权保护 + 多云 CDN 智能调度 + 审核合规）
- **关联主文档**：[04 版权与 Web 兼容规范](../../04-drm-security-and-cdn.md) / [06 研发路线图](../../06-local-dev-and-roadmap.md) / [07 UI 设计规范](../../07-ui-design-spec.md)
- **状态**：已验收（`deepseek-harness` ACP `b98a2793` 开发，Antigravity 审查验收）
- **Git Commit**：`feat(req-3.2): add forensic blind watermark and MutationObserver dynamic watermark guard`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
即便经过 DRM 加密，用户仍可通过手机翻拍或系统录屏泄露内容。必须落地第三层版权防线（双水印）：
1. **服务端视频盲/暗水印**：在转码或混流环节把不可见溯源种子/批次嵌入视频帧及元数据，发生盗录时可逆向提取溯源；
2. **Web 前端动态漂移明水印（`z-20` 层）**：以低透明度在画面上方随机漂移绘制 `脱敏 UID + 时间戳`，并挂载 `MutationObserver` 守护节点；一旦用户通过 DevTools 删除、隐藏、透明化或覆盖水印节点，立即暂停播放并上报风控事件。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：在 `app/transcode-worker/internal/biz/` 与 `data/` 增加数字盲水印载荷编码器 `BlindWatermarkPayload`（支持 64-bit 溯源载荷编码/校验提取 + FFmpeg `drawtext`/频域微扰滤镜 + `-metadata comment=...` 溯源签名），并在真实 FFmpeg 测试中验证暗水印视频产出与元数据提取校验。
- [ ] **AC-2**：在 `web/packages/player-sdk/src/watermark.ts` 实现 `DynamicWatermarkGuard`（对应 `z-20` 层，`pointerEvents: 'none'`）：
  - 定时按 `driftIntervalMs` 随机漂移绘制 `displayText`（如 `u-****-1 18:00:00`），默认低透明度 `0.15 ~ 0.25`；
  - 支持注入抽象 `DomObserverAdapter` / `WatermarkNodeLike`（无需真实浏览器即可单测）：实时监控水印节点与 Canvas 属性（`remove`、`display: none`、`visibility: hidden`、`opacity === '0'`、`zIndex` 篡改）；
  - 一旦检测到篡改，立即触发 `onTamperDetected`（自动暂停 `UnifiedMediaPlayer` 并上报风控回调），支持重建恢复或锁定播放。
- [ ] **AC-3**：导出 `watermark.ts` 至 `web/packages/player-sdk/src/index.ts`，并分别在 Go 和 TS 端完成全面单元测试与回归测试。

### 1.3 架构边界与红线约束
- **MUST DO**：水印层严格位于 `z-20`（`z-10` 视频之上、`z-30` 弹幕之下）；明水印文本严禁展示完整手机号或未脱敏明文 UID；篡改检测触发后必须暂停播放。
- **MUST NOT**：严禁把明水印做成可被 CSS 轻易遮挡或无守护的普通静态文本 `<div>`。

---

## 2. 方案设计（Technical Design）

### 2.1 双端协同设计
- **Go 端 (`app/transcode-worker/internal/biz/watermark.go`)**：
  - `EncodeForensicTag(seed, batchID)` -> 带 CRC32 校验的 16 进制盲水印标签；
  - `VerifyForensicTag(tag)` -> 校验完整性；
  - `BuildBlindWatermarkFilter(tag)` -> FFmpeg 微扰频域/极低透明度不可见像素水印滤镜链。
- **Web 端 (`web/packages/player-sdk/src/watermark.ts`)**：
  - `WATERMARK_Z_INDEX = Z_INDEX.WATERMARK` (`20`)；
  - `DynamicWatermarkGuard`：集成 `TimerScheduler` 漂移重绘 + `DomMutationObserver` 防篡改守护。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单（由 `deepseek-harness` 会话 `b98a2793-643b-4ba0-9936-8eb6030dbb4a` 交付）
- `app/transcode-worker/internal/biz/watermark.go` & `watermark_test.go`：实现带 CRC32 IEEE 校验和与 64-bit FNV-1a TraceID 的数字盲水印编解码 `EncodeForensicTag` / `VerifyForensicTag`、`BuildBlindWatermarkFilter` 及真实 FFmpeg 注入 + `ffprobe` 提取往返测试。
- `app/transcode-worker/internal/data/ffmpeg_packager.go`：接入规范化盲水印滤镜与 `-metadata comment=wm:<tag>` 写入。
- `web/packages/player-sdk/src/watermark.ts` & `src/index.ts`：实现 `DynamicWatermarkGuard`（`z-20` 层、透明度夹紧 `0.08~0.35`、随机漂移重绘、`maskUserId` 脱敏、`MutationObserver` 7 种篡改检测与自动暂停 `UnifiedMediaPlayer`）。
- `web/packages/player-sdk/test/watermark.test.ts`：新增 4 个测试套件 11 个单元测试用例。

### 3.2 代码审查结论
- 暗水印 CRC32 校验防篡改严格，实测 FFmpeg + FFprobe 真实元数据提取往返成功；明水印严格遵循 `z-20` 规范且篡改立即触发暂停播放。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试与回归测试结果
- `golangci-lint run ./...`：`0 issues.`。
- `go test -race ./...`：全库 14 个 Go 测试包（含 `TestRealFFmpegBlindWatermarkMetadataRoundTrip`）全部 PASS。
- `cd web && npm run typecheck && npm test`：15 suites / 92 tests 全部 PASS。

### 4.2 验收结论
AC-1 ~ AC-3 全部满足，予以验收通过。
