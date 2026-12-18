# REQ-7.1：点播 S3/MinIO Multipart 分片上传引擎与断点持久化

- **所属阶段**：阶段 7（点播大文件分片并发直传与断点续传）
- **关联主文档**：[10 点播分片上传调研与评审](../../10-vod-multipart-upload-and-architecture-review.md) / [03 服务边界与规范](../../03-service-boundaries-and-specs.md)
- **状态**：已验收（`deepseek-harness` ACP `812aba9f-4872-44b1-9e9c-fa7d24902ecf` 编码实现，Antigravity 主控审查终验）
- **Git Commit**：`feat(req-7.1)`（见提交记录）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
当前 `media-vod` 仅通过 `PresignUpload` 下发单次 HTTP PUT 预签名地址，上传数 GB 的 4K 原片时极易超时中断且无法续传。本需求在不引入外部 `tusd` 中转服务的前提下，落地完整的 **S3/MinIO 原生 Multipart Upload 引擎**、**PostgreSQL 断点续传持久化**与 **小文件单 PUT / 大文件分片双轨自动路由**，并无缝衔接现有的 `VodFastPublishWorkflow` / `VodHeatUpgradeWorkflow` / `VodDistributedTranscodeWorkflow`。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（PostgreSQL 迁移与 Schema 兼容校验）**：
  - 新增 `migrations/postgres/000007_vod_multipart_upload.up.sql` 与 `.down.sql`：
    - `vod.upload_sessions` 增加 `upload_mode VARCHAR(16) NOT NULL DEFAULT 'single'`、`multipart_upload_id VARCHAR(256) NOT NULL DEFAULT ''`、`part_size_bytes BIGINT NOT NULL DEFAULT 0`、`total_parts INT NOT NULL DEFAULT 0`、`sha256 VARCHAR(64) NOT NULL DEFAULT ''`；
    - 建立部分索引 `idx_vod_upload_sessions_resume`（`owner_uid, sha256, size_bytes` where `completed = FALSE AND multipart_upload_id <> ''`）。
  - 现有 `pkg/db` 迁移解析测试全部通过。
- [x] **AC-2（Vod Protobuf 契约向后兼容扩展）**：
  - `api/vod/v1/vod.proto` 向后兼容扩展：
    - 新增 `UploadedPart { int32 part_number = 1; string etag = 2; int64 size_bytes = 3; }`、`SignedUploadPart { int32 part_number = 1; string upload_url = 2; int64 expires_at_unix = 3; }`；
    - `CreateUploadSessionResponse` 新增：`string upload_mode = 7;`（`"single"` | `"multipart"`）、`string upload_id = 8;`、`int64 part_size_bytes = 9;`、`int32 total_parts = 10;`、`bool resumed = 11;`、`repeated UploadedPart uploaded_parts = 12;`；
    - `CompleteUploadRequest` 新增：`string upload_id = 3;`、`repeated UploadedPart parts = 4;`；
    - 新增 3 个 RPC：`SignUploadParts`、`ListUploadParts`、`AbortUpload`；
  - 执行 `buf lint && buf generate` 零告警通过。
- [x] **AC-3（零重型依赖的 S3/MinIO SigV4 Multipart 客户端）**：
  - 新增 `app/media-vod/internal/data/s3_multipart.go`：
    - 实现支持额外查询参数的 `PresignS3URLWithQuery`（正确按字典序合并 `partNumber`、`uploadId` 与 `X-Amz-*` 生成 Canonical Query String）；
    - 实现 `CreateMultipartUpload`（`POST ?uploads` 解析 XML `UploadId`）、`PresignUploadPart`（`PUT ?partNumber=N&uploadId=ID`）、`ListParts`（`GET ?uploadId=ID`，自动处理 `IsTruncated` / `NextPartNumberMarker` 分页）、`CompleteMultipartUpload`（`POST ?uploadId=ID` 发送按 `PartNumber` 升序排列的 `<CompleteMultipartUpload>` XML 并校验 2xx 且无 XML `<Error>`）、`AbortMultipartUpload`（`DELETE ?uploadId=ID`，404/NoSuchUpload 视为幂等成功）。
