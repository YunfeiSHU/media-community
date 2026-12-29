# REQ-12.2：BFF 契约真源收口、Wire 统一与选型文档纠偏（闭环 DT-002 + DT-007）

## 1. 需求背景与问题定位

在 [24. 全栈工程加固与多人连麦/PK 闭环分阶段优化规划](../../24-platform-hardening-and-linkmic-optimization-plan.md) 中识别出四处契约、装配与文档漂移问题：

1. `app/bff-web/internal/server/http.go` 存在 5 条手写 JSON 业务路由（`StudioSnapshot`、`StudioQuality`、`StopStudioPublish`、`LeaveLinkMic`、`EnsureLiveABR`）未纳入 `api/bff/web/v1/bff.proto`，脱离 `buf breaking` 与 `scripts/check-proto-ts-contract.mjs` 契约门禁保护；
2. 8 个 Go 业务微服务中 `bff-web` 与 `transcode-worker` 缺失 `wire.go` / `wire_gen.go`，与其他 6 个服务的 Google Wire 依赖注入范式不一致；
3. [DT-002](../../11-design-tradeoffs-and-tech-debt.md) 登记的 36 处 BFF 响应 `snake_case` 兼容冗余分布在 10 个 `Raw*` 接口与 `adapters.ts` / `multipartUpload.ts` 中，降低前端类型层清晰度；
4. [DT-007](../../11-design-tradeoffs-and-tech-debt.md) 登记的 `docs/02-tech-stack.md` 仍声明 `Go 1.22+`、`gorm + sqlc`、`twmb/franz-go` 与 Nacos，与实际代码（`Go 1.26`、`pgx/v5` + `sqlc` schema 形状校验、`segmentio/kafka-go`、`pkg/config.HotConfigStore`）不符。

## 2. 方案设计与核心实现

### 2.1 BFF JSON 业务路由全部纳入 `bff.proto`

- 在 `api/bff/web/v1/bff.proto` 新增 5 条带 `google.api.http` 注解的 RPC 与对应消息：
  - `LeaveLinkMic` (`POST /api/v1/live/rooms/{room_id}/link-mic/leave`)
  - `EnsureLiveABR` (`POST /api/v1/live/rooms/{room_id}/abr/ensure`)
  - `GetStudioSnapshot` (`GET /api/v1/studio/rooms/{room_id}/snapshot`)
  - `GetStudioQuality` (`GET /api/v1/studio/rooms/{room_id}/quality`)
  - `StopStudioPublish` (`POST /api/v1/studio/rooms/{room_id}/stop`)
- 执行 `buf lint`、`buf breaking --against ".git#ref=HEAD"` 与 `buf generate` 生成 Kratos HTTP/gRPC 桩代码。
- 在 `app/bff-web/internal/server/http.go` 移除全部 5 条手写 JSON 路由，仅保留文件头白名单注释中显式允许的 2 条非 JSON/基础设施端点（`GET /healthz` 与 `GET /api/v1/live/rooms/{room_id}/master.m3u8`），并通过 `bffRequestDecoder` / `bffResponseEncoder` 兼容无 `Content-Type` 的空 POST 请求体、`StopStudioPublish` 的 1024B 上限与 `202 Accepted` 状态码；Studio 业务方法统一设置 `Cache-Control: private, no-store`。

### 2.2 全仓 8 个业务微服务统一 `google/wire` 静态注入

- 新增 `app/bff-web/cmd/bff-web/wire.go` 并通过 `wire` 生成 `wire_gen.go`，重构 `main.go` 通过 `initBffHTTPServer` 装配下游 gRPC 连接、SRS 探针、Usecase、Service 与 HTTP Server。
- 新增 `app/transcode-worker/cmd/transcode-worker/wire.go` 并通过 `wire` 生成 `wire_gen.go`，`buildWorkerServers` 统一经由 `initWorkerServers` 注入 `ScratchReaperServer` 与 `TemporalWorkerServer`。

### 2.3 闭环 DT-002：清理 36 处 BFF 响应 `snake_case` 冗余

- 清理 `web/apps/portal/src/lib/types.ts` 中 10 个 `Raw*` 接口的全部 36 处 `snake_case` 冗余字段，新增 7 个与 proto 对应的 `Raw*` 接口（`RawLiveAbrProfile`、`RawStudioOriginStream`、`RawGetStudioSnapshotResponse`、`RawGetStudioQualityResponse`、`RawStopStudioPublishResponse`、`RawLeaveLinkMicResponse` 等）并全部接入 `scripts/check-proto-ts-contract.mjs`（覆盖升至 53 条消息 / 238 个字段）。
- 严格保留 `api.ts` 中 `QoeReportEvent` 的 `snake_case` 请求体契约（遵循 `DT-002 §4` 边界）。
- `api.ts` 中 `studioSnapshot` / `studioQuality` / `stopPublish` 显式通过 `parseInt64` 归一化 protojson 字符串化的 `int64` 字段，确保 `RoomQualityPanel` 与 `LiveAnchorStudioPage` 计算与时间格式化准确无误。
- 简化 `adapters.ts` 与 `multipartUpload.ts` 移除 `pickRawText`/`pickRawValue` 双写兜底，并将 `adapters.test.ts` 的 3 组旧用例改写为 camelCase + 缺省值断言。

### 2.4 闭环 DT-007：选型文档与 `sqlc.yaml` 诚实对齐

- 修订 `docs/02-tech-stack.md` 同步真实技术栈（Go 1.26+、`pgx/v5` + `sqlc` 形状校验、`segmentio/kafka-go`、`pkg/config.HotConfigStore`）。
- 在 `sqlc.yaml` 头部添加用途说明注释。
- 在 `docs/11-design-tradeoffs-and-tech-debt.md` 关闭 `DT-002` 与 `DT-007`。

## 3. 测试与验收结果

- `buf lint` & `buf breaking --against ".git#ref=HEAD"`：通过（0 警告、0 破坏性变更）。
- `wire ./app/bff-web/cmd/bff-web ./app/transcode-worker/cmd/transcode-worker`：8/8 个 Go 业务微服务均具备 `wire.go` + `wire_gen.go` 且编译通过。
- `node scripts/check-proto-ts-contract.mjs`：通过（53 messages, 238 fields verified）；`scripts/check-proto-ts-contract.test.mjs`：4/4 通过。
- `go vet ./...` 与 `go test -race -count=1 ./...`：全仓通过（含新增 `TestBffHTTPServer_StudioProtoRoutes`）。
- `app/vod-edge`、`web/` SDK、`web/apps/portal/`（`typecheck` + `test` + `vite build`）：全部通过。
