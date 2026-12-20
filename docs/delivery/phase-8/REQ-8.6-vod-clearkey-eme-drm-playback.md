# REQ-8.6：本地 W3C EME ClearKey 真加密真解密闭环（Shaka Packager + `drm-license` + `PlayerStage`）

- **所属阶段**：阶段 8（点播全链路安全加固、状态机修复与生产能力收口）
- **关联主文档**：[19 点播加固与优化规划](../../19-vod-pipeline-hardening-and-optimization-plan.md) / [04 版权保护与 CDN](../../04-drm-security-and-cdn.md) / [16 阶段 7 评审（DT-016）](../../16-stage-7-drm-gslb-review.md)
- **来源**：2026-12-21 实机联调 `REQ-8.3` 真 CBCS 加密视频时，因本地无商用 Widevine/FairPlay 证书且 `hls.js` 未接 EME，导致真加密视频在 Chrome 黑屏不可播放
- **状态**：已验收（`deepseek-harness` ACP `6bb8ba08-7a92-430f-a0be-df787797ddce` 编码实现，主控双端回归终验）
- **Git Commit**：`feat(req-8.6)`（见提交记录）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
`REQ-8.3` 消除“假 DRM”后，开启 DRM 的视频已由 Shaka Packager 真正做 `CMAF + CBCS (SAMPLE-AES)` 加密。但本地开发无商用 Widevine/FairPlay 商业证书，且前端 `PlayerStage.tsx` 未启用 `hls.js` EME，导致加密视频无法在本地 Chrome 解密播放。本需求在不破坏生产 Widevine/FairPlay 架构的前提下，补齐 **W3C 标准 EME ClearKey（`org.w3.clearkey`）本地真加密真解密闭环**：

- 转码产物仍为真实 AES-128 CBCS 密文（无密钥不可播）；
- 播放器凭 BFF 下发的一次性 `PlayToken` 请求 `drm-license` `/drm/v1/clearkey` 换取标准 JWK ClearKey 响应；
- 校验 `PlayToken` 一次性消费 + 绑定 `video_id`（防止用免费视频 Token 解密他人/VIP 视频，同步加固 `DT-016`）；
- 通过环境开关控制 ClearKey（开发默认开启，生产可显式关闭只放行商业 Widevine/FairPlay）。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（`transcode-worker`：Shaka Common PSSH + HLS ClearKey `#EXT-X-KEY` 注入）**：
  - `VODPipelineConfig` 新增 `EnableClearKey`（环境变量 `VOD_DRM_ENABLE_CLEARKEY`，默认 `true`，生产可设 `false`）；
  - `BuildPackagerArgs` / `BuildProductionPackagerArgs` 当启用 DRM 且开启 ClearKey 时，使用 `--protection_systems Widevine,FairPlay,Common`（在 `init.mp4` 与 `manifest.mpd` 中写入标准 W3C Common System v1 PSSH `1077efec-c0b2-4d02-ace3-3c1e52e2fb4b`）；关闭 ClearKey 时保持 `Widevine,FairPlay`；
  - 新增后置清单处理函数 `InjectClearKeyHLSKeyTags(cmafDir, keyIDHex)`：在 Shaka 生成的加密子清单（含 `#EXT-X-KEY:METHOD=SAMPLE-AES` 的 `v*.m3u8` / `a*.m3u8`）中幂等注入标准 ClearKey 标签：
    ```m3u8
    #EXT-X-KEY:METHOD=SAMPLE-AES,URI="clearkey://<key_id_hex>",KEYID=0x<key_id_hex>,KEYFORMAT="org.w3.clearkey",KEYFORMATVERSIONS="1"
    ```
    使 `hls.js` 原生 EME 控制器可直接识别 `org.w3.clearkey` 并按统一 `URI` 复用单次 License 请求；
  - 补充单元测试验证 `Common` PSSH 参数开关与 `.m3u8` 注入幂等性。
- [x] **AC-2（`drm-license`：W3C ClearKey HTTP 端点 + PlayToken 绑定 `video_id`）**：
  - `MemoryPlayTokenStore` 扩展支持将一次性 `PlayToken` 绑定到签发时的 `video_id`（保持既有 `SaveOneTimeToken` / `ConsumeOneTimeToken` 接口向后兼容，新增可选 `BoundPlayTokenStore` 接口）；
  - `DrmUsecase` 新增 `AcquireClearKeyLicense(ctx, videoID, playToken string, requestedKIDs []string) ([]byte, error)`：
    - 校验开关 `DRM_CLEARKEY_ENABLED`（默认 `true`，设 `false`/`0` 时拒绝返回 `Forbidden`）；
    - 原子消费一次性 `play_token` 并校验与 `video_id` 匹配（无效、过期、重放或跨 `video_id` 一律拒绝 `403`）；
    - 调用 `kms.GetContentKey(ctx, videoID)` 获取与 `transcode-worker` 一致的 16 字节 `keyID` 与 `contentKey`，按 W3C ClearKey 规范以无填充 Base64URL（`base64.RawURLEncoding`）输出标准 JWK JSON：
      ```json
      {"keys":[{"kty":"oct","kid":"<b64url>","k":"<b64url>"}],"type":"temporary"}
      ```
  - `app/drm-license/internal/server/server.go` 注册原生 HTTP 路由 `POST /drm/v1/clearkey`（从查询参数 `?video_id=...&play_token=...` 或 Header 读取凭据，透传可选 challenge JSON，返回 `Content-Type: application/json`；鉴权失败返回 `403`）；
  - 补充单元测试覆盖：正常换取 JWK 且 Base64URL 解码与 `DeriveProductionDRMKeys` 严格一致、重放 Token 403、跨 `video_id` Token 403、开关关闭 403。
