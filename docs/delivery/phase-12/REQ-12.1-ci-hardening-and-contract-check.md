# REQ-12.1：CI 门禁升级与 Proto ↔ TS 契约一致性校验（闭环 DT-001）

- **所属阶段**：阶段 12（契约唯一真源、前端架构收敛与 CI 工程治理 · 提前落地护栏）
- **关联主文档**：[24 全栈工程加固与多人连麦/PK 闭环分阶段优化规划](../../24-platform-hardening-and-linkmic-optimization-plan.md) / [DT-001](../../11-design-tradeoffs-and-tech-debt.md)
- **状态**：✅ 已验收
- **Git Commit**：`feat(req-12.1): harden CI workflow and add Proto-TS contract consistency checker`

---

## 1. 变更摘要

1. **Proto ↔ TS 契约一致性自动校验**（[`scripts/check-proto-ts-contract.mjs`](../../../scripts/check-proto-ts-contract.mjs) + [`scripts/check-proto-ts-contract.test.mjs`](../../../scripts/check-proto-ts-contract.test.mjs)）：
   - 覆盖 `api/bff/web/v1/bff.proto`、`vod.proto`、`live.proto`、`gslb.proto`、`drm.proto`、`interact.proto`、`common.proto`、`qoe.proto` 共 **34 个 Wire 消息 / 158 个字段**；
   - 校验过程中当场发现并修复了 [`web/apps/portal/src/lib/types.ts`](../../../web/apps/portal/src/lib/types.ts) 的 3 处既有契约漂移（`RawLiveRoom` 缺失 `publishId` / `stopPendingUntil`、`RawVideoAsset` 缺失 `vipRequired`）；
   - 单测包含 `DT-001 AC-3` 反向拦截验证（向 `vod.proto` 注入未同步字段 `unsynced_audit_tag` 时精准报错并指出字段名与目标接口 `RawVideoAsset`）。
2. **CI 门禁全面加固**（[`.github/workflows/ci.yml`](../../../.github/workflows/ci.yml)）：
   - `proto-and-go` 改为 `go-version-file: go.mod`（自动对齐 Go 1.26）与 `fetch-depth: 0`，移除 `buf breaking ... || true` 吞错；
   - 新增 `proto-ts-contract-and-edge` 作业（运行契约校验 + 单测 + `app/vod-edge/vod-fallback.test.cjs`）；
   - 补齐 `web-sdk` 的 `npm run typecheck`，新增 `web-portal` 作业（`typecheck` + `test` + `build`）。
3. **文档纠偏**：同步修订 [`docs/02-tech-stack.md`](../../02-tech-stack.md) 关于 Protobuf TS 维护机制的说明并关闭 [DT-001](../../11-design-tradeoffs-and-tech-debt.md)。

---

## 2. 验收验证结果

- `node scripts/check-proto-ts-contract.mjs`：✅ PASS（34 messages, 158 fields verified）
- `node --test scripts/check-proto-ts-contract.test.mjs`：✅ PASS（4/4，含 `DT-001 AC-3` 反向拦截）
- `node --test app/vod-edge/vod-fallback.test.cjs`：✅ PASS（6/6）
- `web/` SDK (`typecheck` + `test`)：✅ PASS（116/116）
- `web/apps/portal/` (`typecheck` + `test` + `build`)：✅ PASS（216/216 + 生产构建通过）
