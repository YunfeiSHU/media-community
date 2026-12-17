# REQ-3.1：`drm-license` Multi-DRM 代理与 CMAF+CBCS 统一加密

- **所属阶段**：阶段 3（严格版权保护 + 多云 CDN 智能调度 + 审核合规）
- **关联主文档**：[03 微服务边界规范](../../03-service-boundaries-and-specs.md) / [04 版权与 Web 兼容规范](../../04-drm-security-and-cdn.md) / [06 研发路线图](../../06-local-dev-and-roadmap.md)
- **状态**：已验收（`deepseek-harness` ACP `34f23610` 开发，Antigravity 审查验收）
- **Git Commit**：`feat(req-3.1): implement drm-license Multi-DRM proxy and CMAF+CBCS unified encryption`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
为保护高价值点播内容防盗录/防直链下载，且避免为 Widevine（Chrome/Edge/Android）和 FairPlay（Safari/iOS）分别转码存储两份切片（节省 50% 存储并使 CDN 缓存命中率翻倍），需实现 `drm-license` 微服务并完善 `transcode-worker` 的 **CMAF + CBCS 统一加密切片**（同时产出 `.mpd` + `.m3u8`）。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：新建 `app/drm-license/`（Kratos 四层架构 + `wire` 注入，暴露 gRPC + HTTP `/drm/v1/license` 路由），实现 `IssuePlayToken` 与 `AcquireLicense`。
- [ ] **AC-2**：**一次性 PlayToken 校验与防并发共享**：
  - `IssuePlayToken` 校验播放资格（如 VIP 内容需 `is_vip=true`），签发短时效（默认 60s）一次性 PlayToken 并返回动态明水印参数（脱敏 UID + 时间戳模板、opacity、font_size、drift_interval）；
  - `AcquireLicense` 原子消费（Burn-after-read）一次性 PlayToken，重放同一 Token 必须拒绝（返回 `ERROR_REASON_DRM_FORBIDDEN` 403），并通过 `KMSClient` 代理请求 Widevine/FairPlay License。
- [ ] **AC-3**：**KMS 密钥代理与安全审计红线**：抽象 `MultiDRMKMSClient`（支持 Widevine / FairPlay Challenge 转发及本地测试确定性密钥派生/模拟 KMS HTTP 客户端）；审计日志严格通过 `pkg/middleware.SanitizeAuditFields` 脱敏，**严禁**明文日志打印解密密钥、私钥或完整手机号。
- [ ] **AC-4**：在 `app/transcode-worker` 增强 `DRMKeyProvider` 支持向 KMS/密钥管理获取确定性 `KeyIDHex`/`ContentKeyHex`，并增加真实 `ffmpeg` + `packager` 执行 **CMAF + CBCS 统一加密切片**（生成单一加密 `.m4s` 同时带 `.mpd` + `.m3u8`）的端到端测试！
- [ ] **AC-5**：`app/drm-license` 与 `app/transcode-worker` 单测及全库 `golangci-lint`、`go test -race ./...` 全部通过。

### 1.3 架构边界与红线约束
- **MUST DO**：严禁为 Widevine 和 FairPlay 分别切片两份媒体文件；PlayToken 必须一次性失效（防并发多端共享）；UID/手机号必须脱敏。
- **MUST NOT**：严禁日志明文输出 `ContentKey`、`PlayToken`、`PrivateKey` 或未脱敏手机号。

---

## 2. 方案设计（Technical Design）

### 2.1 时序与模块划分
```text
app/drm-license/
├── cmd/drm-license/{main,wire,wire_gen}.go
├── internal/
│   ├── server/server.go       # gRPC + HTTP (/drm/v1/license) 双协议 Server
│   ├── service/drm.go
│   ├── biz/{drm,drm_test}.go  # IssuePlayToken / AcquireLicense / 脱敏水印参数生成
│   └── data/kms_repo.go       # PlayTokenStore (原子消费) + MultiDRMKMSClient
```

### 2.2 `transcode-worker` CBCS 加密集成
- `PipelineUsecase` 在 `task.EnableDRM == true` 且未显式提供密钥时，通过 `KeyProvider` 获取 16-byte `KeyIDHex` 与 `ContentKeyHex` 并传入 `PackageCMAF`（`--enable_raw_key_encryption --protection_scheme cbcs --protection_systems Widevine,FairPlay`）。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单（由 `deepseek-harness` 会话 `34f23610-102e-419c-9459-97aae457a23c` 交付）
- `app/drm-license/`：新增 Kratos 四层结构微服务（含 `wire_gen.go`、gRPC 与 HTTP `/drm/v1/license` 双协议 Server），实现 VIP 播放权限校验、60s 一次性 PlayToken 原子消费（Burn-after-read 防并发共享）、Widevine/FairPlay KMS 代理及脱敏水印参数下发。
- `app/transcode-worker/internal/{biz/pipeline,data/ffmpeg_packager}.go`：增加 `DRMKeyProvider` 自动密钥解析，完善 Shaka Packager CBCS 加密参数（`--clear_lead 0`、`--protection_scheme cbcs`、`Widevine,FairPlay`）。
- `app/drm-license/internal/{biz/drm_test,server/server_test}.go` & `app/transcode-worker/internal/biz/pipeline_test.go`：单测与真实 FFmpeg + Shaka Packager CBCS 加密 E2E 测试。

### 3.2 代码审查结论
- 审计日志严格经过 `SanitizeAuditFields` 与 `MaskValue` 脱敏（实测日志输出 `user_uid=u-****-1`、`play_token=pt****20`、`key_id=e3****7c`）；真实 Shaka Packager 验证单份加密 `.m4s` 同时产出 `.mpd` 与 `.m3u8`。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试与集成测试结果
- `app/drm-license/internal/biz`：5 个测试套件（含 VIP 鉴权、并发一次性 PlayToken 消费、审计脱敏、KMS 代理）全部 PASS。
- `app/drm-license/internal/server`：`TestDrmServers_HTTPAcquireLicenseAndReplay` PASS。
- `app/transcode-worker/internal/biz`：6 个测试套件（含 `TestExecMediaRunner_RealFFmpegAndShakaPackagerCBCS`）全部 PASS。

### 4.2 回归测试结果
- `golangci-lint run ./...`：`0 issues.`。
- `go test -race ./...`：全库 14 个 Go 测试包全部 PASS。

### 4.3 验收结论
AC-1 ~ AC-5 全部满足，予以验收通过。
