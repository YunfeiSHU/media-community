# REQ-OPT-1：MinIO 存储生命周期治理（Lifecycle TTL）与过期上传会话垃圾回收

- **所属阶段**：阶段 5（生产演进优化 · Phase A）
- **关联主文档**：[08 工业界生产架构调研与演进方案](../../08-production-evolution-and-benchmarking.md) / [03 服务边界规范](../../03-service-boundaries-and-specs.md)
- **状态**：已验收（`deepseek-harness` ACP `9424c399-8067-4d1b-ab92-d88e347ed6b6` 开发，Antigravity 主控审查终验）
- **Git Commit**：`1d0ac7f`（`feat(opt-phase-a): add MinIO lifecycle TTL, upload session GC, scratch disk guard and MOT split transcode via deepseek-harness`，与 REQ-OPT-2 合并于 Phase A 提交）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
当前项目虽然已在 `media-vod` 与 PostgreSQL `vod.videos` 实现了基于 `sha256` 的秒传去重，但 MinIO `raw-upload` 桶中已转码上架的源片、中断上传产生的残片以及 PostgreSQL `vod.upload_sessions` 中已过期且未完成的上传会话均缺少自动过期与垃圾回收（GC）机制，长期运行会导致本地镜像盘与对象存储空间无序膨胀。

本需求对标字节 ByteTier / S3 原生生命周期治理实践，通过 **S3/MinIO Bucket Lifecycle 原生规则 + 对象转码完成打标 + 数据库过期会话定时 Reaper** 实现存储零手工自净。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（S3 Lifecycle 规则配置与初始化）**：
  - `S3MinioClient` 实现零第三方依赖的 AWS SigV4 `PutBucketLifecycle`（`PUT /<bucket>?lifecycle`），自动配置三条规则：`raw/` 前缀默认 `7 天`（`RAW_RETENTION_DAYS`）自动过期、`raw/` + 标签 `transcoded=true` 加速 `1 天`（`RAW_TRANSCODED_RETENTION_DAYS`）自动过期、未完成分片上传 `AbortIncompleteMultipartUpload` `1 天`清理；
  - `local-infra/docker-compose.yml` 新增幂等 `minio-init` 服务及 `local-infra/scripts/init-minio-lifecycle.sh`，初始化 `raw-upload`、`vod-media`、`tmp-chunks` 桶与 ILM 规则。
- [x] **AC-2（转码完成对象打标）**：
  - `S3MinioClient` 实现 `PutObjectTagging`（`PUT /<bucket>/<key>?tagging`，带 `Content-MD5` 与 `x-amz-content-sha256` 签名）；
  - `VodTranscodeActivity` 在转码与 gRPC 回调成功后，对 `rawKey` 执行 best-effort `transcoded=true` 打标，打标异常仅记录日志，不导致已就绪视频失败。
- [x] **AC-3（过期上传会话安全 GC）**：
  - `media-vod` 定义 `UploadSessionGCStore` 接口与 `VodUsecase.CleanupExpiredUploadSessions`，在 `PostgresVodRepo` 与 `MemoryVodRepo` 中仅删除 `completed = FALSE AND expires_at < before` 且关联视频仍处于 `UPLOADING` 状态的过期会话，绝不误删正在转码或已就绪的视频会话；
  - 新增 `UploadSessionReaper` Kratos `transport.Server`（间隔由 `VOD_UPLOAD_GC_INTERVAL` 控制，默认 `10m`），支持并发 `Stop` 与优雅退出。

### 1.3 架构边界与红线约束
- **MUST DO**：清理与初始化操作必须完全幂等；严禁引入额外第三方 Go SDK 依赖；保持 `media-vod` `initVodServer` / `wire_gen.go` 与历史单测 100% 向后兼容。
- **MUST NOT**：不得误删 `TRANSCODING` / `READY` 状态视频对应的会话；不得因离线本地未启动 MinIO 导致 `transcode-worker` 启动失败。

---

## 2. 方案设计（Technical Design）

### 2.1 模块与拓扑设计
```text
local-infra/
├── docker-compose.yml                # 新增 minio-init 一次性生命周期初始化容器
└── scripts/init-minio-lifecycle.sh   # 幂等创建桶与 mc ilm 过期规则

app/transcode-worker/
├── cmd/transcode-worker/main.go      # 启动时 best-effort EnsureRawBucketLifecycle
└── internal/data/
    ├── minio_s3.go                   # SigV4 头部签名、BuildRawLifecycleXML、PutBucketLifecycle、PutObjectTagging
    └── vod_transcode_activity.go     # 转码回调成功后 best-effort tagRawTranscoded

app/media-vod/
├── cmd/media-vod/{factory.go,main.go}# 挂载 UploadSessionReaper 到 Kratos 生命周期
└── internal/
    ├── biz/vod.go                    # UploadSessionGCStore 可选接口 + VodUsecase.CleanupExpiredUploadSessions
    ├── data/{pg_vod_repo.go,vod_repo.go} # PG 与 Memory 幂等安全清理实现
    └── server/{grpc.go,reaper.go}    # Kratos transport.Server 定时 GC 协程
```

