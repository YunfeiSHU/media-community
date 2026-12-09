# danmaku-service-go · 弹幕服务

弹幕实时广播（WebSocket）+ 敏感词过滤 + 双层限流 + 异步落库 + 历史查询。

> **核心设计：双链路解耦。** 实时链路（内存 Hub + Redis 热数据）与持久化链路（RabbitMQ → MySQL）互不影响：
> MySQL / Redis / MQ 任一故障都不会导致「观众看不到弹幕」。

| 项 | 值 |
| --- | --- |
| 端口 | **9003**（`danmaku-service` 核心/单机）；**9004**（`danmaku-edge` 无状态边缘 WS 网关） |
| 数据库 | **与 Java 共用** `auth_service` 库（或 `MEDIA_MYSQL_*` 独立库）：表 `media_danmaku` / `media_sensitive_word`（`danmaku-edge` 不连 MySQL） |
| Redis | **与 Java 共用** `127.0.0.1:6379` db 0（或 `MEDIA_REDIS_*` 独立实例；key 前缀 `danmaku:` + 边缘人数上报 `live:ws:nodes:{roomId}`） |
| 依赖 | MySQL · Redis · RabbitMQ（`danmaku-edge` 仅连 Redis 与 `DANMAKU_CORE_URL`）；核心 Go 服务之间只走 MQ topic 事件，无 gRPC |
| 技术栈 | Go · Gin · GORM · `gorilla/websocket` · `go-redis` · `amqp091-go` · `pkg/auth`(JWKS/HS256) · `pkg/metrics` |

## 文档

| 文档 | 内容 |
| --- | --- |
| [设计文档](设计文档.md) | **WebSocket Hub 并发模型（重点）**、发送链路与顺序理由、敏感词 Trie、限流 Lua、持久化链路、冷热分离、验收标准、已知限制 |
| [接口文档](接口文档.md) | HTTP 接口 + **WebSocket 帧协议**、客户端示例、端到端验收脚本 |

## 快速开始

```powershell
# 核心进程（9003）
go run ./cmd/danmaku -config configs/danmaku.yaml
curl.exe http://localhost:9003/readyz   # 关注 filter 一项的 words 数量
curl.exe http://localhost:9003/metrics

# 可选：拆分无状态边缘 WS 网关（9004），core 需启用 DANMAKU_WS_PUBSUB_ENABLED=true
$env:DANMAKU_PORT='9004'; $env:DANMAKU_CORE_URL='http://127.0.0.1:9003'
go run ./cmd/danmaku-edge -config configs/danmaku.yaml
```

## 关键配置开关

| 环境变量 | 默认 | 说明 |
| --- | --- | --- |
| `DANMAKU_EVENTS_DRIVER` | `rabbitmq` | MQ 不可用时降级为进程内总线；投递失败进 Redis 补发队列 `danmaku:pending:persist` |
| `DANMAKU_REDIS_ADDR` | `127.0.0.1:6379` | 与 Java 同实例、同 db 0（或通过 `MEDIA_REDIS_*` 切换） |
| `DANMAKU_MYSQL_DSN` | `...@tcp(127.0.0.1:3306)/auth_service...` | 与 Java 同库（或通过 `MEDIA_MYSQL_*` 切换） |
| `DANMAKU_WS_PUBSUB_ENABLED` | `false`（`danmaku-edge` 强制启用） | 开启 `RedisBackend` 跨节点按需订阅广播与 `4001` 跨节点踢旧 |
| `DANMAKU_WS_BATCH_INTERVAL` | `100ms` | 微批合帧时间窗（合并下发 `danmaku_batch`） |
| `DANMAKU_JWT_JWKS_URI` / `JWT_RSA_PUBLIC_KEY_PEM` | 空（回退 `JWT_SECRET` HS256） | 边缘直连 `/ws/danmaku` 的 RS256 本地验签与 `auth:blacklist:revoke` 订阅 |
| `NACOS_REGISTER_ENABLED` | `false` | 开启后向 Nacos 注册实例（`pkg/discovery`） |

限流阈值（用户 5 条/秒、房间 200 条/秒）、热数据条数（500）、撤回窗口（120s）、心跳周期都在
`configs/config.yaml` 的 `danmaku` / `ws` / `ratelimit` 段。

## WebSocket 协议速览

```text
# 推荐：先 POST /api/v1/danmaku/ws-ticket 获取 30s 一次性票据
ws://localhost:9004/ws/danmaku?roomId=5001&ticket=<ticket>&nickname=小明
ws://localhost:9003/ws/danmaku?videoId=1001

服务端 → 客户端： welcome | danmaku | danmaku_batch | system(含 ROOM_STATS) | pong | error
客户端 → 服务端： danmaku | ping
```

## 并发与边缘扩展模型要点

| 设计 | 目的 |
| --- | --- |
| 每连接 2 个 goroutine（readPump / writePump） | `gorilla/websocket` 不允许并发读写；分离后天然满足约束 |
| 每连接带缓冲 `send chan`，广播用 `select` + `default` 丢弃 | **慢客户端不阻塞整个房间的广播**（背压隔离） |
| `100ms` 微批合帧（`danmaku_batch`） | 高频弹幕按房间微批合并后一次推送，降低 JSON 编码与系统调用开销 |
| `RedisBackend` 按房间 `0→1` 订阅 + `danmaku:conn` | 支持多实例水平扩展、`danmaku-edge` 跨节点广播与 `4001` 跨节点踢旧 |
| 丢弃数 & 活跃连接暴露至 `GET /metrics` | 导出 `media_ws_connections_active`、`media_ws_rooms_active`、`media_ws_frames_dropped_total` |
| Room 空闲保留 60s 宽限期 | 观众抖动时不反复重建 Hub 结构，退订 Redis 频道 |

## 已知边界（当前实现）

1. **多实例与边缘分离已实现**：`RedisBackend`（`DANMAKU_WS_PUBSUB_ENABLED=true`）与独立无状态 `cmd/danmaku-edge`（`:9004`）均已落地；仅在未开 Pub/Sub 的单实例模式下退化为内存广播。
2. 敏感词不做繁简转换；热数据 TTL 2 小时，之后第一页查询回落到 MySQL。
3. 点播弹幕完全信任客户端上报的 `timeMs`。
4. **观测边界**：已实现 Prometheus `GET /metrics`、W3C `traceparent` 与结构化日志，完整 OTel/Jaeger Span Collector 仍预留。
