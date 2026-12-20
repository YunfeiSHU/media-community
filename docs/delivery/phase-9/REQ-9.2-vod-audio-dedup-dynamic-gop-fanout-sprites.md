# REQ-9.2: 音视频分离编码、动态 FPS GOP 对齐与 Temporal Parallel Fan-out（多雪碧图 + WebVTT）

- **阶段**: Phase 9 — 点播链路生产级对齐
- **状态**: Completed (`84bbccf`)
- **负责人**: Master (Antigravity) 规划与验收 / Worker (DeepSeek Harness `bff65c1e-9ae3-463e-93d5-7ad6de67c0b9`) 实现
- **涉及服务**: `app/transcode-worker`

## 1. 背景与差距

1. **音频重复编码**：Shaka 打包路径下，`packageWithShaka` 对 1080p/720p/360p 每一档都执行了 `-c:a aac -b:a 128k`，随后 Shaka 只从第 0 路提取音频，白费了 N-1 份音频编码 CPU，且纯静音视频会触发第 0 路音频缺失风险。
2. **GOP 硬编码 `-g 48`**：当前按 24fps 写死 `-g 48 -keyint_min 48`，遇到 25/30/60fps 源片时 GOP 时长偏离 2 秒。
3. **Shaka DASH 清单为 `dynamic`**：`BuildPackagerArgsWithClearKey` 未传 `--generate_static_live_mpd`，导致 Shaka 输出 `type="dynamic"` 直播型 MPD，Web 端 Shaka Player 会将其误判为直播流。
4. **串行封面/雪碧图与单张拼图**：封面与雪碧图仍在 `VodTranscodeActivity` 内部与转码串行执行，尚未拆为 Temporal Parallel Fan-out；雪碧图仍是单张 10×6 `sprite.jpg`，而非分页多张 `sprite_%02d.jpg` + 标准 WebVTT（`sprites.vtt`）。

## 2. 技术设计

### 2.1 动态源 FPS GOP 计算
- 新增纯函数 `computeGOPFrames(frameRate float64, gopSec float64) int`（`defaultGOPSec = 2.0`）：
  - `frameRate <= 0` 或非有限数时回退 `24.0`；
  - `gopSec <= 0` 时回退 `2.0`；
  - `frames = int(math.Round(frameRate * gopSec))`，clamp 到 `[24, 240]`（24fps→48、25fps→50、29.97/30fps→60、50fps→100、59.94/60fps→120），严格整除 6s 切片边界（`-force_key_frames "expr:gte(t,n_forced*6)"`）。
- `encodeRuntimeOpts` 新增 `GOPFrames int`（`<= 0` 时默认 `48` 保持旧单测向后兼容），在 `appendAlignedVideoEncodeArgsWithOpts`（NVENC 与 libx264/libx265）及 `buildMOTCMAFArgsWithOpts` 统一使用动态 `GOPFrames`；`runPipeline` / `runHeatUpgradePipeline` 统一由 `computeGOPFrames(meta.FrameRate, 2.0)` 传入。

### 2.2 Shaka 路径音视频分离编码 + 静态 VOD MPD
- `encodeRuntimeOpts` 新增 `VideoOnly bool`：当 `VideoOnly == true` 时，`buildRungMP4ArgsWithOpts` 仅映射 `-map 0:v:0` 并添加 `-an`，跳过音频编码；`VideoOnly == false` 时保持原有行为兼容旧单测。
- 新增 `buildAudioMP4Args(inputPath, outMP4 string) []string` 与 `encodeShakaAudioMP4(...)`：当 `meta.HasAudio || meta.ProbeDegraded` 时仅执行 1 次独立音频编码（`-vn -map 0:a:0? -c:a aac -b:a 128k -ar 48000 -ac 2 -avoid_negative_ts make_zero -movflags +faststart`）输出 `audio.mp4`；若源视频无音轨则不生成 `audio.mp4` 也不报错。
- `ffmpeg_packager.go`：
  - `BuildPackagerArgsWithClearKey` 增加 `--generate_static_live_mpd` 确保点播 MPD 为 `type="static"`；
  - 新增 `BuildPackagerArgsSeparated(videoMP4s []string, audioMP4 string, outDir string, enableDRM bool, keyIDHex, contentKeyHex string, enableClearKey bool)` 与 `BuildProductionPackagerArgsSeparated(...)`：各视频档位生成 `stream=video`，仅当 `audioMP4 != ""` 时生成 1 条 `in=<audioMP4>,stream=audio,...`，`packageWithShaka` 全面切换至分离编码 + 分离打包。

