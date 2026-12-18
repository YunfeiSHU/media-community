# 10. 点播大文件分片并发直传、断点续传与架构优化评审

> **适用范围**：基于当前 `media-project` 已落地的点播底座（`media-vod` + `bff-web` + `MinIO S3` + `Temporal` + `VodFastPublishWorkflow` / `VodHeatUpgradeWorkflow` / `VodDistributedTranscodeWorkflow`），针对大体积 4K 原片上传脆弱性进行工业界对标调研、方案评审与分阶段改造落地。  
> **范围边界**：全部基于现有 MinIO / S3 兼容协议本地闭环实现，**不引入 `tusd` 等额外有状态中转服务**，兼容本地 MinIO 与生产级阿里云 OSS / AWS S3 / 火山引擎 TOS。

---

## 一、现状盘点与工业界对标（MediaPlatform vs TikTok / Bilibili / YouTube）

结合现有源码审计与主流视频平台实践对比：

| 对比维度 | 当前架构（As-Is） | TikTok / Bilibili / YouTube 实践 | 差距与优先级评估 |
| :--- | :--- | :--- | :--- |
| **上传方式** | 浏览器通过 `putFileToPresignedUrl` 发起**单次 HTTP PUT** 整文件直传 MinIO `raw-upload` | **分片并发直传 + 跨刷新断点续传**（S3 Multipart / Resumable Upload），支持单片重试、暂停/恢复与中止清理 | **P0 核心隐患**：多 GB 4K 原片在弱网/代理超时下整文件 PUT 失败即前功尽弃，必须升级 |
| **传转并行度** | 严格串行（完传后触发 Temporal 工作流） | YouTube/头部活动支持渐进式边传边转；B站普通稿件仍以完传触发为主 | **工程权衡（暂不做边传边转）**：S3 Multipart 合并前对象不可读，且常规 MP4 的 `moov` box 常位于文件尾部，盲目自研边传边转中转网关会大幅推高复杂度与故障面 |
| **分片与调度策略** | 双轨制：小片单机 MOT，大片（`>=15m` 或 `>=500MiB`）GOP HTTP Range 分布式并行 | 成熟分片转码集群（按 GOP/场景切分并行编码） | ✅ 已于阶段 5 (`REQ-OPT-4`) 落地 |
| **画质与编码策略** | 两阶段热度分级：`VodFastPublishWorkflow`（快发 480p/720p）+ `VodHeatUpgradeWorkflow`（热播补齐 1080p/HEVC 原子合并 `master.m3u8`） | 先低后高渐进发布 + 冷视频省算力 + 爆款升级高压缩编码 | ✅ 已于阶段 5 (`REQ-OPT-3`) 落地；升级分片上传后完传合并即无缝衔接两阶段转码与分布式转码 |

---

## 二、方案选型与架构评审

### 2.1 分片上传路线对比

| 备选方案 | 优点 | 缺陷 | 评审结论 |
| :--- | :--- | :--- | :--- |
| **方案 A：自建 / 引入 `tusd` 断点续传中转服务** | 协议标准化，前端有现成客户端 | 1. 需额外运维有状态中转节点与本地暂存盘；<br>2. 视频流量需经 `tusd` 二次转发至 MinIO，带宽翻倍；<br>3. 增加本地开发与生产部署复杂度 | ❌ 否决 |
| **方案 B：服务端代理分片流式写入 MinIO** | 浏览器无跨域问题 | 所有 GB 级视频流经 `bff-web` / `media-vod` 业务网关，极易打满业务 Pod 内存与网卡，违背“数据面与控制面分离”原则 | ❌ 否决 |
| **方案 C：S3 / MinIO 原生 Multipart Upload + 双轨阈值 + 服务端 `ListParts` 断点恢复（推荐）** | 1. **零新增中间件**，复用现有 MinIO，平滑迁移生产 OSS/S3/TOS；<br>2. **数据面 100% 浏览器直传 MinIO**，控制面只签发短时效 `UploadPart` Presigned URL；<br>3. 复用 `raw-upload` 已配置的 `abort-incomplete-multipart-uploads-after-1d` 生命周期规则防孤儿碎片；<br>4. 小文件自动走单 PUT 零额外 RTT，大文件自动切并发分片+断点续传 | 需在后端封装 S3 SigV4 Multipart XML REST 客户端，并做好浏览器 `ETag` CORS 兼容与服务端 `ListParts` 兜底 | ✅ **通过（采纳）** |

