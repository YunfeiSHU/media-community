# REQ-10.3：生产认证、DRM 与启动配置 Fail-Fast 闸门

- **所属阶段**：阶段 10（基线止血、安全与资损清零）
- **关联主文档**：[24 全栈工程加固与多人连麦/PK 闭环分阶段优化规划](../../24-platform-hardening-and-linkmic-optimization-plan.md) / [DT-016](../../16-stage-7-drm-gslb-review.md)
- **状态**：✅ 已验收
- **Git Commit**：`fix(req-10.3): enforce fail-fast auth, DRM KMS/ClearKey gates and data-driven VIP flag`

---

## 1. 变更摘要

1. **`bff-web` 生产认证 Fail-Fast**（[`app/bff-web/cmd/bff-web/config.go`](../../../app/bff-web/cmd/bff-web/config.go)、[`main.go`](../../../app/bff-web/cmd/bff-web/main.go)）：
   - 非本地环境（`APP_ENV=production|prod|staging`）或显式 `BFF_REQUIRE_AUTH=true` 下强制要求非默认、长度 `>= 32` 的 `JWT_SECRET`，强制关闭 `optionalAuth`（忽略 `BFF_ALLOW_OPTIONAL_AUTH`），未带 Bearer Token 的写请求返回 `401 Unauthorized` 且不采信 `X-LinkMic-Guest-ID`。
2. **`drm-license` 生产闸门与数据化 VIP**（[`app/drm-license/cmd/drm-license/factory.go`](../../../app/drm-license/cmd/drm-license/factory.go)、[`drm.go`](../../../app/drm-license/internal/biz/drm.go)、[`api/vod/v1/vod.proto`](../../../api/vod/v1/vod.proto)、[`api/drm/v1/drm.proto`](../../../api/drm/v1/drm.proto)、[`000012_vod_vip_flag.{up,down}.sql`](../../../migrations/postgres/000012_vod_vip_flag.up.sql)）：
   - 新增 `DRM_KMS_MODE=local|real`：非本地环境禁止 `local` 模式且强制校验有效 `DRM_KMS_PROXY_URL`；
   - 非本地环境下 `DRM_CLEARKEY_ENABLED` 强制关闭（返回 `DRM_FORBIDDEN`）；
   - 新增 `vod.videos.vip_required`、`vod.v1.VideoAsset.vip_required` 与 `drm.v1.IssuePlayTokenRequest.vip_required`，由 `bff-web` 透传，彻底移除 `strings.Contains(videoID, "vip")` 子串判定。
3. **`live-ctrl` 与 `media-vod` 启动边界收口**：
   - [`app/live-ctrl/cmd/live-ctrl/factory.go`](../../../app/live-ctrl/cmd/live-ctrl/factory.go)：非本地环境启用连麦时强校验 `LIVEKIT_API_KEY` 与长度 `>= 32` 的 `LIVEKIT_API_SECRET`（`LIVE_LINKMIC_DISABLED=true` 时可显式跳过）；
   - [`app/media-vod/cmd/media-vod/factory.go`](../../../app/media-vod/cmd/media-vod/factory.go)：非本地环境强制要求 `DATABASE_URL` + `TEMPORAL_ADDR`，并明确禁止已废弃的进程内 `MINIO_REAL_PIPELINE`（`docker exec ffmpeg`）。

---

## 2. 验收验证结果

- `buf lint` / `buf breaking --against ".git#ref=HEAD"` / `buf generate`：0 错误。
- `go vet ./...` 与 `go test -race -count=1 ./app/bff-web/... ./app/drm-license/... ./app/live-ctrl/... ./app/media-vod/... ./pkg/db/... ./test/integration/...`：全绿通过。
- 新增单测：`config_test.go`（`bff-web` 认证与 HTTP 401 验证）、`factory_test.go`（`drm-license` KMS/ClearKey 闸门）、`TestClearKeyDisabledInNonLocalEnv`、`TestIssuePlayToken_VIPAuthAndWatermark`（非子串判定）、`live-ctrl` 与 `media-vod` 非本地 fail-fast 用例。
