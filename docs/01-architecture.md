# 01. 总体软件架构设计

> **项目定位**：面向 Web（PC / 移动端 H5）全终端的大规模视频点播（VOD）+ 实时直播（Live）+ 超低延迟连麦互动平台  
> **目标规模**：10万+ 峰值同时在线（按 2 Mbps 均码率估算，下行峰值带宽约 **200 Gbps**）  
> **部署模式**：混合架构（开源自建源站 / 转码 / 互动网关 + 多云商用 CDN 分发）  
> **后端主力技术栈**：Go + `go-kratos/kratos`（HTTP + gRPC 双协议微服务）

---

## 1. 架构设计原则

1. **媒体流与业务信令彻底解耦**：SRS / LiveKit 只做纯粹的音视频流收发与合流，所有鉴权、房间状态、账务、弹幕和调度全部下沉到独立业务服务与 Centrifugo 网关。
2. **点播与直播双链路分离、底座复用**：点播偏重离线吞吐、多码率压缩与冷热存储分层；直播偏重低延迟传输、热点回源合并与弱网抗抖动；两者复用对象存储、多云 CDN、全局调度（GSLB）、DRM 版权中心与 QoE 监控。
3. **连麦与大房间分层隔离（控本核心）**：主播与连麦嘉宾（2~9 人）走 WebRTC（`< 500ms`）；10万+ 普通观众绝不走 WebRTC，统一由 `LiveKit Egress` 实时混流推入 SRS，再通过商用 CDN 低成本分发。
4. **多活容灾与降级优先**：源站双可用区热备、商用 CDN 至少接入 2~3 家动态切换、业务层启用 Kratos BBR 自适应过载保护，确保极端并发下核心观看与礼物交易不中断。

---

## 2. 系统总体分层拓扑

```mermaid
flowchart TB
    subgraph Client["Web 消费与生产端 (PC / 移动端 H5)"]
        P1["Shaka Player (点播 / DRM 加密流)"]
        P2["mpegts.js / hls.js (常规直播拉流)"]
        P3["LiveKit Client SDK (主播 / 连麦 WebRTC)"]
        P4["Centrifugo SDK + Canvas (弹幕 / 聊天 / 礼物)"]
    end

    subgraph Edge["边缘接入与分发层"]
        CDN["多云商用 CDN 集群 (2~3 家容灾调度)"]
        APISIX["APISIX / OpenResty 入口网关"]
        SFU["LiveKit SFU 集群 (双可用区)"]
        CENT["Centrifugo 长连接网关集群"]
    end

    subgraph Media["自建媒体源站与处理层 (K8s)"]
        SRS["SRS Origin 源站集群 (主备 + Shield)"]
        EGRESS["LiveKit Egress 混流集群 (GPU)"]
        OSS["对象存储 OSS/S3 (raw-upload / vod-media)"]
        WORKER["transcode-worker (GPU NVENC + Shaka Packager)"]
    end

    subgraph Biz["Go Kratos 微服务控制面"]
        BFF["bff-web (HTTP 聚合层)"]
        VOD["media-vod (媒资与工作流触发)"]
        LIVE["live-ctrl (直播 / 连麦 / Webhook)"]
        GSLB["gslb-cdn (多云调度与防盗链)"]
        DRM["drm-license (Widevine/FairPlay 代理)"]
        INT["interact (礼物强一致 + 弹幕聚合削峰)"]
        QOE["qoe-ingest (播放质量打点采集)"]
    end

    subgraph Infra["数据、编排与可观测底座"]
        PG["PostgreSQL (业务主从)"]
        REDIS["Redis Cluster (状态 / 账务 / 缓存分离)"]
        KAFKA["Kafka (事件 / 账务 / QoE 异步削峰)"]
        TEMP["Temporal (点播 DAG 编排)"]
        CH["ClickHouse (QoE 实时分析)"]
        NACOS["Nacos (配置热更新与发现)"]
        PROM["Prometheus + Grafana + OpenTelemetry"]
    end

    P1 & P2 --> CDN
    P1 & P2 & P4 --> APISIX
    P3 <--> SFU
    P4 <--> CENT

    CDN -->|点播回源| OSS
    CDN -->|直播回源合并| SRS
    SFU -->|Egress 混流 RTMP| EGRESS --> SRS
    SRS -->|DVR 录制归档| OSS
    OSS -->|上传事件| VOD --> TEMP --> WORKER --> OSS

    APISIX --> BFF
    APISIX --> DRM
    APISIX --> QOE
    BFF -->|gRPC 并发聚合| VOD & LIVE & GSLB & DRM & INT
    SRS & SFU -.->|内网 HTTP Webhook| LIVE
    INT -->|gRPC 广播| CENT
    INT --> KAFKA
    QOE --> KAFKA --> CH
    GSLB -.->|QoE 反馈自动切流| CH
```

