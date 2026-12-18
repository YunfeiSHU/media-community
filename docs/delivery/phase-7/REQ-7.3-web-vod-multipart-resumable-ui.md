# REQ-7.3：Web 端大文件并发分片直传、重试与断点续传工作台

- **所属阶段**：阶段 7（点播大文件分片并发直传与断点续传）
- **关联主文档**：[10 点播分片上传调研与评审](../../10-vod-multipart-upload-and-architecture-review.md) / [REQ-7.2](REQ-7.2-vod-multipart-bff-api.md)
- **状态**：已验收（`deepseek-harness` ACP `8f88e679-1989-48a5-8c53-6cef08fc61c1` 编码实现，Antigravity 主控审查终验）
- **Git Commit**：`feat(req-7.3)`（见提交记录）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
目前前端上传页（`VodUploadStudioPage.tsx`）仅调用 `putFileToPresignedUrl` 整文件直传，面对数 GB 的 4K 原片既无分片并发、无失败重试，也不能断点续传或取消上传。本需求落地生产级浏览器并发分片直传引擎与断点续传交互，小文件仍保持零开销单 PUT，大文件自动切换多并发分片直传。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（API 客户端与适配器扩展）**：
  - `web/apps/portal/src/lib/types.ts`、`api.ts`、`adapters.ts`：
    - `UploadSession` 扩展 `uploadMode`（`'single' | 'multipart'`）、`uploadId`、`partSizeBytes`、`totalParts`、`resumed`、`uploadedParts`（兼容 camelCase 与 snake_case）；
    - `PortalApiClient` 新增 `signVodUploadParts`、`listVodUploadParts`、`abortVodUpload`，`completeVodUpload` 支持可选 `{ uploadId, parts }` 参数（保持旧双参调用向后兼容）。
- [x] **AC-2（并发分片上传引擎与断点续传核心模块）**：
  - `web/apps/portal/src/lib/minioUpload.ts` 保留并增强 `putFileToPresignedUrl`（返回 `{ etag: string }`，尝试读取响应头 `ETag` 并规范化引号）；
  - 新增纯可测引擎 `web/apps/portal/src/lib/multipartUpload.ts`：
    - `sliceFileForPart(file, partNumber, partSizeBytes)`（1-based 分片切片）；
    - `uploadFileMultipart(params)`：
      - 支持并发窗口（默认 `concurrency = 4`）；
      - 按批次向后端请求缺失分片的预签名 URL（默认每批最多 `16` 个分片，减少无效签名与过期风险）；
      - 自动跳过 `uploadedParts`（服务端 `ListParts` + 本地 checkpoint 合并）实现真正断点续传；
      - 单片失败自动指数退避重试（默认最多 `3` 次），支持外部 `AbortSignal` 立即中止所有在途 XHR；
      - 实时聚合所有分片真实已传字节，回调 `{ uploadedBytes, totalBytes, percent, completedParts, totalParts, speedBytesPerSec }`；
      - 持久化与清理本地断点记录（`localStorage` key 基于 `sha256 + sizeBytes`）。
- [x] **AC-3（上传工作台 UI 升级）**：
  - `web/apps/portal/src/pages/VodUploadStudioPage.tsx`：
    - 根据后端返回的 `uploadMode` 自动选择单 PUT 或并发分片直传；
    - 上传期间实时展示模式标签（`S3 分片并发直传` / `断点续传已恢复` / `单次极速直传`）、已完成分片数（如 `18 / 64 分片`）、实时传输速率（`MB/s`）与真实字节进度条；
    - 上传过程中提供「取消上传」按钮，触发 `AbortController` 中止在途分片并调用 `api.abortVodUpload` 清理 MinIO 碎片；
    - 完成后将 `{ uploadId, parts }` 提交给 `api.completeVodUpload`，无缝进入后续转码状态轮询。