- [x] **AC-3（Web Portal + Vite 代理：`hls.js` EME ClearKey 真解密接入）**：
  - `web/apps/portal/vite.config.ts` 增加 `/drm` 反向代理至 `process.env.VITE_DRM_TARGET || 'http://127.0.0.1:8002'`；
  - `web/apps/portal/src/utils/hlsQualitySwitch.ts` 扩展 `buildHlsPlayerConfig(mode, drmOptions?)` 与 `buildClearKeyLicenseUrl(videoId, playToken)`：当 `mode === 'vod'` 且 `drmOptions?.enabled && drmOptions.playToken` 时自动启用：
    - `emeEnabled: true`
    - `drmSystems: { 'org.w3.clearkey': { licenseUrl } }`
  - `VodPlayerPage.tsx` 将 `session.drm?.playToken`、`display.drm`、`display.videoId` 传入 `PlayerStage.tsx`；
  - `PlayerStage.tsx` 在检测到加密流但无有效 `playToken` 或 License 请求失败时展示明确提示，不静默黑屏；
  - 补充前端单元测试验证 ClearKey `drmSystems` 配置生成、无 DRM/无 Token 时保持 `emeEnabled: false`。

---

## 2. 方案设计（Technical Design）

```mermaid
sequenceDiagram
    participant Chrome as Chrome (hls.js EME)
    participant Vite as Vite Proxy (:5173)
    participant BFF as bff-web (:18080)
    participant DRM as drm-license (:8002/:9004)
    participant MinIO as MinIO (:9000)

    Chrome->>BFF: GET /api/v1/vod/videos/{id}/playback
    BFF->>DRM: gRPC IssuePlayToken(video_id, uid, is_vip)
    DRM-->>BFF: play_token (60s 一次性 + 绑定 video_id)
    BFF-->>Chrome: hls_lines + drm.play_token
    Chrome->>MinIO: GET /minio-vod/vod-media/{id}/cmaf/master.m3u8 & v0.m3u8 (含 KEYFORMAT="org.w3.clearkey")
    Chrome->>MinIO: GET v0_init.mp4 (含 Common PSSH) & v0_1.m4s (CBCS 密文)
    Chrome->>Vite: POST /drm/v1/clearkey?video_id={id}&play_token={token}
    Vite->>DRM: POST /drm/v1/clearkey
    DRM->>DRM: 原子消费 play_token + 校验 video_id 绑定 + 派生 16B Key
    DRM-->>Chrome: 200 OK {"keys":[{"kty":"oct","kid":"...","k":"..."}],"type":"temporary"}
    Chrome->>Chrome: ClearKey CDM 解密 CBCS 分片并渲染播放
```

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- `app/transcode-worker/internal/data/{minio_s3.go,ffmpeg_packager.go,ffmpeg_packager_test.go,vod_transcode_activity.go,req8_3_test.go}`：新增 `EnableClearKey`（`VOD_DRM_ENABLE_CLEARKEY` 默认 `true`）、`BuildPackagerArgsWithClearKey`/`BuildProductionPackagerArgsWithClearKey`（`Widevine,FairPlay,Common`）、`InjectClearKeyHLSKeyTags` 幂等注入 `KEYFORMAT="org.w3.clearkey"`。
- `app/drm-license/internal/{biz/drm.go,biz/drm_test.go,data/kms_repo.go,service/drm.go,server/server.go,server/server_test.go}`：新增 `BoundPlayTokenStore` 将一次性 Token 绑定 `video_id`、`AcquireClearKeyLicense` 输出 W3C 无填充 Base64URL JWK JSON、原生 `POST /drm/v1/clearkey` 与 `OPTIONS` CORS 路由。
- `web/apps/portal/{vite.config.ts,src/utils/hlsQualitySwitch.ts,src/pages/VodPlayerPage.tsx,src/components/PlayerStage.tsx,src/test/playerQualitySwitch.test.ts}`：Vite 新增 `/drm` 代理到 `:8002`、`hls.js` 接入 `emeEnabled: true` + `org.w3.clearkey` 与错误提示。

---

## 4. 测试与验收（Test & Acceptance）

- `go test ./app/drm-license/... ./app/transcode-worker/... ./test/integration/...`：全部通过。
- `web/apps/portal`：`npm test`（130/130 通过）、`npm run typecheck`（`tsc --noEmit` 通过）。
- **结论**：AC-1～AC-3 全部满足，本地 W3C ClearKey EME 真加密真解密闭环打通。
