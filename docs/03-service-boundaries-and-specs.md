# 03. 微服务边界、工程结构与研发规范约束

本文档定义各微服务的**职责边界（什么该做、什么绝对不能做）**、Kratos Monorepo 工程组织、接口通信规范以及高并发下的稳定性约束。

---

## 1. 微服务拆分与职责边界矩阵

系统划分为 **1 个聚合网关层 + 7 个领域微服务**，严格遵循“**数据库私有、禁止跨库直连、仅通过 gRPC/事件通信**”原则。

| 服务名 | 对外/对内协议 | 持有数据 | 核心职责（MUST DO） | 严格边界（MUST NOT） |
| :--- | :--- | :--- | :--- | :--- |
| **`bff-web`** | HTTP (对外)<br>gRPC (调下游) | 无状态 | 面向 PC/H5 的接口裁剪与并发聚合（如进房一次拉齐 4 个下游服务）、JWT 用户态解析透传 | **严禁**直连任何业务 DB；**严禁**包含复杂业务状态机与账务逻辑 |
| **`media-vod`** | gRPC | PG (`vod` schema)<br>Redis | 上传 STS/tusd 凭证签发、媒资元数据 CRUD、触发 `Temporal` 转码 DAG、接收审核结果上下架 | **严禁**直接执行 FFmpeg 耗 CPU/GPU 任务；**严禁**中转视频文件流 |
| **`transcode-worker`** | Temporal Worker | 无状态 (读写 OSS) | 消费 Temporal 任务执行 GPU 转码、Shaka Packager CMAF 切片/加密、封面与雪碧图提取、暗水印注入 | **严禁**直连业务数据库（结果全部通过 Temporal 返回或回调 `media-vod`） |
| **`live-ctrl`** | gRPC (给 BFF)<br>HTTP (内网 Webhook) | PG (`live` schema)<br>Redis | 开播/关播、推流密钥鉴权、承接 SRS/LiveKit Webhook、管理连麦/PK 状态及触发 `LiveKit Egress` 混流与 DVR 归档 | **严禁**将 Webhook HTTP 端口暴露到公网；**严禁**处理聊天弹幕广播 |
| **`gslb-cdn`** | gRPC | Nacos 热配置<br>Redis (健康状态) | 统一封装多云 CDN 签名算法、按地域/运营商/权重/QoE 健康度下发主备拉流 URL、故障自动切流 | **严禁**硬编码任何 CDN AuthKey 或写死单家 CDN 域名 |
| **`drm-license`** | HTTP (给播放器)<br>gRPC (给 BFF) | Redis (Token 校验)<br>KMS 凭证 | 校验播放权限/会员资格、代理请求 Widevine/FairPlay License、下发明水印动态参数 | **严禁**明文日志打印解密密钥、私钥或用户敏感完整手机号 |
| **`interact`** | gRPC<br>Kafka 生产/消费 | PG (`interact`/`billing`)<br>Redis (独立账务库) | 礼物 Redis Lua 原子扣款 + Kafka 异步落账、弹幕/点赞时间窗内存聚合与限流、调 Centrifugo gRPC 广播、签发 WSS Token | **严禁**维护前端 WebSocket 长连接（交由 Centrifugo）；**严禁**未聚合直接广播高频点赞/进房消息 |
| **`qoe-ingest`** | HTTP (对外打点) | Kafka → ClickHouse | 高吞吐接收前端播放器 QoE 心跳与报错日志，做基础清洗后批量写 Kafka 落 ClickHouse | **严禁**同步写入 PostgreSQL 或阻塞主业务链路 |

---

## 2. Kratos Monorepo 目录结构规范

采用单仓库（Monorepo）统一管理所有 Protobuf 契约、微服务代码与公共库：

```text
media-project/
├── api/                         # 唯一接口真源（Protobuf），由 buf 统一检查与生成
│   ├── bff/web/v1/              # 对外 Web HTTP/JSON 契约
│   ├── vod/v1/                  # media-vod gRPC 契约
│   ├── live/v1/                 # live-ctrl gRPC + SRS/LiveKit Webhook 契约
│   ├── gslb/v1/                 # gslb-cdn gRPC 契约
│   ├── drm/v1/                  # drm-license HTTP/gRPC 契约
│   ├── interact/v1/             # interact gRPC 契约
│   └── common/v1/               # 公共分页、错误码、媒体结构体
├── app/                         # 微服务实现目录（每个子目录独立可编译部署）
│   ├── bff-web/
│   ├── media-vod/
│   ├── transcode-worker/
│   ├── live-ctrl/
│   ├── gslb-cdn/
│   ├── drm-license/
│   ├── interact/
│   └── qoe-ingest/
├── pkg/                         # 无业务状态的跨服务共享包
│   ├── cdn/                     # 多云 CDN 签名器接口与各厂商实现
│   ├── media/                   # SRS API / LiveKit SDK / Centrifugo gRPC 客户端封装
│   ├── middleware/              # Kratos 通用中间件（JWT、防重放、房间限流、Trace）
│   └── config/                  # Nacos 热配置加载辅助
├── deploy/                      # K8s Helm Charts、HPA/KEDA 策略、GPU 节点亲和性配置
├── local-infra/                 # 本地 docker-compose 联调底座
├── docs/                        # 架构、选型、规范与运维文档
├── buf.yaml / buf.gen.yaml      # Protobuf 规范与代码生成配置
└── Makefile                     # 统一构建、生成、Lint、测试入口
```

