# BUG-006：秒传键为大文件采样指纹且服务端命中不比对 size，存在误命中导致内容被静默替换的风险

- **状态**：✅ 已修复（`8f33c09` / [REQ-8.1](../delivery/phase-8/REQ-8.1-vod-auth-fingerprint-failfast.md)）
- **严重级别**：P2（内容完整性：用户上传 B 却拿到 A 的 videoId；触发依赖首尾 4MB 恰好一致）
- **模块**：`media-vod`（`CreateUploadSession` / `FindReadyBySHA256`）、`web/apps/portal`（`fileFingerprint.ts`）
- **发现日期**：2026-12-20
- **关联需求**：REQ-1.3 点播核心闭环（SHA256 秒传）、REQ-7.3 Web 分片上传引擎（采样指纹）
- **关联设计条目**：[DT-005](../11-design-tradeoffs-and-tech-debt.md)（秒传跨 owner 复用，定性为权衡——本条是与其正交的**碰撞面**问题，非归属问题）

---

## 1. 现象

两个事实叠加，使「秒传命中」不再等价于「同一文件」：

1. **前端**：>16MB 的文件不做全文件 SHA256，而是取**首尾各 4MB 采样**计算指纹，并把结果放进 `CreateUploadSessionRequest.sha256` 字段（字段语义与实现不一致）；
2. **服务端**：秒传命中查询只按 `sha256 + status=READY` 匹配，**不比对 `size_bytes`**，也不区分该哈希是全量还是采样。

后果：首尾 4MB 相同、正片不同的两个文件（同片头片尾模板的剧集、同源素材的不同剪辑、刻意构造的文件）会误命中秒传——用户上传 B，服务端直接返回 A 的 `video_id` 并标记 `instant_hit=true`，B 的内容从未上传，用户拿到的是 A。

对照：断点续传查询 `FindResumableMultipartSession` 是带 `sizeBytes` 参数的（`vod.go:150-156`），秒传路径反而没有同等约束。

## 2. 预期行为

- 秒传命中必须满足「指纹一致 **且** 文件大小一致」；
- 采样指纹只能与同尺寸的采样指纹匹配，不得与全文件 SHA256 混配；
- 长期：秒传依据应为服务端对 raw 对象计算的全量哈希，客户端声明值仅作提示。

## 3. 复现路径

1. 构造文件 A：合法视频，正常上传并等待 READY（>16MB，走采样指纹）；
2. 构造文件 B：复制 A 的首 4MB 与末 4MB，中间替换为任意其他视频数据，**保持总大小与 A 不同**（最易触发）或相同（更难但同样命中）；
3. 以另一用户上传 B：`CreateUploadSession` 返回 `instant_hit=true` 与 A 的 `video_id`；
4. 播放该 `video_id`，内容为 A 而非 B——上传内容被静默替换。

## 4. 代码线索与根因

### 4.1 前端采样指纹进入 sha256 字段

```ts
// web/apps/portal/src/utils/fileFingerprint.ts:11-12
export const FULL_HASH_MAX_BYTES = 16 * 1024 * 1024;
export const FINGERPRINT_SAMPLE_BYTES = 4 * 1024 * 1024;
```

`VodUploadStudioPage.tsx:291-296`：`computeFileFingerprint` 的结果直接 `setSha256(digest)`，UI 提示「首尾 4MB 采样」，但请求字段仍叫 `sha256`。另有兜底路径：指纹计算异常时退化为 `sha256Hex(filename:size:lastModified)`（`:299`），碰撞面更大。

### 4.2 服务端命中不校验 size、不区分指纹类型

```sql
-- app/media-vod/internal/data/pg_vod_repo.go:84-87
SELECT ... FROM vod.videos WHERE sha256 = $1 AND status = $2 LIMIT 1
```

```go
// app/media-vod/internal/biz/vod.go:132-139
if req.GetSha256() != "" {
    if existing, err := uc.repo.FindReadyBySHA256(ctx, req.GetSha256()); err == nil && existing != nil {
        return &vodv1.CreateUploadSessionResponse{VideoId: existing.GetVideoId(), InstantHit: true}, nil
```

`req.GetSizeBytes()` 在同一请求中可用（分片规划就在用），但未参与命中判定。

### 4.3 上传完成后无服务端哈希回填

CompleteUpload / 转码 Activity 均不对 raw 对象计算全量 SHA256 回填 `vod.videos.sha256`，秒传键永远是客户端声明值。

## 5. 排查建议

- 统计生产 `vod.videos` 中 `sha256` 相同但 `size_bytes` 不同的记录（当前即潜在误命中对）；
- 用 §3 的构造样本在本地验证命中行为；
- 检查 `MemoryVodRepo.FindReadyBySHA256` 是否同样无 size 约束（修复需两实现同步）。

## 6. 修复方向

1. **一行级止血**：命中条件加 `AND size_bytes = $2`（`FindReadyBySHA256` 增加 size 参数，biz 传 `req.GetSizeBytes()`；PG 与内存实现同步）。
2. **指纹类型隔离**：采样指纹加显式前缀（如 `s1:`）或独立字段，只与同类型、同尺寸指纹匹配；兜底 `filename:size:mtime` 指纹不得参与秒传。
3. **长期**：转码 Activity 下载 raw 后顺带计算全量 SHA256 回填；秒传只信服务端哈希，客户端采样值仅用于断点续传会话查找。

## 7. 验收标准

- [ ] **AC-1**：首尾 4MB 相同、大小不同的两个文件不再互相命中秒传。
- [ ] **AC-2**：同尺寸采样指纹与全文件 SHA256 不混配命中。
- [ ] **AC-3**：指纹兜底路径（filename:size:mtime）不产生秒传命中。
- [ ] **AC-4**：新增单测覆盖 AC-1~AC-3；`go test ./app/media-vod/...` 与前端 `fileFingerprint` 测试全绿。

## 8. 处理记录

| 日期 | 事项 |
| :--- | :--- |
| 2026-12-20 | 点播链路复审发现并登记；与 DT-005（归属权衡）区分定性 |
| 2026-12-20 | 已随 [REQ-8.1](../delivery/phase-8/REQ-8.1-vod-auth-fingerprint-failfast.md)（`8f33c09`）修复：新增迁移 `000008` 扩 `sha256` 至 `VARCHAR(96)` 并增 `size_bytes` 列，前端大文件采样加 `s1:`、兜底加 `fb:`，服务端 `FindReadyBySHA256` 强制比对 `size_bytes` 并拦截 `fb:` 秒传 |