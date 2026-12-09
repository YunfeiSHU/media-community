# Go 媒体微服务群 · 公共约定

> 适用范围：`cmd/video`（点播）、`cmd/live`（直播）、`cmd/danmaku`（弹幕），同一 module `github.com/example/media-platform`。
> 本文只写三个服务**必须一致**的横切约定：目录骨架、配置、统一响应、错误码、身份传递、
> 消息拓扑、Redis 命名、幂等、时区与单位。
>
> 业务细节见各服务 [`docs/go/<svc>/设计文档.md`](go/) / `接口文档.md`；网关接入见
> [`gateway-service/技术文档.md` §11](../gateway-service/技术文档.md)（3 条直连路由、白名单、WS 查询参数令牌）；
> 踩坑与排查清单见 [`Go微服务-问题解决记录.md`](Go微服务-问题解决记录.md) §9；部署与端口总表见
> [`deploy/README.md`](../deploy/README.md)，整体架构见[根 README](../README.md) §1。

## 1. 服务一览与演进架构

| 服务 / 进程 | 端口 | 核心职责 | Go 侧 MySQL 表 |
| --- | --- | --- | --- |
| `video-service-go` | **9001** | 点播上传（MinIO，含分片断点续传与 S3 Presign 直传）、异步转码触发、`imgproxy`/本地缩略图、防盗链验签、QoS 上报 | `media_video`、`media_video_category`、`media_video_tag`、`media_transcode_task`、`media_upload_session`、`media_video_like`、`media_video_favorite` |
| `transcode-worker` | **9011**（探针） | 独立 FFmpeg 多码率转码 Worker（`--profile worker` 或 `VIDEO_SEPARATE_WORKER=true` 剥离 CPU/IO） | 共用 `media_transcode_task` / `media_video` |
| `live-service-go` | **9002** | 直播间 CRUD、开播/关播状态机、GSLB 多区边缘调度、防盗链签名与验签、在线人数（ZSet + 边缘 WSS 聚合）、SRS 回调、QoS | `media_live_room`、`media_live_record` |
| `danmaku-service-go` | **9003** | 弹幕核心 API（发送/撤回/历史冷热分离/敏感词/双层限流/MQ 异步落库）、WS 票据签发（`ws-ticket`）与单机/分布式广播 | `media_danmaku`、`media_sensitive_word` |
| `danmaku-edge` | **9004** | 无状态边缘 WebSocket 弹幕网关（不连 MySQL/MQ；JWKS/HS256 + 一次性 Ticket 鉴权、Redis Pub/Sub 按需订阅、100ms `danmaku_batch` 合帧、转发发送至 core、聚合推送 `ROOM_STATS`） | 无（纯内存 + Redis + Core HTTP） |

详细文档见 [video](go/video/) · [live](go/live/) · [danmaku](go/danmaku/)
下的 `设计文档.md` / `接口文档.md`。

服务间通信**只有** RabbitMQ topic 事件（`go.media.video` / `go.media.live` / `go.media.danmaku`）以及 `danmaku-edge` 到 `danmaku-core` 的写转发 HTTP 调用；Go 核心服务之间没有 gRPC、没有同步 RPC。
网关对三个核心 HTTP 服务默认提供直连 `uri` 路由（`VIDEO_SERVICE_URI` / `LIVE_SERVICE_URI` / `DANMAKU_SERVICE_URI`，默认 `localhost:9001~9003`），同时代码已内置轻量 **Nacos HTTP 注册（`pkg/discovery`）**，设置 `NACOS_REGISTER_ENABLED=true` 即可向 Nacos 8848 注册并配合网关 `lb://` 扩展多实例。

端口纪律：HTTP 服务端口避开 Java 的 8000（网关）/ 8001 / 8002 / 8003（+Dubbo 20880）/ 8004，Go 核心使用 9001 / 9002 / 9003，`danmaku-edge` 使用 9004，`transcode-worker` 探针使用 9011；`deploy/dev-up.ps1` 中将 SRS WebRTC 映射端口固定改为 `8100` 以避开 `user-service` 8001。
MinIO 控制台是 **9090** 而不是 9001——9001 被 video-service 占用，容器里也显式写了 `--console-address :9090`（`deploy/compose.infra.yml`）。

