# Media Platform（视频点播 + 直播 + 互动连麦全栈平台）

[![Media Platform CI](https://github.com/YunfeiSHU/media-community/actions/workflows/ci.yml/badge.svg)](https://github.com/YunfeiSHU/media-community/actions/workflows/ci.yml)

本项目是一套面向 **Web（PC / 移动端 H5）** 全终端、目标 **10万+ 峰值并发** 的音视频平台，完整实现 **视频点播（VOD）、常规低延迟直播、超低延迟连麦 / PK、高并发弹幕礼物互动、版权保护（CMAF CBCS Multi-DRM + 双水印）** 与可观测容灾闭环。

核心采用 **Go (`go-kratos/kratos`) + React/Vite (`@media/player-sdk` / `@media/danmaku-engine`) + 开源媒体引擎（SRS / LiveKit SFU / Centrifugo / FFmpeg / Shaka Packager / Temporal）+ 多云商用 CDN** 混合架构。

---

## 实景运行效果演示（真实点播 · 真实 SRS 直播 · 连麦 PK）

> 以下演示均基于本仓库真实运行环境现场录制：**PostgreSQL + Redis + MinIO + SRS 5 + LiveKit SFU + Centrifugo v5 + Temporal + 7 个 Go Kratos 微服务 + React Portal**，视频与直播画面均为真实解码播放，非静态贴图或 Mock 数据。

### 1. 点播全链路实播（MinIO CMAF + Shaka Packager + DRM 解密 + 双水印 + 清晰度切换）

展示首页片库拉取、进入 MinIO 已转码 1080p/720p/480p CMAF 加密片源、一次性 PlayToken 换取 DRM 许可证解密起播、动态漂移防录屏水印 + 顶栏暗水印以及无缝清晰度切换。

[![点播实播演示](docs/assets/demos/demo-vod-real.webp)](https://github.com/YunfeiSHU/media-community/releases/download/demo-v1.0/demo-vod-real.mp4)

> 🎬 **高清原片（1280×720 H.264 MP4）**：[点击观看 / 下载 `demo-vod-real.mp4`](https://github.com/YunfeiSHU/media-community/releases/download/demo-v1.0/demo-vod-real.mp4)

---

### 2. 真实 SRS 低延迟直播 + Canvas 实时弹幕 + 原子礼物连击

展示真实 `FFmpeg` RTMP 推流至 SRS 5 触发 `on_publish` 签名鉴权开播、浏览器 `mpegts.js` 真实拉取 HTTP-FLV 720p 直播画面、Centrifugo WebSocket 实时推送 Canvas 弹幕，以及 `interact` 原子扣款触发火箭 `×3` 礼物连击动效、实时聊天与贡献榜联动。

[![SRS 直播与弹幕礼物实播演示](docs/assets/demos/demo-live-srs-real.webp)](https://github.com/YunfeiSHU/media-community/releases/download/demo-v1.0/demo-live-srs-real.mp4)

> 🎬 **高清原片（1280×720 H.264 MP4）**：[点击观看 / 下载 `demo-live-srs-real.mp4`](https://github.com/YunfeiSHU/media-community/releases/download/demo-v1.0/demo-live-srs-real.mp4)

---

### 3. 多人连麦审批 + 主播分屏 PK + `< 1s` RTC/CDN 自动回滚保护

展示主播开启 PK 分屏连麦、独立 `egress_token` 推送无冲突 `<roomId>_mix` 双路合流至 SRS、直播间顶部 PK 实时能量条与倒计时、送礼触发连击动效与实时榜单更新，以及观众发起切麦时若 LiveKit WebRTC 握手超 `1000ms` 自动回滚至 CDN 播放且画面零黑屏的容灾兜底机制。

[![连麦与 PK 分屏实战演示](docs/assets/demos/demo-linkmic-pk-real.webp)](https://github.com/YunfeiSHU/media-community/releases/download/demo-v1.0/demo-linkmic-pk-real.mp4)

> 🎬 **高清原片（1280×720 H.264 MP4）**：[点击观看 / 下载 `demo-linkmic-pk-real.mp4`](https://github.com/YunfeiSHU/media-community/releases/download/demo-v1.0/demo-linkmic-pk-real.mp4)

---

## 点播 HTTPS 入口

Windows 本地恢复点播后端可运行 `pwsh -NoProfile -File ./local-infra/scripts/start-vod-backend.ps1`。该脚本复用原有数据库卷，并检查列表、播放接口和样例清单。详见[故障复盘与处理指南](docs/vod-quic-incident.md)。

已有 Portal 服务时，在仓库根目录执行 `go run ./app/vod-edge -cert cert.pem -key key.pem`，通过 [HTTPS 入口](https://127.0.0.1:8443) 打开点播页。证书须受浏览器信任并覆盖访问地址。网关同时提供 HTTP/3、HTTP/2 和 HTTP/1.1。详见[证书、部署和回退验证](docs/vod-edge.md)。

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
| **交付** | [研发交付追踪与工程治理看板](docs/delivery/README.md) | 阶段 1～13 全生命周期评审、设计、单测/回归与 Git 追溯看板 |
| **11** | [设计张力、权衡取舍与技术债台账](docs/11-design-tradeoffs-and-tech-debt.md) | DT-001~021 全局总表索引与处置决策，含字段级信任边界总表与维护约定 |
| **12** | [代码精读路线图与阶段评审记录](docs/12-code-reading-roadmap-and-stage-review.md) | 10 阶段精读路线、已执行阶段覆盖与发现、横切主题、待决事项与修订后路线 |
| **13** | [阶段 4 评审：点播全链路](docs/13-stage-4-vod-pipeline-review.md) | 直传 → Temporal DAG → CMAF → 播放；DT-008~010 / DT-020~021 与 BUG-002 / BUG-005~008 |
| **14** | [阶段 5 评审：直播与连麦](docs/14-stage-5-live-review.md) | 推流鉴权 → Webhook → 麦位 → Egress → 实时 ABR；DT-011 麦位竞态、DT-012 Webhook 永远成功；关联 BUG-003 |
| **15** | [阶段 6 评审：互动与账务](docs/15-stage-6-interact-review.md) | 礼物强一致链路与弹幕削峰；DT-013 扣款后无补偿、DT-014 双钱包一致性、DT-015 进程内状态多副本退化；关联 BUG-004 |
| **16** | [阶段 7 评审：DRM、GSLB 与审核](docs/16-stage-7-drm-gslb-review.md) | PlayToken → 许可证 → 多 CDN 调度；DT-016 DRM 模拟实现与 Token 未绑定资源、DT-017 降级无滞回 |
| **17** | [阶段 8 评审：QoE 闭环与容灾](docs/17-stage-8-qoe-review.md) | 打点 → Kafka → ClickHouse → 健康评估 → 降权 → 热度升档；DT-006 可观测性实现缺失与真实切流链路澄清 |
| **18** | [阶段 9 评审：演进与生产部署](docs/18-stage-9-evolution-deploy-review.md) | 分布式转码、磁盘守卫、K8s 三节点池、KEDA；DT-018 触发器与代码不一致、DT-019 GOP 拼接与 NFR 差距；H2 优雅停机对照 |
| **19** | [点播全链路核实、方案调研与阶段 8 优化规划](docs/19-vod-pipeline-hardening-and-optimization-plan.md) | 点播 6 缺陷 + 9 技术债代码核实、工业界选型与阶段 8（`REQ-8.1`～`REQ-8.4`）分片实施规划 |
| **20** | [直播 / 点播业务全景指南](docs/20-live-streaming-domain-knowledge-and-implementation.md) · [点播指南](docs/20-vod-domain-knowledge-and-implementation-guide.md) | 直播策略 C 懒转码与点播全链路专业知识、业务常识及源码映射 |
| **21~23** | [QoE 审计](docs/21-qoe-quality-audit.md) · [直播控台/QoE 审查](docs/22-live-studio-qoe-backend-review.md) · [实施记录](docs/23-studio-qoe-delivery.md) | 直播控台、推流版本隔离停播与增量 QoE 质检的分阶段审查与本地验收留痕 |
| **24** | [全栈工程加固与多人连麦/PK 闭环分阶段优化规划](docs/24-platform-hardening-and-linkmic-optimization-plan.md) | 阶段 10～13（`REQ-10.1`～`REQ-13.4`）：基线止血与资损清零、多人连麦/PK 闭环、契约/前端/CI 收敛、多副本与 K8s 生产验收 |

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
