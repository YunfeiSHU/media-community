# REQ-7.2：BFF 点播分片上传 REST 聚合接口与鉴权透传

- **所属阶段**：阶段 7（点播大文件分片并发直传与断点续传）
- **关联主文档**：[10 点播分片上传调研与评审](../../10-vod-multipart-upload-and-architecture-review.md) / [REQ-7.1](REQ-7.1-vod-multipart-engine.md)
- **状态**：待开发
- **Git Commit**：`<待验收后回填>`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
为使 Web 前端能够通过标准 REST API 与 `media-vod` 分片上传引擎协同，本需求在 `bff-web` 向后兼容扩展既有上传接口并新增分片签名、已传分片查询与中止上传端点，统一完成 JWT `owner_uid` 透传与超时护栏。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1（BFF Protobuf 契约向后兼容扩展）**：
  - `api/bff/web/v1/bff.proto` 扩展：
    - `CreateVodUploadResponse` 新增：`string upload_mode = 7;`、`string upload_id = 8;`、`int64 part_size_bytes = 9;`、`int32 total_parts = 10;`、`bool resumed = 11;`、`repeated vod.v1.UploadedPart uploaded_parts = 12;`；
    - `CompleteVodUploadRequest` 新增：`string upload_id = 3;`、`repeated vod.v1.UploadedPart parts = 4;`；
    - 新增 3 个 REST + gRPC 接口：
      - `POST /api/v1/vod/uploads/{video_id}/parts/sign`（`SignVodUploadParts`）
      - `GET /api/v1/vod/uploads/{video_id}/parts`（`ListVodUploadParts`）
      - `POST /api/v1/vod/uploads/{video_id}/abort`（`AbortVodUpload`）
  - 执行 `buf lint && buf generate` 零告警通过。
- [ ] **AC-2（`bff-web` 聚合层透传与护栏）**：
  - `BffUsecase` 更新 `CreateVodUpload`、`CompleteVodUpload`，新增 `SignVodUploadParts`、`ListVodUploadParts`、`AbortVodUpload`，统一从 JWT 上下文提取 `owner_uid` 传入 `media-vod`，并受 `uc.aggTimeout`（1.5s）超时保护；
  - `BffService` 完整映射上述 3 个新 RPC。
- [ ] **AC-3（单元测试与 HTTP 路由回归全通过）**：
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
- `<待实现后回填>`

### 3.2 关键实现细节与偏离说明
- `<待实现后回填>`

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `<待验收后回填>`

### 4.2 回归测试结果
- `<待验收后回填>`

### 4.3 验收结论
- `<待验收后回填>`
