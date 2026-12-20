# BUG-002：`CompleteUpload` 全链路无归属校验，可被未授权修改他人视频状态与内容

- **状态**：✅ 已修复（`8f33c09` / [REQ-8.1](../delivery/phase-8/REQ-8.1-vod-auth-fingerprint-failfast.md)）
- **严重级别**：P1（未授权修改他人资源状态与内容；匿名可触发）
- **模块**：`bff-web`（`CompleteVodUpload`）、`media-vod`（`CompleteUpload` / `MarkUploadCompleted`）、`api/vod/v1/vod.proto`
- **发现日期**：2026-12-19
- **关联需求**：REQ-1.3 点播核心闭环、REQ-7.2 分片上传 BFF API、REQ-7.3 分片上传 Web UI
- **关联设计条目**：[DT-004](../11-design-tradeoffs-and-tech-debt.md)（同次审查，multipart 归属校验 fail-open）、[DT-005](../11-design-tradeoffs-and-tech-debt.md)（秒传跨 owner，定性为权衡）

---

## 1. 现象

`POST /api/v1/vod/videos/{video_id}/complete` 接受客户端提供的 `video_id` 与 `raw_object_key`，整条链路**没有任何一处校验「调用者是否拥有该视频」**：

1. 任意已登录用户（乃至匿名请求，BFF 的 JWT 校验为可选）可对**他人任意视频**（含已上架 READY 的视频）调用完成上传，使其状态被重置为 `TRANSCODING` 并触发一次重新转码；
2. 配合传入攻击者自己上传的对象 key，可使**他人的 `video_id` 转码出攻击者的内容**；
3. 配合传入他人的 raw key（格式可预测，见 §4.1），可用**自己的 `video_id` 转码他人原片**。

关联现象（同一次审查发现，建议一并修复）：`GET /api/v1/vod/videos/{video_id}/playback` 不检查 `video.Status`，对 `BLOCKED` / `TRANSCODING` 状态的视频也会签发 DRM play token 并走完聚合流程，目前仅靠前端 `onlyReady` 过滤与 manifest 路径为空「碰巧」拿不到流。

## 2. 预期行为

- 只有视频归属者（`owner_uid` 与 JWT 身份一致）才能对其执行完成上传；
- 完成上传只应对 `UPLOADING` 状态的视频生效，已 `READY` / `BLOCKED` / `FAILED` 的视频应被拒绝；
- 转码输入对象必须来自服务端记录的上传会话，而非客户端任意指定；
- 播放接口应对非 `READY` 视频返回明确错误（或不下发任何播放凭证）。

## 3. 复现路径

1. 以用户 A 登录，上传并完成一个视频，记录其 `video_id`（`vid_A`）并等待其变为 READY；
2. 以用户 B 登录（或不带 `Authorization` 头），发送：
   ```http
   POST /api/v1/vod/videos/vid_A/complete
   Content-Type: application/json

   {"raw_object_key": "raw/B/anybody.mp4"}
   ```
3. 观察返回 `{"status": "VIDEO_STATUS_TRANSCODING"}`；以用户 A 身份查询视频列表，`vid_A` 已从 READY 列表消失；
4. 等待转码完成，播放 `vid_A`，内容为 `raw/B/anybody.mp4` 的内容。

## 4. 代码线索与根因

### 4.1 契约层没有身份字段

```protobuf
// api/vod/v1/vod.proto:61-66
message CompleteUploadRequest {
    string video_id = 1;
    string raw_object_key = 2;
    string upload_id = 3;
    repeated UploadedPart parts = 4;
}
```

对比同文件 `SignUploadPartsRequest` / `ListUploadPartsRequest` / `AbortUploadRequest` 均含 `owner_uid`。

### 4.2 BFF 未注入身份，原样透传客户端值

```go
// app/bff-web/internal/biz/bff.go:116-127
func (uc *BffUsecase) CompleteVodUpload(ctx context.Context, req *bffwebv1.CompleteVodUploadRequest) (...) {
    resp, err := uc.clients.Vod.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
        VideoId:      req.GetVideoId(),
        RawObjectKey: req.GetRawObjectKey(),   // 客户端说了算
        UploadId:     req.GetUploadId(),
        Parts:        req.GetParts(),
    })
```

同文件相邻的 `SignVodUploadParts`（`:151-154`）、`ListVodUploadParts`（`:179-182`）、`AbortVodUpload` 均调用 `callerUID(ctx)` 并注入 `OwnerUid`；`CompleteVodUpload` 是五个上传接口中唯一未做身份绑定的。BFF 的 `JWTAuth` 为 `optional=true`（`internal/server/http.go`），匿名请求直接放行。

### 4.3 media-vod 取到资产却不校验归属；单片路径采信客户端 raw key