```mermaid
graph LR
    C["客户端 / CDN 边缘"] -->|"HTTP / API"| GW["gateway :8000<br/>RS256(JWKS)/HS256 · 注入 X-User-*"]
    C -->|"WSS /ws/danmaku"| DE["danmaku-edge :9004<br/>Ticket/JWKS · 100ms 合帧"]
    GW -->|"直连 / 可选 Nacos lb://"| V["video :9001"]
    GW -->|"直连 / 可选 Nacos lb://"| L["live :9002"]
    GW -->|"直连 / 可选 Nacos lb://"| D["danmaku :9003"]
    DE -->|"发送转发 HTTP / 读状态"| D
    DE <-->|"Redis Pub/Sub"| DATA["MySQL media_* · Redis db0 · MinIO"]
    V --> MQ["RabbitMQ go.media.*"]
    L --> MQ
    D --> MQ
    MQ -->|"video.uploaded"| W["transcode-worker :9011<br/>FFmpeg ABR 4s切片"]
    W --> DATA
    V --> DATA
    L --> DATA
    D --> DATA
    L <-->|"http_hooks 回调 / HTTP API"| SRS["SRS Origin + Edge<br/>RTMP → HLS / HTTP-FLV / WebRTC"]
    C -.->|"RTMP 推流 / 多区 GSLB 拉流"| SRS
```

## 2. 共用数据层与命名空间

与 Java 体系默认**共用同一个 MySQL 实例、同一个库 `auth_service`、同一个 Redis db 0**；同时 `deploy/compose.go.yml` 已预留 `MEDIA_MYSQL_*` / `MEDIA_REDIS_*` 环境变量覆盖，生产可无缝拆分为独立媒体库与独立 Redis 实例。
共库模式下 Go 直接复用 Java 侧账号与会话生态，代价是表名与 key 必须自带命名空间——
`media_` 前缀和 `video:` / `live:` / `danmaku:` 前缀**不是风格偏好，而是硬约束**。

- 建表：启动时 GORM `AutoMigrate` 自动创建（只增不删），或手工执行 `deploy/db/go/media-tables.sql`（幂等）；两者一致性用 `deploy/db/verify-schema.ps1` 校验。18 张表的归属与顺序见 [`deploy/db/README.md`](../deploy/db/README.md)。
- Java 已占用、Go **不得使用**的表名：`account` / `user` / `product` / `sku` / `inventory` / `order` / `order_item` / `payment_order` / `payment_record`；`AutoMigrate` 只注册媒体侧的 9 张 `media_*` 表，不会触碰 Java 的 9 张表。

### 2.1 Redis key 全表

Key 形态 `<域>:<实体>:<ID>`。Java 已占用前缀：`auth:verification:*`、`auth:blacklist:*`、
`gateway:rate:global:*`、`gateway:rate:ip:*`——新增 key 前先确认前缀未被占用，Go 侧不得使用 `auth:` / `gateway:`。

