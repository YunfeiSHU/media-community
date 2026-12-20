# REQ-9.5 — 修复 1080p CUDA 32px 对齐显示 `1088P` 与 Shaka DASH 断点续播起播点回零缺陷

- **Status**: `Completed`
- **Owner**: Master (Antigravity) → Worker (DeepSeek Harness)
- **Origin**: `verify-e2e` 黑盒真机验收在 `EP04`（`vid_6ea99f8b5f29e1cc`）上捕获的 2 个真实运行态缺陷（3-Way Triage → Suspected App Bug）
- **Scope**:
  - 后端转码管线：`app/transcode-worker/internal/data/vod_transcode_activity.go` 及单测
  - 前端画质归一化与 Shaka 续播：`web/apps/portal/src/lib/qualityControl.ts`、`web/apps/portal/src/utils/vodPlaybackProtocol.ts`、`web/apps/portal/src/components/PlayerStage.tsx` 及单测

---

## 1. 缺陷复盘与根因确认

### Bug A：`1080p` 显示为 `1088P (1920×1088)`

1. **后端根因（已在本机 RTX 3050 实测验证）**：
   - `buildRungMP4CUDAArgs` 在启用 `overlay_cuda` 暗水印叠加后，FFmpeg 的 `overlay_cuda` 会输出 32px 垂直对齐的 `AVHWFramesContext`（`1920×1088`），而滤镜链元数据仍报告 `1920×1080`。
   - 后置 `scale_cuda=w=1920:h=1080:format=yuv420p` 在输入与目标同尺寸且同格式时，因默认 `passthrough=1` 触发短路直通，将 `1920×1088` 直接送入 `h264_nvenc` / `hevc_nvenc`，最终导致 `manifest.mpd` 中 `Representation` 写出 `width="1920" height="1088"`（而 720p/480p 因发生缩放未走 passthrough，保持了精准 `720`/`480`）。
   - 实测结论：将后置 `scale_cuda` 改为显式禁用 passthrough（`scale_cuda=w=1920:h=1080:format=yuv420p:passthrough=0` 或无显式 `scaleTarget` 时 `scale_cuda=format=yuv420p:passthrough=0`），`ffprobe` 输出 `width=1920, height=1080, coded_width=1920, coded_height=1080`（H.264 / HEVC 均适用）。
2. **前端根因（历史资产与行业 H.264 宏块对齐兼容）**：
   - 历史已转码资产（如 `EP04` 的 `manifest.mpd`）及业界常见 H.264 16px 宏块对齐流仍可能上报 `1920×1088`；
   - `qualityControl.ts` 与 `vodPlaybackProtocol.ts` 未对 H.264/CUDA 宏块对齐高 `1088` 做标准高度归一化，导致菜单项、右上角状态徽章和分辨率明细全部显示 `1088P` / `1920×1088`。

### Bug B：Shaka DASH 断点续播弹窗提示与实际起播点不一致

- **根因**：
  - `PlayerStage.tsx` 在 `<video>` 上注册了 `loadedmetadata` 监听器调用 `restorePendingTime` / `applyInitialPosition`；
  - 而在 `resolvedStreamType === 'dash'` 分支仅调用 `await player.load(src)`（未传第 2 参数 `startTime`）；
  - 当 Shaka 内部异步加载 init segment 触发 `loadedmetadata` 时，监听器抢先设置 `video.currentTime = 625` 并触发 `onInitialPositionApplied(625)` 弹出「已从上次观看位置 10:25 继续播放」Toast，随后 Shaka 内部 `Playhead` 按默认 `startTime = 0` 完成初始化，把起播位置重置回 `00:00`（实测 `00:01 / 24:59`）。

---

## 2. 技术方案与验收标准

### 2.1 后端（`app/transcode-worker`）

1. 修改 `app/transcode-worker/internal/data/vod_transcode_activity.go` 中的 `buildRungMP4CUDAArgs`：
   - 当 `useOverlay == true` 时，后置 `trailingScale` 必须追加 `:passthrough=0`：
     - 有 `scaleTarget` 时：`scale_cuda=<scaleTarget>:format=yuv420p:passthrough=0`
     - 无 `scaleTarget` 时：`scale_cuda=format=yuv420p:passthrough=0`
   - 保持无水印分支（`useOverlay == false`）的 `scale_cuda` 与 3 级降级逻辑（CUDA 零拷贝 → 半 GPU NVENC → CPU 软编）不受破坏。
