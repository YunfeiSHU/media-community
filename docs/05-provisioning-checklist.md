# 05. 生产与预发环境配置清单（Provisioning Checklist）

本文档用于指导运维与研发按顺序完成**资质、域名、云资源、开源中间件、Kratos 微服务**的全量配置。  
> **执行提醒**：第一部分（域名备案、SSL 证书、商业 DRM 授权）外部审批周期最长，务必在项目启动 **Day 0** 同步推进。

---

## 一、前置资源：域名、证书与外部授权

- [ ] **独立子域名与 DNS 解析规划**
  - `api.example.com` → APISIX 入口网关（`bff-web` / `drm-license` / `qoe-ingest`）
  - `ws.example.com` → Centrifugo 长连接网关集群
  - `rtc.example.com` & `turn.example.com` → LiveKit SFU 与 TURN 中继
  - `push.example.com` → 主播推流入口（直连 SRS/LiveKit 源站或推流加速，**不走普通拉流 CDN**）
  - `upload.example.com` → 对象存储 / `tusd` 分片直传入口
  - `vod-cdn1.example.com` / `vod-cdn2.example.com` → 多云点播 CDN 加速域名
  - `live-cdn1.example.com` / `live-cdn2.example.com` → 多云直播 CDN 加速域名
- [ ] **SSL/TLS 证书**
  - 签发通配符证书（`*.example.com`）或分域名证书，并配置自动续期（cert-manager / 云厂商托管）；WebRTC 与 Safari FairPlay 强制 HTTPS/WSS。
- [ ] **Multi-DRM 授权与密钥**
  - 推荐：开通第三方商用 Multi-DRM 托管 KMS（Axinom / BuyDRM / ExpressPlay / 阿里云或腾讯云 DRM），获取 `TenantID`、`API Key` 与 `License Proxy Endpoint`；
  - 自建备选：向 Apple 申请 **FairPlay Streaming (FPS) Deployment Package**（`cert` / `privateKey` / `ASk`）及向 Google 申请 Widevine 合作伙伴资质。
- [ ] **内容安全与业务合规**
  - 完成域名 ICP 备案及视听/直播类行业所需合规资质；
  - 申请第三方内容安全 API 凭证（视频抽帧审核 + 音频审核 + 弹幕文本审核）。

---

## 二、云资源、对象存储与多云 CDN 配置

- [ ] **商用 CDN（至少 2 家，按 200 Gbps 峰值提前报备带宽容量）**
  - **点播加速**：回源指向 `vod-media` 私有桶（开启私有桶回源鉴权）；开启 `Range` 回源；`.m4s`/`.mp4` 长缓存（7~30天），`.m3u8`/`.mpd` 短缓存。
  - **直播加速**：回源指向自建 SRS Origin Shield VIP；**开启回源请求合并**；协议同时输出 `HTTP-FLV` 与 `HLS / LL-HLS`。
  - **防盗链鉴权**：各厂商统一开启时间戳+签名鉴权（Type-A/C），妥善保管每家 CDN 的 `AuthKey`。
  - **CORS 跨域响应头（Web 播放必配）**：
    - `Access-Control-Allow-Origin`: 允许前端业务域名（支持动态 Origin 匹配）
    - `Access-Control-Allow-Methods`: `GET, HEAD, OPTIONS`
    - `Access-Control-Expose-Headers`: `Content-Length, Content-Range, Date`
  - **协议优化**：开启 HTTPS、HTTP/2、HTTP/3 (QUIC)，对 `.m3u8`/`.mpd` 开启 Gzip/Brotli。
- [ ] **对象存储（OSS / S3）**
  - 创建 `raw-upload` 桶：私有读写，配置生命周期规则（7~30 天自动转归档冷存储或清理），配置允许浏览器直传的 **CORS 规则**（`PUT/POST/HEAD`）及最小权限 STS IAM Role。
  - 创建 `vod-media` 桶：私有读写，仅授权商用 CDN 回源读取；配置上传完成事件通知（触发 `media-vod` 或投递 Kafka）。
- [ ] **K8s 集群与三类计算节点池**
  - **通用 CPU 节点池**：部署 Kratos 微服务、APISIX、Centrifugo、Temporal、Nacos（配置 HPA 自动扩缩）。
  - **高网络吞吐节点池（双可用区部署）**：部署 SRS Origin 与 LiveKit SFU（选万兆内网、高 PPS、关闭 CPU 超售）；配置安全组/防火墙放行：
    - RTMP：`1935/tcp`
    - SRT：`10080/udp`
    - LiveKit WebRTC 媒体端口段：`50000-60000/udp` + `7881/tcp`
    - TURN 中继：`3478/udp,tcp` + `443/tcp` (TLS，穿透严格企业防火墙)
  - **GPU 弹性节点池**：选用 **NVIDIA L4 / T4**，安装 `NVIDIA Device Plugin` 与 `KEDA`，部署 `transcode-worker` 与 `LiveKit Egress`，按任务队列自动扩缩容。

