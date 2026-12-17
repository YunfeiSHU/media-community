# REQ-1.1：Kratos Monorepo 骨架、Buf 契约与 CI 校验

- **所属阶段**：阶段 1（工程骨架 + 点播与常规直播 MVP 闭环）
- **关联主文档**：[02 技术栈选型](../../02-tech-stack.md) / [03 微服务边界与研发规范](../../03-service-boundaries-and-specs.md) / [06 研发路线图](../../06-local-dev-and-roadmap.md)
- **状态**：已验收
- **Git Commit**：`feat(req-1.1): initialize Kratos monorepo, Buf contracts, shared middleware and CI`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
按照 `docs/03-service-boundaries-and-specs.md` 的 Monorepo 规范，本项目需要以单一 Go Module 管理 8 个微服务与公共库，并以 `api/` 下的 Protobuf 文件作为唯一接口真源（Single Source of Truth）。必须从 Day 1 建立 `buf lint`、`buf breaking`、`golangci-lint` 与自动化测试基线，防止跨服务接口破坏与工程规范漂移。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：建立规范的 Monorepo 目录结构（`api/`、`app/`、`pkg/`、`migrations/`、`deploy/`、`web/`、`scripts/`），初始化 `go.mod` 与 `Makefile`。
- [ ] **AC-2**：定义全量领域 Protobuf 契约（`common/v1`、`vod/v1`、`live/v1`、`gslb/v1`、`drm/v1`、`interact/v1`、`qoe/v1`、`bff/web/v1`），完成 `buf lint` 零告警且通过 `buf generate` 成功生成 Go/gRPC/HTTP/Errors 代码。
- [ ] **AC-3**：实现 `pkg/middleware`（Kratos BBR 过载保护、下游超时传递、JWT 解析透传、防重放、结构化脱敏审计日志）与 `pkg/config`（动态热更新 Watcher 抽象与本地/内存实现）。
- [ ] **AC-4**：提供 `.golangci.yml` 与 `.github/workflows/ci.yml`，覆盖 `buf lint`、`go vet`、`golangci-lint`、`go test -race ./...` 校验链路。
- [ ] **AC-5**：`pkg/` 核心中间件、错误码映射、热配置 Watcher 具备完整单元测试，全库 `go test ./...` 与 `golangci-lint` 通过。

### 1.3 架构边界与红线约束
- **MUST DO**：
  - 所有错误码统一在 `api/common/v1/error_reason.proto` 中枚举定义，映射标准 HTTP/gRPC 状态码；
  - 对外服务默认挂载 BBR 过载保护，内部调用默认强制 Deadline 超时控制（默认 `<= 500ms` 查询 / `<= 1.5s` 聚合）；
  - 热更新配置通过 `Watcher` 接口解耦 Nacos 具体实现，支持运行期毫秒级热回调。
- **MUST NOT**：
  - 严禁在 `pkg/` 中引入任何业务数据库（PG/Redis）状态或特定微服务业务逻辑；
  - 严禁向前端暴露数据库原始报错或敏感脱敏前字段（如密钥、完整手机号）。

---

## 2. 方案设计（Technical Design）

### 2.1 Monorepo 目录与 Protobuf 契约拓扑
```text
media-project/
├── api/
│   ├── common/v1/       # ErrorReason、PageRequest/PageResponse、MediaProfile
│   ├── vod/v1/          # media-vod gRPC + 审核/工作流回调契约
│   ├── live/v1/         # live-ctrl gRPC + SRS/LiveKit Webhook 契约
│   ├── gslb/v1/         # gslb-cdn gRPC 调度契约
│   ├── drm/v1/          # drm-license HTTP/gRPC 契约
│   ├── interact/v1/     # interact 弹幕/礼物/WSS Token 契约
│   ├── qoe/v1/          # qoe-ingest 打点上报契约
│   └── bff/web/v1/      # bff-web 对外 HTTP/JSON 聚合契约
├── pkg/
│   ├── middleware/      # JWT、防重放、BBR/超时、审计日志
│   └── config/          # HotConfigStore / Watcher 热更新接口与实现
├── buf.yaml / buf.gen.yaml
├── .golangci.yml
├── Makefile
└── .github/workflows/ci.yml
```