```go
// app/media-vod/internal/biz/vod.go:278、294-302
asset, err := uc.repo.GetVideo(ctx, videoID)     // 取到 asset，但 OwnerUid 从未被使用
...
if !isMultipart {
    rawKey := strings.TrimSpace(req.GetRawObjectKey())   // 采信客户端
    ...
    uc.repo.MarkUploadCompleted(ctx, videoID)
    wfID, err := uc.workflow.StartVodTranscodeDAG(ctx, videoID, rawKey, asset.GetDrmEnabled())
}
```

对比 multipart 分支用会话记录覆盖客户端值（`vod.go:325-327`：`if session.RawObjectKey != "" { rawKey = session.RawObjectKey }`），单片分支没有同等保护。

### 4.4 落库无状态守卫

```go
// app/media-vod/internal/data/pg_vod_repo.go:441-444
`UPDATE vod.videos SET status = $2, updated_at = NOW() WHERE video_id = $1`
```

无 `AND status = $UPLOADING`，已 READY 视频可被打回 TRANSCODING。内存实现 `MemoryVodRepo.MarkUploadCompleted` 同样无守卫。

### 4.5 raw key 可预测

```go
// app/media-vod/internal/biz/multipart.go:217-219
func defaultRawObjectKey(ownerUID, videoID, filename string) string {
    return fmt.Sprintf("raw/%s/%s%s", ownerUID, videoID, filepath.Ext(filename))
}
```

对已公开的 READY 视频，`owner_uid` 与 `video_id` 均随 `VideoAsset` 下发，仅扩展名需猜测（常见为 `.mp4`）。

### 4.6 播放侧无状态门禁（关联项）

`bff.go:323-424` `GetVodPlayback` 调用 `GetVideo` 后未检查 `video.GetStatus()`，直接进入 GSLB 签名与 DRM token 签发。

## 5. 排查建议

- 在本地以两个不同 JWT（或匿名）按 §3 复现，观察 PG `vod.videos.status` 变化与 Temporal UI 中是否出现新的 `wf-vod-<id>`；
- 检查 `vod.upload_sessions` 中该视频的 `raw_object_key` 与实际被转码的对象是否一致；
- 检查 `adapters.ts` / `VodUploadStudioPage.tsx` 是否依赖「完成接口对他人视频也能成功」的行为（预期不依赖）。

## 6. 修复方向

三处必须同时修，缺一不可：

1. **契约**：`vod.v1.CompleteUploadRequest` 新增 `string owner_uid = 5;`（新增字段，向后兼容）。
2. **BFF**：`CompleteVodUpload` 调用 `callerUID(ctx)` 并设置 `OwnerUid: uid`，与另外三个上传接口对齐。
3. **media-vod**：
   - `CompleteUpload` 校验 `strings.TrimSpace(req.GetOwnerUid()) != ""` 且 `asset.GetOwnerUid() == req.GetOwnerUid()`，否则返回 `FORBIDDEN`；
   - 单片路径改为优先使用 `SaveUploadSession` 记录的 `raw_object_key`（需为 `VodRepo` 增加按 `video_id` 读取会话的方法，或复用 `MultipartSessionStore.GetUploadSession`），客户端值仅在没有会话记录时兜底，且校验前缀 `raw/<owner_uid>/`；
   - `MarkUploadCompleted`（PG 与内存实现）增加 `AND status = $UPLOADING` 守卫，影响行数为 0 时返回 `InvalidArgument("video is not in UPLOADING state")`。
4. **关联项**：`GetVodPlayback` 在 `video.GetStatus() != READY` 时返回 `ErrorErrorReasonVideoNotFound` 或新增语义化错误（如 `VIDEO_NOT_READY`），并不签发 DRM token。

## 7. 验收标准

- [x] **AC-1**：用户 B 对用户 A 的视频调用完成接口，返回 `FORBIDDEN`；A 的视频状态不变。
- [x] **AC-2**：匿名请求调用完成接口，返回 `UNAUTHORIZED` 或 `INVALID_ARGUMENT`（取决于是否要求登录），不得进入转码。
- [x] **AC-3**：对已 READY 视频再次调用完成接口，返回 `INVALID_ARGUMENT`，状态保持 READY。
- [x] **AC-4**：传入的 `raw_object_key` 与会话记录不一致时被拒绝或被会话记录覆盖；转码输入始终为会话记录的对象。
- [x] **AC-5**：`GetVodPlayback` 对 `BLOCKED` 视频不返回任何可播放 URL 与 DRM token。
- [x] **AC-6**：新增单测覆盖 AC-1~AC-5；`go test ./app/media-vod/... ./app/bff-web/...` 全绿；`buf breaking` 通过（新增字段不破坏兼容）。
- [x] **AC-7**：`test/integration` 增加一条「跨用户完成上传被拒绝」的回归用例。

## 8. 处理记录

| 日期 | 事项 |
| :--- | :--- |
| 2026-12-19 | 阶段 3 审查发现并登记 |
| 2026-12-20 | 已随 [REQ-8.1](../delivery/phase-8/REQ-8.1-vod-auth-fingerprint-failfast.md)（`8f33c09`）完成全链路修复（含 `live-ctrl` DVR 调用点同步）与集成回归验证，状态置已修复 |
