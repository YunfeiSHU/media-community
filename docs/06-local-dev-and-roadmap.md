# 06. 本地开发方案与分阶段研发上线路线图

本文档包含两部分：**第一部分**用于开发人员在 15 分钟内拉起本地全套流媒体与互动联调环境；**第二部分**给出从 MVP 骨架到 10万+ 并发压测上线的 4 阶段实施路线图与验收标准。

---

## 第一部分：本地开发方案（Docker 底座 + 本机 Kratos 热跑）

本地开发坚持“**重型媒体/中间件跑在 Docker，Go Kratos 服务和前端跑在宿主机**”原则，便于 IDE 断点调试与秒级重启。开发期**暂不需要**商用 CDN、GPU、ClickHouse 和商业 DRM KMS。

### 1. 宿主机前置工具安装

- **Go 1.22+** 及 Kratos 工具链：`kratos`、`buf`、`wire`、`protoc`
- **Docker & Docker Compose v2**
- **Temporal 本地轻量版**：安装官方 `temporal` CLI，单命令启动内置 UI 与服务：
  ```bash
  temporal server start-dev --ui-port 8233
  ```
- **本地媒体 CLI 工具**：安装 `ffmpeg` 与 `packager`（Shaka Packager）供宿主机 `transcode-worker` 直接调用。
- **推流工具**：安装 OBS Studio 或直接使用 `ffmpeg` 循环推本地测试 MP4。

### 2. 一键拉起本地中间件底座

本地编排与初始配置已固化在仓库的 `local-infra/` 目录中：

- 编排文件：`local-infra/docker-compose.yml`
- 初始配置：`local-infra/configs/srs.conf`、`livekit.yaml`、`centrifugo.json`

```bash
cd local-infra
docker compose up -d
```

启动后各服务本地端口一览：

| 组件 | 端口 | 用途 / 控制台 |
| :--- | :--- | :--- |
| **PostgreSQL** | `5432` | 业务数据库（库名 `video_platform`，账密 `app / app_dev_password`） |
| **Redis** | `6379` | 状态缓存、LiveKit 与 Centrifugo 共享引擎 |
| **MinIO** | `9000` / `9001` | S3 API / Web 控制台 `http://localhost:9001`（`minioadmin / minioadmin`） |
| **SRS** | `1935` / `8080` / `1985` / `10080(udp)` | RTMP 推流 / FLV & HLS 拉流 / HTTP API / SRT |
| **LiveKit** | `7880` / `7881` / `7882(udp)` | WebRTC 信令 / TCP / 单端口 UDP 复用 |
| **Centrifugo** | `8100` / `10000` | WebSocket 与管理台 `http://localhost:8100`（密码 `admin`） / gRPC 推送端口 |
| **Temporal (CLI)** | `7233` / `8233` | gRPC 服务 / Web UI `http://localhost:8233` |

### 3. 本地 3 分钟冒烟验证步骤

1. **初始化对象存储桶**：打开 `http://localhost:9001`，新建 `raw-upload` 与 `vod-media` 两个桶（开发期将 `vod-media` 设为公共读并放开 CORS）。
2. **验证直播推拉流**：
   ```bash
   # 使用 FFmpeg 推一个测试流到 SRS（替换为任意本地 MP4）
   ffmpeg -re -stream_loop -1 -i sample.mp4 -c copy -f flv rtmp://localhost:1935/live/test
   ```
   使用 VLC 或 Web 播放器验证：
   - HTTP-FLV：`http://localhost:8080/live/test.flv`
   - HLS：`http://localhost:8080/live/test.m3u8`
3. **验证互动消息网关**：登录 `http://localhost:8100`，通过左侧 Actions 面板向频道 `room_chat:1001` 发送测试 JSON，确认连接与订阅正常。
4. **联调宿主机 Kratos Webhook**：当 `live-ctrl` 在宿主机 `8001` 端口跑起来后，取消 `local-infra/configs/srs.conf` 和 `livekit.yaml` 中 `http_hooks` / `webhook` 的注释并重启容器，即可打通推流鉴权与房间状态同步。

---

## 第二部分：后续 4 阶段研发与上线路线图

建议按以下 4 个阶段递进交付，避免一次性铺开导致联调阻塞：

