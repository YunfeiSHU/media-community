# REQ-8.5：单机生产路径 NVENC 硬编与线程限制、Shaka 6 秒切片并发上传、孤儿会话回滚与前端进度修正

- **所属阶段**：阶段 8（点播全链路安全加固、状态机修复与生产能力收口）
- **关联主文档**：[19 点播加固与优化规划](../../19-vod-pipeline-hardening-and-optimization-plan.md) / [REQ-8.3](REQ-8.3-vod-abr-align-shaka-drm-watermark.md)
- **来源**：2026-12-20 本地实机 414 MB / 24 分钟长片（RTX 3050 Laptop）端到端联调暴露的四项性能与体验问题
- **状态**：已验收（`deepseek-harness` ACP `ac61ea0a-d2ea-4c03-b917-b2d33921ccc4` 编码实现，主控双端回归终验）
- **Git Commit**：`feat(req-8.5)`（见提交记录）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
在 2026-12-20 本地实机联调 `REQ-8.1~8.4` 期间，上传 414 MB / 24 分钟 1080p 长片暴露出四项真实生产痛点：
1. **单机生产路径未接通 GPU 硬编且未限制软编线程**：`vod_transcode_activity.go` 硬编码 `libx264`/`libx265` 未消费 `cfg.UseNVENC`（`VOD_USE_NVENC`），且未传 `-threads` 上限，导致 3 档重编码持续打满 9～10 核 CPU 与 >1 GB 内存长达 12 分钟；
2. **Shaka 2 秒切片过细 + 串行上传 MinIO 耗时过长**：`BuildPackagerArgs` 硬编码 `--segment_duration 2`，24 分钟 4 轨产出 2,894 个 `.m4s` 文件，逐个串行 PUT 到 MinIO 耗时 ~5 分钟；
3. **前端进度条文案失真**：后端 `TRANSCODING` 状态被静态映射为 `65%`，导致无论是否开启 DRM、无论是否还在跑 FFmpeg，页面都显示「2. FFmpeg 多码率转码 已完成」「3. Shaka CBCS 加密切片 进行中」；
4. **`CreateUploadSession` 失败残余 `UPLOADING` 孤儿记录**：`CreateVideo` 在 `CreateMultipartUpload` / `SaveMultipartUploadSession` / `PresignUpload` / `SaveUploadSession` 之前落库，后续任一步失败都会在 `vod.videos` 留下永久孤儿记录。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（单机生产路径 NVENC GPU 硬编 + 自动软编降级 + 线程上限）**：
  - `VODPipelineConfig` 新增 `FFmpegThreads`（环境变量 `VOD_FFMPEG_THREADS`，默认 `0` 表示自动限制软编线程，如宿主机 CPU 的一半且至少 2 核、最多 4 核；显式设置正整数时按配置值传递 `-threads N`）；
  - `vod_transcode_activity.go` 单档（`buildRungCMAFArgs` / `buildRungMP4Args`）与 MOT（`buildMOTCMAFArgs`）支持 `useNVENC`：启用时选择 `h264_nvenc` / `hevc_nvenc`（`-preset p4 -rc vbr -no-scenecut 1 -forced-idr 1`，且不传递不兼容的 `-x264-params` / `-x265-params`）；
  - 当 NVENC 执行失败（无 GPU、驱动不支持或消费级显卡并发会话数打满）时，自动回退到 CPU `libx264`/`libx265`（带 `-threads` 限流），并记录清晰降级日志；
  - 软编路径传递 `-threads <N>`，防止打满整机 CPU 导致宿主机假死。
- [x] **AC-2（Shaka 6 秒切片对齐 + MinIO 有界并发上传池）**：
  - `BuildPackagerArgs`（及新增可配置选项）默认 `--segment_duration 6`（与转码 `-force_key_frames expr:gte(t,n_forced*6)` 严格对齐，24 分钟分片数从 ~2,894 降至 ~960）；
  - `VODPipelineConfig` 新增 `UploadConcurrency`（环境变量 `VOD_UPLOAD_CONCURRENCY`，默认 `8`）；
  - `vod_transcode_activity.go` 一阶段与二阶段产物上传均改为有界并发 worker pool（`errgroup` / semaphore 限流 + `context` 取消传播），保持先上传分片/init、最后上传清单文件（`.m3u8` / `.mpd`）的原子可见性顺序；
  - 补充单元测试验证并发上传正确性、错误取消传播、清单最后上传顺序以及 `--segment_duration 6`。