2. 更新/补充 `app/transcode-worker/internal/data/req9_4_test.go`：
   - 校验带水印的 1080p / 720p CUDA 命令中包含 `:passthrough=0`；
   - 确认 `go test -race -count=1 ./app/transcode-worker/...` 全量通过。

### 2.2 前端画质高度归一化（`web/apps/portal`）

1. 在 `web/apps/portal/src/lib/qualityControl.ts` 新增并导出纯函数 `normalizeDisplayHeight(height: number): number`：
   - 对常见的 1080p 宏块/32px 对齐高度 `1088` 归一化为 `1080`（其它正高度保持 `Math.round(height)`，非正数返回 `0`）；
   - 确保以下所有画质展示与匹配链路保持一致：
     - `qualityLabelForHeight(1088)` → `'1080P'`
     - `formatResolution(1920, 1088)` → `'1920×1080'`
     - `buildQualityOptionsFromHlsLevels`（`id: '1080p'`, `label: '1080P'`, `detail: '1920×1080 · ...'`）
     - `buildQualityOptionsFromProfiles` / `resolveProfileForQuality`
     - `resolveHlsLevelIndex`：当用户手动点击 `'1080p'`（或 `'1080p_hevc'`、`'1920x1080'`）时，既能匹配原始 `height: 1080`，也能准确匹配上报 `height: 1088` 的轨道！
     - `formatActiveQualityStatus`：当 `activeLevel.height === 1088` 时输出 `自适应 ABR · 1080P` 或 `1080P · ...`。
2. 在 `web/apps/portal/src/utils/vodPlaybackProtocol.ts` 的 `mapShakaVariantTracksToLevels` 中：
   - 使用 `normalizeDisplayHeight` 归一化 Shaka 上报的 `height`（保留原始 `trackId` 以保证 `player.selectVariantTrack(targetTrack, false)` 精确命中），使 DASH 1088 轨道在全链路中呈现为 `1080p` / `1920×1080` 且可无缝手动切换。
3. 在 `web/apps/portal/src/test/qualityControl.test.ts` 与 `web/apps/portal/src/test/vodPlaybackProtocol.test.ts` 补充对应单测（覆盖 `1088 -> 1080P`、去重、手动切换 `1080p` 命中 `trackId` 等）。

### 2.3 前端 Shaka DASH 断点续播（`web/apps/portal`）

1. 在 `web/apps/portal/src/utils/vodPlaybackProtocol.ts` 新增并导出纯函数 `resolveShakaStartTime`（便于 `node --test` 单测覆盖）：
   ```ts
   export interface ShakaStartTimeInput {
     pendingResumeTime?: number | null;
     initialPositionSec?: number | null;
     initialSeekApplied?: boolean;
   }

   export interface ShakaStartTimeResolution {
     startTime?: number;
     source: 'pending' | 'initial' | 'none';
   }
   ```
   - 优先级：
     1. 若 `pendingResumeTime` 为有限正数（例如切换 CDN 线路保留当前进度），返回 `{ startTime: pendingResumeTime, source: 'pending' }`；
     2. 否则若 `!initialSeekApplied` 且 `initialPositionSec` 为有限正数（断点续播），返回 `{ startTime: initialPositionSec, source: 'initial' }`；
     3. 否则返回 `{ startTime: undefined, source: 'none' }`。