### 2.2 关键组件设计
1. **Middleware 链**：
   - `TimeoutGuard(defaultTimeout)`：若上游未设置 Deadline，自动注入默认超时，防止无超时阻塞；
   - `JWTAuth(secret)`：解析 Bearer Token，向 `context.Context` 注入脱敏 `UserClaims`（`UserID`、`Role`、`DeviceID`），供下游业务和水印脱敏使用；
   - `ReplayGuard(store, window)`：基于 `X-Nonce` + `X-Timestamp` 防重放，拒绝过期或重复请求；
   - `AuditLogger`：结构化审计日志，自动对 `token`、`secret`、`phone`、`key` 字段掩码脱敏。
2. **HotConfigWatcher (`pkg/config`)**：
   - 提供 `Register(key, handler)` 与 `Update(key, rawJSON)`，支持线程安全快照读取与热变更广播通知。

### 2.3 测试策略
- `pkg/middleware/middleware_test.go`：测试 JWT 解析/失效拦截、Nonce 防重放窗口、超时强制注入、审计日志脱敏、BBR 中间件装配。
- `pkg/config/hot_config_test.go`：测试并发读写热更新、JSON 反序列化失败回滚旧配置、Watch 回调触发。
- `api/common/v1/common_test.go`：验证 Kratos ErrorReason 生成代码的 HTTP 状态码与业务原因映射。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- `go.mod` / `go.sum`：初始化 `github.com/media-project/media-project` Monorepo 模块及 Kratos v2.9.2 / gRPC / Protobuf 依赖。
- `buf.yaml` / `buf.gen.yaml` / `buf.lock`：启用 Buf v2 `STANDARD` Lint 与 `FILE` Breaking Check，自动生成 `.pb.go`、`_grpc.pb.go`、`_http.pb.go` 与 `_errors.pb.go`。
- `api/{common,vod,live,gslb,drm,interact,qoe,bff/web}/v1/*.proto`：建立全领域 8 套 Protobuf 契约及生成代码。
- `pkg/config/hot_config.go`：线程安全热配置 `HotConfigStore`，支持 `Watch` 快照回放与校验失败自动回滚。
- `pkg/middleware/middleware.go`：实现 `JWTAuth`、`TimeoutGuard`、`ReplayGuard`（`MemoryNonceStore`）、`BBRRateLimit` 与 `SanitizeAuditFields`。
- `Makefile` / `.golangci.yml` / `.github/workflows/ci.yml`：统一构建、Lint 与 CI 校验流水线。

### 3.2 关键实现细节与偏离说明
- 为满足 `buf lint` 严格的 RPC Request/Response 独占命名规范，将 `bff.proto` 和 `live.proto` 的请求/响应体统一独立命名，避免跨 RPC 复用消息体。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `api/common/v1/common_test.go`：`TestErrorReasonHTTPStatusMapping`（402/503 错误码与 Kratos ErrorReason 映射）PASS。
- `pkg/config/hot_config_test.go`：`TestHotConfigStore_WatchAndRollback`、`TestHotConfigStore_WatchReplaysSnapshotConcurrently` PASS。
- `pkg/middleware/middleware_test.go`：`TestJWTAuth_SignVerifyAndMiddleware`、`TestReplayGuard_BlocksDuplicateAndExpired`、`TestTimeoutGuard_InjectsDeadline`、`TestSanitizeAuditFields_MasksSecrets`、`TestBBRRateLimit_BuildsCleanly` PASS。

### 4.2 回归测试结果
- `buf lint`：通过（0 告警）。
- `go vet ./...`：通过。
- `golangci-lint run ./...`：`0 issues.`。
- `go test -race -v ./...`：3 个测试包共 8 个用例全部 PASS。

### 4.3 验收结论
AC-1 ~ AC-5 全部满足，予以验收通过。