### 2.2 总体分片上传与断点续传闭环

```mermaid
sequenceDiagram
    autonumber
    participant Web as Web 上传工作台 (Portal)
    participant BFF as bff-web (HTTP 聚合)
    participant VOD as media-vod (控制面 + PG)
    participant S3 as MinIO / S3 (raw-upload)
    participant WF as Temporal (FastPublish / Distributed)

    Web->>Web: 计算大文件采样指纹 (首尾 4MB SHA-256)
    Web->>BFF: POST /api/v1/vod/uploads (title, filename, size, sha256)
    BFF->>VOD: CreateUploadSession
    alt 命中秒传 (已存在 READY 同 SHA256)
        VOD-->>Web: instant_hit=true (跳过上传)
    else 小文件 (< 16 MiB)
        VOD-->>Web: upload_mode="single", upload_url (单 PUT 直传)
    else 大文件 (>= 16 MiB)
        alt 存在同 owner+sha256+size 未过期分片会话
            VOD->>S3: ListParts(rawKey, uploadId)
            VOD-->>Web: upload_mode="multipart", resumed=true, upload_id, uploaded_parts
        else 新建分片会话
            VOD->>S3: CreateMultipartUpload(rawKey)
            VOD-->>Web: upload_mode="multipart", upload_id, part_size_bytes, total_parts
        end
        loop 并发窗口 (默认 4 并发 + 单片指数退避重试)
            Web->>BFF: POST /api/v1/vod/uploads/{videoId}/parts/sign (partNumbers)
            BFF->>VOD: SignUploadParts (批量签发 Presigned UploadPart URL)
            Web->>S3: PUT <presignedUrl>?partNumber=N&uploadId=ID (分片直传)
            S3-->>Web: 200 OK + ETag
        end
        Web->>BFF: POST /api/v1/vod/videos/{videoId}/complete (uploadId, parts[{partNumber, etag}])
        BFF->>VOD: CompleteUpload
        VOD->>S3: (若客户端缺少 ETag 则 ListParts 补全) -> CompleteMultipartUpload
        VOD->>WF: StartVodTranscodeDAG (无缝衔接 FastPublish / HeatUpgrade / Distributed GOP)
        VOD-->>Web: workflow_id, status=TRANSCODING
    end
```

### 2.3 关键工程细节与避坑设计

1. **智能分片大小规划（`PlanMultipartUpload`）**：
   - 触发阈值：`VOD_MULTIPART_THRESHOLD_BYTES` 默认 **`16 MiB`**（小于 16 MiB 仍走单 PUT 极速直传，保持向后兼容）。
   - 默认分片大小：`VOD_MULTIPART_PART_SIZE_BYTES` 默认 **`8 MiB`**（严格满足 S3 规范最小 `5 MiB` 约束，避免 10,000 分片上限）；
   - 超大文件自适应：若 `ceil(sizeBytes / partSize) > 10000`（如 > 80 GiB 文件），自动按 `1 MiB` 向上对齐放大 `partSize`，确保 `1 <= totalParts <= 10000`。
2. **S3 SigV4 带查询参数签名与原生 XML REST 客户端**：
   - `UploadPart` 预签名 URL 必须将 `partNumber`、`uploadId` 与 `X-Amz-*` 参数按字典序合并进 Canonical Query String，且严禁在浏览器额外附加未签名的自定义 Header。
   - 服务端实现轻量、零重型外部 SDK 依赖的 S3 Multipart REST 客户端：`CreateMultipartUpload`、`PresignUploadPart`、`ListParts`（支持分页 `part-number-marker`）、`CompleteMultipartUpload`、`AbortMultipartUpload`。
