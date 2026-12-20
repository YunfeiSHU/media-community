# REQ-9.1: 单片直传 `CompleteUpload` 前置 MinIO `StatObject` 完整性校验

- **阶段**: Phase 9 — 点播链路生产级对齐
- **状态**: Completed (`a8797b3`)
- **负责人**: Master (Antigravity) 规划与验收 / Worker (DeepSeek Harness `2fd614fa-508c-48f1-88fb-ecd643332f2d`) 实现
- **涉及服务**: `app/media-vod`

## 1. 背景与差距

当前 [vod.go](../../../app/media-vod/internal/biz/vod.go) 中 `VodUsecase.CompleteUpload` 的单片直传分支（`!isMultipart`）未校验 MinIO 中 `raw_object_key` 是否真实存在、非空以及与上传会话声明的 `size_bytes` 一致，便直接推进 `MarkUploadCompleted` 并触发 Temporal `StartVodTranscodeDAG`。若客户端跳过直传或上传被截断，故障只能推迟到 `transcode-worker` 下载阶段才因 404 按 `NonRetryable` 拦截。

## 2. 目标与接口设计

1. **领域层可选接口**（`app/media-vod/internal/biz/vod.go`）：
   - 新增 `RawObjectInfo{SizeBytes int64, ETag string}` 与 `ObjectStatClient` 接口：
     ```go
     type RawObjectInfo struct {
         SizeBytes int64
         ETag      string
     }
     type ObjectStatClient interface {
         StatObject(ctx context.Context, rawObjectKey string) (RawObjectInfo, error)
     }
     ```
   - 新增哨兵错误 `ErrRawObjectNotFound = errors.New("vod: raw object not found")`（供 `data` 层返回 404）。
   - `VodUsecase` 构造时自动检测 `signer.(ObjectStatClient)`，同时提供 `WithObjectStatClient(client ObjectStatClient) *VodUsecase` 方便单测注入；未配置时保持向后兼容。
2. **存储层实现**（`app/media-vod/internal/data/s3_multipart.go`）：
   - `MinioStorageSigner` 实现 `biz.ObjectStatClient`（编译期 `var _ biz.ObjectStatClient = (*MinioStorageSigner)(nil)`）。
   - 抽出带响应头的 SigV4 请求辅助方法 `sendSignedS3RequestWithHeaders`，发送 `HEAD /<bucket>/<rawObjectKey>`：
     - `404` → 返回 `fmt.Errorf("minio stat object %s: %w", rawObjectKey, biz.ErrRawObjectNotFound)`；
     - `200` → 解析 `Content-Length` 与 `ETag`（去首尾引号）返回 `biz.RawObjectInfo`；
     - 其他非 2xx → 返回 `s3StatusError("stat object", status, body)`。
3. **业务校验规则**（`VodUsecase.CompleteUpload` 单片分支，位于 `MarkUploadCompleted` 与 `StartVodTranscodeDAG` **之前**）：
   - 若存在 `ObjectStatClient`：
     1. 调用 `StatObject(ctx, rawKey)`；
     2. 命中 `errors.Is(err, ErrRawObjectNotFound)` → 返回 `commonv1.ErrorErrorReasonInvalidArgument("raw object not found in storage: %s", rawKey)`；其他错误直接透传返回；
     3. `info.SizeBytes <= 0` → 返回 `commonv1.ErrorErrorReasonInvalidArgument("raw object is empty: %s", rawKey)`；
     4. `session != nil && session.SizeBytes > 0 && info.SizeBytes != session.SizeBytes` → 返回 `commonv1.ErrorErrorReasonInvalidArgument("raw object size mismatch: expected %d bytes, got %d bytes", session.SizeBytes, info.SizeBytes)`；
   - 任何校验失败均不得调用 `MarkUploadCompleted`，不得触发 `StartVodTranscodeDAG`，视频保持 `UPLOADING` 状态。

## 3. 验收标准与测试清单

- `go test -race ./app/media-vod/...` 全绿：
  - 单片直传：MinIO 存在且字节数与 session 声明一致 → 校验通过、标记完成、启动 Temporal DAG；
  - 单片直传：MinIO 返回 404 → 返回 `InvalidArgument`，不调用 `MarkUploadCompleted`，不启动 DAG；
  - 单片直传：MinIO 字节数为 0 → 返回 `InvalidArgument`，不推进状态；
  - 单片直传：MinIO 字节数与 session 声明不一致 → 返回 `InvalidArgument`，不推进状态；
  - `MinioStorageSigner.StatObject`：`httptest.Server` 覆盖 `HEAD` SigV4 签名、200 解析 `Content-Length`/`ETag`、404 映射 `ErrRawObjectNotFound`、500 错误透传。