---

## 三、核心开源媒体与中间件配置

- [ ] **SRS (`srs.conf`)**
  - 启用 RTMP / HTTP-FLV / HLS / LL-HLS / SRT 及 Prometheus Exporter；
  - 配置内网 HTTP Hooks：`on_publish` / `on_unpublish` / `on_dvr` 指向 `live-ctrl` K8s Service；
  - 开启 `gop_cache on`、配置低延迟分片（HLS 1~2s / LL-HLS）与双活 Origin Cluster 热备。
- [ ] **LiveKit (`livekit.yaml` & `egress.yaml`)**
  - 配置 `api_key` / `api_secret`、分布式 Redis Cluster 地址、TURN TLS 证书与端口；
  - 配置内网 Webhook URL 指向 `live-ctrl`；
  - 配置 `LiveKit Egress` 连接 Redis、绑定 GPU 混流参数与 RTMP 回推 SRS 模板。
- [ ] **Centrifugo (`config.json`)**
  - 配置与 `interact` 共享的 `token_hmac_secret_key`；
  - 开启 `grpc_api: true` 并配置 `grpc_api_key`；
  - 配置 `engine: redis`（Redis Cluster 模式，横向扩展承接 10万+ 连接）；
  - 配置隔离的 Namespace：`room_chat`（开启频控）、`room_gift`（必达）、`room_sys`（系统信令）。
- [ ] **APISIX 入口网关**
  - 配置路由：`/api/*` → `bff-web`、`/drm/*` → `drm-license`、`/qoe/*` → `qoe-ingest`；
  - 启用全局 CORS、IP/UID 限流、JWT 预校验、WAF 规则与 Prometheus 监控插件。
- [ ] **数据与异步编排底座**
  - **PostgreSQL（主从高可用）**：建库与分 Schema（`vod`、`live`、`interact`、`billing`），配置定时备份与只读副本。
  - **Redis Cluster（物理拆分两套）**：
    - `redis-state`（持久化开启、`noeviction`）：存账务扣减、幂等锁、房间状态、Centrifugo 引擎；
    - `redis-cache`（`allkeys-lru`）：存热点媒资与列表缓存。
  - **Kafka**：创建核心 Topic（`vod.upload.events`、`interact.gift.ledger`、`interact.danmaku.raw`、`qoe.player.metrics`），合理规划分区数与 3~7 天保留期。
  - **ClickHouse**：建立 QoE 播放日志表（`MergeTree`、按天分区、`TTL 30 DAY` 自动清理）与按分钟聚合的物化视图。
  - **Temporal**：配置持久化数据库、Namespace（`vod-pipeline`）及转码 Activity 重试退避策略。
- [ ] **可观测性栈**
  - 部署 Prometheus + Grafana + Loki + OpenTelemetry Collector，导入 SRS、LiveKit、Centrifugo、APISIX、Kratos 及 GPU NVENC 利用率监控面板，配置核心告警规则。

---

## 四、Kratos 微服务配置管理（Nacos + K8s Secret）

> **安全边界**：所有密钥/密码/证书放入 **K8s Secret / Vault**；所有运行期调度与限流参数放入 **Nacos** 并开启 Kratos `config.Watch` 热生效。

- [ ] **公共配置（全服务统一）**
  - Nacos/Etcd 地址、OpenTelemetry Endpoint、Prometheus `/metrics` 端口、日志级别（生产默认 `INFO` + JSON）、BBR 过载保护参数。
- [ ] **`gslb-cdn` 配置（支持热更新）**
  - 各家 CDN 域名池、`AuthKey`（Secret）、默认签名有效期（5~15 min）；
  - 分地区/运营商流量权重表；
  - 自动切流阈值（如 3 分钟内卡顿率 `> 5%` 或错误率 `> 2%` 自动摘除）。
- [ ] **`media-vod` & `transcode-worker` 配置**
  - OSS Bucket / STS Role、审核 API Key；
  - 转码清晰度档位矩阵（360p/720p/1080p 码率、GOP、H.264/H.265 灰度开关）；
  - `Shaka Packager` CMAF + CBCS 加密模板与 KMS 接口配置。
- [ ] **`drm-license` 配置**
  - Multi-DRM KMS 端点与鉴权密钥（Secret）、PlayToken 有效期（如 60 秒一次性失效）；
  - 前端动态明水印模板（透明度、字号、漂移间隔）。
- [ ] **`live-ctrl` & `interact` 配置（支持热更新）**
  - SRS 集群地址与推流鉴权盐值、LiveKit Key/Secret、连麦最大人数上限；
  - Centrifugo gRPC Endpoint 与 Key；
  - 弹幕聚合时间窗（默认 `300ms`）、单房每秒普通弹幕最大放行上限、大房间紧急降级总开关。