| Key | 类型 | TTL | 归属 | 说明 |
| --- | --- | --- | --- | --- |
| `video:detail:{videoId}` | String(JSON) | 300s | video | 详情缓存；改/删/发布/下架/转码提交与完成时 `DEL` |
| `video:view:{videoId}` | String(计数) | 持久 | video | 播放量缓冲，定时回写 MySQL 后删除 |
| `video:cate:all` | String(JSON) | 600s | video | 分类列表；分类增改时 `DEL` |
| `live:room:{roomId}` | Hash | 30s | live | 实时状态：status / sessionId / startedAt / ownerId / peakBase / viewerTotalBase |
| `live:online:{roomId}` | ZSet | 120s（2×online_ttl） | live | member = `u:{uid}` / `anon:{sid}`，score = 最后心跳时间戳 |
| `live:peak:{roomId}` | String | 持久 | live | 本场在线峰值（开播时清空） |
| `live:viewers:{roomId}` | String | 持久 | live | 本场累计人次，关播时累加到 `viewer_total` |
| `live:key:{streamKey}` | Hash | 24h | live | 推流密钥反查 `roomId` / `sessionId` |
| `live:mine:{ownerId}` | String | 持久 | live | 「一人一房间」快速路径，MySQL 是权威兜底 |
| `live:detail:{roomId}` | String(JSON) | 30s | live | 详情缓存；不存在的房间写 `__nil__` 60s |
| `live:stats:started` / `live:stats:stopped` | String | 持久 | live | 自消费 `live.*` 事件的计数 |
| `live:ws:nodes:{roomId}` | Hash | 60s | danmaku-edge / live | 边缘节点在线人数上报（`field=nodeId`, `val="count:unixTs"`），`live/online` 优先聚合展示 |
| `danmaku:room:{roomId}:recent` | List | 2h | danmaku | 直播热数据，`LPUSH` + `LTRIM 500` |
| `danmaku:video:{videoId}:recent` | List | 2h | danmaku | 点播热数据，同上 |
| `danmaku:rate:u:{uid}` | String(计数) | 1s | danmaku | 用户级固定窗口 |
| `danmaku:rate:room:{roomId}` | String(计数) | 1s | danmaku | 房间级固定窗口（保护广播扇出） |
| `danmaku:dedup:{clientMsgId}` | String(首发响应快照) | 10s | danmaku | 客户端重试去重 |
| `danmaku:idem:{eventId}` | String | 1h | danmaku | 落库消费幂等 |
| `danmaku:pending:persist` | List | 持久 | danmaku | MQ 不可用时的补发队列，上限 10 万条 |
| `danmaku:live:{roomId}` | String(`1`/`0`) | 持久 | danmaku | 是否直播中，由 `live.*` 事件维护（关播写 `0`，不删键） |
| `danmaku:ws_ticket:{ticket}` | String(JSON) | 30s | danmaku / edge | 一次性 WS 握手票据（`GETDEL` 原子消费，替代 URL 明文传 JWT） |
| `danmaku:conn:{uid}:{subject}` | ZSet | 动态清理 | danmaku-edge | 分布式 WS 会话登记（成员 `nodeId:clientId`），支撑跨节点 `4001` 踢旧 |
| `danmaku:room:{subject}` / `danmaku:ctrl:{nodeId}` | Pub/Sub 频道 | — | danmaku / edge | 分布式弹幕跨节点按需订阅广播与节点踢人控制信令 |
| `auth:blacklist:revoke` | Pub/Sub 频道 | — | auth / pkg/auth | Java 撤销令牌事件推送，边缘 Go 进程维护进程内黑名单缓存避免每次握手查 Redis |
| `mq:idem:{eventId}` | String | 1h | video / live | 事件消费幂等（danmaku 用 `danmaku:idem:`，见 §7） |

- 热数据用 **List + `LPUSH`/`LTRIM`** 而不是 ZSet：只需「最新 N 条、按时间倒序」，O(1) 且天然有界；ZSet 还要维护 member 唯一性，而弹幕内容可重复。
- 在线人数用 ZSet：score 就是心跳时间戳，心跳/查询路径顺手 `ZADD → ZREMRANGEBYSCORE -inf (now-60s) → ZCARD`，没有独立清理任务；`ZADD` 新增成员数 > 0 才算「新进入」。
- 扫描必须带完整域前缀（如 `SCAN video:view:*`）；**绝不能**对共用的 db 0 做 `KEYS *` / `FLUSHDB`。

## 3. 统一目录结构

三个服务在**同一个 Go module**（`github.com/example/media-platform`）里，共用 `pkg/`，隔离 `internal/<svc>/`：

