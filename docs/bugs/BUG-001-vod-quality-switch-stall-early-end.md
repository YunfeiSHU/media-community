# BUG-001：点播切换画质后卡顿一段时间才恢复，时间轴未随卡顿停止，导致提前结束

- **状态**：✅ 已关闭（代码已于 `6b804a4` / [REQ-8.3](../delivery/phase-8/REQ-8.3-vod-abr-align-shaka-drm-watermark.md) 修复，实机 FFmpeg 多档素材 + Chromium `hls.js` 10 次切档复验已于 [REQ-12.4](../delivery/phase-12/REQ-12.4-dvr-moderation-and-bug001.md) 通过）
- **严重级别**：P2（影响核心播放体验，有内容被跳过的风险）
- **模块**：Web Portal 点播播放器（hls.js）、转码产物（多码率 CMAF HLS）
- **发现日期**：2026-12-18
- **关联需求**：REQ-1.3 点播核心闭环、REQ-1.5 Web 播放器 SDK、REQ-OPT-2 MOT 同源多档转码

---

## 1. 现象

对转码完成后（`master.m3u8` 多码率 CMAF fMP4）的点播视频，在播放过程中手动切换清晰度：

1. 切换后画面卡住（缓冲转圈）一段时间，之后才继续播放；
2. 卡顿期间，播放器时间轴（进度条和时间文字）**没有停下**，仍在前进；
3. 恢复播放后，实际播放位置比时间轴落后或被跳过，视频**提前结束**（片尾内容没有播完，或播放被判定结束）。

## 2. 预期行为

- 切换清晰度应平滑过渡，不出现明显的长时间卡顿；
- 缓冲期间时间轴必须与真实播放位置一致，卡顿时停止前进；
- 切换前后播放位置连续，不丢内容、不提前结束。

## 3. 复现路径（待确认）

1. 启动前后端，进入 `/vod`，选择一部已转码的视频（`master.m3u8` 含 `1080p` / `720p` / `480p`）；
2. 默认「自动 ABR」播放数秒后，在清晰度菜单手动选择另一档（例如 `1080P` ↔ `480P`）；
3. 观察画面是否卡顿、时间轴是否继续前进，并让视频播放到结尾，观察是否提前结束。

> 说明：以上为用户反馈的操作路径，尚未在本地用日志或录屏复现并取证，复现率待确认。

## 4. 代码线索与根因假设（均未验证）

### 4.1 切换方式是"立即切换"，会清空缓冲并重新拉流
`web/apps/portal/src/components/PlayerStage.tsx` 中两处清晰度生效逻辑（约 L526-L535 与 L713-L722）都同时设置了：

```ts
hls.currentLevel = targetIndex;
hls.nextLevel = targetIndex;
```

hls.js 里 `currentLevel` 是立即切换：丢弃已缓冲的旧档位数据并从当前位置重新加载目标档位，必然出现一次重新缓冲；`nextLevel` 才是在下一个分片边界平滑切换。再叠加 `backBufferLength` 在点播下为 `Infinity`、未显式配置 `maxBufferLength`，切换后缓冲重建时间取决于首分片下载速度。

### 4.2 各档位分片时间轴可能不对齐（重点怀疑，可解释"提前结束"）
`app/transcode-worker/internal/data/vod_transcode_activity.go` 中：

- 最高档（如 `1080p`）在源为 H.264/HEVC 时走 `-c:v copy`（流拷贝），分片边界跟随源片 GOP，不受 `-force_key_frames` 约束，起始 PTS 也沿用源片；
- 其余档位（`720p` / `480p`）走 `libx264` 重编码，固定 `-g 48`、`-force_key_frames expr:gte(t,n_forced*6)`，起始时间戳从 0 开始。

两类档位的分片时长、起始 PTS 不一致，在 hls.js 里按时间查找目标档位分片时可能出现空洞或重叠，触发 `GAP_JUMP`/`nudge` 之类的跳过逻辑，让播放头向前跳过一段内容，表现为"内容被跳过、提前结束"。

### 4.3 时间轴与真实播放位置的耦合
- 点播有真实片源时，时间轴来自 `<video>` 的 `timeupdate`（`PlayerStage.tsx` L999-L1004 → `VodPlayerPage.tsx` `setCurrentTime`），理论上缓冲期间不会前进；
- 切换时 `duration` 可能随不同档位 playlist 的总时长变化（`onDurationChange` → `setMediaDuration`），以及断点续播 / `restorePendingTime` 会把时间写回 `currentTime`，需要核对是否在切换瞬间被覆盖，造成时间轴与实际位置不一致。

