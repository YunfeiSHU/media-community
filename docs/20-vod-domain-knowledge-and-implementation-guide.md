# 点播（VOD）业务知识、工程常识与全链路实现指南

> **文档定位**：面向本项目（`media-project`）最新 `main` 分支（已包含 Phase 7 分片续传、Phase 8 安全与加密加固 `REQ-8.1`~`8.6`、Phase 9 生产对齐与全链路 CUDA 零拷贝 `REQ-9.1`~`9.5`）的**点播全栈技术手册**。  
> 文档按「**专业基础 → 业务常识 → 端到端架构链路 → 代码级实现细节与避坑清单**」四个层次组织，所有参数、接口、数据表与源码路径均与仓库现网实现保持一致。

---

## 目录

1. [模块一：音视频与点播专业基础知识](#模块一音视频与点播专业基础知识)
2. [模块二：点播业务常识与生产设计原则](#模块二点播业务常识与生产设计原则)
3. [模块三：本项目点播端到端业务实现链路](#模块三本项目点播端到端业务实现链路)
4. [模块四：各环节代码级实现细节、配置参数与避坑清单](#模块四各环节代码级实现细节配置参数与避坑清单)

---

## 模块一：音视频与点播专业基础知识

### 1.1 封装容器、编解码与像素/色彩标准

| 概念 | 说明 | 在点播系统中的作用 |
| :--- | :--- | :--- |
| **编码格式（Codec）** | 视频常用 **H.264 (AVC)**、**H.265 (HEVC)**、AV1；音频常用 **AAC-LC**、Opus。编码决定压缩率与终端解码兼容性。 | H.264 兼容性近 100%；H.265 同画质可节省约 **30%** 码率，但需检测端侧硬解支持且封装标签需写 `hvc1`（Apple 生态强制要求）。 |
| **封装格式（Container）** | **MP4 / fMP4 (Fragmented MP4)**、TS、MKV。封装决定索引结构、时间戳（PTS/DTS）与流式加载方式。 | 传统 MP4 需把 `moov` 元数据原子前移（`-movflags +faststart`）才支持边下边播；现代点播切分为 **fMP4 / CMAF（`.m4s` + `init.mp4`）**。 |
| **像素格式（Pixel Format）** | 常见 `yuv420p`（平面 Y/U/V）、`nv12`（GPU 硬件解码常用半平面 Y + UV 交错）。 | Web 浏览器与硬解器普遍要求 8-bit `yuv420p`；CUDA 滤镜链中不同滤镜对格式敏感（例如 `overlay_cuda` 不支持 `nv12` 底图，需先转 `yuv420p`）。 |
| **色彩标准（Colorimetry）** | 高清 SDR 视频标准为 **BT.709**（`colour_primaries=1`、`transfer_characteristics=1`、`matrix_coefficients=1`）。 | 未显式写入 BT.709 标签时，不同浏览器可能按 BT.601 解码导致色偏或发灰。 |
| **宏块对齐（Macroblock Alignment）** | H.264 编码块为 16×16，GPU/CUDA 硬件表面常按 16px/32px 对齐。1080 不是 16/32 的整数倍（`1080 / 16 = 67.5`），向上对齐即 **1088**。 | 编码器需靠 SPS Crop 或显式缩放裁回 1080；若硬件滤镜直接透传了 1088 表面，清单元数据会写出 `1920×1088`，需在编码侧禁止透传并在播放端做 `1088 → 1080P` 归一化。 |

### 1.2 GOP、关键帧（IDR）与 ABR 自适应码率切换原理

**ABR（Adaptive Bitrate Streaming，自适应码率流媒体）**的核心机制：将同一片源转码为多档分辨率/码率（如 `1080p / 720p / 480p`），按固定时长切成小分片；播放器在每个分片边界根据实时吞吐量与缓冲区水位动态决定下一片拉取哪一档。

要实现**无缝切换不卡顿、不花屏、不提前结束**，所有清晰度档位必须同时满足 4 个强约束：

1. **固定闭合 GOP（Closed GOP）**：每个分片必须以 **IDR 关键帧**开头，且不依赖前一个分片的参考帧。
2. **禁止场景切换自动插关键帧**：关闭 `sc_threshold`（软编 `-sc_threshold 0` / NVENC `-no-scenecut 1`），防止不同档位在画面突变处各自乱插关键帧导致切片时间轴错位。
3. **GOP 严格整除切片时长（并随源帧率动态计算）**：
   - 若切片时长为 `6s`、GOP 时长为 `2s`，则每个分片正好包含 3 个 GOP；
   - GOP 帧数必须按源片帧率计算（`round(fps × 2.0)`）：24fps → `48`、25fps → `50`、29.97/30fps → `60`、60fps → `120`，不能写死 `48`。
4. **统一时间基与起播归零**：使用 `-force_key_frames "expr:gte(t,n_forced*6)"` 锚定硬切点，配合 `-avoid_negative_ts make_zero` 保证跨档位 PTS 严格对齐。
   - *经典反例*：若为了省算力对最高档直接 `-c:v copy`（直通源流）而低档重新编码，最高档的 GOP 边界完全跟随源视频，与其他档位切片边界错位，切档时必然出现卡顿、回跳或误判流结束（见 [BUG-001](file:///c:/Users/79042/Desktop/media-project/docs/bugs/BUG-001-vod-quality-switch-stall-early-end.md)）。

### 1.3 CMAF、DASH 与 HLS 协议体系

| 协议 / 标准 | 清单格式 | 底层切片 | 典型终端 | 特点 |
| :--- | :--- | :--- | :--- | :--- |
| **CMAF（Common Media Application Format）** | 无独立清单，作为统一媒体容器 | `init.mp4` + `*.m4s`（fMP4） | 全终端 | **一次转码打包、单份分片存储，同时服务 DASH 与 HLS**，存储成本与 CDN 回源命中率收益翻倍。 |
| **MPEG-DASH** | `manifest.mpd`（XML） | 复用 CMAF `.m4s` | Chrome / Edge / Firefox / Android（通过 Shaka Player / dash.js + MSE） | 开放 ISO 标准；点播必须显式声明 `type="static"`（否则播放器会误判为直播流而禁掉总时长/完整拖动条）。 |
| **HLS（HTTP Live Streaming）** | `master.m3u8` + 子清单 `v0.m3u8` / `a0.m3u8` | 复用同一份 CMAF `.m4s`（HLS v7+） | Safari / iOS 原生支持；桌面浏览器可通过 `hls.js` | Apple 生态原生硬性标准；音频通过 `#EXT-X-MEDIA` 独立成轨，与视频轨解耦复用。 |

### 1.4 GPU 硬编解码与全链路 CUDA 显存零拷贝

视频转码包含「**解码（Decode）→ 缩放/水印滤镜（Filter）→ 编码（Encode）**」三段算力：

- **纯 CPU 软编（`libx264` / `libx265`）**：兼容性最好、画质调优参数丰富，但 1080p 3 档转码极吃 CPU（单机极易飙到 100% 且耗时长达数十分钟）。
- **半 GPU 管线（仅 `-c:v h264_nvenc`）**：只把编码卸载到显卡 NVENC 单元，解码与缩放/文字水印仍在 CPU 内存执行；每帧解码后的未压缩 YUV 画面（1080p ≈ 3MB/帧）需经 PCIe 总线反复在「系统内存 ↔ 显存」之间搬运，导致 CPU 仍居高不下（实测约 55%）。
- **全链路 CUDA 零拷贝管线（`NVDEC → scale_cuda → overlay_cuda → NVENC`）**：
  - 通过 `-hwaccel cuda -hwaccel_output_format cuda` 让解码后的画面帧直接驻留显存；
  - 缩放用 `scale_cuda`，暗水印预渲染为小 PNG 一次性 `hwupload_cuda` 到显存并用 `overlay_cuda` 叠加；
  - 色彩标签通过比特流过滤器 `-bsf:v h264_metadata` / `hevc_metadata` 在编码后零拷贝写入，避免触发 CPU `auto_scale` 回落；
  - 整个视频帧生命周期**零 PCIe 回拷**，大幅压低 CPU 与内存开销。

### 1.5 DRM 版权保护与双水印体系

1. **通用加密与模式（CENC / CBCS）**：
   - **CBCS（AES-128 CBC Pattern Encryption，1:9 样式加密）** 是目前唯一能同时被 **Widevine（Chrome/Android）、FairPlay（Safari/iOS）、PlayReady（Edge/Windows）及 W3C ClearKey** 共同支持的标准模式，使 CMAF 单份密文实现跨平台 Multi-DRM。
2. **PSSH Box 与 W3C EME（Encrypted Media Extensions）**：
   - 打包器在 `init.mp4` 和清单（`.mpd` 的 `<ContentProtection>` / `.m3u8` 的 `#EXT-X-KEY`）中写入 KeyID 与各 DRM 系统的 **PSSH**（Protection System Specific Header）；
   - 浏览器遇到密文分片触发 EME `encrypted` 事件 → 本地 CDM（Content Decryption Module）生成 License Challenge → 播放器携带鉴权凭据向 License Server 换取内容密钥（Content Key）→ CDM 在受保护管线内解密渲染。
3. **双水印防盗录取证**：
   - **服务端暗水印（Forensic Watermark）**：转码阶段按 `video_id` 派生防篡改 CRC32 标识，同时写入画面低可见度像素与 MP4 `comment` 元数据，用于外泄片源溯源。
   - **播放端动态明水印（Dynamic Overlay Watermark）**：播放阶段下发脱敏 UID（如 `gu****st`）与随机漂移配置，叠加在播放器上层并配合 `MutationObserver` 防 DOM 篡改检测（一旦检测到节点被删或被隐藏，立即暂停并锁定播放）。

### 1.6 进度条预览：多雪碧图 + WebVTT

拖动进度条时若实时解码视频抽帧会严重卡顿。生产方案是在转码期离线生成**分页雪碧图**（如每张 `5×5` 网格、单帧 `160×90`、单张 `800×450` JPEG）以及一份纯文本 **WebVTT（`sprites.vtt`）** 时间索引：

```vtt
WEBVTT

00:00:00.000 --> 00:00:05.000
sprite_01.jpg#xywh=0,0,160,90

00:00:05.000 --> 00:00:10.000
sprite_01.jpg#xywh=160,0,160,90
```

前端悬停进度条时仅解析几 KB 的 `.vtt`，**按需加载当前时间点所在的那一张 `sprite_XX.jpg`**，再通过 Canvas `drawImage(img, x, y, w, h, ...)` 精准裁切展示，避免长视频单张超大雪碧图一次性拉取慢、超大图被移动浏览器 GPU 纹理限制（如 4096px）截断的问题。

---

## 模块二：点播业务常识与生产设计原则

### 2.1 上传与存储常识

1. **客户端直传对象存储，流量绝不经过业务后端**：
   - 后端只签发短时有效（如 15 分钟）的 AWS SigV4 预签名 URL；大视频字节流由浏览器直接 `PUT` 到 MinIO/OSS，避免网关与微服务带宽和内存被打爆。
2. **小文件单片直传 vs 大文件分片断点续传**：
   - 超过阈值（本项目 **16 MiB**）自动切换 S3 Multipart Upload（默认 **8 MiB/片**，动态放大确保总片数 ≤ S3 上限 10,000 片），支持并发上传、单片指数退避重试、刷新页面后通过 `ListParts` 续传与 `Abort` 清理垃圾碎片。
3. **秒传与在途去重必须兼顾安全与浏览器内存**：
   - 浏览器对大文件全量读入内存算 SHA256 极易 OOM，因此 `> 16 MiB` 采用**首尾各 4 MiB + 元数据采样指纹（`s1:` 前缀）**；
   - **安全铁律**：采样指纹可能碰撞，因此后端秒传校验必须同时匹配 `(sha256, size_bytes)` 双字段，且严禁弱回退指纹（`fb:` 前缀）命中秒传（见 [BUG-006](file:///c:/Users/79042/Desktop/media-project/docs/bugs/BUG-006-vod-instant-hit-sampled-fingerprint-no-size-check.md)）；
   - **在途去重**：同一个用户重复提交同一部正在转码/审核中的片源，直接复用既有任务而不重复上传与重复转码。
4. **上传完成必须做后端存储侧实校验 + 归属权校验**：
   - 客户端调用 `CompleteUpload` 时，必须校验 `owner_uid` 归属（防越权触发他人任务，见 [BUG-002](file:///c:/Users/79042/Desktop/media-project/docs/bugs/BUG-002-vod-complete-upload-missing-ownership-check.md)）；
   - 分片模式经 `CompleteMultipartUpload` 合并确认，单片直传模式必须先向 MinIO 发 `HEAD`（`StatObject`）确认对象真实存在、非空且字节数等于声明的 `size_bytes`，才允许推进状态和触发转码（防止伪造完成导致 Worker 空跑）。
5. **孤儿会话回滚与定时 GC**：
   - `CreateUploadSession` 中若预签名失败，必须立即回滚刚插入的 `UPLOADING` 记录；过期未完成的上传会话与 MinIO 残余分片由后台 Reaper 定期回收。

### 2.2 转码编排、成本优化与可靠性常识

1. **持久化工作流编排（Temporal）优于裸队列/内存协程**：
   - 单个 1080p/4K 视频转码耗时数分钟到数十分钟；Temporal 提供**状态持久化、Activity 心跳（Heartbeat）、指数退避重试、NonRetryable 永久错误快速失败、Parallel Fan-out 并行调度**，Worker 进程重启或机器宕机后可断点恢复而不丢任务。
2. **Parallel Fan-out 压缩端到端上架耗时**：
   - 封面与多雪碧图抽取只依赖原片，不依赖转码结果；将其与多码率转码拆成并行分支同时执行，再汇聚（Join）进入审核，任一分支失败立即上报失败并阻止进入审核。
3. **不花冤枉钱的三项转码成本原则**：
   - **禁止上采样（No-Upscale）**：720p 源片绝不拉升到 1080p；
   - **音视频分离 + 智能直拷**：多档视频全部 `-an` 纯视频编码，音轨独立处理仅 1 次；当源音频已是标准 `AAC 48kHz 2ch ≤ 320kbps` 时直接 `-c:a copy` 零重编开销；
   - **分阶段热度驱动转码（Two-Stage Tiered Transcoding）**：普通新片可先跑 Stage-1 Fast Publish（480p/720p 极速上架），待 ClickHouse QoE 播放热度达标后再投递低优先级队列（`vod-transcode-hq`）补齐 Stage-2 高清 1080p 与 HEVC 档位，把昂贵算力花在真正有流量的片源上。
4. **6 秒切片 + 并发上传池 + 磁盘准入护栏**：
   - 2 秒切片会使 1 小时视频产生近万个小文件，对象存储 PUT 与 CDN 回源开销极高；**6 秒切片**将分片数砍掉 2/3，配合 Worker 并发上传池（默认 8 并发）可将上传耗时从分钟级压到十几秒；
   - Worker 启动转码前检查本地暂存盘使用率，超过阈值直接拒绝接单触发调度重试，避免打满磁盘引发雪崩；临时目录由 `defer` + 启动 Reaper 双重清理。
5. **状态机单调性与防僵尸任务（Reaper）**：
   - 高清升级回调严禁把已下架/封禁（`BLOCKED`/`FAILED`）的视频重新覆写回 `READY`（见 [BUG-008](file:///c:/Users/79042/Desktop/media-project/docs/bugs/BUG-008-vod-hq-callback-overwrites-non-ready-status.md)）；
   - 后台 Reaper 定期巡检超时卡在 `TRANSCODING` 或 `HQ_QUEUED` 的僵尸任务并回滚/标记失败（见 [BUG-007](file:///c:/Users/79042/Desktop/media-project/docs/bugs/BUG-007-vod-hq-queued-stuck-no-reconciliation.md)）。

### 2.3 内容安全与版权风控常识

1. **审核必须 Fail-Closed（默认拒绝）**：
   - 严禁“审核服务不可用或未配置时自动放行”（见 [BUG-005](file:///c:/Users/79042/Desktop/media-project/docs/bugs/BUG-005-vod-auto-approve-moderation-bypass.md)）；
   - 只有状态为 `READY` 且 `audit_status == APPROVED` 的视频才允许下发播放地址；`BLOCKED` 视频请求播放接口必须直接拒绝（404/403），前端不得渲染 `<video>`。
2. **DRM 严禁“假加密降级”**：
   - 当视频要求 `enable_drm = true` 时，如果 Shaka Packager 不可用或加密失败，必须**直接失败（Fail-Closed）**，绝不能偷偷产出明文流同时把数据库标记为 `drm_enabled = true`。
3. **PlayToken 必须短时效、一次性、绑定资源 ID**：
   - 播放接口签发的 `PlayToken` 仅 60 秒有效、原子消费一次即焚，且严格绑定 `video_id`，杜绝拿免费视频 Token 去换取 VIP/付费视频解密密钥的越权攻击。

### 2.4 播放端体验常识

1. **按浏览器能力自动分流协议**：
   - Safari / iOS 优先走原生 HLS（`.m3u8`），免除 MSE 兼容负担且最省电；
   - Chrome / Edge / Firefox 等 MSE 浏览器优先走 Shaka Player 消费 DASH（`.mpd`），无 MPD 时平滑降级 `hls.js`。
2. **真实后端驱动，禁止用前端本地缓存掩盖真实状态**：
   - 片库、转码状态、观看历史与播放地址一律以真实后端 API 为唯一可信源，避免出现后端已删/已失败而前端仍展示“幽灵卡片”或假进度。
3. **断点续播的内核时序一致性**：
   - 不同播放内核起播定位机制不同：`hls.js` 可在 `loadedmetadata` 设置 `video.currentTime`，而 Shaka Player 必须通过 `player.load(src, startTime)` 把起播秒数交给内部 `Playhead`，否则异步初始化会把起播点重置回 `0`，且可以直接跳过第 0 片直接拉取目标时间点对应分片，首帧更快、更省流量。

---

## 模块三：本项目点播端到端业务实现链路

### 3.1 全链路架构与数据流总览

```mermaid
flowchart TB
    subgraph Client["Web Portal (React + Vite :5173)"]
        UP["上传工作台\n指纹采样 / 分片续传 / 直传 MinIO"]
        PL["点播播放器 (PlayerStage)\nShaka DASH / hls.js / 原生 HLS\nClearKey EME / WebVTT 雪碧图 / 动态水印"]
    end

    subgraph Edge["网关与调度"]
        BFF["bff-web (:18080)\nHTTP REST 聚合与鉴权"]
        GSLB["gslb-cdn (:9003)\n多 CDN 线路防盗链签名"]
        DRM["drm-license (:9004 gRPC / :8002 HTTP)\nPlayToken 签发 + ClearKey/KMS 许可"]
    end

    subgraph Core["点播核心与异步编排"]
        VOD["media-vod (:19001 gRPC)\n媒资状态机 / 上传会话 / 审核 / 观看历史 / Reaper"]
        TMP["Temporal (:7233 / UI :8233)\nWorkflow 持久化编排"]
        WRK["transcode-worker\nFFprobe / CUDA 零拷贝转码 / Shaka Packager / 抽图"]
    end

    subgraph Infra["存储与观测"]
        PG[("PostgreSQL (:5432)\nvod.* 4 张核心表")]
        S3[("MinIO / S3 (:9000)\nraw-upload & vod-media")]
        CH[("ClickHouse / qoe-ingest\n播放热度与卡顿指标")]
    end

    UP -- "1. 申请上传/秒传检查" --> BFF --> VOD
    VOD <--> PG
    VOD -- "SigV4 预签名" --> S3
    UP -- "2. 直传字节流 (不经过后端)" --> S3
    UP -- "3. CompleteUpload" --> BFF --> VOD
    VOD -- "StatObject / CompleteMultipart" --> S3
    VOD -- "4. 启动 DAG" --> TMP --> WRK
    WRK -- "下载原片 / 上传 CMAF+双清单+封面+雪碧图" --> S3
    WRK -- "5. 回调转码结果 & 送审" --> VOD
    PL -- "6. 获取播放会话 & 历史断点" --> BFF
    BFF --> VOD
    BFF --> GSLB
    BFF --> DRM
    PL -- "7. 拉取 .mpd/.m3u8/.m4s/sprites.vtt" --> S3
    PL -- "8. EME ClearKey 换取 JWK 密钥" --> DRM
    PL -- "9. 播放心跳/断点上报 & QoE 埋点" --> BFF
    CH -. "10. 热度达标触发 Stage-2 HQ 升级" .-> VOD
```

### 3.2 视频资产核心状态机

```mermaid
stateDiagram-v2
    [*] --> UPLOADING : CreateUploadSession\n(非秒传 / 非在途命中)
    UPLOADING --> [*] : Presign 失败立即回滚\n或 Reaper 清理过期会话
    UPLOADING --> TRANSCODING : CompleteUpload\n(归属权 + StatObject/Multipart 校验通过)
    TRANSCODING --> AUDITING : Parallel Fan-out 完成\n(VodThumbnail + VodTranscode 均成功)
    TRANSCODING --> FAILED : 任一分支失败 / NonRetryable\n或 Reaper 超时回收
    AUDITING --> READY : SubmitForModeration\n(AuditStatus = APPROVED)
    AUDITING --> BLOCKED : SubmitForModeration\n(AuditStatus = REJECTED 命中风险词/违规)
    READY --> READY : Stage-2 热度 HQ/HEVC 升级\n(仅 READY 允许合并新档位)
```

### 3.3 微服务与前端模块职责边界

| 组件 | 协议/端口（本地） | 核心职责 | 关键代码入口 |
| :--- | :--- | :--- | :--- |
| **Web Portal** | HTTP `:5173`（Vite 代理 `/api`、`/drm`、`/minio-vod`） | 文件指纹、分片续传 UI、Shaka DASH / hls.js 双核播放、ClearKey EME、WebVTT 雪碧图、动态水印、观看历史 | [VodUploadStudioPage.tsx](file:///c:/Users/79042/Desktop/media-project/web/apps/portal/src/pages/VodUploadStudioPage.tsx)、[VodPlayerPage.tsx](file:///c:/Users/79042/Desktop/media-project/web/apps/portal/src/pages/VodPlayerPage.tsx)、[PlayerStage.tsx](file:///c:/Users/79042/Desktop/media-project/web/apps/portal/src/components/PlayerStage.tsx) |
| **bff-web** | HTTP `:18080` | 聚合 `media-vod` + `gslb-cdn` + `drm-license`；统一认证、参数校验与 REST 映射 | `app/bff-web/` |
| **media-vod** | gRPC `:19001` | 媒资 CRUD、秒传/在途去重、单片/分片上传会话、StatObject 校验、Temporal 触发、审核裁决、观看历史、热度调度器与 Reaper | [vod.go](file:///c:/Users/79042/Desktop/media-project/app/media-vod/internal/biz/vod.go)、[multipart.go](file:///c:/Users/79042/Desktop/media-project/app/media-vod/internal/biz/multipart.go)、[s3_multipart.go](file:///c:/Users/79042/Desktop/media-project/app/media-vod/internal/data/s3_multipart.go) |
| **transcode-worker** | Temporal Worker（连 `:7233`） | 消费 `vod-transcode` 与 `vod-transcode-hq` 队列；执行抽图、全链路 CUDA/NVENC/CPU 三级转码、Shaka CMAF+CBCS 打包、并发上传、结果回写与触发审核 | [workflow.go](file:///c:/Users/79042/Desktop/media-project/app/transcode-worker/internal/biz/workflow.go)、[vod_transcode_activity.go](file:///c:/Users/79042/Desktop/media-project/app/transcode-worker/internal/data/vod_transcode_activity.go)、[ffmpeg_packager.go](file:///c:/Users/79042/Desktop/media-project/app/transcode-worker/internal/data/ffmpeg_packager.go) |
| **drm-license** | gRPC `:9004` / HTTP `:8002` | 签发 60s 一次性绑定 `PlayToken`、下发动态水印参数、代理 Multi-DRM KMS、提供 W3C ClearKey `POST /drm/v1/clearkey` | [drm.go](file:///c:/Users/79042/Desktop/media-project/app/drm-license/internal/biz/drm.go)、[server.go](file:///c:/Users/79042/Desktop/media-project/app/drm-license/internal/server/server.go) |
| **gslb-cdn** | gRPC `:9003` | 按地域/运营商返回多 CDN 优先级线路（阿里云/腾讯云/自建）与防盗链签名 URL | `app/gslb-cdn/` |

### 3.4 PostgreSQL 核心数据模型（`vod` Schema）

| 表名 | 核心字段 | 关键约束与索引 | 迁移文件 |
| :--- | :--- | :--- | :--- |
| `vod.videos` | `video_id`、`owner_uid`、`title`、`sha256(96)`、`size_bytes`、`status`、`audit_status`、`duration_ms`、`cover_path`、`sprite_path`、`dash_manifest_path`、`hls_manifest_path`、`drm_enabled`、`watermark_seed`、`transcode_stage`、`heat_score`、`hq_updated_at` | `idx_vod_videos_sha256_ready (sha256) WHERE status=4`；`idx_vod_videos_owner_created`；`idx_vod_videos_stage_ready` | [000002](file:///c:/Users/79042/Desktop/media-project/migrations/postgres/000002_vod_tables.up.sql)、[000005](file:///c:/Users/79042/Desktop/media-project/migrations/postgres/000005_vod_tiered_transcode.up.sql)、[000008](file:///c:/Users/79042/Desktop/media-project/migrations/postgres/000008_vod_video_size_and_fingerprint.up.sql) |
| `vod.video_profiles` | `video_id`、`quality`、`width`、`height`、`bitrate_kbps`、`codec`、`playlist_path` | 唯一索引 `(video_id, quality, codec)`，外键级联删除 | [000002](file:///c:/Users/79042/Desktop/media-project/migrations/postgres/000002_vod_tables.up.sql) |
| `vod.upload_sessions` | `session_id`、`video_id`、`owner_uid`、`raw_object_key`、`size_bytes`、`upload_mode`、`multipart_upload_id`、`part_size_bytes`、`total_parts`、`sha256(96)`、`completed`、`expires_at` | 断点续传部分索引 `(owner_uid, sha256, size_bytes) WHERE completed=FALSE AND multipart_upload_id<>''` | [000002](file:///c:/Users/79042/Desktop/media-project/migrations/postgres/000002_vod_tables.up.sql)、[000007](file:///c:/Users/79042/Desktop/media-project/migrations/postgres/000007_vod_multipart_upload.up.sql)、[000008](file:///c:/Users/79042/Desktop/media-project/migrations/postgres/000008_vod_video_size_and_fingerprint.up.sql) |
| `vod.watch_history` | `user_uid`、`video_id`、`episode`、`position_sec`、`duration_sec`、`progress_percent`、`completed`、`title`、`cover_path`、`watched_at` | 主键 `(user_uid, video_id)`；按用户最近观看倒序索引 | [000006](file:///c:/Users/79042/Desktop/media-project/migrations/postgres/000006_vod_watch_history.up.sql) |

---

## 模块四：各环节代码级实现细节、配置参数与避坑清单

### 4.1 阶段一：上传申请、指纹去重与完整性校验

1. **内存安全指纹计算**（[fileFingerprint.ts](file:///c:/Users/79042/Desktop/media-project/web/apps/portal/src/utils/fileFingerprint.ts)）：
   - `file.size <= 16 MiB`：全量 `SHA-256`（64 位十六进制）；
   - `file.size > 16 MiB`：仅切片读取**首 4 MiB + 尾 4 MiB**，与 `name|size|lastModified|headLen|tailLen` 拼接再哈希，加 `s1:` 前缀（67 字符），杜绝浏览器读 500MB+ 视频 OOM；
   - 非安全上下文无 `crypto.subtle` 时降级为 `fb:` 前缀，后端明确禁止 `fb:` 参与秒传。
2. **双层去重策略**（[vod.go](file:///c:/Users/79042/Desktop/media-project/app/media-vod/internal/biz/vod.go#L232-L255)）：
   - 先查 `FindReadyBySHA256(sha256, sizeBytes)`：已上架同片秒传直出 `instant_hit = true`；
   - 再查 `FindInFlightByOwnerSHA256(ownerUID, sha256, sizeBytes)`：同用户正在 `TRANSCODING` / `AUDITING` 中的同片直接复用（`instant_hit = true, resumed = true`），防止用户连点造成重复转码。
3. **单片 vs S3 分片自动规划**（[multipart.go](file:///c:/Users/79042/Desktop/media-project/app/media-vod/internal/biz/multipart.go#L16-L80)）：
   - `< 16 MiB`：`single` 模式，下发 AWS SigV4 单片 PUT 预签名 URL；
   - `>= 16 MiB`：`multipart` 模式，默认 `8 MiB/片`（遵守 S3 最小 `5 MiB`、最多 `10,000` 片规范，按 `1 MiB` 向上对齐），会话 TTL `24h`，单批次最多签发 `100` 个分片 URL（TTL `15min`），支持 `ListParts` 断点续传与 `Abort`。
4. **`CompleteUpload` 强校验护栏**（[REQ-9.1](file:///c:/Users/79042/Desktop/media-project/docs/delivery/phase-9/REQ-9.1-vod-single-upload-statobject.md)）：
   - 校验会话归属 `session.OwnerUID == req.OwnerUID`；
   - 分片模式合并 S3 Multipart 并校验分片完整；
   - 单片直传模式通过 `MinioStorageSigner.StatObject` 发送 SigV4 `HEAD /raw-upload/<key>`，严格验证：**对象存在（非 404）+ `Content-Length > 0` + 字节数与 `session.SizeBytes` 精确一致**，全部通过才标记完成并启动 Temporal DAG。

### 4.2 阶段二：Temporal Parallel Fan-out DAG 编排

代码入口：[workflow.go](file:///c:/Users/79042/Desktop/media-project/app/transcode-worker/internal/biz/workflow.go#L169-L303)

- **3 条 Workflow**：
  - `VodTranscodeWorkflow`（队列 `vod-transcode`）：全梯队转码 + 抽图 Fan-out → 审核；
  - `VodFastPublishWorkflow`（队列 `vod-transcode`）：Stage-1 极速上架（`tier = "fast"`，>=1080p 源片先出 `720p + 480p`）→ 审核；
  - `VodHeatUpgradeWorkflow`（队列 `vod-transcode-hq`）：Stage-2 低优热度升级（`tier = "hq"`，补齐 `1080p` 及可选 `1080p_hevc` 并合并清单，失败按是否源片丢失区分临时回滚或永久标记不可升级）。
- **Parallel Fan-out 并行执行**：
  - `VodThumbnailActivity`（负责 `cover.jpg` + `sprite_%02d.jpg` + `sprites.vtt`）与 `VodTranscodeActivity(SkipThumbnails=true)` 并行拉起；
  - 两者均配置 `StartToCloseTimeout: 60m`、`HeartbeatTimeout: 3m`、`MaximumAttempts: 3`，并将 `NonRetryableTranscodeError`（如源对象 404、空文件）列入 `NonRetryableErrorTypes` 避免无效重试；
  - 任一分支失败即执行 `ReportTranscodeFailedActivity` 把视频置为 `FAILED`，**绝不进入** `VodModerationActivity`。

### 4.3 阶段三：媒体探测、ABR 梯队与全链路 CUDA 零拷贝转码

1. **`ffprobe` JSON 优先探测**（[ffmpeg_packager.go](file:///c:/Users/79042/Desktop/media-project/app/transcode-worker/internal/data/ffmpeg_packager.go#L58-L141)）：
   - 提取视频宽高、编码、精确帧率（`avg_frame_rate` 优先、`r_frame_rate` 兜底）、时长，以及音频编码、采样率、声道数、码率；
   - 探测失败降级解析 `ffmpeg -i` stderr，若仍缺失关键字段则置 `ProbeDegraded = true` 而绝不伪造时长。
2. **ABR 梯队策略**（[vod_transcode_activity.go](file:///c:/Users/79042/Desktop/media-project/app/transcode-worker/internal/data/vod_transcode_activity.go#L1417-L1545)）：
   - 默认全梯队（不向上拉伸，宽按原比例偶数对齐）：
     - 源片 `>= 1080p`：`1080p (5000k)` + `720p (2500k)` + `480p (1000k)`
     - 源片 `>= 720p`：`720p (2500k)` + `480p (1000k)`
     - 源片 `>= 480p`：`480p (1000k)` + `360p (600k)`
     - 更低分辨率：原高 `600k`
   - HEVC 档位码率按同分辨率 H.264 的 **70%** 计算（`1080p_hevc = 3500k`），编码器使用 `hevc_nvenc` / `libx265` + `-tag:v hvc1`。
3. **动态 FPS GOP 计算**（[REQ-9.2](file:///c:/Users/79042/Desktop/media-project/docs/delivery/phase-9/REQ-9.2-vod-audio-dedup-dynamic-gop-fanout-sprites.md)）：
   - `computeGOPFrames(meta.FrameRate, 2.0)`：按 `round(fps * 2.0)` 计算并钳位至 `[24, 240]`，同时绑定 `-g <gop> -keyint_min <gop> -force_key_frames "expr:gte(t,n_forced*6)"`。
4. **纯 Go 透明暗水印 PNG**（[watermark_png.go](file:///c:/Users/79042/Desktop/media-project/app/transcode-worker/internal/biz/watermark_png.go)）：
   - 仅用 Go 标准库内置 5×7 点阵字体将 CRC32 取证标签渲染成 `< 2KB` 透明 `NRGBA` PNG（`alpha ≈ 12/255`，偶数尺寸），零 fontconfig / 外部字体依赖。
5. **全链路 CUDA 显存零拷贝与三级自动回退**（[vod_transcode_activity.go](file:///c:/Users/79042/Desktop/media-project/app/transcode-worker/internal/data/vod_transcode_activity.go#L1836-L1922)，[REQ-9.4](file:///c:/Users/79042/Desktop/media-project/docs/delivery/phase-9/REQ-9.4-vod-full-cuda-zerocopy-and-smart-audio.md) + [REQ-9.5](file:///c:/Users/79042/Desktop/media-project/docs/delivery/phase-9/REQ-9.5-vod-1080p-height-and-shaka-resume-fix.md)）：
   - **L1 全链路 CUDA 零拷贝**（核心滤镜链）：
     ```text
     -hwaccel cuda -hwaccel_output_format cuda -i input.mp4 -i watermark.png
     -filter_complex "[0:v]scale_cuda=format=yuv420p[src];
                      [1:v]format=yuva420p,hwupload_cuda[wm];
                      [src][wm]overlay_cuda=x=8:y=8:eof_action=repeat[wmed];
                      [wmed]scale_cuda=w=1920:h=1080:format=yuv420p:passthrough=0[vout]"
     -map "[vout]" -c:v h264_nvenc -preset p4 -rc vbr -no-scenecut 1 -forced-idr 1
     -g <gop> -keyint_min <gop> -force_key_frames "expr:gte(t,n_forced*6)"
     -bsf:v h264_metadata=colour_primaries=1:transfer_characteristics=1:matrix_coefficients=1
     -avoid_negative_ts make_zero -an -metadata comment=wm:<tag> -movflags +faststart
     ```
     > **关键避坑点**：① `overlay_cuda` 要求底图为 `yuv420p` 而非 `nv12`；② `overlay_cuda` 会做 32px 垂直对齐（`1080 → 1088`），后置 `scale_cuda` **必须加 `:passthrough=0`** 才能强制输出精准 `1920×1080`；③ CUDA 硬件帧不可加 `-pix_fmt yuv420p` 或 `-colorspace bt709`（会触发 CPU `auto_scale` 报错 `-40`），必须改用 `-bsf:v h264_metadata` / `hevc_metadata`。
   - **L2 半 GPU 回退**：遇到 10-bit HEVC / AV1 或无 CUDA 滤镜时，自动清残余文件并回退到「CPU 解码/滤镜 + `h264_nvenc`」；
   - **L3 CPU 软编回退**：无 GPU 或 NVENC 会话满时自动回退到 `libx264` / `libx265`（受 `VOD_FFMPEG_THREADS` 限流保护宿主机）。
6. **音视频分离与智能 `-c:a copy`**（[vod_transcode_activity.go](file:///c:/Users/79042/Desktop/media-project/app/transcode-worker/internal/data/vod_transcode_activity.go#L1927-L1955)）：
   - 所有视频档位均 `-an` 纯视频输出；
   - 仅当源片含音轨时独立生成 1 份 `audio.mp4`：满足 `aac + 48000Hz + 2ch + <= 320kbps` 时直接 `-c:a copy`，否则重编为 `aac 128k 48kHz stereo`（拷贝失败亦自动回退重编）；纯静音视频优雅跳过不报错。

### 4.4 阶段四：Shaka Packager 单份 CMAF + 双清单 + CBCS DRM + 并发上传

代码入口：[ffmpeg_packager.go](file:///c:/Users/79042/Desktop/media-project/app/transcode-worker/internal/data/ffmpeg_packager.go#L273-L370)

- **分离打包输入**：N 路纯视频中间 MP4 各自映射为 `stream=video`（`v0_$Number$.m4s` + `v0_init.mp4` + `v0.m3u8`），独立 `audio.mp4` 映射为 1 条 `stream=audio`（`a0_$Number$.m4s` + `a0_init.mp4` + `a0.m3u8`）。
- **双清单与静态 VOD**：
  - 必带 `--generate_static_live_mpd`（产出 `type="static"` 点播 MPD）、`--segment_duration 6`、`--mpd_output cmaf/manifest.mpd`、`--hls_master_playlist_output cmaf/master.m3u8`。
- **CBCS 加密与本地 ClearKey 闭环**（[REQ-8.6](file:///c:/Users/79042/Desktop/media-project/docs/delivery/phase-8/REQ-8.6-vod-clearkey-eme-drm-playback.md)）：
  - 启用 DRM 时附加 `--enable_raw_key_encryption --protection_scheme cbcs --clear_lead 0 --keys label=:key_id=<kid>:key=<key> --hls_key_uri skd://<kid>`；
  - `VOD_DRM_ENABLE_CLEARKEY=true` 时 `--protection_systems Widevine,FairPlay,Common`（写入 W3C Common PSSH），并在打包后对加密 HLS 子清单幂等注入 `#EXT-X-KEY:METHOD=SAMPLE-AES,URI="clearkey://<kid>",KEYID=0x<kid>,KEYFORMAT="org.w3.clearkey",KEYFORMATVERSIONS="1"`；生产环境设为 `false` 即可只保留商业 `Widevine,FairPlay`。
- **并发上传与本地磁盘守卫**：
  - 使用 `uploadFilesConcurrently` 按 `VOD_UPLOAD_CONCURRENCY`（默认 `8`）并发上传全量产物至 MinIO `vod-media/<videoId>/`，自动映射 `.mpd` / `.m3u8` / `.m4s` / `.vtt`（`text/vtt; charset=utf-8`）Content-Type；
  - 转码前 `checkScratchAdmission` 检查暂存盘使用率（`VOD_MAX_SCRATCH_USAGE_RATIO`），超限拒绝接单防磁盘打爆。

### 4.5 阶段五：多雪碧图 `sprite_%02d.jpg` + `sprites.vtt`

代码入口：[sprite_vtt.go](file:///c:/Users/79042/Desktop/media-project/app/transcode-worker/internal/data/sprite_vtt.go)

- **网格与帧数上限**：每张 `5×5`（25 帧），单帧 `160×90`（单张 `800×450`），全片上限 `200` 帧（最多 8 张图）。
- **自适应采样间隔**：`< 25s` 短片 `1s/帧`；普通视频默认 `5s/帧`；长片按 `max(5, ceil(durationSec / 200))` 自动放宽间隔。
- **长片关键帧快抽**：`durationSec >= 120s` 时优先用 `-skip_frame nokey` 仅解关键帧提速，失败自动回退全帧解码；随后生成标准 WebVTT `sprites.vtt` 随 `cover.jpg`、`sprite_*.jpg` 一并上传。

### 4.6 阶段六：内容安全审核、回调与僵尸任务回收

- **Fail-Closed 审核**（[vod.go](file:///c:/Users/79042/Desktop/media-project/app/media-vod/internal/biz/vod.go#L182-L230)）：
  - `VodModerationActivity` 回调 `media-vod` `SubmitForModeration`，聚合审查标题、抽帧标签与音频转写文本；
  - 未配置审核器或审核调用报错时**绝不自动通过**，直接报错等待重试/人工介入；命中违禁词则置为 `BLOCKED`（`MEDIA_AUDIT_STATUS_REJECTED`），审核通过才进入 `READY`（`MEDIA_AUDIT_STATUS_APPROVED`）。
- **Reaper 与热度调度**：
  - `app/media-vod/internal/server/reaper.go` 定期清理过期未完成上传会话、回收超时僵尸 `TRANSCODING` 视频及卡死 `HQ_QUEUED` 任务；
  - `app/media-vod/internal/server/heat_scheduler.go` 消费 ClickHouse 播放热度，触发 Stage-2 `VodHeatUpgradeWorkflow`。

### 4.7 阶段七：播放鉴权、Web 双核播放器、ABR 归一化与续播

1. **播放会话聚合（`GET /api/v1/vod/videos/{id}/playback`）**：
   - 校验视频必须为 `READY` 且过审，否则直接拒绝；
   - 调 `gslb-cdn` 生成多线路签名地址（DASH `.mpd` + HLS `.m3u8`）；
   - 调 `drm-license` 签发 `60s` 一次性且绑定 `video_id` 的 `play_token` + 脱敏动态水印配置（`opacity`、`fontSizePx`、`driftIntervalMs`）。
2. **播放协议分支**（[vodPlaybackProtocol.ts](file:///c:/Users/79042/Desktop/media-project/web/apps/portal/src/utils/vodPlaybackProtocol.ts#L34-L50)）：
   - Safari / iOS 原生支持 HLS 且 `.m3u8` 非空 → 走原生 HLS；
   - MSE 浏览器且 `.mpd` 非空 → 走 **Shaka Player DASH**（主路径）；
   - 其余情况平滑降级 **`hls.js`**。
3. **ClearKey EME 真解密**（[PlayerStage.tsx](file:///c:/Users/79042/Desktop/media-project/web/apps/portal/src/components/PlayerStage.tsx#L821-L855)）：
   - Shaka 配置 `drm.servers['org.w3.clearkey'] = '/drm/v1/clearkey?video_id=...&play_token=...'` 并在 `NetworkingEngine` 注入 `X-Video-ID` / `X-Play-Token` 请求头；
   - `drm-license` 原子消费 Token + 校验 `video_id` 匹配 + 从 KMS 派生一致的 16 字节 `keyID/contentKey`，以无填充 Base64URL 输出标准 W3C JWK JSON。
4. **画质菜单与 `1088 → 1080P` 归一化**（[qualityControl.ts](file:///c:/Users/79042/Desktop/media-project/web/apps/portal/src/lib/qualityControl.ts#L92-L111)）：
   - 统一导出 `normalizeDisplayHeight`，将历史或第三方 H.264 宏块对齐高 `1088` 归一化为 `1080`，保留原始 Shaka `trackId`，使右上角状态徽章（`DRM · DASH · 自适应 ABR · 1080P`）、画质菜单（`1920×1080`）与手动切档（`selectVariantTrack(targetTrack, false)` 保留缓冲无缝切换）完全一致。
5. **Shaka DASH 断点续播与后端观看历史**（[PlayerStage.tsx](file:///c:/Users/79042/Desktop/media-project/web/apps/portal/src/components/PlayerStage.tsx#L882-L928)、[VodPlayerPage.tsx](file:///c:/Users/79042/Desktop/media-project/web/apps/portal/src/pages/VodPlayerPage.tsx)）：
   - 页面打开时并行请求 `playback` 与后端 `GET /api/v1/vod/history`；
   - Shaka 分支屏蔽 `loadedmetadata` 抢先 seek，通过 `resolveShakaStartTime` 决策起播点（切线路保留进度 `pendingResumeTime` 优先于首次断点 `initialPositionSec`），直接调用 `await player.load(src, startTime)` 让 Shaka 直接拉取目标时间对应分片（如 `10:45` 直接拉 `v0_108.m4s`），加载完成后再弹续播 Toast；
   - 播放期间每 5 秒、暂停、拖动结束与 `pagehide` 实时调用 `PUT /api/v1/vod/history/{videoId}` 持久化至 PostgreSQL。
6. **WebVTT 多雪碧图按需预览**（[spriteVtt.ts](file:///c:/Users/79042/Desktop/media-project/web/apps/portal/src/utils/spriteVtt.ts)、[SpritePreview.tsx](file:///c:/Users/79042/Desktop/media-project/web/apps/portal/src/components/SpritePreview.tsx)）：
   - 识别 `.vtt` 自动拉取并缓存 Cue 列表，仅在鼠标悬停进度条时按需请求对应分页 `sprite_XX.jpg` 裁切渲染，同时向后兼容旧版单张 `10×6` `sprite.jpg`。

---

### 4.8 核心运行参数速查表

| 服务 | 环境变量 | 推荐 / 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `transcode-worker` | `VOD_USE_NVENC` | `true`（有 NVIDIA GPU） | 开启后宿主机优先走全链路 CUDA 零拷贝，自动三级回退 |
| `transcode-worker` | `VOD_DRM_ENABLE_CLEARKEY` | 开发 `true` / 生产 `false` | 控制 Shaka 是否写入 Common PSSH 与 HLS ClearKey 标签 |
| `transcode-worker` | `VOD_FFMPEG_THREADS` | `4` | 软编降级时的线程上限，避免打满宿主机 CPU |
| `transcode-worker` | `VOD_UPLOAD_CONCURRENCY` | `8` | 转码产物并发上传 MinIO 协程数 |
| `transcode-worker` | `VOD_MAX_SCRATCH_USAGE_RATIO` | 默认 `0.85`（本机可设 `0.95`） | 本地暂存目录所在磁盘使用率准入红线 |
| `drm-license` | `DRM_CLEARKEY_ENABLED` | 开发 `true` / 生产 `false` | 是否放行 `POST /drm/v1/clearkey` 端点 |
| `media-vod` | `MINIO_ENDPOINT` / `MINIO_PUBLIC_ENDPOINT` | `http://127.0.0.1:9000` | 内网 S3 操作地址与签发给浏览器的公网直传地址 |

### 4.9 历史演进与典型排障索引

- **缺陷归档**：[BUG-001 切档卡顿/早停](file:///c:/Users/79042/Desktop/media-project/docs/bugs/BUG-001-vod-quality-switch-stall-early-end.md) · [BUG-002 完成上传缺归属权](file:///c:/Users/79042/Desktop/media-project/docs/bugs/BUG-002-vod-complete-upload-missing-ownership-check.md) · [BUG-005 审核自动放行漏洞](file:///c:/Users/79042/Desktop/media-project/docs/bugs/BUG-005-vod-auto-approve-moderation-bypass.md) · [BUG-006 采样指纹秒传缺大小校验](file:///c:/Users/79042/Desktop/media-project/docs/bugs/BUG-006-vod-instant-hit-sampled-fingerprint-no-size-check.md) · [BUG-007 HQ 队列卡死无回收](file:///c:/Users/79042/Desktop/media-project/docs/bugs/BUG-007-vod-hq-queued-stuck-no-reconciliation.md) · [BUG-008 HQ 回调覆写非 READY 状态](file:///c:/Users/79042/Desktop/media-project/docs/bugs/BUG-008-vod-hq-callback-overwrites-non-ready-status.md)
- **Phase 9 生产对齐交付记录**：[REQ-9.1 StatObject 校验](file:///c:/Users/79042/Desktop/media-project/docs/delivery/phase-9/REQ-9.1-vod-single-upload-statobject.md) · [REQ-9.2 音频解耦/动态 GOP/Fan-out/WebVTT](file:///c:/Users/79042/Desktop/media-project/docs/delivery/phase-9/REQ-9.2-vod-audio-dedup-dynamic-gop-fanout-sprites.md) · [REQ-9.3 Shaka DASH 与 WebVTT 前端](file:///c:/Users/79042/Desktop/media-project/docs/delivery/phase-9/REQ-9.3-web-shaka-dash-and-webvtt-sprites.md) · [REQ-9.4 全链路 CUDA 零拷贝与智能音频拷贝](file:///c:/Users/79042/Desktop/media-project/docs/delivery/phase-9/REQ-9.4-vod-full-cuda-zerocopy-and-smart-audio.md) · [REQ-9.5 1080p 对齐与 Shaka 续播修复](file:///c:/Users/79042/Desktop/media-project/docs/delivery/phase-9/REQ-9.5-vod-1080p-height-and-shaka-resume-fix.md)