```text
backend/
├── go.mod                          # 单 module：video / live / danmaku / edge / worker 共用
├── configs/{video,live,danmaku}.yaml   # 各服务默认配置（支持 ${ENV:-default} 占位）
├── cmd/
│   ├── video/main.go               # 点播 API 进程（:9001）
│   ├── transcode-worker/main.go    # 独立 FFmpeg 转码消费进程（:9011 探针）
│   ├── live/main.go                # 直播控制面与 GSLB 进程（:9002）
│   ├── danmaku/main.go             # 弹幕核心/单机混合进程（:9003）
│   ├── danmaku-edge/main.go        # 无状态边缘 WebSocket 网关进程（:9004）
│   └── bootstrap-minio/main.go     # 对象存储桶与策略初始化工具
├── pkg/                            # 平台基础设施，与业务无关、可复用
│   ├── auth/verifier.go            # JWKS(RS256)/HS256 本地 JWT 验签 + jti 黑名单订阅
│   ├── configx/                    # 公共配置结构体（含 NacosConfig）、YAML + ${ENV:-default} 加载与校验
│   ├── discovery/nacos.go          # 轻量 Nacos HTTP OpenAPI 注册与心跳保活
│   ├── errs/errs.go                # 通用 ErrorCode + BizError（含 WithData / ExtraData）
│   ├── events/                     # 统一事件信封 + RabbitMQ / LocalBus 总线与路由键
│   ├── httpx/                      # 通用 HTTP 参数绑定与 /healthz /readyz 探针
│   ├── identity/identity.go        # CurrentUser + 归属判断 + 请求头解析
│   ├── logx/  trace/               # 日志 / X-Request-Id 与 W3C traceparent 链路传播
│   ├── mediasign/sign.go           # 目录前缀级 HMAC-SHA256 媒体防盗链签名与校验
│   ├── metrics/metrics.go          # Prometheus 文本导出（HTTP / QoS / WS / 转码 / GSLB 指标）
│   ├── middleware/                 # RequestID(traceparent) / Recovery / Logger / CORS / Auth / AdminOnly / ErrorHandler
│   ├── response/response.go        # 统一响应体、分页体与渲染函数
│   └── store/                      # 通用 MySQL（GORM）与 Redis 连接初始化
├── internal/                       # 本服务实现，禁止被外部导入
│   ├── <svc>/dto/                  # 对外请求 / 响应契约
│   ├── <svc>/handler/              # HTTP / WS 出入口（只做参数绑定 + 调 service）
│   ├── <svc>/service/              # 业务逻辑（live 含 GSLB，danmaku 含 core 协议与持久化）
│   ├── <svc>/repository/  model/   # 数据访问 + GORM 实体
│   ├── <svc>/config/               # 领域配置结构、默认值与校验
│   ├── <svc>/migrate/              # AutoMigrate（依赖各服务 model 表集合）
│   ├── <svc>/errcode/codes.go      # 本服务域错误码（只能落在自己的号段）
│   ├── danmaku/edge/               # danmaku-edge 专属：CoreBridge 转发与 OnlineReporter 上报
│   └── <svc>/infra/                # 领域基础设施：cache / router / media / storage / hub / filter / ratelimit
├── docs/go/<svc>/                  # 设计文档.md / 接口文档.md / README.md
└── Dockerfile.* · deploy/ · tools/
```

`internal/<svc>/migrate` **不共享**（依赖各服务自己的 `model` 表集合）；其余横切基础设施（`auth`、`configx`、`discovery`、`events`、`httpx`、`mediasign`、`metrics`、`middleware`、`store`、`trace`）统一收敛在 `pkg/`。

各服务多出的专属包：`danmaku` 的 `infra/hub`（含 `RedisBackend` 跨节点 Pub/Sub 与 100ms 批量合帧）、`infra/filter`（敏感词前缀树）、`infra/ratelimit`（Redis Lua 固定窗口）与 `danmaku/edge`；`live` 的 `infra/media`（SRS 适配器与 `EdgeScheduler` 多区 GSLB）；`video` 的 `infra/media`（单解码 ABR 多码率 FFmpeg 转码）与 `infra/storage`（MinIO 分片与 SigV4 预签名直传）。

建表 DDL 不在服务目录内，而是仓库 `deploy/db/go/media-tables.sql`（三个服务共库）。
**分层纪律**：`handler` 不写业务、不碰 GORM；`service` 不感知 `*gin.Context`；`repository` 只做数据存取；
三者之间用 `context.Context` + 实体/领域对象传递。依赖只能单向向内，`pkg` 不得反向依赖 `internal`。

## 4. 统一响应与错误码

### 4.1 响应信封

```json
{ "code": 0, "message": "success", "data": { } }
```

分页统一 `{"items": [...], "total": 123, "page": 1, "pageSize": 20}`（`pkg/response.PageData`）。
与 Java 侧的差异（刻意为之，不破坏契约）：失败时 `data` 为 `null`（Java 侧 `non_null` 会省略该字段，前端只判断 `code`，两种都能兼容）；
长整型 ID 按数字输出（Go `int64`），超出 `Number.MAX_SAFE_INTEGER` 的 ID 前端需按字符串兜底；时间格式见 §6。

实现：`pkg/errs/errs.go` 定义 `ErrorCode{Code, Message, HTTPStatus}` 与 `BizError`；`handler` 只返回
`errs.CodeX.New("...")`，由 `middleware.ErrorHandler` 渲染（`pkg/middleware/middleware.go`）；
`BizError.Detail` 非空时覆盖默认 message——统一提示由错误码保证，具体原因由 Detail 提供。

### 4.2 错误码分段与全表

通用码只有一份定义（`pkg/errs`），域码在 `internal/<svc>/errcode/codes.go`，且只能落在自己的段内；`tools/verify-contract.ps1` 会拦越段与跨域同号，Java 侧同一套号段（见 `docs/契约约定.md` §1）。

