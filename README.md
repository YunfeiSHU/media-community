# GiliGili 音视频社区（media-platform）

一个前后端分离的云边协同音视频社区平台：React（GiliGili）负责页面、动效与播放器，Java 负责账号、交易与权限，Go 负责点播转码、直播控制、边缘弹幕网关与长连接。覆盖点播分片直传/ABR 转码/播放、直播推流与实时弹幕、点赞收藏关注、商城订单、管理后台与端到端 QoS 观测。

<img src="web/docs/screenshots/home-light.png" alt="首页" width="100%" />

## 1. 项目概览

### 三层职责

| 层 | 服务 | 职责 | 边界 |
| --- | --- | --- | --- |
| **Web** | React SPA（GiliGili） | 秋日森林动效顶栏与主题切换、路由与页面组合、TanStack Query 缓存、Presigned 直传编排、HLS / FLV 播放与 QoS 上报、弹幕渲染与微批消费 | 不判断权限、不计算库存与订单金额，只按后端返回渲染 |
| **Java** | gateway / auth / user / product / order | JWT（RS256/JWKS）校验与身份注入、限流与防伪造代理校验、注册登录与会话撤销广播、资料与关注、商品 / SKU / 库存、订单 / 支付、管理接口 | 不接大文件、不转码、不维持 WebSocket 长连接 |
| **Go** | video / transcode-worker / live / danmaku / danmaku-edge | Presigned 直传签发与独立 FFmpeg ABR/GOP 对齐转码、防盗链签名、点播点赞收藏；直播间与 GSLB 多区调度、开播/结束；边缘弹幕 WS Ticket、100ms 合帧广播与在线人数聚合 | 不处理登录、不扣库存、不下单 |

**分工原则**

- **Web 薄**：只做展示、交互与客户端状态，接口契约统一走 `/api`，业务规则以服务端为准。
- **Java 稳**：账号、权限、商品库存、订单支付这类需要事务与边界校验的写操作放在 Java 服务。
- **Go 快**：大文件、转码、音视频切片、长连接与高并发广播放在 Go 服务，避免阻塞业务服务。

请求链路：`Web → Nginx → Gateway → Java / Go 服务`。Gateway 校验 JWT 后注入
`X-User-Id` / `X-User-Role`，下游服务只信任这两个头。

---

## 2. 技术栈

**前端**