### 2.3 多张雪碧图 `sprite_%02d.jpg` + WebVTT (`sprites.vtt`)
- 新增纯函数规划与生成模块（可在 `app/transcode-worker/internal/data/sprite_vtt.go` 实现）：
  - 网格：`5x5`（每张 25 帧，单帧 `160x90`，单张 `800x450`）；
  - 采样间隔计算 `computeSpritePlan(durationSec float64)`：
    - `durationSec <= 0` 回退 `60`；
    - 目标总帧数上限 `200`（最多 8 张图），默认间隔 `5s`，短片（`< 25s`）用 `1s`，长片用 `max(5, ceil(durationSec / 200))`；
  - FFmpeg 命令：`-vf "fps=1/<interval>,scale=160:90,tile=5x5"` 输出 `sprite_%02d.jpg`（不加 `-frames:v 1` / `-update 1`）；
  - 根据实际生成的 `sprite_01.jpg ... sprite_NN.jpg` 及 `durationSec` 生成标准 WebVTT `sprites.vtt`：
    ```vtt
    WEBVTT

    00:00:00.000 --> 00:00:05.000
    sprite_01.jpg#xywh=0,0,160,90
    ```
  - `detectObjectContentType` 补充 `.vtt` → `text/vtt; charset=utf-8`。
  - `VodThumbnailActivity` 上传 `cover.jpg`、`sprite_*.jpg`、`sprites.vtt` 至 MinIO `vod-media/<videoId>/`，返回 `CoverPath = "/vod-media/<videoId>/cover.jpg"`、`SpritePath = "/vod-media/<videoId>/sprites.vtt"`。

### 2.4 Temporal Parallel Fan-out DAG
- `app/transcode-worker/internal/biz/workflow.go`：
  - 新增 `VodThumbnailActivityName = "VodThumbnailActivity"` 与 `VodThumbnailOutput{CoverPath, SpritePath string; SpriteCount int}`；
  - `VodTranscodeInput` 新增 `SkipThumbnails bool`（JSON 兼容 `SkipThumbnails` / `skip_thumbnails`）；
  - `VodTranscodeWorkflow` 与 `VodFastPublishWorkflow` 并发 Fan-out：
    1. `thumbFuture := workflow.ExecuteActivity(tctx, VodThumbnailActivityName, input)`
    2. `transcodeInput := input; transcodeInput.SkipThumbnails = true`
       `transcodeFuture := workflow.ExecuteActivity(actx, VodTranscodeActivityName, transcodeInput)`
    3. 并发等待两者完成：任一失败均走 `reportTranscodeFailure` 并返回错误（绝不进入 `VodModerationActivity` 误上架）；两者皆成功后进入 `runModerationActivity`。
  - `VodTranscodeActivity`：
    - 当 `input.SkipThumbnails == true` 时跳过本地封面/雪碧图提取，直接将 `CoverPath = base + "/cover.jpg"`、`SpritePath = base + "/sprites.vtt"` 随 `UpdateTranscodeResult` 上报（同时保留 `SkipThumbnails == false` 时的完整独立兼容路径）；
    - 新增 `ExecuteThumbnails(ctx, input) (biz.VodThumbnailOutput, error)` 并在 `temporal_worker.go` 注册 `VodThumbnailActivityName`（带心跳）。

## 3. 验收标准与测试清单

- `go test -race ./app/transcode-worker/...` 全绿：
  - `computeGOPFrames`：24/25/29.97/30/50/60/0/异常 fps 全部精确断言；
  - 分离编码：`buildRungMP4ArgsWithOpts`（`VideoOnly: true` 含 `-an` 且不含 `-c:a`）、`buildAudioMP4Args`、`BuildProductionPackagerArgsSeparated`（视频 N 路 + 音频 1 路、无音轨 0 路音频、含 `--generate_static_live_mpd`）；
  - 多雪碧图 + WebVTT：`computeSpritePlan`、`RenderSpriteVTT` 输出格式与坐标（`#xywh=x,y,160,90`）、多张跨页换图验证；
  - Temporal Parallel Fan-out：`workflow_test.go` 验证 `VodThumbnailActivity` 与 `VodTranscodeActivity` 并发执行、`SkipThumbnails=true` 传入、任一分支失败触发 `ReportTranscodeFailedActivity` 且不进入审核。