| 段 | code | HTTP | 含义 |
| --- | --- | --- | --- |
| 成功 | `0` | 200 | 成功 |
| 通用 | `40001` / `40101` / `40301` | 400 / 401 / 403 | 参数不合法（message 为「字段名 + 原因」）/ 未认证（缺 `X-User-Id` 或令牌失效）/ 无权限或非资源所有者 |
| 通用 | `40909` / `42901` | 409 / 429 | 通用冲突（敏感词已存在、并发重复提交兜底）/ 请求过于频繁（danmaku、live） |
| 通用 | `50000` / `50001` | 500 / 503 | 内部错误 / 下游依赖不可用（MySQL / Redis / MQ / MinIO） |
| video | `40401` / `40402` / `40403` / `40404` | 404 | 视频 / 分类 / 转码任务 / 上传会话不存在 |
| video | `60001` | 400 | 文件类型不支持 |
| video | `60002` | 413 | 文件超出大小限制（> 2GB） |
| video | `60003` | 409 | 视频状态不允许该操作 |
| video | `60004` | 503 | 转码任务提交失败 |
| video | `60005` | 400 | 上传分片不合法（大小不符 / 序号越界 / partSize < 5MiB） |
| video | `60006` | 409 | 分片尚未全部上传 |
| live | `70001` | 409 | 直播间不在直播中 |
| live | `70002` | 409 | 推流密钥无效或会话已过期 |
| live | `70003` | 409 | 超出单用户直播间数量上限 |
| live | `70004` | 409 | 该用户已有正在直播的直播间 |
| live | `70005` | 404 | 直播间不存在 |
| live | `70006` | 503 | 媒体服务器（SRS）不可用 |
| danmaku | `40440` | 404 | 弹幕不存在（旧号 `40401` 与 video 撞车，已迁段） |
| danmaku | `80001` | 400 | 弹幕内容不合法（空 / 超长 / 命中敏感词） |
| danmaku | `80002` | 429 | 发送过于频繁（`data.retryAfterMs`） |
| danmaku | `80003` | 409 | 直播间当前未开播，不允许发送弹幕 |
| danmaku | `40001` | 409 | 撤回超窗：复用通用参数码但 HTTP 是 409，属刻意例外 |

> 编号一旦占用就不再改语义；新增域码往本段尾部加，越段或跨域复用会被门禁拦下。

## 5. 身份传递与中间件

REST API 场景下身份由网关统一鉴权后通过请求头下传，核心业务接口**不解析 JWT**：

| 头 | 语义 | 来源 |
| --- | --- | --- |
| `X-User-Id` | 当前用户 ID（字符串） | JWT 的 `sub`，网关**先清后写**，客户端伪造无效 |
| `X-User-Role` | `ADMIN` / `user`，缺失按 `user` | JWT 的 `role` claim |

直连边缘 WebSocket 节点（`danmaku-edge :9004` 或 `/ws/danmaku`）时，优先采用 **`POST /api/v1/danmaku/ws-ticket` 换取 30s 一次性票据**（`?ticket=...`），避免在 URL 中暴露长期 JWT；同时也支持 `pkg/auth.Verifier` 基于 **JWKS（RS256 公钥缓存）/ HS256 + `auth:blacklist:revoke` 增量黑名单** 本地验签直连令牌（`?access_token=...`）。

令牌生命周期由 auth-service 独占：access **1800s**（30 分钟）/ refresh **604800s**（7 天），Go 侧不参与签发与续期。直连 REST 接口调试（绕过网关）需手工补 `X-User-Id`，否则一律 `401 / 40101`。

| 中间件 / 公共挂载 | 行为 |
| --- | --- |
| `RequestID` | 解析或生成 W3C `traceparent` 与 `X-Request-Id`，回写响应头并注入 `context.Context`（发 MQ 事件时携带 `traceId`） |
| `metrics.HTTPMiddleware` | 自动统计 `http_requests_total` 与 `http_request_duration_seconds`（按 `c.FullPath` 防基数爆炸），由 `GET /metrics` 暴露 |
| `Recovery` | 捕获 panic → 日志 + `500 / 50000` |
| `Logger` | method / path / status / 耗时 / requestId / uid |
| `CORS` | 允许跨域，HLS 播放与 WebSocket 握手需要 |
| `Auth` | 解析两个身份头到 context，缺失即 `401 / 40101` |
| `AdminOnly` | 要求 `X-User-Role: ADMIN`，否则 `403 / 40301`（挂在 `Auth` 之后） |
| `ErrorHandler` | 把 `*errs.BizError` 渲染成统一响应；非业务错误归 `500 / 50000` |

