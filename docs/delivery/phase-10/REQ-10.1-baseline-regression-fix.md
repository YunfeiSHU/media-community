# REQ-10.1：当前工作树回归修复、本地配置对齐与基线收口

- **所属阶段**：阶段 10（基线止血、安全与资损清零）
- **关联主文档**：[24 全栈工程加固与多人连麦/PK 闭环分阶段优化规划](../../24-platform-hardening-and-linkmic-optimization-plan.md) / [23 直播控台与 QoE 实施记录](../../23-studio-qoe-delivery.md)
- **状态**：✅ 已验收
- **Git Commit**：`fix(req-10.1): align live webhook integration test with publish client_id guard and baseline plan`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与问题
在 `602c8ec` 之后的未提交工作树中，`live-ctrl` 的 `OnSrsUnpublish` 新增了推流实例 `client_id` 条件守卫（缺失或旧 `client_id` 不直接置 `IDLE`，避免旧推流断流回调误关新连接）。由于前期仅跑了定向回归，导致 [`test/integration/live_webhook_auth_test.go`](../../../test/integration/live_webhook_auth_test.go) 在全量 `go test ./...` 下失败；同时 `local-infra/configs/srs.conf` 的 Webhook 配置注释与 `live-ctrl` 默认 fail-closed 鉴权语义不一致，且大量工作树改动尚未提交。

### 1.2 验收标准（AC）
- [x] **AC-1**：修复 `TestLiveWebhookAuth_EndToEndRegression`，覆盖未签拒绝、空/旧 `client_id` 防误关新流、匹配 `client_id` 签名断流正常转 `IDLE`。
- [x] **AC-2**：`local-infra/configs/srs.conf` 明确标注 `?hook_secret=<secret>` 与 `LIVE_WEBHOOK_INSECURE=true` 的本地联调鉴权约定。
- [x] **AC-3**：全仓 `go vet ./...`、`go test -race -count=1 ./...`、`web/` SDK、`web/apps/portal/`、`app/vod-edge/` 及 Playwright Studio 专项全部通过。
- [x] **AC-4**：将已有工作树按主题结构化提交，形成干净的 `main` 基线以推进 `REQ-10.2`～`REQ-13.4`。

---

## 2. 变更清单

- [`test/integration/live_webhook_auth_test.go`](../../../test/integration/live_webhook_auth_test.go)：为 `unpublishBody` 补齐匹配的 `ClientId: "srs-it-client-1"`，新增 `missing client_id` 与 `stale client_id` 签名回调不误关活跃直播间的反向断言。
- [`local-infra/configs/srs.conf`](../../../local-infra/configs/srs.conf)：更新 `http_hooks` 注释，明确 `?hook_secret=` 与 `LIVE_WEBHOOK_INSECURE=true` 本地边界。
- [`docs/24-platform-hardening-and-linkmic-optimization-plan.md`](../../24-platform-hardening-and-linkmic-optimization-plan.md)、[`README.md`](../../../README.md)、[`docs/delivery/README.md`](../README.md)：落地阶段 10～13 共 15 个切片规划并同步索引。

---

## 3. 测试与验收结果（2026-12-29）

| 检查项 | 命令 | 结果 |
| :--- | :--- | :--- |
| Go 静态检查 | `go vet ./...` | ✅ PASS |
| Go 全仓竞态测试 | `go test -race -buildvcs=false -count=1 ./...` + 独立复跑 `./test/integration/...` | ✅ PASS（30+ 包 + 5/5 集成测试全绿，`TestChaos_DownstreamOutageDegradesWithinSLA` P99 `197.3ms < 200ms`） |
| Web SDK | `cd web && npm run typecheck && npm test` | ✅ PASS（116/116） |
| Web Portal | `cd web/apps/portal && npm run typecheck && npm test` | ✅ PASS（216/216） |
| VOD Edge JS Worker | `node --test app/vod-edge/vod-fallback.test.cjs` | ✅ PASS（6/6） |
| Playwright Studio E2E | `playwright test --config playwright.studio.config.ts` | ✅ PASS（2/2，26.6s） |