- [x] **AC-4（智能双轨规划、断点恢复与 ETag 兜底合并）**：
  - 实现 `PlanMultipartUpload(sizeBytes, thresholdBytes, preferredPartSize int64) MultipartPlan`：
    - 默认阈值 `16 MiB`（`VOD_MULTIPART_THRESHOLD_BYTES`），默认分片 `8 MiB`（`VOD_MULTIPART_PART_SIZE_BYTES`，最小 `5 MiB`）；
    - `< threshold` 走 `single`；`>= threshold` 走 `multipart` 并保证 `1 <= totalParts <= 10000`（超 80 GiB 文件自动按 `1 MiB` 对齐放大分片）。
  - `CreateUploadSession`：
    - 优先秒传去重（`FindReadyBySHA256`）；
    - 其次若为 `multipart` 且提供 `sha256`，检索同一 `(owner_uid, sha256, size_bytes)` 未完成且未过期的分片会话；若存在且 `ListParts` 成功，直接返回 `resumed=true` 及已上传分片清单（若 `uploadId` 已在 MinIO 失效则回退创建新分片会话）；
    - 否则调用 `CreateMultipartUpload` 并持久化会话（TTL 默认 `24h` 保障大文件续传，单 PUT 保持 `15m`）。
  - `SignUploadParts`：校验会话归属与状态（`UPLOADING` 且 `multipart`），校验 `part_numbers` 在 `1..total_parts` 范围内，批量签发预签名 URL（单次最多 100 个分片，防止滥用）。
  - `ListUploadParts`：返回该会话在 MinIO 上权威已上传分片清单。
  - `CompleteUpload`：
    - 单 PUT 会话保持原行为完全不变；
    - 分片会话：若客户端未提供 `parts` 或部分分片缺失 `etag`（如浏览器 CORS 屏蔽），自动调用 `ListParts` 补全权威 ETag；校验 `1..total_parts` 齐全后调用 `CompleteMultipartUpload`，随后标记上传完成并触发既有 `StartVodTranscodeDAG`。
  - `AbortUpload`：调用 `AbortMultipartUpload` 清理 MinIO 碎片并将视频置为 `FAILED` / 标记会话中止，幂等安全。
- [x] **AC-5（单元测试与回归全通过）**：
  - 使用 `httptest.Server` 完整仿真 MinIO S3 Multipart REST 协议，覆盖 SigV4 Query 签名、分片规划边界（小文件/临界/超大 100GiB）、创建与跨刷新断点恢复、批量签发与越界拒绝、CORS 缺 ETag 服务端 `ListParts` 自动兜底合并、缺分片拒绝合并、幂等中止、`MemoryVodRepo` 与 `PostgresVodRepo` 兼容逻辑。

### 1.3 架构边界与红线约束
- **MUST DO**：保持 `VodUsecase`、`VodRepo`、`StorageSigner` 既有签名向后兼容（通过可选接口 `MultipartStorageClient` / `MultipartSessionStore` 扩展，类似 `OptionalVideoSHAStore` / `UploadSessionGCStore` 模式），不破坏既有 `vod_test.go`、`wire.go` 及 `transcode-worker` / `bff-web` 既有单测。
- **MUST NOT**：不修改 `app/bff-web/`、`web/`、`app/live-ctrl/`、`deploy/`；不新增外部重量级 S3 SDK 依赖（复用项目零依赖标准库 SigV4 风格）。

---

## 2. 方案设计（Technical Design）

### 2.1 模块与文件规划
```text
migrations/postgres/
├── 000007_vod_multipart_upload.up.sql
└── 000007_vod_multipart_upload.down.sql

api/vod/v1/
└── vod.proto                                # 扩展 CreateUploadSessionResponse / CompleteUploadRequest + 新增 3 RPC

app/media-vod/
├── internal/
│   ├── biz/
│   │   ├── multipart.go                     # MultipartPlan、PlanMultipartUpload、MultipartStorageClient、MultipartSessionStore、Sign/List/Abort 业务方法
│   │   ├── multipart_test.go                # 全量领域单测
│   │   └── vod.go                           # CreateUploadSession / CompleteUpload 接入双轨与断点恢复
│   ├── data/
│   │   ├── s3_multipart.go                  # PresignS3URLWithQuery + MinIO S3 Multipart XML REST 客户端（实现 MultipartStorageClient）
│   │   ├── s3_multipart_test.go             # httptest S3 Multipart 全协议单测
│   │   ├── vod_repo.go                      # MemoryVodRepo 实现 MultipartSessionStore；MinioStorageSigner 挂载 Multipart 能力
│   │   └── pg_vod_repo.go                   # PostgresVodRepo 实现 MultipartSessionStore（读写 000007 新列）
│   └── service/
│       └── vod.go                           # 注册 SignUploadParts / ListUploadParts / AbortUpload
└── cmd/media-vod/
    └── factory.go                           # 确认 signer 自动作为 MultipartStorageClient 装配
```