- 归属校验在 service 层：`X-User-Id != 资源.ownerId` → `403 / 40301`；ADMIN 不绕过归属，只执行治理动作（下架视频、强制关播、撤回弹幕）。
- 「登录可有可无」的接口（观众心跳）与白名单接口（视频详情、房间列表/详情/播放地址、弹幕历史、SRS 回调）**不挂 `Auth`**，
  由 handler 自行判定；需要登录的接口用 `middleware.Auth()` 显式声明，不靠约定。

## 6. 时区、时间格式与金额单位

| 项 | 约定 | 备注 |
| --- | --- | --- |
| 时区 | 一律 `Asia/Shanghai` | MySQL 连接串 `loc=Local`；容器时区随宿主机 |
| Go 出参时间 | RFC3339：`2026-09-27T10:30:00+08:00` | `time.Time` 默认序列化，带偏移 |
| Java 出参时间 | RFC3339：`2026-09-27T10:30:00+08:00`（`LocalDateTime` 序列化时补 `+08:00`） | 与 Go 一致，可直接解析 |
| 金额 | 一律**分**（`Long`）：`1399800` = 13998.00 元 | 媒体域不涉及金额，跨体系聚合时不要换算成元 |

## 7. 幂等约定

| 场景 | 机制 | Key / TTL |
| --- | --- | --- |
| MQ 消费（video / live） | `SETNX` 认领事件，处理失败释放 | `mq:idem:{eventId}`，1h |
| MQ 消费（danmaku 落库 worker） | 同上，前缀尚未统一 | `danmaku:idem:{eventId}`，1h |
| 弹幕重试去重 | 客户端带 `clientMsgId`，10s 内回放首发响应快照 | `danmaku:dedup:{clientMsgId}`，10s |
| 分片上传 init | 同 `(videoId, fileSize, partSize)` 且会话未超 24h → 复用原 `uploadId` | `media_upload_session` |

- 除 MQ 外，幂等靠**业务唯一键 + 状态机**：发布/下架/开播/关播在「当前状态不允许」时返回 `409 / 60003`、`409 / 70001`，重复请求不会产生第二条记录。
- 消费侧是「先占位、失败回滚」（`internal/danmaku/service/persist_worker.go:52`、`:96`）：进程在「已占位、未落库」之间被 kill 会残留幂等键，1h 内重投被跳过——排查「MQ 重投了但库里没有」先看这个 key。
- 脏数据（缺 uid / 内容为空）直接丢弃且不返回 error：重投一万次也不会变好，只会把队列堵死。

## 8. 消息拓扑（RabbitMQ）

统一 **topic exchange + 持久化队列 + 手动 ACK + 死信队列**；消费失败按配置重试（默认 3 次）后进死信。

| Exchange | Routing Key | 生产者 | 消费者 | 用途 |
| --- | --- | --- | --- | --- |
| `go.media.video` | `video.uploaded` | video | video（transcode worker） | 触发异步转码 |
| `go.media.video` | `video.transcoded` | video | video | 转码完成回调（发布/通知） |
| `go.media.live` | `live.started` | live | live（统计计数）、**danmaku**（房间激活 + WS `system` 帧） | 开播事件 |
| `go.media.live` | `live.stopped` | live | live、**danmaku** | 关播事件 |
| `go.media.danmaku` | `danmaku.created` | danmaku | danmaku（persist worker） | 弹幕异步落库 |

### 8.1 队列名必须带「消费方 exchange」前缀

```
队列 = <消费方 exchange>.<routingKey>.q     # go.media.danmaku.live.started.q
DLQ  = <消费方 exchange>.<routingKey>.dlq   # go.media.danmaku.live.started.dlq
DLX  = <消费方 exchange>.dlx                # go.media.danmaku.dlx
```

`live.started` 同时被 live 与 danmaku 订阅。若队列名只由 routing key 推导（`live.started.q`），两个服务会争抢同一个队列；而各自的 DLX 按自己的 exchange 命名，后启动者直接拿到 `406 PRECONDITION_FAILED - inequivalent arg 'x-dead-letter-exchange'` 而启动失败。
自产自消同样带前缀：video 订阅自己的 `video.uploaded` → `go.media.video.video.uploaded.q`（`pkg/events/bus.go`）。

