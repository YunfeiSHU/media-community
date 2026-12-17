# Media Platform（视频点播 + 直播 + 互动连麦架构与工程规范）

本项目旨在建设一套面向 **Web（PC / 移动端 H5）** 全终端、支撑 **10万+ 峰值并发** 的音视频平台，完整覆盖 **视频点播（VOD）、常规直播、超低延迟连麦 / PK、高并发弹幕礼物互动、严格版权保护（DRM + 双水印）**。

核心采用 **Go (`go-kratos/kratos`) + 开源媒体引擎（SRS / LiveKit / Centrifugo / FFmpeg / Shaka Packager / Temporal）+ 多云商用 CDN** 混合架构。

---

## 文档导航

| 编号 | 文档 | 核心内容 |
| :--- | :--- | :--- |
| **01** | [总体软件架构设计](docs/01-architecture.md) | 架构设计原则、总体分层拓扑、点播 / 直播 / 连麦 / 互动核心链路与 QoE 容灾闭环 |
| **02** | [技术栈选型与开源组件清单](docs/02-tech-stack.md) | 全栈开源选型依据、Go Kratos 配套生态、备选切换条件及明确禁止项（避坑红线） |
| **03** | [微服务边界与研发规范约束](docs/03-service-boundaries-and-specs.md) | 8 个核心服务职责矩阵（MUST DO / MUST NOT）、Monorepo 目录规范、Protobuf 协议与稳定性红线 |
| **04** | [版权保护、多云 CDN 与 Web 兼容规范](docs/04-drm-security-and-cdn.md) | PC / iOS Safari 协议矩阵、CMAF + CBCS（Widevine/FairPlay）加密时序、双水印、多 CDN 调度与内容审核 |
| **05** | [生产与预发环境配置清单](docs/05-provisioning-checklist.md) | 域名、SSL、DRM 商业授权、CDN & CORS、OSS、K8s 三类节点池、开源中间件与 Nacos/Secret 全量 Checklist |
| **06** | [本地开发方案与研发路线图](docs/06-local-dev-and-roadmap.md) | 本地 Docker 底座拉起步骤、3 分钟冒烟验证，以及 4 阶段研发与 10万+ 并发压测上线路线图 |
| **07** | [前端 UI 设计规范与效果图](docs/07-ui-design-spec.md) | PC 与移动端 H5 四张高保真效果图、W3C Design Tokens、播放器层级堆叠与 iOS Safari 适配约束 |
| **07** | [研发交付追踪与工程治理看板](docs/delivery/README.md) | 4 阶段 17 个小需求的全生命周期评审、设计、单测/回归与 Git 追溯看板 |

---

## 本地快速启动（流媒体与互动中间件）

本仓库已内置开箱即用的本地最小联调编排文件：

- [`local-infra/docker-compose.yml`](local-infra/docker-compose.yml)（PostgreSQL + Redis + MinIO + SRS + LiveKit + Centrifugo）
- [`local-infra/configs/srs.conf`](local-infra/configs/srs.conf)
- [`local-infra/configs/livekit.yaml`](local-infra/configs/livekit.yaml)
- [`local-infra/configs/centrifugo.json`](local-infra/configs/centrifugo.json)

```bash
cd local-infra
docker compose up -d
```

> 详细的冒烟测试、宿主机 Temporal CLI 启动方式及后续研发步骤，请阅读 [06. 本地开发方案与研发路线图](docs/06-local-dev-and-roadmap.md)。