---

## 3. 核心业务链路设计

### 3.1 视频点播（VOD）全链路

`上传直传 → 事件触发 → DAG 异步处理 → 分层存储 → 多云 CDN 分发 → 播放与 QoE`

1. **客户端分片直传**：浏览器向 `media-vod` 申请临时上传凭证（STS 或 `tusd` 断点续传会话），直接将原始视频上传至 `raw-upload` 桶，流量不经过业务后端；支持文件 Hash 秒传。
2. **Temporal DAG 媒资管道**：
   - 上传回调触发 `Temporal` 工作流；
   - **元信息校验与探测**：`ffprobe` 校验分辨率、编码、时长、音轨合法性；
   - **GPU 多码率并行转码**：`transcode-worker` 调用 FFmpeg NVENC 生成多档清晰度（如 360p / 720p / 1080p，输出 H.264 兜底 + H.265 降本流）；
   - **CMAF 封装与 DRM 加密**：调用 `Shaka Packager` 生成统一 **CMAF (fMP4) + CBCS 加密切片**，一次切片同时产出 DASH `.mpd`（Widevine）和 HLS `.m3u8`（FairPlay）；
   - **衍生治理**：抽取首帧封面、进度条雪碧图、硬编暗水印，并调用内容安全 API 完成审核；
   - **上架归档**：写入 `vod-media` 私有桶并更新数据库状态，原片按生命周期自动转冷存储。
3. **播放起播优化**：前端通过 `bff-web` 获取最优 CDN 签名 URL 与 DRM License Token，配合 `Shaka Player` 自适应码率（ABR）与 HTTP/3 (QUIC) 预建连，压低首帧耗时（TTFF）。

### 3.2 常规直播与连麦（Live + RTC）全链路

`采集推流 → 源站实时处理 → 多延迟档位分发 → 旁路互动`

1. **常规推拉流**：
   - 主播端通过 OBS（RTMP / SRT）或 Web（WebRTC WHIP）推流至 `push.example.com`；
   - SRS 收到推流后同步触发内网 `on_publish` Webhook 至 `live-ctrl` 校验房间权限与推流密钥；
   - SRS 内部完成 `gop_cache` 首帧缓存、HTTP-FLV / HLS / LL-HLS 实时封装、DVR 录制切片与定时抽帧送审；
   - 多家商用 CDN 通过 Origin Shield 回源合并拉流并分发给 10万+ 观众。
2. **连麦 / PK 切换流程**：
   - 主播发起连麦或 PK，双方及连麦嘉宾通过 `LiveKit Client SDK` 进入 `LiveKit` 房间（`< 500ms` 双向互动）；
   - `live-ctrl` 调用 `LiveKit Egress` 启动云端合流，按布局模板合成为单路 RTMP 推往 SRS Origin，普通观众无感知继续观看 CDN 直播流；
   - 当某普通观众申请上麦通过时，前端 SDK 在 1 秒内无缝切入 LiveKit，下麦后立刻切回 CDN。

| 延迟档位 | 适用人群 | 协议选型 | 目标端到端延迟 |
| :--- | :--- | :--- | :--- |
| **超低延迟** | 主播、PK 对手、上麦嘉宾 | WebRTC（LiveKit SFU） | 300ms ~ 500ms |
| **低延迟** | PC 浏览器普通观众 | HTTP-FLV (`mpegts.js`) / LL-HLS | 2s ~ 4s |
| **兼容低延迟** | iOS Safari / 移动端 H5 观众 | HLS / LL-HLS (fMP4) | 3s ~ 6s |