### 8.2 绑定要绑到「生产方」的交换机

`ExchangeFor(routingKey)` 取路由键第一段（`live.started` → `go.media.live`）作为绑定目标
（`pkg/events/event.go:33`）。danmaku 订阅 `live.started` 时若绑到自己的 `go.media.danmaku`，
**队列有消费者、绑定显示成功、零报错，但永远收不到消息**：

```
go.media.live    → go.media.danmaku.live.started.q   (routing_key=live.started)   ✅
go.media.danmaku → go.media.danmaku.live.started.q                                ❌
```

这类问题只能靠端到端联调发现，单元测试结构上测不出来。

### 8.3 载荷：信封固定，ID 一律字符串

消息体为 JSON，外层信封固定 `eventId`（幂等键）/ `eventType` / `occurredAt` / `traceId` / `payload`（`pkg/events/event.go:44-50`）。
`roomId`、`videoId`、`uid`、`sessionId` 在载荷里**一律字符串**（`"roomId":"5"`，不是 `5`）。发布方塞 `uint64` 时消费方会得到

```
json: cannot unmarshal number into Go struct field LiveStartedPayload.roomId of type string
```

然后消息一直重试到进死信，业务侧表现为「功能静默失效」。发布侧 `strconv.FormatUint(id, 10)` 转一次即可；房间在 Redis key、WebSocket 帧、网关注入里本来都是字符串形态，统一成字符串才没有转换边界。

> 本节只写必须遵守的规则；`406` 报文、`/api/bindings` 定位手法、死信深度查看命令见 **`Go微服务-问题解决记录.md` §1**。

## 9. 配置加载

`configs/{video,live,danmaku}.yaml` 支持 `${VAR:-default}` 占位，由 `pkg/configx` 在解析前展开；不引入 viper，结构体字段用 `yaml` tag 与文件键名一一对应，环境变量（以及部分专用注入，如 `LIVE_SRS_EDGES_JSON` / `MEDIA_MYSQL_*` / `MEDIA_REDIS_*`）在加载与 compose 展开阶段覆盖。

```yaml
mysql:
  dsn: "${VIDEO_MYSQL_DSN:-root:<password>@tcp(127.0.0.1:3306)/auth_service?charset=utf8mb4&parseTime=True&loc=Local}"
redis:
  addr: "${VIDEO_REDIS_ADDR:-127.0.0.1:6379}"
  password: "${VIDEO_REDIS_PASSWORD:-}"
  db: 0
events:
  driver: "${VIDEO_EVENTS_DRIVER:-rabbitmq}"   # rabbitmq | local（仅开发）
  exchange: "${VIDEO_EVENTS_EXCHANGE:-go.media.video}"
nacos:
  enabled: ${NACOS_REGISTER_ENABLED:-false}
media_sign:
  enabled: ${MEDIA_SIGN_ENABLED:-false}
```

- 环境变量命名 `<SERVICE>_<SECTION>_<KEY>`（如 `VIDEO_MINIO_ENDPOINT`、`LIVE_RABBITMQ_URL`）；生产只用环境变量覆盖，密钥不进仓库。
- `APP_ENV` 控制 gin mode、日志格式（文本/JSON）与「开发专用路由是否注册」（如 live 的 `/api/v1/live/dev/*`）。
- 默认值刻意指向「Java 那套」实例，做到零配置可跑；跨服务只允许用环境变量改地址，不允许改协议。

**数值型占位符不能加引号**：默认值替换发生在 YAML 解析**之前**，`rtmp_port: "${LIVE_SRS_RTMP_PORT:-1936}"`
展开后是字符串 `"1936"`，yaml.v3 写不进 `int` 字段，服务直接起不来：

```
yaml: unmarshal errors: line 47: cannot unmarshal !!str '1936' into int
```

正确写法 `rtmp_port: ${LIVE_SRS_RTMP_PORT:-1936}`，只有字符串型才加引号
（`configs/live.yaml:49-52`）。详见 `Go微服务-问题解决记录.md` §2.1。

## 10. 关键实现落点（以代码为准）