3. **浏览器 CORS `ETag` 不可读兜底机制**：
   - 浏览器跨域直传 MinIO 时，若代理或 CORS 未暴露 `ETag` 响应头，前端 `xhr.getResponseHeader('ETag')` 可能返回 `null`。
   - **双保险方案**：
     1. 本地 `docker-compose.yml` / MinIO 保持 CORS 允许，同时前端支持优先读取 `ETag`；
     2. 服务端在 `CompleteUpload` 时，若前端传来的 `parts` 为空或存在缺失 `etag` 的分片，自动调用 MinIO `ListParts(rawKey, uploadId)` 拉取权威分片清单并校验完整覆盖 `1..totalParts` 后再执行 `CompleteMultipartUpload`——彻底消除 CORS 导致的合并失败隐患！
4. **跨刷新真·断点续传与孤儿清理**：
   - PostgreSQL `vod.upload_sessions` 通过迁移 `000007_vod_multipart_upload` 扩展 `upload_mode`、`multipart_upload_id`、`part_size_bytes`、`total_parts`、`sha256` 字段及断点恢复部分索引；
   - 用户刷新页面或断网重选同一大文件时，`CreateUploadSession` 命中未完成且未过期的会话并调用 `ListParts` 返回已上传分片，前端直接跳过已传分片继续上传剩余分片；
   - 前端提供「取消上传」按钮触发 `AbortMultipartUpload` 立即释放 MinIO 临时碎片，同时 MinIO `raw-upload` 既有 `1 天自动中止未完成分片` Lifecycle 规则作为最终兜底；
   - `UploadSessionReaper` 定期清理过期会话时，对过期分片会话可尝试 best-effort `AbortMultipartUpload`。
5. **与 `VodFastPublishWorkflow` / `VodHeatUpgradeWorkflow` / `VodDistributedTranscodeWorkflow` 无缝衔接**：
   - `CompleteMultipartUpload` 成功后，MinIO 中生成与原单 PUT 完全一致的 `raw/<owner>/<videoId>.<ext>` 对象，直接触发既有 `StartVodTranscodeDAG`，零改动兼容阶段 5 全部转码增强能力。

---

## 三、需求拆解路线（阶段 7）

本优化方案拆解为 3 个独立可测、可单独提交的工程切片，统一归档于 `docs/delivery/phase-7/`：

| 需求编号 | 切片名称 | 涉及模块 | 核心交付 |
| :--- | :--- | :--- | :--- |
| **REQ-7.1** | 点播 S3/MinIO Multipart 分片上传引擎与断点持久化 | `migrations/postgres/000007_*`、`api/vod/v1`、`app/media-vod` | 数据库迁移、Proto 分片 RPC 扩展、S3 SigV4 Multipart XML 客户端、`PlanMultipartUpload`、跨刷新断点恢复、`ListParts` ETag 兜底合并、`AbortUpload` 与完整单测 |
| **REQ-7.2** | BFF 点播分片上传 REST 聚合接口与鉴权透传 | `api/bff/web/v1`、`app/bff-web` | `CreateVodUpload` / `CompleteVodUpload` 分片字段扩展、新增 `SignVodUploadParts` / `ListVodUploadParts` / `AbortVodUpload` HTTP+gRPC 路由与全量单测 |
| **REQ-7.3** | Web 端大文件并发分片直传、重试与断点续传工作台 | `web/apps/portal` | 并发分片调度器（4 并发 + 单片指数退避重试 + 字节级进度/速率/分片计数）、`ETag` 捕获、跨刷新断点续传与取消中止 UI 及全量前端单测 |

---

## 四、评审结论

- **评审结论**：✅ **通过**。该方案精准补齐了当前点播架构相对大厂的最后一块核心短板（大文件分片并发直传与断点续传），与已落地的 `FastPublish` + `HeatUpgrade` + `Distributed GOP` 转码体系形成完整闭环，且零新增中间件、全本地可验。
- **下一步**：按 `REQ-7.1 → REQ-7.2 → REQ-7.3` 固化需求与详细设计文档，由主控委派 `DS Harness` 逐切片实现并严格评审验收。
