# 02. 技术栈选型与开源组件清单

本文档固化项目各层的标准技术栈、GitHub 开源组件选型依据、备选方案及明确禁止使用的过时组件。

---

## 1. 全栈选型总览

| 分层 | 标准选型 (GitHub / 产品) | 语言 / 形态 | 选型核心理由 |
| :--- | :--- | :--- | :--- |
| **业务微服务框架** | `go-kratos/kratos` | Go 1.26+ | B 站音视频业务沉淀；HTTP + gRPC 同源生成；原生 BBR 过载保护与完善中间件生态 |
| **API 入口网关** | `apache/apisix` (或 `openresty/openresty`) | Lua / Nginx | 高并发动态路由、CORS、JWT 预校验、限流与边缘鉴权 |
| **常规直播源站** | `ossrs/srs` (SRS v5+) | C++ | 社区最活跃，开箱支持 RTMP / FLV / HLS / LL-HLS / SRT / WebRTC、DVR 录制与主备集群 |
| **连麦 / PK SFU** | `livekit/livekit` + `livekit/egress` | Go | 现代开源 WebRTC 标杆；支持万人房、强类型 Go SDK 与云端合流转推 SRS |
| **点播分片直传** | `tus/tusd` + `transloadit/uppy` (或 OSS STS 直传) | Go / TS | 标准化断点续传与浏览器大文件分片上传 |
| **媒体转码引擎** | `FFmpeg/FFmpeg` (NVIDIA NVENC / QSV) | C | 音视频处理事实标准，GPU 硬编大幅降低单位转码成本 |
| **切片与 DRM 封装** | `shaka-project/shaka-packager` | C++ | Google 开源，原生输出 CMAF (fMP4) + CBCS 统一加密切片（通吃 Widevine & FairPlay） |
| **工作流编排** | `temporalio/temporal` (Go SDK) | Go | 高可靠 DAG 流水线编排，原生支持重试、超时、补偿与状态可视化 |
| **弹幕 / 聊天室网关** | `centrifugal/centrifugo` (v5+) | Go | 原生 gRPC 推送 API + Redis Cluster 水平扩展，轻松承接 10万+ 长连接广播 |
| **对象存储** | 公有云 OSS/S3（本地开发用 `minio/minio`） | 托管 / Go | S3 协议兼容，便于跨云迁移与冷热分层归档 |
| **公网分发网络** | 2~3 家商用 CDN（阿里云/腾讯云/网宿/Cloudflare） | 商用服务 | 200 Gbps 峰值带宽下，商用 CDN 比自建多运营商 BGP 更稳、更省钱 |
| **Web 播放器内核** | `shaka-project/shaka-player` + `xqq/mpegts.js` + `video-dev/hls.js` | TypeScript | 分别覆盖点播/DRM、PC 低延迟 FLV、H5/LL-HLS；需自研一层统一适配 SDK |
| **Web 连麦 SDK** | `livekit/client-sdk-js` | TypeScript | 与 LiveKit 服务端无缝匹配 |
| **数据库与缓存** | PostgreSQL 16 + Redis 7 Cluster | C | PG 保证强一致业务与账务，Redis 扛高频状态、限流与原子扣减 |
| **消息队列与分析** | Apache Kafka (`segmentio/kafka-go`) + ClickHouse | Go / C++ | Kafka 承接礼物/弹幕/QoE 高吞吐削峰（当前 Go 侧采用纯 Go `segmentio/kafka-go` 驱动）；ClickHouse 支撑毫秒级 QoE 聚合分析 |
| **配置与服务发现** | `pkg/config.HotConfigStore`（文件 / K8s ConfigMap 热加载）+ K8s DNS | Go / K8s | 支持 CDN 权重、弹幕限流、礼物价目表与灰度开关运行期热更新（预留 Nacos / Etcd 适配扩展点） |
| **可观测性** | Prometheus + Grafana + Loki + OpenTelemetry | Go / 生态 | SRS / LiveKit / Centrifugo / Kratos 均原生暴露标准指标与 Trace |

---