- [x] **AC-3（`CreateUploadSession` 失败自动清理 `vod.videos` 孤儿记录）**：
  - `VodRepo`（PG 与内存实现同步）补充 `DeleteVideo(ctx, videoID)`（或 `OptionalVideoDeleter` 接口），仅允许删除仍处于 `UPLOADING` 状态的孤儿视频；
  - `CreateUploadSession`（单片与分片两条路径）在 `CreateVideo` 成功之后、若 `SetVideoFingerprint` / `CreateMultipartUpload` / `SaveMultipartUploadSession` / `PresignUpload` / `SaveUploadSession` 任一步骤失败，自动调用清理方法回滚孤儿视频记录（分片模式下若 `CreateMultipartUpload` 已成功但 `SaveMultipartUploadSession` 失败，同时尽力调用 `AbortMultipartUpload`）；
  - 补充单元测试覆盖单片与分片会话保存失败后 `vod.videos` 不留脏记录。
- [x] **AC-4（前端上传工作台进度文案与状态映射修正）**：
  - `web/apps/portal/src/pages/VodUploadStudioPage.tsx`（并抽离纯函数 helper 便于单测）：
    - 步骤 3 标题按 `enableDrm` 动态区分：开启 DRM 显示 `Shaka CBCS 加密切片与上传`，关闭 DRM 显示 `Shaka CMAF 双清单切片与上传`；
    - 后端处于 `transcoding` 时，不再错误把进度标为 `65%` 假装第 2 步「FFmpeg 多码率转码」已完成，而是映射为 `50%`（第 2 步显示「进行中」，第 3 步显示「等待中/打包上传」并附清晰提示文案区分转码与上传阶段）；
    - 补充前端单元测试覆盖 DRM 开/关文案与各状态映射。

---

## 2. 方案设计（Technical Design）
1. **NVENC + 线程保护**：
   - 在 `app/transcode-worker/internal/data/vod_transcode_activity.go` 中为编码构造器传入 `encodeRuntimeOpts{Preset, UseNVENC, Threads}`；
   - NVENC 编码器参数：`h264_nvenc` / `hevc_nvenc` + `-preset p4 -rc vbr -no-scenecut 1 -forced-idr 1`（保留 `-b:v`、`-maxrate`、`-bufsize`、`-g 48 -keyint_min 48 -force_key_frames expr:gte(t,n_forced*6)`、`-pix_fmt yuv420p`、BT.709、暗水印滤镜）；
   - 执行时若 `UseNVENC == true` 失败，记录 `log.Printf("... falling back to CPU ...")` 并自动以 `UseNVENC: false`（带 `-threads`）重试。
2. **Shaka 6 秒切片 + 并发上传**：
   - 将 `ffmpeg_packager.go` 中 `BuildPackagerArgs` 的 `--segment_duration` 默认改为 `6`（同步更新 `ffmpeg_packager_test.go` 断言）；
   - 提取 `uploadFilesConcurrently(ctx, items, concurrency, uploadFn)`：先并发上传所有非清单文件（`.m4s`、`init.mp4`、`.jpg`），全部成功后最后上传 `.m3u8` / `.mpd` 清单文件，确保 CDN/播放器永远不会读到尚未上传完分片的清单。
3. **孤儿清理**：
   - `PostgresVodRepo.DeleteUploadingVideo(ctx, videoID)` 执行 `DELETE FROM vod.videos WHERE video_id = $1 AND status = $2`（只删 `UPLOADING`），`MemoryVodRepo` 同语义实现。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- `app/transcode-worker/internal/data/{minio_s3.go,ffmpeg_packager.go,ffmpeg_packager_test.go,vod_transcode_activity.go,req8_5_test.go}`：单机生产路径全量接入 NVENC（`h264_nvenc` / `hevc_nvenc` + 自动降级 CPU 软编）、软编 `-threads` 上限（`VOD_FFMPEG_THREADS`）、Shaka `--segment_duration 6`、两阶段 `uploadFilesConcurrently` 有界并发上传池（先传分片后传清单）。
- `app/media-vod/internal/{biz/vod.go,biz/vod_test.go,data/pg_vod_repo.go,data/vod_repo.go}`：新增 `OptionalVideoDeleter` / `DeleteUploadingVideo`（仅删 `UPLOADING`），`CreateUploadSession` 单片与分片失败路径自动回滚孤儿记录并尽力中止分片会话。
- `web/apps/portal/src/{utils/uploadPipelineSteps.ts,test/uploadPipelineSteps.test.ts,pages/VodUploadStudioPage.tsx,styles/pages.css}`：步骤 3 按 DRM 开关动态文案、`transcoding` 映射 `50%` 不误标第 2 步完成并补充防重复提交提示。

---

## 4. 测试与验收（Test & Acceptance）

- `go test ./app/transcode-worker/... ./app/media-vod/... ./pkg/... ./test/integration/...`：全部通过。
- `web/apps/portal`：`npm test`（126/126 通过）、`npm run typecheck`（`tsc --noEmit` 通过）。
- **结论**：AC-1～AC-4 全部验收通过。