### 2.2 关键接口摘要
- `biz.MultipartStorageClient`（由 `*data.MinioStorageSigner` 可选实现，或通过 `WithMultipartStorage` 注入）：
  - `CreateMultipartUpload(ctx, rawKey, contentType string) (uploadID string, err error)`
  - `PresignUploadPart(ctx, rawKey, uploadID string, partNumber int32, ttl time.Duration) (uploadURL string, expiresAt int64, err error)`
  - `ListParts(ctx, rawKey, uploadID string) ([]*vodv1.UploadedPart, error)`
  - `CompleteMultipartUpload(ctx, rawKey, uploadID string, parts []*vodv1.UploadedPart) (etag string, err error)`
  - `AbortMultipartUpload(ctx, rawKey, uploadID string) error`
- `biz.MultipartSessionStore`（由 `*data.MemoryVodRepo` 与 `*data.PostgresVodRepo` 可选实现）：
  - `SaveMultipartUploadSession(ctx, rec MultipartSessionRecord) error`
  - `GetUploadSession(ctx, videoID string) (*MultipartSessionRecord, error)`
  - `FindResumableMultipartSession(ctx, ownerUID, sha256 string, sizeBytes int64, now time.Time) (*MultipartSessionRecord, error)`
  - `AbortUploadSession(ctx, videoID string) error`

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- 新增：`migrations/postgres/000007_vod_multipart_upload.up.sql`、`migrations/postgres/000007_vod_multipart_upload.down.sql`、`app/media-vod/internal/biz/multipart.go`、`app/media-vod/internal/biz/multipart_test.go`、`app/media-vod/internal/data/s3_multipart.go`、`app/media-vod/internal/data/s3_multipart_test.go`。
- 修改：`api/vod/v1/vod.proto`、`api/vod/v1/vod.pb.go`、`api/vod/v1/vod_grpc.pb.go`、`app/media-vod/internal/biz/vod.go`、`app/media-vod/internal/data/minio_pipeline.go`、`app/media-vod/internal/data/vod_repo.go`、`app/media-vod/internal/data/pg_vod_repo.go`、`app/media-vod/internal/service/vod.go`。

### 3.2 关键实现细节与偏离说明
- DS Harness 会话 `812aba9f-4872-44b1-9e9c-fa7d24902ecf`（69 次工具调用 0 失败，上下文 174k）一轮完成全部编码、单测与零 lint 自检。
- `MinioStorageSigner` 同时支持内网 `Endpoint` 与浏览器直连 `PublicEndpoint`；`CompleteUpload` 在浏览器缺失 ETag 时自动调用 MinIO `ListParts` 权威补全，彻底规避跨域 `ETag` 头暴露异常。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `go test -race -count=1 ./pkg/db/... ./app/media-vod/...`：全部通过（覆盖 `000007` 迁移校验、SigV4 带参数签名、S3 Multipart 全协议 XML 解析与 200-Error 容错、分片规划 100GiB 自适应、跨刷新断点恢复、批量签发与越界拒绝、CORS 缺 ETag 兜底合并及幂等中止）。

### 4.2 回归测试结果
- `buf lint`：通过。
- `go vet ./...`：通过。
- `golangci-lint run ./app/media-vod/...`：`0 issues`。
- 跨模块回归 `go test -race -count=1 ./app/bff-web/...`：全部通过。

### 4.3 验收结论
AC-1 ~ AC-5 全部满足，零竞态、零 lint 告警、零重型外部依赖，准予合入并推进 `REQ-7.2`。
