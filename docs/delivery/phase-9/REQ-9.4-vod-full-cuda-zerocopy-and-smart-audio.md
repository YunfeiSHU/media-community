# REQ-9.4: 全链路 CUDA 显存零拷贝转码管线（NVDEC + `scale_cuda` + `overlay_cuda` + 智能音频 `-c:a copy`）

- **阶段**: Phase 9 — 点播链路生产级对齐
- **状态**: Completed (`e7f0b43`)
- **负责人**: Master (Antigravity) 调研、真机验证与验收 / Worker (DeepSeek Harness `c18252a1-c004-44d5-918d-dfac81d1a4c4`) 实现
- **涉及服务**: `app/transcode-worker`

## 1. 背景与实测诊断

在 RTX 3050 启用 `VOD_USE_NVENC=true` 后，GPU `Video Encode` 已达 ~69%，但系统 CPU 占用仍达 ~55%。排查代码与本机 FFmpeg 实测确认根因如下：
1. **当前为半 GPU 管线**：输入缺少 `-hwaccel cuda -hwaccel_output_format cuda`，导致源片解码在 CPU 上跑（且 3 档 ABR 重复软解 3 遍）；缩放 `scale=-2:<H>` 与每帧 2 次 `drawtext` 暗水印滤镜全部在 CPU 内存执行后再拷入显存。
2. **本机实测验证的精确全链路 CUDA 约束**（RTX 3050 + host `ffmpeg` 实测通过）：
   - `overlay_cuda` 不接受 `nv12`（报错 `Can't overlay yuva420p on nv12`），底图必须经 `scale_cuda=format=yuv420p`，水印 PNG 经 `format=yuva420p,hwupload_cuda`；
   - `overlay_cuda` 会做 32px 对齐（将 720p 输出为 736p），因此需按 **`scale_cuda=format=yuv420p` → `overlay_cuda` → `scale_cuda=w=<W>:h=<H>:format=yuv420p`** 顺序编排，确保精确输出 `1920x1080`、`1280x720`、`640x360`；
   - CUDA 硬件帧输出不可传 `-pix_fmt yuv420p` 或 `-colorspace bt709`（会触发 CPU `auto_scale` 报错 `-40`），改用 bitstream filter `-bsf:v h264_metadata=colour_primaries=1:transfer_characteristics=1:matrix_coefficients=1`（HEVC 使用 `hevc_metadata=colour_primaries=1:transfer_characteristics=1:matrix_coefficients=1`）零拷贝写入 BT.709 色彩标签。
3. **音频智能拷贝**：当 `ffprobe` 探测源音轨本身已是标准 `AAC + 48000Hz + 2ch` 且码率 ≤ 320kbps 时，单份 `audio.mp4` 可直接 `-c:a copy`，跳过冗余重编并在失败时自动回退重编。

## 2. 技术设计

### 2.1 纯 Go 静态透明暗水印 PNG 生成（`app/transcode-worker/internal/biz/watermark_png.go`）
- 仅使用 Go 标准库 `image`、`image/color`、`image/png`（无外部字体/fontconfig 依赖）：
  - 实现 `RenderBlindWatermarkPNG(tag string) ([]byte, error)` 与 `WriteBlindWatermarkPNG(tag, outPath string) error`；
  - 使用内置轻量 5×7 点阵像素字体将 `EncodeForensicTag(seed, batchID)` 渲染至透明 `image.NRGBA` 画布（低可见度白字 `alpha ≈ 12/255`，高度 16~20px，宽度按 tag 长度自适应并确保偶数尺寸），生成极小透明 PNG（< 2KB），供 `overlay_cuda` 一次性 `hwupload_cuda` 驻留显存。

