# REQ-8.1：点播上传/播放鉴权安全门禁、秒传防误命中与配置 Fail-Fast

- **所属阶段**：阶段 8（点播全链路安全加固、状态机修复与生产能力收口）
- **关联主文档**：[19 点播加固与优化规划](../../19-vod-pipeline-hardening-and-optimization-plan.md) / [11 技术债台账](../../11-design-tradeoffs-and-tech-debt.md) / [13 阶段 4 评审](../../13-stage-4-vod-pipeline-review.md)
- **覆盖条目**：`BUG-002`、`DT-004`、`BUG-006`、`DT-010`、`DT-021`
- **状态**：已验收（`deepseek-harness` ACP `94e2a492-6e88-47c9-a2ac-91eca1943aab` 编码实现，主控补齐 `live-ctrl` DVR `OwnerUid` 并终验）
- **Git Commit**：`feat(req-8.1)`（见提交记录）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
2026-12-19/20 评审暴露出点播入口链路的五项高优先级安全与配置漏洞：未授权调用 `CompleteUpload` 可篡改他人视频状态与内容、播放接口不拦截非 `READY` 视频、multipart 归属校验为 fail-open、秒传不校验文件大小且不区分采样/兜底指纹、MinIO 默认管理员凭据与 `media-vod` 半配置（有 PG 无 Temporal）静默降级。本需求作为阶段 8 第一切片，优先完成全入口安全止血与配置 Fail-Fast。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（BUG-002：CompleteUpload 归属校验、会话 raw key 与状态守卫）**：
  - `api/vod/v1/vod.proto` 的 `CompleteUploadRequest` 新增 `string owner_uid = 5;` 并执行 `buf generate`；
  - `bff-web` 的 `CompleteVodUpload` 调用 `callerUID(ctx)` 并注入 `OwnerUid`；
  - `media-vod` 的 `CompleteUpload` 强制校验 `owner_uid` 非空（否则 `InvalidArgument`）且等于 `asset.GetOwnerUid()`（否则 `Forbidden`）；
  - 单片路径优先使用已持久化的上传会话 `RawObjectKey`（通过 `GetUploadSession`），仅当会话记录不存在时兜底客户端值并校验前缀 `raw/<owner_uid>/`；
  - `MarkUploadCompleted`（PG 与内存实现）增加 `status = UPLOADING` 守卫，非 `UPLOADING` 状态返回 `InvalidArgument`。
- [x] **AC-2（BUG-002 关联：GetVodPlayback 非 READY 门禁）**：
  - `bff-web` 的 `GetVodPlayback` 在 `video.GetStatus() != VIDEO_STATUS_READY` 时直接返回错误，不调用 GSLB、不签发 DRM PlayToken、不返回可播放线路。
- [x] **AC-3（DT-004：multipart 归属校验改 fail-closed）**：
  - `app/media-vod/internal/biz/multipart.go` 中 `SignUploadParts`、`ListUploadParts`、`AbortUpload` 四处 `ownerUID != "" && ...` 收敛为 fail-closed 校验（空 `owner_uid` 返回 `InvalidArgument`，不匹配返回 `Forbidden`）。
- [x] **AC-4（BUG-006：秒传防误命中与指纹类型隔离）**：
  - 新增配对迁移 `migrations/postgres/000008_vod_video_size_and_fingerprint.{up,down}.sql`：`vod.videos` 放宽 `sha256` 至 `VARCHAR(96)` 并新增 `size_bytes BIGINT NOT NULL DEFAULT 0`；
  - 前端 `fileFingerprint.ts` 为 `> 16 MiB` 采样指纹加 `s1:` 前缀；`VodUploadStudioPage.tsx` 兜底路径（`filename:size:lastModified`）加 `fb:` 前缀；
  - 服务端 `CreateUploadSession` 遇到 `fb:` 前缀跳过秒传命中；`FindReadyBySHA256(ctx, sha256, sizeBytes)`（PG 与内存实现同步）校验 `size_bytes` 匹配（`sizeBytes > 0` 时，已存记录 `size_bytes` 必须等于 `sizeBytes`，兼容历史行 `size_bytes = 0` 时不做误命中），并在创建视频时持久化 `size_bytes`。
- [x] **AC-5（DT-010：MinIO 凭据 Fail-Fast）**：
  - `media-vod` 与 `transcode-worker` 仅在 `MINIO_INSECURE_DEV_DEFAULTS=true`（或 `1`）时回退 `minioadmin`；未开启开关且缺少 `MINIO_ACCESS_KEY`/`MINIO_SECRET_KEY` 且显式启用真实 MinIO/存储操作时启动/配置校验失败并提示缺失变量名；
  - `local-infra/docker-compose.yml` 与本地开发配置兼容；`pkg/deploy/manifest_test.go` 断言 Helm chart 不为业务 Pod 注入 `MINIO_INSECURE_DEV_DEFAULTS`。
- [x] **AC-6（DT-021：media-vod 半配置 Fail-Fast）**：
  - `app/media-vod/cmd/media-vod/factory.go` 在 `DATABASE_URL != ""` 且 `TEMPORAL_ADDR == ""` 时返回明确错误并提示两个环境变量名；全内存本地模式（两者均空）与正常生产模式（两者均有）行为不变。