### 单个 Kratos 服务内部四层约束

每个 `app/<service>/` 严格遵循 Kratos Clean Architecture，**禁止跨层逆向依赖**：

```text
cmd/<service>/   → 程序入口、wire 依赖注入、配置加载
internal/server/ → 注册 HTTP / gRPC / Kafka / Temporal Server 及中间件链
internal/service/→ 薄适配层：DTO <-> Domain 转换，禁止写核心业务逻辑
internal/biz/    → 领域实体、核心业务规则、Repo/Client 接口定义（零外部存储依赖）
internal/data/   → 实现 biz 接口（PG / Redis / Kafka / 下游 gRPC 客户端）
```

---

## 3. 通信协议与 API 设计规范

### 3.1 协议分层约定
- **Web 端 ↔ `bff-web` / `drm-license` / `qoe-ingest`**：HTTPS + JSON（通过 Kratos `google.api.http` 注解从 `.proto` 自动映射）。
- **服务 ↔ 服务（内部）**：纯 **gRPC（Protobuf）**，强制开启超时传递（Deadline Propagation）与 OpenTelemetry Metadata 透传。
- **SRS / LiveKit → `live-ctrl`**：K8s 内网 HTTP POST Webhook，必须校验共享签名 Secret 或仅限内网 NetworkPolicy 访问。
- **`interact` → `Centrifugo`**：内部 **gRPC API**（携带 `grpc_api_key`），严禁走低效 HTTP 轮询。

### 3.2 Protobuf 与错误码约束
- **命名规范**：包名 `<domain>.v1`（如 `live.v1`），消息名 `PascalCase`，字段名 `snake_case`。
- **向后兼容红线**：通过 `buf breaking` 在 CI 强制拦截——禁止删除或复用已占用字段编号、禁止修改已有字段类型。
- **错误码定义**：统一使用 Kratos `errors` 插件在 `api/common/v1/error_reason.proto` 中枚举定义，映射标准 HTTP/gRPC 状态码，**严禁直接把数据库原始错误或栈信息暴露给前端**。

---

## 4. 高并发稳定性与工程红线

1. **统一优雅停机（Graceful Shutdown）**：
   - 所有常驻后台组件（`Temporal Worker`、`Kafka Consumer`）必须实现 Kratos 的 `transport.Server` 接口（`Start(ctx)` / `Stop(ctx)`）并注册进 `kratos.App`。
   - 收到 K8s `SIGTERM` 时，先停止接收新流量/新任务，等待在途请求、礼物扣款和当前转码上报完成后再退出（K8s `terminationGracePeriodSeconds` 业务服务设 30s，`transcode-worker` 视分片粒度设 300s+）。
2. **过载保护与分级降级**：
   - 所有对外暴露与高并发核心服务默认挂载 Kratos **BBR 自适应限流中间件**；
   - 下游 gRPC 调用必须显式配置超时（常规查询 `≤ 500ms`，聚合接口总超时 `≤ 1.5s`），**严禁无超时阻塞调用**；
   - `bff-web` 聚合接口中，非核心依赖（如推荐榜单、历史弹幕）失败时必须**降级返回空数据而非拖垮整个进房接口**。
3. **Redis 隔离与防穿透**：
   - 必须物理拆分两套 Redis Cluster：**关键状态与账务库**（持久化开启、`noeviction`，存房间状态、钱包扣款、幂等锁）与 **普通缓存库**（`allkeys-lru`）；
   - 所有大 Key（单 Key `> 10KB` 或集合元素 `> 5000`）必须在评审阶段拦截；直播间在线列表严禁全量 `SMEMBERS`，必须分页或抽样。
4. **敏感信息与审计红线**：
   - 密钥、DB 密码、CDN AuthKey、DRM 证书严禁提交到 Git 仓库，必须通过 K8s Secret / Vault 注入；
   - 礼物扣款、直播封禁断流、DRM 密钥下发、CDN 权重切换必须记录结构化审计日志。
5. **配置热更新规范**：
   - 以下参数**必须**托管在 Nacos 并通过 Kratos `config.Watch` 热生效，禁止发版重启才能改：
     - 多云 CDN 区域/运营商流量权重与紧急摘除开关；
     - 直播间弹幕聚合窗口时间与每秒最大放行条数；
     - H.265 下发灰度比例与降级开关。