## 2. Go 微服务配套生态选型（与 Kratos 强绑定）

| 能力 | 推荐选型 | 使用边界说明 |
| :--- | :--- | :--- |
| **Protobuf 管理** | `bufbuild/buf` + `kratos-cli` | 强制统一 Lint、破坏性变更检查并生成 Go 服务端代码；前端 TS Wire 类型采用三层隔离手写维护，并由 CI 脚本 `scripts/check-proto-ts-contract.mjs` 强制校验与 `.proto` 字段一致性 |
| **依赖注入** | `google/wire` | Kratos 官方标配，编译期静态注入，禁止运行时反射容器 |
| **数据库访问** | `jackc/pgx/v5`（手写参数化 SQL）+ `sqlc`（Schema 校验） | 全仓业务服务（`media-vod`、`live-ctrl`、`interact`、`drm-license`）统一基于 `pgx/v5` 原生连接池与显式事务/行锁编写参数化 SQL；[`sqlc.yaml`](../sqlc.yaml) 与 `pkg/db/sqlc` 仅用于迁移 Schema 与高频查询形状校验，暂未引入 `gorm` |
| **Kafka 客户端** | `segmentio/kafka-go` | 纯 Go 实现，支持 `kafka.Writer` / `kafka.Reader` 与上下文超时透传（当前全仓事件发布与消费均使用该驱动；如需极致吞吐可在后续平滑迁移至 `twmb/franz-go`） |
| **数据库迁移** | `golang-migrate/migrate` 或 `ariga/atlas` | 所有 Schema 变更必须版本化入库，禁止手动在生产库改表 |
| **并发聚合** | `golang.org/x/sync/errgroup` | `bff-web` 聚合多下游 gRPC 必用，统一透传超时 Context |

---

## 3. 备选方案评估（何时考虑切换）

| 当前选型 | 备选方案 | 何时切换 |
| :--- | :--- | :--- |
| `ossrs/srs` | `ZLMediaKit/ZLMediaKit` | 若未来需要深度对接安防监控（GB28181 / RTSP 摄像机拉流）或极端压榨单机 C++ 并发时优先考虑 |
| `go-kratos/kratos` | `zeromicro/go-zero` 或 `cloudwego/kitex + hertz` | 仅当团队已有深度 `go-zero` 或字节 CloudWeGo 内部基建沉淀时切换，不建议中途混用多套框架 |
| 离线全量预切片 | `kaltura/nginx-vod-module` | 若未来点播长尾视频极多（大量视频几乎无人播放），可用其按需将 MP4 动态封装为 HLS/DASH 以压缩存储成本 |
| `centrifugal/centrifugo` | `Terry-Mao/goim` | 仅当需要完全自定义二进制私有协议或特殊自定义分发算法时再考虑自研/二开 `goim` |

---

## 4. 选型红线与避坑清单（明确禁止项）

1. **禁止新项目引入 `arut/nginx-rtmp-module`**：多年未活跃维护，缺乏 SRT、WebRTC、LL-HLS 能力，且高并发扩展性差。
2. **禁止使用已废弃的 `bilibili/flv.js`**：已停止维护，Web 端 HTTP-FLV 播放统一使用其现代继任者 **`xqq/mpegts.js`**。
3. **禁止使用 DOM 节点渲染直播弹幕**：10万+ 在线房间高并发弹幕下 DOM 重排会瞬间卡死移动端 H5，必须使用 **Canvas / WebGL** 渲染。
4. **禁止纯 CPU 跑生产级大规模实时转码与混流**：1080p 多路实时转码纯 CPU 成本极高，生产环境必须使用 **NVIDIA L4 / T4 GPU (NVENC)** 节点池。
5. **禁止自建公网全网边缘 CDN**：源站、转码、连麦网关全部开源自建可控成本；但 200 Gbps 公网下行必须走商用 CDN 集群。
6. **禁止将弹幕/聊天室直接耦合进 SRS 或业务 API 进程**：长连接必须独立隔离在 `Centrifugo` 网关集群中，避免慢连接拖垮业务接口。
