# REQ-12.4：直播 DVR 真文件归档、定时抽帧审核与 BUG-001 实机结案

- **所属阶段**：阶段 12（契约收敛、工程整洁度与质量债闭环）
- **规划锚点**：[docs/24 §四 REQ-12.4](../../24-platform-hardening-and-linkmic-optimization-plan.md)
- **关联缺陷**：[BUG-001](../../bugs/BUG-001-vod-quality-switch-stall-early-end.md)（实机复验关闭）
- **当前状态**：✅ 已验收

---

## 一、改动清单

### 1. SRS DVR / SRT 配置与真实 DVR 文件归档闭环
- `local-infra/configs/srs.conf`：新增 `srt_server`（监听 `10080/udp`，与 `docker-compose.yml` 端口映射对齐）以及 `vhost __defaultVhost__.dvr` 会话级录制配置（`dvr_plan session`，落盘 `./objs/nginx/html/dvr/[app]/[stream]/[timestamp].mp4` 至共享卷 `srs_dvr`）。
- `app/live-ctrl/internal/data/dvr_uploader.go`：实现 `ResolveDVRFilePath`（安全映射容器/相对路径到 `SRS_DVR_ROOT` 并阻断 `..` 路径穿越）、`VerifyAndHashDVRFile`（校验文件存在且非空并计算真实字节大小与 SHA-256 指纹）及 `PresignedHTTPDVRUploader`（支持单片 PUT 与 Multipart 分片签名上传）。
- `app/live-ctrl/internal/data/live_repo.go`：升级 `VodRPCTrigger.CreateVodFromDVR`，先校验本地/共享卷真实录制文件并计算指纹，调用 `media-vod.CreateUploadSession` 获取预签名 URL 与 `raw_object_key`（命中秒传时跳过重复上传），完成真实字节上传后再调用 `CompleteUpload` 触发正常 Temporal 转码审核流水线。
- `app/live-ctrl/internal/biz/live.go`：`OnSrsDvr` 新增按 `(room_id, file_path)` 幂等去重，防止重复 Webhook 触发多次归档。

### 2. 直播定时抽帧送审巡检与云内容安全适配
- `pkg/moderation/cloud_http.go`：新增 `HTTPFrameRiskDetector`（支持将抽帧本地图像 Base64 编码后附带 Bearer 鉴权头 POST 至 `MODERATION_CLOUD_URL`）、`CompositeFrameRiskDetector` 及 `NewContentAuditorFromEnv()`。
- `app/live-ctrl/internal/server/moderation_scanner.go`：实现 `LiveModerationScanner`（`transport.Server`）与 `FFmpegFrameSampler`，默认巡检周期 `10s`（新开播 `60s` 内房间高频 `5s` 抽检），高危命中时在 `<= 3s` 预算内（`2800ms`）调用 `ForceCutoff` 踢断 SRS 推流、停 Egress、封禁房间并记录审计表（`PostgresLiveRepo.RecordModerationEvent` 写入 `interact.moderation_events`）。
- `app/live-ctrl/internal/server/server.go` & `app/live-ctrl/cmd/live-ctrl/factory.go`：将 `ModerationScanner` 正式注册进 `Servers.AllServers()`（可通过 `LIVE_MODERATION_ENABLED=false` 关闭）。

### 3. `BUG-001` 实机多档素材复验关闭
- 使用本机 `ffmpeg 7.1` 生成 18 秒 1080p 24fps + 48kHz 音频真实测试 MP4，按 `REQ-8.3` 统一 Closed GOP + `-force_key_frames expr:gte(t,n_forced*6)` + BT.709 打包 `1080p` / `720p` / `480p` CMAF fMP4 HLS 清单。
- `ffprobe` 校验三档位分段时长全部为 `[6, 6, 6]s`、总时长 `18.000s`、起始 PTS 全部为 `0.020996s`（零偏移）。
- 在真实 Chromium + `hls.js` 中连续执行 10 次 `nextLevel` 手动清晰度切换，观测指标：`maxStallMs=1053ms`（`< 2000ms`）、`timelineMovedWhileWaiting=false`、`maxBackwardJumpSec=0`、`fatalErrors=[]`、自然播放至真实片尾 `18.027s / 18.027s`。已正式关闭 `BUG-001`。

---

## 二、验证结果

- `go test -race -count=1 ./pkg/moderation/... ./app/live-ctrl/...`：新增 `TestHTTPFrameRiskDetector_SendsBase64FramesAndParsesRisks`、`TestVodRPCTrigger_UploadsRealDVRFileAndCompletesUpload`、`TestVodRPCTrigger_RejectsMissingOrEmptyOrTraversalDVRFile`、`TestOnSrsDvr_DeduplicatesPerRoomAndFile`、`TestLiveModerationScanner_HighRiskTriggersForceCutoffWithin3Seconds`、`TestLiveModerationScanner_NewRoomFastIntervalVsSteadyInterval` 全部 PASS。
- 全库回归：`go vet ./...`、`go test -race -count=1 ./...`、Web SDK / Portal 单测与契约脚本全绿。
