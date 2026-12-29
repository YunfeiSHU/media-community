# 缺陷跟踪清单

缺陷单统一放在本目录，命名为 `BUG-<序号>-<简短英文描述>.md`，包含现象、预期行为、复现路径、代码线索、排查建议、修复方向与验收标准。修复时关联对应的 `REQ-*` 交付文档（见 [docs/delivery](../delivery/README.md)）。

| 编号 | 标题 | 级别 | 状态 | 文档 |
| :--- | :--- | :--- | :--- | :--- |
| BUG-001 | 点播切换画质后卡顿一段时间才恢复，时间轴未随卡顿停止，导致提前结束 | P2 | ✅ 已关闭（`6b804a4` / `REQ-8.3` 修复，`REQ-12.4` 实机复验关闭） | [BUG-001](BUG-001-vod-quality-switch-stall-early-end.md) |
| BUG-002 | `CompleteUpload` 全链路无归属校验，可未授权修改他人视频状态与内容（含播放接口无状态门禁） | P1 | ✅ 已修复（`8f33c09` / `REQ-8.1`） | [BUG-002](BUG-002-vod-complete-upload-missing-ownership-check.md) |
| BUG-003 | SRS / LiveKit Webhook 未校验来源签名，已注入的 `SRS_HOOK_SECRET` 无代码消费 | P1 | ✅ 已修复（`REQ-1.4`） | [BUG-003](BUG-003-live-webhook-missing-source-auth.md) |
| BUG-004 | 礼物单价 `unit_price_cents` 由客户端声明，服务端无价目表校验 | P1 | ✅ 已修复（`REQ-10.2`） | [BUG-004](BUG-004-gift-unit-price-client-controlled.md) |
| BUG-005 | 生产转码回调无条件自动过审，内容审核引擎从未接入生产链路 | P1 | ✅ 已修复（`0b23425` / `REQ-8.2`） | [BUG-005](BUG-005-vod-auto-approve-moderation-bypass.md) |
| BUG-006 | 秒传键为大文件采样指纹且命中不比对 size，误命中可致内容被静默替换 | P2 | ✅ 已修复（`8f33c09` / `REQ-8.1`） | [BUG-006](BUG-006-vod-instant-hit-sampled-fingerprint-no-size-check.md) |
| BUG-007 | HQ 升档 Activity 永久失败后 `HQ_QUEUED` 无对账回滚，视频永久失去升档资格 | P2 | ✅ 已修复（`0b23425` / `REQ-8.2`） | [BUG-007](BUG-007-vod-hq-queued-stuck-no-reconciliation.md) |
| BUG-008 | HQ 升档回调对非 READY 视频走通用分支，覆写审核状态并清空重建 profiles | P3 | ✅ 已修复（`0b23425` / `REQ-8.2`） | [BUG-008](BUG-008-vod-hq-callback-overwrites-non-ready-status.md) |