### 1.3 架构边界与红线约束
- 新增 proto 字段必须严格向后兼容（仅追加编号），`buf lint` 零告警；
- PG 迁移必须 `.up.sql` / `.down.sql` 成对且严格限定 `vod` schema，通过 `pkg/db` 测试；
- 保持 `MemoryVodRepo` 与 `PostgresVodRepo` 语义一致，不破坏既有集成测试（`test/integration`）。

---

## 2. 方案设计（Technical Design）

### 2.1 模块与接口变更
1. **Protobuf 契约**：`api/vod/v1/vod.proto` `CompleteUploadRequest` 追加 `string owner_uid = 5;`。
2. **PostgreSQL 迁移**：`migrations/postgres/000008_vod_video_size_and_fingerprint.up.sql`：
   ```sql
   ALTER TABLE vod.videos
       ALTER COLUMN sha256 TYPE VARCHAR(96),
       ADD COLUMN IF NOT EXISTS size_bytes BIGINT NOT NULL DEFAULT 0;
   ```
3. **归属校验收敛**：`app/media-vod/internal/biz/multipart.go` 提供 `validateOwnerUID(expectedOwner, callerOwner string) error`：
   - `strings.TrimSpace(callerOwner) == ""` → `InvalidArgument("owner_uid is required")`
   - `expectedOwner != callerOwner` → `Forbidden("resource does not belong to owner")`
4. **秒传签名与指纹前缀**：
   - 常量 `SampledFingerprintPrefix = "s1:"`、`FallbackFingerprintPrefix = "fb:"`；
   - `OptionalVideoSHAStore` 或 `VodRepo` 扩展 `FindReadyBySHA256AndSize` / 更新 `FindReadyBySHA256(ctx, sha256 string, sizeBytes int64)` + `SetVideoFingerprint(ctx, videoID, sha256 string, sizeBytes int64)`；
   - 前端 `computeFileFingerprint` 对大文件返回 `` `s1:${digest}` ``，`VodUploadStudioPage.tsx` fallback 返回 `` `fb:${digest}` ``。
5. **MinIO 凭据与装配守卫**：
   - 新增可测校验函数 `ValidateMinioCredentials(accessKey, secretKey string, allowInsecureDefaults bool) error` / `ResolveMinioCredentialsFromEnv()`；
   - 当未配置 `MINIO_ENDPOINT` 且处于纯内存测试模式时不误伤单测；当显式配置 `MINIO_ENDPOINT` 或服务启动装配真实 MinIO 客户端且未设 `MINIO_INSECURE_DEV_DEFAULTS=true` 时，缺 `MINIO_ACCESS_KEY` 或 `MINIO_SECRET_KEY` 直接 fail-fast 返回错误。

### 2.2 测试与回归策略
- `go test ./api/... ./pkg/db/... ./pkg/deploy/... ./app/media-vod/... ./app/bff-web/... ./app/transcode-worker/... ./test/integration/...`
- `web/apps/portal`：`npm test` + `npm run typecheck`

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- `api/vod/v1/vod.proto`、`api/vod/v1/vod.pb.go`：`CompleteUploadRequest` 新增向后兼容字段 `owner_uid = 5`。
- `migrations/postgres/000008_vod_video_size_and_fingerprint.{up,down}.sql`：`vod.videos` 扩 `sha256` 至 `VARCHAR(96)` 并增 `size_bytes BIGINT NOT NULL DEFAULT 0`。
- `app/bff-web/internal/biz/bff.go`：`CompleteVodUpload` 注入 `callerUID(ctx)`；`GetVodPlayback` 拦截非 `READY` 视频。
- `app/media-vod/internal/biz/{vod.go,multipart.go}` & `internal/data/{vod_repo.go,pg_vod_repo.go,minio_pipeline.go}` & `cmd/media-vod/factory.go` & `export.go`：统一 `validateOwnerUID` fail-closed 归属检查、单片路径会话 `raw_object_key` 优先与前缀校验、`MarkUploadCompleted` `UPLOADING` 守卫、`FindReadyBySHA256` 校验 `size_bytes` 与 `fb:` 跳过、MinIO 凭据与半配置 Fail-Fast。
- `app/live-ctrl/internal/data/live_repo.go`：主控审查补齐 DVR 转点播调用 `CompleteUpload` 时传入 `OwnerUid: anchorUID`。
- `app/transcode-worker/internal/data/minio_s3.go` & `cmd/transcode-worker/main.go`：MinIO 凭据校验与显式开发开关。
- `pkg/deploy/manifest_test.go`、`local-infra/docker-compose.yml`、`test/integration/vod_auth_test.go`：Helm 禁止开发开关断言与跨用户完成上传回归测试。
- `web/apps/portal/src/{utils/fileFingerprint.ts,pages/VodUploadStudioPage.tsx,test/fileFingerprint.test.ts}`：采样指纹加 `s1:`、异常兜底加 `fb:` 前缀。

---

## 4. 测试与验收（Test & Acceptance）

- `buf lint`：通过。
- `go test ./api/... ./pkg/... ./app/media-vod/... ./app/bff-web/... ./app/live-ctrl/... ./app/transcode-worker/... ./test/integration/...`：全部通过。
- `web/apps/portal`：`npm test`（117/117 通过）、`npm run typecheck`（`tsc --noEmit` 通过）。
- **结论**：AC-1～AC-6 全部满足，`BUG-002`、`DT-004`、`BUG-006`、`DT-010`、`DT-021` 验收闭环。
