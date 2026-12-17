# REQ-1.3：点播核心闭环（`media-vod` + `transcode-worker`）

- **所属阶段**：阶段 1（工程骨架 + 点播与常规直播 MVP 闭环）
- **关联主文档**：[01 架构设计](../../01-architecture.md) / [03 微服务边界规范](../../03-service-boundaries-and-specs.md) / [06 研发路线图](../../06-local-dev-and-roadmap.md)
- **状态**：已验收
- **Git Commit**：`feat(req-1.3): implement media-vod and transcode-worker CMAF pipeline`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
打通视频点播（VOD）全链路：`浏览器分片直传凭证签发（支持 SHA256 秒传） → CompleteUpload 触发 Temporal 转码 DAG → FFprobe 探测 → FFmpeg 多码率并行转码 → Shaka Packager 输出单份 CMAF (fMP4) 双清单（DASH .mpd + HLS .m3u8）→ 封面与进度条雪碧图提取 → 回调 media-vod 上架`。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：`app/media-vod` 遵循 Kratos 四层架构（`cmd`/`server`/`service`/`biz`/`data` + `wire`），实现 `CreateUploadSession`（含 SHA256 秒传命中）、`CompleteUpload`（触发 DAG 工作流）、`GetVideo`、`ListVideos`、`UpdateTranscodeResult`、`ApplyModerationResult`。
- [ ] **AC-2**：`app/transcode-worker` 实现 Kratos `transport.Server` 接口（`Start`/`Stop`），支持接收 `SIGTERM` 后等待在途分片任务完成再优雅退出。
- [ ] **AC-3**：`transcode-worker` 封装真实 `ffprobe`、`ffmpeg`（360p/720p/1080p 多档位，支持 H.264 兜底与 H.265 可选）及 `packager`（Shaka Packager CMAF 输出统一 `.m4s` + `.mpd` + `.m3u8`），并生成首帧封面与雪碧图。
- [ ] **AC-4**：使用本地真实 `ffmpeg` + `ffprobe` + `packager` 对合成测试视频完成端到端转码切片集成验证，并通过完整单元测试与全库回归测试。

### 1.3 架构边界与红线约束
- **MUST DO**：
  - `media-vod` 严禁直接执行 FFmpeg 耗 CPU/GPU 任务或中转视频文件流；
  - `transcode-worker` 严禁直连业务数据库，结果全部通过工作流返回或 gRPC 回调 `media-vod`；
  - 同份 CMAF `.m4s` 切片同时产出 `.mpd` 与 `.m3u8`（单份存储双清单）。
- **MUST NOT**：
  - 严禁为 DASH 和 HLS 分别转码/存储两份媒体切片。

---

## 2. 方案设计（Technical Design）

### 2.1 点播管道流转
```text
Client -> media-vod (CreateUploadSession: SHA256秒传检查 / STS & tusd凭证)
Client -> MinIO/OSS (直传原始视频)
Client -> media-vod (CompleteUpload -> TemporalDAGClient.StartVodPipeline)
transcode-worker:
  1. ffprobe 探测元信息（分辨率/编码/时长）
  2. ffmpeg 生成多清晰度 MP4 中间流 + 封面(cover.jpg) + 雪碧图(sprite.jpg)
  3. Shaka Packager 封装统一 CMAF fMP4 (.m4s) + DASH (.mpd) + HLS (.m3u8)
  4. 回调 media-vod.UpdateTranscodeResult 更新状态为 AUDITING / READY
```

### 2.2 测试策略
- `app/media-vod/internal/biz/vod_test.go`：验证秒传命中、非秒传生成签名直传 URL、工作流触发、状态流转（`UPLOADING -> TRANSCODING -> AUDITING -> READY / BLOCKED`）及异常参数错误码。
- `app/transcode-worker/internal/biz/pipeline_test.go`：验证转码命令行构造、DAG 重试与优雅停机等待在途任务完成；并在宿主机有 `ffmpeg`/`packager` 时执行真实音视频合成 + 转码 + Shaka Packager CMAF 切片验证！

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- `app/media-vod/internal/{biz,data,service,server}/` & `cmd/media-vod/{main,wire,wire_gen}.go`：实现 Kratos 四层架构 `VodService`，包含 SHA256 秒传、MinIO/tusd 预签名上传凭证、Temporal DAG 触发与审核上下架状态机。
- `app/transcode-worker/internal/{biz,data}/` & `cmd/transcode-worker/main.go`：实现 `WorkerServer`（实现 Kratos `transport.Server` 优雅停机接口）、`PipelineUsecase`（`errgroup` 并行转码与封面/雪碧图提取）以及 `ExecMediaRunner`（真实 `ffprobe`/`ffmpeg`/`packager` CLI 封装）。
- `app/media-vod/internal/biz/vod_test.go`、`app/transcode-worker/internal/biz/pipeline_test.go`：单测与真实音视频 CLI 端到端转码切片测试。

### 3.2 关键实现细节与偏离说明
- 本地无宿主机 `temporal` 进程时，`LocalTemporalClient` 通过线程安全任务队列抽象 DAG 触发契约；生产环境可无缝替换为 `temporalio/temporal` Go SDK Client。
- `transcode-worker` 真实调用本地 `ffmpeg` + `packager` 完成 2 秒测试视频转码并产出单一 CMAF `.m4s` + `.mpd` + `.m3u8` + `cover.jpg` + `sprite.jpg`。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试与集成测试结果
- `app/media-vod/internal/biz`：`TestVodUsecase_FullUploadTranscodeAndModerationFlow` PASS。
- `app/transcode-worker/internal/biz`：`TestPipelineUsecase_SuccessAndFailureCallback`、`TestWorkerServer_GracefulStopWaitsForInFlightTask`、`TestBuildArgs_CBCSAndHEVC`、`TestExecMediaRunner_RealFFmpegAndShakaPackagerCMAF`（真实 FFmpeg + Shaka Packager 产出 `.mpd`/`.m3u8`/`.jpg`）PASS。

### 4.2 回归测试结果
- `golangci-lint run ./...`：`0 issues.`。
- `go test -race ./...`：全库 6 个测试包全部 PASS。

### 4.3 验收结论
AC-1 ~ AC-4 全部满足，予以验收通过。