### 阶段 1：工程骨架 + 点播与常规直播 MVP 闭环（第 1~3 周）
- **研发任务**：
  - [ ] 初始化 Kratos Monorepo（`api/`、`app/`、`pkg/`、`buf.yaml`、`Makefile`）与 CI 校验（`buf lint` + `buf breaking` + `golangci-lint`）；
  - [ ] 完成 PostgreSQL 核心 Schema 设计与版本化迁移脚本；
  - [ ] 开发 `media-vod` + `transcode-worker`：跑通浏览器分片直传 MinIO → Temporal DAG → FFmpeg 多码率软编 → Shaka Packager 输出 CMAF（阶段 1 先用明文/AES-128）→ 封面与雪碧图提取 → 上架播放；
  - [ ] 开发 `live-ctrl` + `bff-web`：跑通开播鉴权、SRS Webhook 回调、DVR 录制自动转点播、进房并发聚合接口；
  - [ ] 封装 Web 统一播放器 SDK（整合 `Shaka Player` + `mpegts.js` + `hls.js`，兼容 PC 与 iOS Safari）。
- **阶段验收标准**：本地/测试环境完整跑通“视频上传→转码→多清晰度播放”与“OBS 推流→PC/H5 观看→关播生成回放”。

### 阶段 2：超低延迟连麦 + 高并发弹幕与礼物系统（第 4~6 周）
- **研发任务**：
  - [ ] `live-ctrl` 集成 LiveKit Go SDK（连麦房管理、Token 签发、禁麦/踢人）与 **LiveKit Egress** 混流推回 SRS；
  - [ ] Web 端实现“CDN 拉流 ↔ LiveKit 上麦互动 ↔ 下麦回 CDN”平滑切换；
  - [ ] 开发 `interact` 服务：接入 Centrifugo gRPC 广播、实现礼物 Redis Lua 原子扣款 + Kafka 异步落账、实现普通弹幕/点赞 200~500ms 内存聚合限流（对接 Nacos 热调参）；
  - [ ] Web 前端完成 **Canvas / WebGL 高性能弹幕引擎**与礼物特效队列。
- **阶段验收标准**：支持 2~9 人低延迟（`< 500ms`）连麦 PK，同时普通观众无感通过 CDN 观看合流画面；高并发模拟下礼物账务零差错、弹幕不卡顿。

### 阶段 3：严格版权保护 + 多云 CDN 智能调度 + 审核合规（第 7~9 周）
- **研发任务**：
  - [ ] 开发 `drm-license`：对接商业 Multi-DRM KMS（Widevine + FairPlay），`transcode-worker` 切换为 **CMAF + CBCS 统一加密切片**；
  - [ ] 完成转码/混流暗水印注入 + Web 端 `MutationObserver` 守护的 Canvas 动态漂移明水印；
  - [ ] 开发 `gslb-cdn`：接入 2~3 家商用 CDN 的防盗链签名器、配置 CORS、通过 Nacos 热控流量权重，并在前端 SDK 落地主备线路自动故障切换；
  - [ ] 接入音视频与文本内容安全审核 API，跑通高危直播 3 秒内自动强制断流链路。
- **阶段验收标准**：Chrome/Edge/Android（Widevine）与 macOS/iOS Safari（FairPlay）真机加密播放全部通过；手动封禁单家 CDN 线路时播放器 5 秒内自动切流恢复。

### 阶段 4：全链路 QoE、GPU 降本与 10万+ 并发压测上线（第 10~12 周）
- **研发任务**：
  - [ ] 开发 `qoe-ingest` + Kafka + ClickHouse 播放质量平台，搭建 Grafana 大盘并打通“CDN 异常自动降权切流”闭环；
  - [ ] 搭建 K8s 三类生产节点池（含 **NVIDIA L4/T4 GPU + NVENC + KEDA 自动扩缩容**）；
  - [ ] 上线 Web 端 H.265/HEVC 硬件解码能力探测与灰度下发，核验带宽降本收益；
  - [ ] 执行全链路压测与容灾演练：
    - **长连接压测**：Centrifugo 单房间模拟 10万在线 + 高频弹幕/礼物广播；
    - **媒体源站压测**：使用 `ossrs/srs-bench` 与 `livekit-cli load-test` 压测推拉流极限与回源合并效果；
    - **混沌故障演练**：模拟单可用区 SRS 宕机、单家 CDN 故障、Kafka 堆积与 Kratos BBR 过载降级。
- **阶段验收标准**：10万模拟并发下核心指标达标（首帧 TTFF `< 1.5s`、直播卡顿率 `< 1%`、API P99 `< 200ms`、礼物零丢失、单点故障无全局中断），正式灰度放量上线。