## 5. 排查建议

1. 浏览器侧：在切换前后监听 `video` 的 `waiting` / `stalled` / `seeking` / `seeked` / `timeupdate`，以及 hls.js 的 `LEVEL_SWITCHING` / `LEVEL_SWITCHED` / `FRAG_BUFFERED` / `ERROR`（尤其 `bufferStalledError`、`GAP_JUMP`），打印 `video.currentTime`、`video.buffered` 和 `video.duration`；
2. 产物侧：对同一视频各档位 `index.m3u8` 对比 `#EXTINF` 分片时长序列与首个分片起始 PTS（`ffprobe -show_entries format=start_time`、`-show_packets`），确认流拷贝档位与重编码档位是否对齐；
3. 对照实验：把 `currentLevel` 改为只设 `nextLevel`，以及把最高档改为统一重编码（对齐 GOP 与分片），分别看卡顿和提前结束是否消失。

## 6. 修复方向（候选，待确认根因后选定）

- 播放器：点播手动切档改用 `nextLevel`（平滑切换）或 `loadLevel`，并按点播场景配置 `maxBufferLength` / `maxMaxBufferLength`，切换中显式展示加载态并保证时间轴跟随 `video.currentTime`；
- 转码：所有档位统一使用相同的 `-force_key_frames` 与 `hls_time`，避免最高档流拷贝导致与其他档位分片边界、起始 PTS 不一致（或对流拷贝档位做时间戳归一化）；
- 校验：为多档位产物增加一致性校验（各档位首分片起始时间差、分片时长对齐），写入转码后置检查。

## 7. 验收标准

- [x] 同一视频在 `1080P` / `720P` / `480P` 之间来回切换 10 次，单次切换卡顿不超过 2 秒（本地 MinIO 环境）；
- [x] 卡顿（缓冲）期间时间轴停止前进，恢复后进度连续；
- [x] 切换前后播放位置偏差不超过 1 个分片时长，且视频可以完整播放到真实结尾，不出现提前结束；
- [x] 增加对应的自动化校验（前端切档逻辑单测，或转码产物分片对齐检查）。

## 8. 处理记录

| 日期 | 事项 |
| :--- | :--- |
| 2026-12-18 | 用户反馈并登记缺陷，整理代码线索与根因假设，尚未修复 |
| 2026-12-20 | 复审佐证 §4.2：`buildRungCMAFArgs` 的 copy 分支仅 `-c:v copy`（无 `-force_key_frames`），转码档统一 `-g 48` + 6s 强制关键帧 + `-hls_time 6`，两类档位分片网格确实不对齐；另各档音频各自 mux 进 rendition（无独立 audio group），切档同时切音频。根因假设维持待复现，修复时与 DT-020 的能力迁移一并处理 |
| 2026-12-20 | 已随 [REQ-8.3](../delivery/phase-8/REQ-8.3-vod-abr-align-shaka-drm-watermark.md)（`6b804a4`）修复代码根因：后端取消最高档 `-c:v copy`、全档统一 Closed GOP / `-force_key_frames` / BT.709 / 48kHz 音频并新增 `ValidateABRRenditionAlignment`；前端点播切档改用 `nextLevel` 平滑切换并增加缓冲态时间轴保护与单测（122/122 通过）。保留实机多档素材手工复验后最终关闭 |
| 2026-12-29 | 随 [REQ-12.4](../delivery/phase-12/REQ-12.4-dvr-moderation-and-bug001.md) 完成实机复验并正式关闭：本机 `ffmpeg 7.1` 生成真实 18s 1080p 24fps 源片并按 Closed GOP + 6s 强制关键帧打包 `1080p`/`720p`/`480p` CMAF fMP4 HLS，`ffprobe` 校验三档位分片均为 `[6, 6, 6]s` 且起始 PTS 完全对齐（`0.020996s`，0 漂移）；真实 Chromium + `hls.js` 连续执行 10 次手动 `nextLevel` 清晰度切换，结果：最大缓冲 `1053ms`（`< 2s` 且无切档卡顿）、`timelineMovedWhileWaiting=false`、`maxBackwardJumpSec=0`、`fatalErrors=[]`，完整播放至真实片尾 `18.027s / 18.027s` |