### 2.2 全链路 CUDA 零拷贝 FFmpeg 命令构建与三级回退（`vod_transcode_activity.go`）
- `encodeRuntimeOpts` 新增 `CUDAPipeline bool` 与 `WatermarkPNGPath string`：
  - 当 `opts.UseNVENC && opts.CUDAPipeline` 时，新增 `buildRungMP4CUDAArgs(inputPath, outMP4 string, rung abrRung, opts encodeRuntimeOpts, watermarkSeed string) []string`：
    - 输入前置：`-y -hide_banner -loglevel error -hwaccel cuda -hwaccel_output_format cuda -i <inputPath>`；
    - 若 `opts.WatermarkPNGPath != ""` 且 `watermarkSeed != ""`：追加 `-i <WatermarkPNGPath>`，使用 `-filter_complex`：
      ```text
      [0:v]scale_cuda=format=yuv420p[src];[1:v]format=yuva420p,hwupload_cuda[wm];[src][wm]overlay_cuda=x=8:y=8:eof_action=repeat[wmed];[wmed]scale_cuda=w=<W>:h=<H>:format=yuv420p[vout]
      ```
      并 `-map [vout]`；
    - 无水印时使用 `-map 0:v:0 -vf scale_cuda=w=<W>:h=<H>:format=yuv420p`；
    - 编码参数：`h264_nvenc` / `hevc_nvenc`（`-preset p4 -rc vbr -no-scenecut 1 -forced-idr 1`，HEVC 加 `-tag:v hvc1`）、动态 `-g <gop> -keyint_min <gop> -force_key_frames "expr:gte(t,n_forced*6)"`、码率 `-b:v / -maxrate / -bufsize`、`-bsf:v h264_metadata=colour_primaries=1:transfer_characteristics=1:matrix_coefficients=1`（HEVC 用 `hevc_metadata=...`）、`-avoid_negative_ts make_zero`、`-an`（`VideoOnly` 时）或音频参数、`-metadata comment=wm:<tag>`、`-movflags +faststart`；
    - **严禁**在 CUDA 零拷贝输出附加 `-pix_fmt yuv420p` 或 `-color_primaries/-color_trc/-colorspace`。
  - **三级自动回退**（`encodeShakaIntermediateMP4`）：
    1. `UseNVENC && CUDAPipeline` → 尝试全链路 CUDA 零拷贝（`buildRungMP4CUDAArgs`）；
    2. 失败（如 10-bit HEVC、AV1 或未编译 `scale_cuda`/`overlay_cuda`）→ 清理残余文件，回退半 GPU（CPU 解码/滤镜 + NVENC，`CUDAPipeline=false, UseNVENC=true`）；
    3. 仍失败（无 GPU/会话满）→ 清理残余文件，回退 CPU 软编（`CUDAPipeline=false, UseNVENC=false` + `-threads`）。
  - `packageWithShaka`：当 `runtimeOpts.UseNVENC` 为 true 时，在 `hostMP4Dir` 预生成 1 份 `watermark.png`（Docker 模式跳过或同步进容器，本机 host 模式直接复用），开启 `runtimeOpts.CUDAPipeline = !cfg.UseDocker`。

### 2.3 `ffprobe` 音频元数据解析与智能 `-c:a copy`（`ffmpeg_packager.go`、`vod_transcode_activity.go`）
- 扩展 `ffprobeJSON.Streams` 与 `probeMetadata`：增加 `AudioCodec string`、`AudioSampleRate int`、`AudioChannels int`、`AudioBitrateKbps int`。
- 实现纯函数 `canCopyAudioStream(meta probeMetadata) bool`：
  - 仅当 `meta.HasAudio && !meta.ProbeDegraded && strings.ToLower(meta.AudioCodec) == "aac" && meta.AudioSampleRate == 48000 && meta.AudioChannels == 2 && (meta.AudioBitrateKbps <= 0 || meta.AudioBitrateKbps <= 320)` 时返回 `true`。
- 新增 `buildAudioMP4ArgsWithMeta(inputPath, outMP4 string, meta probeMetadata) []string`（保留原 `buildAudioMP4Args` 兼容）：
  - 满足 `canCopyAudioStream(meta)` 时使用 `-c:a copy`，否则使用 `-c:a aac -b:a 128k -ar 48000 -ac 2`；
  - `encodeShakaAudioMP4WithMeta` 在 `-c:a copy` 失败时自动清理并回退 AAC 重编码。

## 3. 验收标准与测试清单

- `go test -race -count=1 ./app/transcode-worker/...` 全绿：
  - `watermark_png_test.go`：验证 `RenderBlindWatermarkPNG` 输出合法 PNG、透明底 RGBA、偶数尺寸、空 tag 返回错误；
  - `req9_4_test.go`：
    - `buildRungMP4CUDAArgs`：验证含 `-hwaccel cuda -hwaccel_output_format cuda`、`scale_cuda=format=yuv420p`、`overlay_cuda`、`scale_cuda=w=...:h=...:format=yuv420p`、`h264_metadata`/`hevc_metadata` BT.709 BSF，且**不含** `-pix_fmt`、`-colorspace`、`drawtext`；
    - 三级回退（CUDA 失败 → 半 GPU NVENC 成功；CUDA + NVENC 均失败 → CPU 软编成功）；
    - `ParseFFprobeJSON` 音频字段解析与 `canCopyAudioStream` 矩阵（AAC 48kHz 2ch 128k→copy、44.1kHz→reencode、5.1ch→reencode、Opus/AC3→reencode、>320k→reencode、ProbeDegraded→reencode）；
    - `encodeShakaAudioMP4WithMeta` 在 `-c:a copy` 失败时自动回退 AAC 重编码。
- 重建并重启 `transcode-worker.exe` 后，在 RTX 3050 真机实测确认命令参数与日志正常。