| 能力 | 实现 | 关键数字 / 取舍 |
| --- | --- | --- |
| 视频分片上传 | MinIO multipart：`init → presign(直传) / parts/{n} → status → complete → abort` | 上限 **2GB**、单片下限 **5MiB**、片数上限 **10000**；支持 `POST /upload/presign` 签发 S3 PUT URL 让浏览器直传对象存储（失败回退服务端中转）；**进度只信 `ListParts`** |
| 转码与边缘加速 | `transcoder.driver`（`mock` / `real`），`VIDEO_SEPARATE_WORKER` 可拆到 `cmd/transcode-worker`（`:9011`） | FFmpeg `-filter_complex split` 单次解码输出多档位 **4s HLS 切片 / 2s GOP** + 版本化路径 `video/hls/{id}/{taskId}/master.m3u8`；`IMAGE_EDGE_ENABLED=true` 接入 `imgproxy` 按需 WebP |
| 媒体防盗链 | `pkg/mediasign` + `/api/v1/media/verify-sign` / `/api/v1/live/verify-sign` | 目录前缀级 HMAC-SHA256 签名（`?prefix=&exp=&sign=`，默认 TTL `2h`，`MEDIA_SIGN_ENABLED=true` 开启），配合 Nginx `auth_request` 本地鉴权切片 |
| 直播多区调度 | `EdgeScheduler`（`Region`/`X-Geo-Region`/`CF-IPCountry` → CIDR → 加权轮询）+ SRS Origin/Edge | 配置 `LIVE_SRS_EDGES_JSON` 即可按区域调度拉流边缘；`danmaku-edge` 上报 `live:ws:nodes:{roomId}` 聚合全站实时在线人数并推送 `ROOM_STATS` |
| 弹幕分布式广播与热冷分离 | 热：Redis List；冷：MySQL；跨节点：`RedisBackend` + `danmaku-edge :9004` | `DANMAKU_WS_PUBSUB_ENABLED=true` 或 `danmaku-edge` 下按房间 `0→1` 订阅 Redis Pub/Sub；`100ms` 时间窗合并 `danmaku_batch` 广播帧 |
| 限流 | 网关令牌桶（全局 + IP）、danmaku 固定窗口双层（用户 + 房间） | 固定窗口 1 key + 1 次 INCR；滑动窗口 ZSet 在 5k msg/s 下内存与 CPU 高一个量级。被房间级拒绝**不回滚**用户级计数 |
| Lua 脚本 | 共 5 段，只用于原子操作：gateway 全局令牌桶、gateway IP 令牌桶、auth Refresh Token 轮换、danmaku 双层限流、video 播放量「读 + 删」 | **库存扣减不是 Lua**：product-service 走 MySQL 条件更新（`UPDATE ... WHERE available_stock >= ?`），仓库里没有 Redis 扣库存实现 |
| 观测与 QoS | `pkg/metrics` `/metrics`（Prometheus 文本格式）+ `/api/v1/{videos,live}/qos` + W3C `traceparent` | 自动导出 HTTP QPS/延迟直方图、转码、WS 活跃连接/丢帧、GSLB 选中计数，以及客户端实测 TTFF / Rebuffer / Stall 指标 |
| 事件总线降级 | `events.driver=rabbitmq`，连不上则退 `local`（进程内，不持久不跨进程） | MQ 凭据错误会静默降级，只有 `/readyz` 暴露；表现是「事件发了没反应」，见问题解决记录 §1.4 |

## 11. 仍未实现 / 故意留白的能力（不要当成已实现）

| 能力 | 当前真实状态 | 误判后果 |
| --- | --- | --- |
| **gRPC**（video 供 live 关联回放） | 无 `.proto`，Go `go.mod` 无 grpc 依赖；核心服务间只有 MQ 事件（另 `danmaku-edge` 通过内部 HTTP 转发写请求至 core） | 「Go 核心服务间走 gRPC」不成立，跨服务解耦仍以 MQ 事件为准 |
| **完整分布式链路追踪 Collector（OTel SDK / Jaeger）** | Go 侧已实现 `GET /metrics`（Prometheus 文本导出）、`POST /api/v1/{videos,live}/qos` 与 W3C `traceparent` 请求头传播，但**未接 OpenTelemetry Exporter / Jaeger 后端**，全链路 span 仍需结合日志 `requestId`/`traceparent` 串联 | 不要把 `traceparent` 传递误判为已有 Jaeger Trace 检索面板 |
| **WebRTC 多人连麦** | SRS 配了 `rtc_server`、live 会生成 `webrtc://` 播放地址，多人连麦（多路混流 / MCU / 房间信令协商）没有实现 | 单主播推拉流可用；「连麦」不可用 |
