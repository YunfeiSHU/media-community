# REQ-7.2：BFF 点播分片上传 REST 聚合接口与鉴权透传

- **所属阶段**：阶段 7（点播大文件分片并发直传与断点续传）
- **关联主文档**：[10 点播分片上传调研与评审](../../10-vod-multipart-upload-and-architecture-review.md) / [REQ-7.1](REQ-7.1-vod-multipart-engine.md)
- **状态**：已验收（`deepseek-harness` ACP `5fb08902-5177-4ed9-97ca-d49c440bfc17` 编码实现，Antigravity 主控审查终验）
- **Git Commit**：`feat(req-7.2)`（见提交记录）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
为使 Web 前端能够通过标准 REST API 与 `media-vod` 分片上传引擎协同，本需求在 `bff-web` 向后兼容扩展既有上传接口并新增分片签名、已传分片查询与中止上传端点，统一完成 JWT `owner_uid` 透传与超时护栏。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（BFF Protobuf 契约向后兼容扩展）**：
  - `api/bff/web/v1/bff.proto` 扩展：
    - `CreateVodUploadResponse` 新增：`string upload_mode = 7;`、`string upload_id = 8;`、`int64 part_size_bytes = 9;`、`int32 total_parts = 10;`、`bool resumed = 11;`、`repeated vod.v1.UploadedPart uploaded_parts = 12;`；
    - `CompleteVodUploadRequest` 新增：`string upload_id = 3;`、`repeated vod.v1.UploadedPart parts = 4;`；
    - 新增 3 个 REST + gRPC 接口：
      - `POST /api/v1/vod/uploads/{video_id}/parts/sign`（`SignVodUploadParts`）
      - `GET /api/v1/vod/uploads/{video_id}/parts`（`ListVodUploadParts`）
      - `POST /api/v1/vod/uploads/{video_id}/abort`（`AbortVodUpload`）
  - 执行 `buf lint && buf generate` 零告警通过。
- [x] **AC-2（`bff-web` 聚合层透传与护栏）**：
  - `BffUsecase` 更新 `CreateVodUpload`、`CompleteVodUpload`，新增 `SignVodUploadParts`、`ListVodUploadParts`、`AbortVodUpload`，统一从 JWT 上下文提取 `owner_uid` 传入 `media-vod`，并受 `uc.aggTimeout`（1.5s）超时保护；
  - `BffService` 完整映射上述 3 个新 RPC。
- [x] **AC-3（单元测试与 HTTP 路由回归全通过）**：
  - 补齐 `app/bff-web/internal/biz/vod_multipart_test.go` 与 `app/bff-web/internal/server/http_test.go` 用例，覆盖单 PUT 兼容、Multipart 创建与恢复、批量签发分片 URL、查询已传分片、携带分片列表完成合并、取消中止、非法参数校验及 HTTP JSON 编解码。

### 1.3 架构边界与红线约束
- **MUST DO**：保持 `bff-web` 无状态无直连数据库；保持单 PUT 旧客户端请求字段 100% 兼容。
- **MUST NOT**：不修改 `web/`、`app/media-vod/`、`migrations/`、`deploy/`。

---

## 2. 方案设计（Technical Design）

### 2.1 变更文件规划
```text
api/bff/web/v1/
└── bff.proto                                    # 扩展 CreateVodUploadResponse / CompleteVodUploadRequest + 3 新 REST RPC

app/bff-web/internal/
├── biz/
│   ├── bff.go                                   # 透传分片字段 + 新增 Sign/List/Abort 3 方法
│   └── vod_multipart_test.go                    # 领域单测
├── service/
│   └── bff.go                                   # 注册 3 新 gRPC/HTTP 委托方法
└── server/
    └── http_test.go                             # 补齐新 REST 路由端到端 HTTP 测试
```

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- 修改：`api/bff/web/v1/bff.proto`、`api/bff/web/v1/bff.pb.go`、`api/bff/web/v1/bff_grpc.pb.go`、`api/bff/web/v1/bff_http.pb.go`、`app/bff-web/internal/biz/bff.go`、`app/bff-web/internal/service/bff.go`、`app/bff-web/internal/server/http_test.go`。
- 新增：`app/bff-web/internal/biz/vod_multipart_test.go`。

### 3.2 关键实现细节与偏离说明
- DS Harness 会话 `5fb08902-5177-4ed9-97ca-d49c440bfc17`（38 次工具调用 0 失败，上下文 75k）一轮完成全部编码、测试与 0-issue lint 校验。
- 为 `CreateVodUpload`、`CompleteVodUpload` 及新增 3 个分片接口统一加固了 `uc.clients.Vod` 非空检查与 `1.5s` `aggTimeout` 护栏。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `go test -race -count=1 ./app/bff-web/...`：全部通过（覆盖单 PUT 兼容、Multipart 创建与恢复字段透传、JWT `owner_uid` 透传、批量签名/查询/合并/中止 5 组 HTTP/JSON 路由及错误边界）。

### 4.2 回归测试结果
- `buf lint`：通过。
- `go vet ./...`：通过。
- `golangci-lint run ./app/bff-web/...`：`0 issues`。
- 跨模块回归 `go test -race -count=1 ./app/media-vod/...`：全部通过。

### 4.3 验收结论
AC-1 ~ AC-3 全部满足，零竞态、零 lint 告警、完全向后兼容，准予合入并推进 `REQ-7.3`。