![React 18](https://img.shields.io/badge/React_18-61DAFB?logo=react&logoColor=black&style=flat-square)
![TypeScript 5.6](https://img.shields.io/badge/TypeScript_5.6-3178C6?logo=typescript&logoColor=white&style=flat-square)
![Vite 6](https://img.shields.io/badge/Vite_6-646CFF?logo=vite&logoColor=white&style=flat-square)
![React Router 6](https://img.shields.io/badge/React_Router_6-CA4245?logo=reactrouter&logoColor=white&style=flat-square)
![TanStack Query 5](https://img.shields.io/badge/TanStack_Query_5-FF4154?logo=reactquery&logoColor=white&style=flat-square)
![Zustand 5](https://img.shields.io/badge/Zustand_5-2D3748?style=flat-square)
![Tailwind CSS 3](https://img.shields.io/badge/Tailwind_CSS_3-06B6D4?logo=tailwindcss&logoColor=white&style=flat-square)
![hls.js](https://img.shields.io/badge/hls.js-1F2937?style=flat-square)
![Playwright](https://img.shields.io/badge/Playwright-2EAD33?style=flat-square)

**Java 服务**

![Java 17](https://img.shields.io/badge/Java_17-ED8B00?logo=openjdk&logoColor=white&style=flat-square)
![Spring Boot 3](https://img.shields.io/badge/Spring_Boot_3-6DB33F?logo=springboot&logoColor=white&style=flat-square)
![Spring Cloud 2023](https://img.shields.io/badge/Spring_Cloud_2023-6DB33F?logo=spring&logoColor=white&style=flat-square)
![MyBatis 3](https://img.shields.io/badge/MyBatis_3-B52E31?style=flat-square)
![Nacos](https://img.shields.io/badge/Nacos-1F7A8C?style=flat-square)

**Go 服务**

![Go 1.25](https://img.shields.io/badge/Go_1.25-00ADD8?logo=go&logoColor=white&style=flat-square)
![Gin](https://img.shields.io/badge/Gin-008ECF?logo=gin&logoColor=white&style=flat-square)
![GORM](https://img.shields.io/badge/GORM-00ADD8?style=flat-square)
![MinIO](https://img.shields.io/badge/MinIO-C72E49?logo=minio&logoColor=white&style=flat-square)
![WebSocket](https://img.shields.io/badge/WebSocket-010101?style=flat-square)

**基础设施**

![MySQL 8](https://img.shields.io/badge/MySQL_8-4479A1?logo=mysql&logoColor=white&style=flat-square)
![Redis 7](https://img.shields.io/badge/Redis_7-DC382D?logo=redis&logoColor=white&style=flat-square)
![RabbitMQ](https://img.shields.io/badge/RabbitMQ-FF6600?logo=rabbitmq&logoColor=white&style=flat-square)
![SRS 5](https://img.shields.io/badge/SRS_5-2B2B2B?style=flat-square)
![Nginx](https://img.shields.io/badge/Nginx-009639?logo=nginx&logoColor=white&style=flat-square)
![Docker](https://img.shields.io/badge/Docker-2496ED?logo=docker&logoColor=white&style=flat-square)
![Kubernetes](https://img.shields.io/badge/Kubernetes-326CE5?logo=kubernetes&logoColor=white&style=flat-square)

---

## 3. 代码结构

```text
media-platform/
├─ web/                                  React SPA
│  ├─ src/app/                           路由、布局、全局 Provider
│  ├─ src/pages/                         按业务域拆分的路由页面
│  │  ├─ home/ search/ video/            首页、搜索、播放页
│  │  ├─ upload/ studio/                 投稿、视频/商品管理
│  │  ├─ live/                           直播列表、开播管理、直播间
│  │  ├─ shop/ orders/                   商城、商品详情、订单
│  │  ├─ user/ space/                    他人主页、个人空间、资料编辑
│  │  ├─ admin/ auth/                    管理后台、登录注册
│  │  └─ not-found/
│  ├─ src/entities/                      领域 API + 类型 + TanStack Query hooks
│  │  └─ video live danmaku product order user category admin upload
│  ├─ src/features/                      跨页面能力
│  │  └─ auth/ danmaku/ video-upload/
│  ├─ src/widgets/                       可复用 UI 组合
│  │  └─ site-header/ video-card/ live-card/ player/ danmaku-layer/ empty-state/
│  └─ src/shared/                        api / ws / store / styles / ui / lib (cdn, qos)
│
├─ docs/
│  ├─ acceptance/                        全流程业务验收视频（H.264 1280×720 @ 30fps）
│  ├─ diagrams/                          系统架构图、核心链路流程图与状态机图（PNG）
│  └─ 后端架构全链路代码审查与演进规划.md  分布式五关治理、云边/MQ/写降维代码审查与演进路线
│
└─ backend/
   ├─ gateway-service/                   Spring Cloud Gateway：路由、JWT/JWKS 校验、限流、身份注入
   ├─ auth-service/                      注册、登录、RS256 签发与 JWKS、刷新、登出撤销广播、验证码
   ├─ user-service/                      资料、公开 profiles、关注/粉丝、角色
   ├─ product-service/                   商品、SKU、库存
   ├─ order-service/                     订单、模拟支付
   ├─ cmd/{video,transcode-worker,live,danmaku,danmaku-edge}/  Go 单 module 各进程入口
   ├─ internal/{video,live,danmaku}/     各服务业务代码
   ├─ pkg/                               Go 跨服务共享包：auth / configx / discovery / errs / events / httpx / identity / logx / mediasign / metrics / middleware / response / store / trace
   ├─ platform-contract|api|web/         Java 共享模块：契约 / Dubbo 接口 / servlet 自动装配
   ├─ deploy/                            Compose、Nginx（Origin Shield & CDN 模板）、SRS、Observability、SQL、启停脚本
   └─ docs/                              契约、联调与问题记录
```

前端按 **页面 → 领域实体 → 通用组件** 分层：页面只做组合与交互，接口与缓存收敛在
`entities/*`，鉴权、上传、弹幕等跨页逻辑放在 `features/*`，请求封装、WebSocket、主题与
基础 UI 放在 `shared/*`。

---

## 4. 业务模块

### 4.1 账号与鉴权

| 层 | 实现 |
| --- | --- |
| 前端 | `/login`、`/register`；`features/auth` 保存会话与用户状态；未登录访问受保护页带 `returnTo` 回跳 |
| 后端 | `gateway-service` 统一校验 JWT 并注入 `X-User-Id` / `X-User-Role`；`auth-service` 负责账号与令牌 |

- 手机号 / 邮箱注册，验证码发送与校验
- 登录、刷新令牌、登出；刷新请求单飞 + 跨标签页锁，避免并发刷新互相失效
- 登出写入 JWT 黑名单；密码 BCrypt 存储
- 网关统一鉴权，下游服务不再解析 JWT

### 4.2 用户与社交

| 层 | 实现 |
| --- | --- |
| 前端 | `/space` 我的空间、`/user/:uid` 他人主页、`/settings` 资料编辑；粉丝/关注列表 |
| 后端 | `user-service`：资料读写、批量 profiles、关注关系、粉丝/关注分页、管理员用户查询 |

- 昵称、头像、性别、简介编辑；头像上传走视频服务图片接口
- 公开主页展示作品数、粉丝数、关注数、作品 / 粉丝 / 关注三个 Tab
- 关注 / 取消关注幂等，返回最新关注状态与计数
- 资料与列表均支持游客只读

### 4.3 点播与上传

| 层 | 实现 |
| --- | --- |
| 前端 | `/` 首页、`/search` 搜索、`/video/:id` 播放页、`/upload` 投稿、`/studio/videos` 视频管理 |
| 后端 | `video-service`（`cmd/video`）：视频 CRUD、分片上传、FFmpeg 转码、HLS、封面上传、视频管理 |

- 首页推荐流、分类筛选、关键词搜索、12 条/页分页
- 播放页：HLS 播放、点赞/收藏、UP 主卡、简介与标签、点播弹幕
- 分片上传：5MiB 分片、优先 S3 Presigned PUT 直传对象存储（跨域受限时自动回退网关分片上传）、并发上传、断点续传、失败退避重试、取消
- FFmpeg 一解多编 ABR 转码：独立 `transcode-worker`（或内嵌）生成 `360p / 720p / 1080p` GOP 对齐与版本化目录隔离 HLS，前端轮询转码状态后发布
- 视频管理：我的投稿、数据概览、状态筛选、编辑标题/简介/分区/标签、下架、删除

### 4.4 互动

| 层 | 实现 |
| --- | --- |
| 前端 | 播放页操作区、个人空间「我的收藏」 |
| 后端 | `video-service`（`cmd/video`） 点赞、收藏、收藏列表、计数聚合 |

- 点赞 / 取消点赞、收藏 / 取消收藏，均幂等
- 收藏列表按收藏时间倒序，和「我的投稿」共用视频列表接口
- 首页、收藏、投稿列表统一 12 条一页，页码 + 上一页/下一页；换分类或切 Tab 回第 1 页
- 批量查询当前用户对一屏视频的点赞/收藏状态，避免 N+1

### 4.5 直播

| 层 | 实现 |
| --- | --- |
| 前端 | `/streams` 直播列表、`/streams/manage` 开播管理、`/streams/:id` 直播间 |
| 后端 | `live-service`（`cmd/live`）：直播间、开播/结束、推流地址、心跳、在线人数 |

- 创建直播间、我的直播间、进入房间
- 主播控制台：开始/结束直播，展示 OBS 推流「服务器 / 串流密钥」并支持分别复制
- 观众端：HLS 优先（hls.js），FLV 兜底；直播模式关闭原生进度条
- 20s 心跳、8s 在线人数轮询；房间状态 LIVING / ENDED / FAILED

### 4.6 弹幕

| 层 | 实现 |
| --- | --- |
| 前端 | `features/danmaku` + `widgets/danmaku-layer`；播放页与直播间共用 |
| 后端 | `danmaku-service`（`cmd/danmaku`）：历史查询、发送、WebSocket 广播 |

- 点播：按视频时间轴回放历史弹幕，发送时绑定当前播放进度
- 直播：支持直连 `danmaku-edge` 无状态长连接网关，通过一次性 WS Ticket 建联、100ms 微批合帧（`danmaku_batch`）与在线人数 `ROOM_STATS` 聚合推送
- 弹幕样式、颜色、滚动轨道、密度闸门限流；REST 作为 WS 断线时的兜底

### 4.7 商城与订单

| 层 | 实现 |
| --- | --- |
| 前端 | `/shop` 商城、`/shop/:id` 商品详情、`/studio/products` 商品管理、`/orders` 订单 |
| 后端 | `product-service`：商品/SKU/库存；`order-service`：下单、支付、订单查询 |

- 商品列表、关键词搜索、商品详情、SKU 选择、数量与库存校验
- 下单、模拟支付、订单列表与订单详情
- 商品管理：创建商品与默认 SKU、上架/下架、改价、补库存

### 4.8 管理后台

| 层 | 实现 |
| --- | --- |
| 前端 | `/admin` 五个 Tab，仅 ADMIN 可见入口 |
| 后端 | `video-service`（`cmd/video`）、`user-service`、`live-service`（`cmd/live`） 的管理接口 |

- 分类创建与列表
- 敏感词词库维护
- 强制关闭直播间
- 按 userId 查询用户
- 视频下架

---

## 5. 架构与接口约定

<img src="docs/diagrams/01-system-arch.png" alt="系统全景架构图" width="100%" />

> 完整架构图、核心流程时序图与状态机图（`docs/diagrams/` 共 10 张）及模块原理拆解见 [系统全景设计、核心模块方案与技术选型详解.md](系统全景设计、核心模块方案与技术选型详解.md)。

```text
浏览器
  └─ Nginx（同源入口）
       ├─ /            → web（React SPA）
       ├─ /api         → gateway:8000（JWT 校验 → 注入 X-User-Id / X-User-Role）
       ├─ /ws          → gateway → danmaku-service / danmaku-edge（WebSocket）
       ├─ /media       → MinIO（HLS 分片、封面）
       └─ /live        → SRS（HLS / HTTP-FLV）

gateway ─┬─ auth-service       (8002) 登录 / JWKS / 刷新 / 登出 / 验证码
         ├─ user-service       (8001) 资料 / profiles / 关注
         ├─ product-service    (8003) 商品 / SKU / 库存
         ├─ order-service      (8004) 订单 / 支付
         ├─ cmd/video          (9001) 视频 / 上传签发 / 互动 / QoS
         ├─ cmd/transcode-worker (9011) 独立 FFmpeg ABR 转码池
         ├─ cmd/live           (9002) 直播间 / 开播 / GSLB 调度 / 心跳
         ├─ cmd/danmaku        (9003) 弹幕 REST + 持久化核心
         └─ cmd/danmaku-edge   (9004) 无状态边缘 WebSocket 网关
```

**接口约定**

- 下游服务只信任网关注入的 `X-User-Id` / `X-User-Role`，不解析 JWT。
- 游客可读、登录后读自己的接口使用 `optional-auth`：有令牌则校验并注入，无令牌放行。
- 默认同源部署（Nginx 反代 `/api`、`/media`、`/live`）；需要前后端不同源时，由网关 CORS 白名单 `GATEWAY_CORS_ALLOWED_ORIGINS` 放行。
- 统一响应 `{ code, message, data }`；时间使用 RFC3339 `+08:00`；分页、空值、枚举约定见
  [契约约定.md](backend/docs/契约约定.md)。

---

## 6. 快速开始

### 前端

```bash
cd web
pnpm install
pnpm dev          # http://localhost:5173
```

默认 `VITE_USE_MOCK=1`，没有后端也能用内置数据浏览页面；联调时改为 `0` 或删除该行。

### 后端

```powershell
cd backend/deploy
.\dev-up.ps1      # 起基础设施 + 导表 + 建桶 + 启动 8 个服务
.\dev-down.ps1    # 停止（-KeepInfra 只停服务）
```

首次启动后按
[deploy/db/README.md](backend/deploy/db/README.md)
导入商品/订单表，再执行
[seed-media.sql](backend/deploy/db/seed-media.sql)。

### 前端容器（可选）

```bash
docker compose -f compose.yml -f compose.web.yml --profile web up -d --build
# http://localhost:8080
```

---

## 7. 核心功能业务流程验收视频

以下视频均在 **真实全栈环境**（MySQL / Redis / RabbitMQ / MinIO / Nacos / SRS + Java 5 服务 + Go 3 核心服务 + Vite 前端 `VITE_USE_MOCK=0`）下通过 Playwright 自动化操作并调用真实 FFmpeg 转码与 RTMP 推流录制生成，统一规格为 `1280×720`、`H.264`、`30fps`：

| 验收视频 | 文件路径 | 时长 / 大小 | 覆盖完整业务闭环 |
| :--- | :--- | :--- | :--- |
| **全链路完整验收（合集）** | [acceptance-full-journey.mp4](docs/acceptance/acceptance-full-journey.mp4) | `102.53s` / `3.07 MiB` | 串联以下四大核心业务流程的一镜到底完整验收 |
| **01 账号与首页发现** | [acceptance-01-auth-discovery.mp4](docs/acceptance/acceptance-01-auth-discovery.mp4) | `27.67s` / `787 KiB` | 手机号注册验证码回填与自动登录 → 登出切换管理员登录 → 首页 Banner/轮播切换/分类筛选/深浅主题切换 → 关键词搜索 → 个人资料编辑 → 公开主页查看与关注 UP 主 |
| **02 点播投稿与播放互动** | [acceptance-02-vod-upload-play.mp4](docs/acceptance/acceptance-02-vod-upload-play.mp4) | `29.07s` / `1.13 MiB` | 填写标题简介分区标签 → 上传封面与测试视频 → 分片上传 → FFmpeg 多码率（360p/720p/1080p）真实转码 → 发布跳转播放页 → HLS 起播、点播弹幕发送、点赞收藏 → 刷新回放历史弹幕 → 个人空间「我的收藏/我的投稿」与创作中心视频管理编辑 |
| **03 直播推流与实时弹幕** | [acceptance-03-live-danmaku.mp4](docs/acceptance/acceptance-03-live-danmaku.mp4) | `23.40s` / `771 KiB` | 直播列表 → 开播管理创建直播间 → 主播控制台「开始直播」获取服务器与串流密钥 → FFmpeg 真实 RTMP 推流至 SRS → 自动流转「直播中」并起播画面 → HLS / FLV 协议切换 → WebSocket 实时弹幕发送与聊天栏同步 →「结束直播」关播 |
| **04 商城订单与管理后台** | [acceptance-04-shop-order-admin.mp4](docs/acceptance/acceptance-04-shop-order-admin.mp4) | `22.40s` / `434 KiB` | 商品管理创建商品（含默认规格）并上架 → 会员购商城搜索选品、增减数量下单 → 订单详情「模拟支付」与状态自动流转「已完成」→ 订单列表核验 → 管理后台（分类、敏感词重载、按用户编号查询、强制关播、视频下架面板） |

---

## 8. 文档索引

| 文档 | 内容 |
| --- | --- |
| [系统全景设计、核心模块方案与技术选型详解.md](系统全景设计、核心模块方案与技术选型详解.md) | 云边协同系统全景、术语扫盲、技术选型对比与六大模块图解实现 |
| [后端架构全链路代码审查与演进规划.md](docs/后端架构全链路代码审查与演进规划.md) | 对照分布式五关治理、MQ 有序性与写降维的逐模块代码审查与演进路线 |
| [契约约定.md](backend/docs/契约约定.md) | 信封、时间、分页、空值、ID、枚举、鉴权、媒体地址 |
| [本地联调.md](backend/docs/本地联调.md) | 本机全栈启动与链路验证步骤 |
| [web/README.md](web/README.md) | 前端目录分层与本地开发说明 |
| [web/docs/UI设计规范.md](web/docs/UI设计规范.md) | 设计 token、组件规则与页面截图 |
| [backend/deploy/README.md](backend/deploy/README.md) | Compose、端口、启停与部署 |
| [开发问题记录.md](开发问题记录.md) | 代码 / 业务逻辑问题的根因与修复 |

---

## 9. 运行注意

1. 转码演示需 `VIDEO_TRANSCODER_DRIVER=real`；`mock` 只生成结构正确但没有分片的 m3u8。
2. Windows 受限终端若 `pnpm build` 报 `spawn EPERM`，把 `TEMP` 指向工作区目录再执行。
3. `mock-pay` 只在本地/演示开启（`MOCK_PAY_ENABLED`），生产必须关闭。
4. 浏览器不能直接 RTMP 推流，主播使用 OBS；种子直播间没有真实推流，需 OBS 或
   `/live/dev/publish` 才能验证完整直播链路。