- [x] **AC-4（前端测试与 TypeScript 构建全通过）**：
  - 新增 `web/apps/portal/src/test/multipartUpload.test.ts` 并更新 `adapters.test.ts`、`api.test.ts`，覆盖并发调度上限、已传分片跳过续传、单片失败重试恢复、取消信号即时中止、进度字节单调聚合、ETag 规范化及新 API 契约；
  - 运行 `npm test`、`npm run typecheck`、`npm run build` 全部通过。

### 1.3 架构边界与红线约束
- **MUST DO**：保持 `putFileToPresignedUrl` 既有调用方与测试向后兼容；大文件仅按需 `file.slice(start, end)` 读取分片，绝不将整个 GB 级文件读入内存。
- **MUST NOT**：不修改 Go 后端、`api/`、`migrations/`、`deploy/`。

---

## 2. 方案设计（Technical Design）

### 2.1 变更文件规划
```text
web/apps/portal/src/
├── lib/
│   ├── types.ts                      # 扩展 UploadSession / UploadedPart / SignedUploadPart 类型
│   ├── adapters.ts                   # normalizeUploadSession 兼容分片字段
│   ├── api.ts                        # signVodUploadParts / listVodUploadParts / abortVodUpload + completeVodUpload 扩展
│   ├── minioUpload.ts                # putFileToPresignedUrl 返回 { etag } + AbortSignal 支持
│   └── multipartUpload.ts            # 并发分片调度器、指数退避重试、断点 checkpoint、速率与进度聚合
├── pages/
│   └── VodUploadStudioPage.tsx       # 接入双轨上传、分片/速率展示、断点提示与取消中止
└── test/
    ├── multipartUpload.test.ts       # 分片并发、续传、重试、取消、进度聚合全量单测
    ├── adapters.test.ts
    └── api.test.ts
```

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- 新增：`web/apps/portal/src/lib/multipartUpload.ts`、`web/apps/portal/src/test/multipartUpload.test.ts`。
- 修改：`web/apps/portal/src/lib/types.ts`、`web/apps/portal/src/lib/adapters.ts`、`web/apps/portal/src/lib/api.ts`、`web/apps/portal/src/lib/minioUpload.ts`、`web/apps/portal/src/pages/VodUploadStudioPage.tsx`、`web/apps/portal/src/styles/pages.css`、`web/apps/portal/src/test/adapters.test.ts`、`web/apps/portal/src/test/api.test.ts`。

### 3.2 关键实现细节与偏离说明
- DS Harness 会话 `8f88e679-1989-48a5-8c53-6cef08fc61c1`（53 次工具调用 0 失败，上下文 143k）一轮完成全部编码、单测与生产构建校验。
- `multipartUpload.ts` 保持纯可测调度模块设计（支持注入 `uploadPart`/`sleep`/`storage`），大文件全程按需 `file.slice()`，零整文件读入内存；`ETag` 读取对跨域屏蔽场景安全返回空串，配合 `REQ-7.1` 服务端 `ListParts` 自动兜底合并。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `web/apps/portal`: `npm test` 全部 117 项通过（0 失败），覆盖 `sliceFileForPart`、`normalizePartEtag`、并发窗口限流、服务端/本地 checkpoint 合并续传、分批签名、指数退避重试与超限报错、`AbortSignal` 即时中止、字节进度/速率聚合及 3 个新 REST 端点。

### 4.2 回归测试结果
- `npm run typecheck`（`tsc --noEmit`）：通过。
- `npm run build`（`tsc --noEmit && vite build`）：`1732 modules transformed`，生产包构建通过。
- 全仓 Go 回归 `buf lint`、`go vet ./...`、`go test -race -count=1 ./...`：全部通过。

### 4.3 验收结论
AC-1 ~ AC-4 全部满足，阶段 7（`REQ-7.1` ~ `REQ-7.3`）点播大文件 S3/MinIO 分片并发直传与断点续传闭环全量验收通过。
