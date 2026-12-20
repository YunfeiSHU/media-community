# REQ-9.3: Web 端 Shaka Player（DASH `.mpd` + ClearKey EME）协议分支与 WebVTT 多雪碧图预览

- **阶段**: Phase 9 — 点播链路生产级对齐
- **状态**: Completed (`a4f62fc`)
- **负责人**: Master (Antigravity) 规划与验收 / Worker (DeepSeek Harness `13276d5b-cb6a-44d2-86f4-c06e51277161`) 实现
- **涉及服务**: `web/apps/portal`

## 1. 背景与差距

1. **前端仅消费 HLS `master.m3u8`**：后端 Shaka Packager 已产出同一份 CMAF 切片的 `manifest.mpd` + `master.m3u8`，但 Web 端只走 `hls.js` 消费 `.m3u8`，尚未按浏览器能力分支用 Shaka Player 消费 `.mpd`（含 ClearKey EME 解密与平滑 ABR 切档）。
2. **雪碧图仅支持单张 10×6 网格**：`SpritePreview.tsx` 目前只按固定 `10x6` 切单张 `sprite.jpg`，无法解析 `sprites.vtt` 并按 hover 时间点按需加载对应分页 `sprite_%02d.jpg` 与 `#xywh=` 精准裁切。

## 2. 技术设计

### 2.1 点播播放协议选型与 DASH URL 解析
- `web/apps/portal/src/lib/streamUrl.ts`：
  - 扩展 `VodManifestLike` 支持 `dashManifestPath?: string`；
  - 新增 `resolveVodDashUrl(video, dashLines)`：优先映射 `video.dashManifestPath`（如 `/vod-media/<id>/cmaf/manifest.mpd` → `/minio-vod/vod-media/<id>/cmaf/manifest.mpd`），其次映射 `dashLines` 中的 `.mpd` 地址。
- 新增纯函数模块 `web/apps/portal/src/utils/vodPlaybackProtocol.ts`：
  - `selectVodPlaybackSource({ dashUrl, hlsUrl, shakaSupported, preferNativeHls })`：
    - 若 `preferNativeHls`（Safari / iOS 原生 HLS 且无 MSE）且 `hlsUrl` 非空 → 选 `hls`；
    - 否则若 `shakaSupported` 且 `dashUrl` 非空 → 选 `dash`（Shaka Player）；
    - 否则若 `hlsUrl` 非空 → 选 `hls`（hls.js）；
    - 否则返回 `{ streamType: 'hls', url: '' }`。
  - 提供 Shaka ClearKey 配置与请求 URL 构造辅助函数 `buildShakaClearKeyConfig(drmConfig)`：
    - 目标服务器 `/drm/v1/clearkey?video_id=<videoId>&play_token=<playToken>`（同时在 request filter 附加 `X-Video-ID` / `X-Play-Token` 头，完全兼容 `drm-license` HTTP 契约）；
    - 提供 `mapShakaVariantTracksToLevels(tracks)` 将 Shaka VariantTrack 列表映射为统一 `HlsLevelInfo[]`（按 height/bandwidth 去重排序），复用现有清晰度菜单与状态展示。

### 2.2 `PlayerStage.tsx` 集成 Shaka Player 内核
- `streamType` 类型扩展为 `'auto' | 'flv' | 'hls' | 'dash' | 'mp4'`（`auto` 识别 `.mpd` → `'dash'`）。
- 已预装 `shaka-player`（位于 `web/apps/portal/package.json`）。
- 当 `resolvedStreamType === 'dash'` 时：
  - 校验 DRM 场景下 `drmPlayToken` 非空（空则 fail-closed 报错）；
  - 初始化 `shaka.polyfill.installAll()`、`shaka.Player.isBrowserSupported()`，创建 `new shaka.Player()` 并 `await player.attach(video)`；
  - 启用 DRM 时通过 `player.configure({ drm: { servers: { 'org.w3.clearkey': licenseUrl } } })` + `networkingEngine.registerRequestFilter` 注入 `X-Video-ID` / `X-Play-Token`；
  - 加载 `manifest.mpd` 后读取 `player.getVariantTracks()` 通知 `onHlsLevelsChange`，监听 `adaptation` / `variantchanged` 通知 `onActiveLevelChange`；
  - 清晰度切换：选择 `auto` 时 `player.configure({ abr: { enabled: true } })`；手动选档位时 `player.configure({ abr: { enabled: false } })` + `player.selectVariantTrack(targetTrack, false)`（不清空缓冲平滑切换）；
  - 监听 `error` 事件：区分 DRM 许可/解密错误与网络/解析错误，输出清晰中文报错，卸载时安全 `await player.destroy()`。
- `VodPlayerPage.tsx`：
  - 使用 `resolveVodDashUrl` + `resolveVodHlsUrl` + `selectVodPlaybackSource` 自动分支 `dash`（Shaka）或 `hls`（hls.js），并在播放器顶部状态标签中清晰显示当前协议（如 `DRM · DASH · 自适应 ABR · 1080P` 或 `HLS · 1080P`）。

### 2.3 WebVTT 多雪碧图解析与按需加载
- 新增纯函数模块 `web/apps/portal/src/utils/spriteVtt.ts`：
  - `SpriteVttCue { startSec, endSec, imageUrl, x, y, w, h }`；
  - `parseSpriteVtt(vttText: string, vttUrl: string): SpriteVttCue[]`：解析 `HH:MM:SS.mmm --> HH:MM:SS.mmm`（及 `MM:SS.mmm`）与 `<file>#xywh=x,y,w,h`，相对路径基于 `vttUrl` 解析；
  - `findSpriteCueAtTime(cues: readonly SpriteVttCue[], timeSec: number): SpriteVttCue | null`（支持首尾边界钳位）；
  - `isSpriteVttUrl(url: string): boolean`。
- 更新 `SpritePreview.tsx` 与 `PlayerStage.tsx`：
  - `SpritePreviewProps` 新增可选 `timeSec?: number`（`PlayerStage` 在进度条 hover 时传入真实 `hoverTime`）；
  - 当 `isSpriteVttUrl(spriteUrl)` 时，拉取并缓存 `.vtt` 解析结果，按 `timeSec` 查 cue，仅按需加载该 cue 指向的 `sprite_XX.jpg` 并用 `drawImage(img, cue.x, cue.y, cue.w, cue.h, ...)` 渲染；
  - 当 `spriteUrl` 为旧版 `.jpg` 时完整兼容原有单张 10×6 雪碧图渲染逻辑。

## 3. 验收标准与测试清单

- `cd web/apps/portal && npm run typecheck && npm test && npm run build` 全部通过：
  - `src/test/vodPlaybackProtocol.test.ts`：覆盖 `resolveVodDashUrl`、Chrome/MSE 优先 DASH、Safari 原生优先 HLS、无 MPD 降级 HLS、Shaka ClearKey 配置与 track 映射；
  - `src/test/spriteVtt.test.ts`：覆盖标准 WebVTT 解析、多张 `sprite_01.jpg`/`sprite_02.jpg` 相对 URL 解析、时间点命中与边界钳位、非法行容错。