### 2.2 关键接口与数据结构
- `VODPipelineConfig` 新增字段：`RawRetentionDays`（`RAW_RETENTION_DAYS`，默认 `7`）、`RawTranscodedRetentionDays`（`RAW_TRANSCODED_RETENTION_DAYS`，默认 `1`）。
- `S3MinioClient` 新增公开方法：
  - `BuildRawLifecycleXML(retentionDays, transcodedDays int) ([]byte, error)`
  - `PutBucketLifecycle(ctx context.Context, bucket string, retentionDays, transcodedDays int) error`
  - `EnsureRawBucketLifecycle(ctx context.Context) error`
  - `PutObjectTagging(ctx context.Context, bucket, key string, tags map[string]string) error`
- `biz.UploadSessionGCStore`：
  - `CleanupExpiredUploadSessions(ctx context.Context, before time.Time) (int64, error)`

### 2.3 容错、降级与测试策略
- **容错降级**：`EnsureRawBucketLifecycle` 与 `tagRawTranscoded` 均为 best-effort，S3 短暂不可达仅输出告警日志，不中断主流程；`UploadSessionReaper` 单轮 DB 错误后继续按周期调度。
- **测试覆盖**：`httptest.NewServer` 校验 SigV4 `Authorization`、`Content-MD5`、`X-Amz-Content-Sha256` 及 XML 内容；MemoryRepo & Usecase 覆盖已完成/未过期/转码中/已就绪保留与幂等清理；Reaper 覆盖周期执行、错误继续与并发优雅停机。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- `app/transcode-worker/internal/data/minio_s3.go`：实现 S3 SigV4 header 签名、Lifecycle XML 构造、`PutBucketLifecycle`、`PutObjectTagging` 与配置解析。
- `app/transcode-worker/internal/data/vod_transcode_activity.go`：在 `reportSuccess` 后调用 best-effort `tagRawTranscoded`。
- `app/transcode-worker/cmd/transcode-worker/main.go`：启动期按环境变量 `MINIO_ENDPOINT` 触发 best-effort 生命周期初始化。
- `local-infra/docker-compose.yml`、`local-infra/scripts/init-minio-lifecycle.sh`：新增幂等 `minio-init` 容器与 ILM 初始化脚本。
- `app/media-vod/internal/biz/vod.go`、`app/media-vod/internal/biz/vod_gc_test.go`：定义并测试 `UploadSessionGCStore` 与 `VodUsecase.CleanupExpiredUploadSessions`。
- `app/media-vod/internal/data/pg_vod_repo.go`、`app/media-vod/internal/data/vod_repo.go`、`app/media-vod/internal/data/vod_repo_cleanup_test.go`：实现 PG/Memory 安全会话清理与测试。
- `app/media-vod/internal/server/reaper.go`、`app/media-vod/internal/server/reaper_test.go`、`app/media-vod/internal/server/grpc.go`、`app/media-vod/cmd/media-vod/{factory.go,main.go}`：实现并挂载 `UploadSessionReaper`。

### 3.2 关键实现细节与偏离说明
- S3 `PutBucketLifecycle` / `PutObjectTagging` 要求标准 `Content-MD5`（Base64）及 canonical query `lifecycle=` / `tagging=`，已在 `minio_s3.go` 中通过纯标准库实现完整 AWS SigV4 签名，无需引入 `aws-sdk-go`。
- 主控验收阶段顺手修复了 `reaper_test.go` 与 `phase_a_test.go` 中 4 处 `golangci-lint` `errcheck` 告警，确保 0 新增 lint 问题。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `go test -race ./app/transcode-worker/... ./app/media-vod/...`：全部通过（覆盖 `TestBuildRawLifecycleXML_RulesContent`、`TestPutBucketLifecycle_SigV4HeadersAndXML`、`TestPutObjectTagging_SigV4HeadersAndXML`、`TestTagRawTranscoded_BestEffort`、`TestUploadSessionReaper_*` 及 `vod_gc_test.go`、`vod_repo_cleanup_test.go`）。

### 4.2 回归测试结果
- 全仓库 `go vet ./...`：通过（0 告警）。
- 全仓库 `go test -race ./...`：全部包通过。
- `golangci-lint run ./app/media-vod/...`：0 issues。

### 4.3 验收结论
AC-1 ~ AC-3 全部满足，验收通过。