### 3.3 高并发互动链路（弹幕 / 聊天室 / 礼物）

10万+ 同时在线的单个热门房间极易引发“写放大”与客户端渲染卡死，必须实行**消息分级与读写削峰**：

- **强一致链路（礼物 / 付费弹幕 / 禁言踢人）**：
  - 请求进入 `interact` → Redis Lua 脚本原子扣减余额与幂等去重 → 投递 Kafka 异步落 PostgreSQL 账务流水 → 立即通过 gRPC 推入 Centrifugo `room_gift` / `room_sys` 频道（必达，不丢弃）。
- **高吞吐可降级链路（普通弹幕 / 点赞 / 进房提示）**：
  - 进房提示与点赞在 `interact` 内存中按 **200ms ~ 500ms 时间窗口聚合**（合并计数后批量推送）；
  - 普通弹幕按房间配额限流（例如单房每秒上限 20~30 条，支持通过 Nacos 热调整），超出部分直接本地采样丢弃；
  - Web 前端严禁使用 DOM 渲染弹幕，统一采用 **Canvas / WebGL 弹幕渲染引擎**。

---

## 4. 点播 vs 直播核心架构差异对照

| 维度 | 视频点播（VOD） | 视频直播（Live） |
| :--- | :--- | :--- |
| **处理模式** | 离线异步（允许大 GOP、B 帧、多 Pass 极致压缩） | 实时同步（低延迟编码，严禁慢于 1x 实时速率） |
| **核心瓶颈** | 海量存储成本、GPU 转码吞吐、长尾内容回源 | 突发高并发热点、弱网丢包、端到端延迟、回源穿透 |
| **缓存特征** | 切片静态不可变，CDN 可长周期高命中缓存 | 滑动时间窗口，缓存极短（秒级），强依赖回源合并 |
| **高可用重点** | 对象存储多副本、Temporal 失败重试、多 CDN | 双路主备推流、SRS/LiveKit 双活、故障自动切流 |
| **成本最大项** | 下行 CDN 带宽（~65%）、存储与转码算力 | 下行 CDN 带宽（~75%）、RTC 混流与实时转码 GPU |

---

## 5. 可观测性与自动容灾闭环

1. **服务端 QoS**：SRS、LiveKit、Centrifugo、APISIX 与所有 Kratos 服务统一暴露 Prometheus 指标，核心盯防指标包括：推流帧率抖动、回源成功率、GPU 转码排队时长、Centrifugo 连接数与消息延迟、Kratos 接口 P99 与 BBR 拒绝率。
2. **播放端 QoE**：Web 播放器 SDK 每 10 秒及异常瞬间上报心跳至 `qoe-ingest` → Kafka → ClickHouse，计算分地域、分运营商、分 CDN 厂商的 **首帧耗时（TTFF）、卡顿率、播放失败率**。
3. **双轨闭环分工（可观测告警 vs 自动切流）**：
   - **Prometheus + Alertmanager（SLO 告警与合规审计）**：所有 Go Kratos 服务（`bff-web`、`media-vod`、`live-ctrl`、`interact`、`drm-license`、`gslb-cdn`、`qoe-ingest`、`transcode-worker`）及 `vod-edge` 统一通过 OpenTelemetry 注入 TraceContext，并在运维端口（生产 `:9090`，本地分端口避免冲突）暴露 `/metrics`、`/healthz`、`/livez`，覆盖 RED 指标、Kratos BBR 拒绝率、Kafka 投递失败、GPU/Egress 队列深度与 QoE 卡顿/报错计数，直接承接 `deploy/monitoring/alerts.yaml` 的 5 条告警规则。
   - **ClickHouse + GSLB 滞回状态机（实时自动切流）**：`qoe-ingest` 经 Redis 分布式租约选主周期查询 ClickHouse `v_qoe_shadow_3m` 3 分钟滑动视图；当某 CDN 在指定大区连续 `M=3` 个采样周期触发卡顿率 `> 5%` 或报错率 `> 2%` 时，携带内部鉴权令牌调用 `gslb-cdn` 降权（保留最后一条健康兜底线路防全摘除），状态经 Redis Hash + Pub/Sub 实时广播全副本，连续 `K=3` 个健康周期或 `5 分钟`冷却期后自动恢复。