2. 修改 `web/apps/portal/src/components/PlayerStage.tsx`：
   - 当 `resolvedStreamType === 'dash'` 时，`handleLoadedMetadata` 不再抢先调用 `restorePendingTime` / `applyInitialPosition`（避免与 Shaka `player.load()` 竞争、避免提前弹出假 Toast）；
   - 在 Shaka 加载分支中：
     - 读取 `pendingResumeRef.current`（若 key 匹配 `currentResumeKey` 则取出并清空）与 `initialPositionRef.current` / `initialSeekKeyRef.current === currentResumeKey`，调用 `resolveShakaStartTime(...)` 得到 `{ startTime, source }`；
     - 调用 `await player.load(src, startTime)`（当 `startTime !== undefined` 时传给 Shaka 作为第 2 参数，否则仅传 `src`）；
     - `player.load` 成功后（且 `!cancelled && shakaPlayer === player`）：
       - 若 `startTime !== undefined && startTime > 0`：
         - 计算安全上界 `maxTime = Number.isFinite(video.duration) && video.duration > 0 ? Math.max(0, video.duration - 0.25) : startTime` 与 `clampedTarget = Math.min(startTime, maxTime)`；
         - 若 `clampedTarget > 0` 且当前 `video.currentTime` 与 `clampedTarget` 偏差超过 2 秒（兜底某些 Shaka/MSE 边缘情况），将 `video.currentTime = clampedTarget`；
         - 计算真实生效时间 `applied = Number.isFinite(video.currentTime) && video.currentTime > 0 ? video.currentTime : clampedTarget`；
         - 更新 `lastTimeRef.current = applied` 并调用 `onVideoTimeUpdateRef.current?.(applied)`；
         - 若 `source === 'initial'`，记录 `initialSeekKeyRef.current = currentResumeKey` 并调用 `onInitialPositionAppliedRef.current?.(applied)`（确保 Toast 仅在真实从续播点加载后弹出，且同一 `resumeKey` 只弹一次）。
   - 不破坏 HLS（`hls.js` / 原生 HLS）、FLV、MP4 原有的 `loadedmetadata` 续播逻辑。
3. 在 `web/apps/portal/src/test/vodPlaybackProtocol.test.ts` 补充 `resolveShakaStartTime` 的正向、优先级（`pending > initial`）、防重复（`initialSeekApplied: true`）及非法值（`0`/`NaN`/`-5`/`Infinity`）单测。

---

## 3. 验证与交付记录

- **后端单测**：`go test -race -count=1 ./app/transcode-worker/...` → **PASS**（3 个包全绿，含 `TestBuildRungMP4CUDAArgs` 的 `1080p` / `720p` / `height-only` `:passthrough=0` 断言）
- **前端检查与单测**：
  - `web/apps/portal` `npm run typecheck` → **PASS**（0 错误）
  - `web/apps/portal` `npm test` → **PASS**（149/149 全绿，含 `normalizeDisplayHeight`、`1088→1080` 去重/切轨及 `resolveShakaStartTime` 单测）
  - `verify-e2e.ps1` 门禁归档：`.tmp/req95-fix/summary.md`（`HealthStatus: PASS HTTP 200`、`TestStatus: PASS exit 0`、`MockWarnings: CLEAN (0)`、`AntiPatterns: CLEAN (0)`）
- **真机 E2E 复测（`verify-e2e`，`http://127.0.0.1:5173/vod/vid_6ea99f8b5f29e1cc`）**：
  1. 右上角状态徽章显示 `DRM · DASH · 自适应 ABR · 1080P`（无 `1088P`），画质菜单显示 `1080P` / `1920×1080 · H.264 · 6.93 Mbps`，手动切换 `1080P ↔ 720P ↔ 1080P` 均生效且持续播放；
  2. 初始后端断点 `00:17` 真实从 `00:17` 起播并推进；Seek 至 ~42% 触发 `PUT /api/v1/vod/history/vid_6ea99f8b5f29e1cc`（HTTP 200）持久化至 `10:45` 后整页重载，Toast 显示 `已从上次观看位置 10:45 继续播放`，Shaka 直接拉取 `v0_108` / `a0_108`（~648s）分片从 `10:47` 稳定推进至 `10:50 / 24:59`；
  3. 全程 0 控制台错误、0 个 4xx/5xx 失败请求、0 Mock 路由。
- **DSH Session**：`cc2ea8ba-e017-460c-ba7a-ce51b961d504`（Turn #1, 26/26 tools ok, 0 failed, context 87k/1049k）
- **Commit**：见 `git log` 最新 `REQ-9.5` 提交
