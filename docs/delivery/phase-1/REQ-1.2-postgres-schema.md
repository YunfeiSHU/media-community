# REQ-1.2：PostgreSQL 核心 Schema 设计与版本化迁移 + sqlc

- **所属阶段**：阶段 1（工程骨架 + 点播与常规直播 MVP 闭环）
- **关联主文档**：[02 技术栈选型](../../02-tech-stack.md) / [03 微服务边界与研发规范](../../03-service-boundaries-and-specs.md) / [05 环境配置清单](../../05-provisioning-checklist.md)
- **状态**：已验收
- **Git Commit**：`feat(req-1.2): add PostgreSQL schema migrations and sqlc data layer`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
根据 `docs/03` 和 `docs/05` 规范，PostgreSQL 需严格实行“**数据库 Schema 私有化、禁止跨库/跨 Schema 直连与外键耦合**”，划分为 `vod`、`live`、`interact`、`billing` 四个独立 Schema；所有表结构变更必须通过 `golang-migrate` 版本化迁移脚本入库，高频资金与业务查询使用 `sqlc` 生成强类型 Go 访问层。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：建立 `migrations/postgres/` 版本化迁移脚本（`up.sql` 与成对 `down.sql`），物理隔离 `vod`、`live`、`interact`、`billing` 四个 Schema。
- [ ] **AC-2**：`vod` Schema 覆盖媒资主表 `vod.videos`（含 SHA256 秒传索引、DRM/水印字段）、清晰度档位表 `vod.video_profiles`、上传会话表 `vod.upload_sessions`。
- [ ] **AC-3**：`live` Schema 覆盖直播间 `live.rooms`、连麦会话 `live.link_mic_sessions`、DVR 录制归档表 `live.dvr_records`。
- [ ] **AC-4**：`billing` 与 `interact` Schema 覆盖用户钱包 `billing.wallets`（余额非负约束）、礼物流水 `billing.gift_ledgers`（`idempotency_key` 唯一约束）、审核封禁事件 `interact.moderation_events`。
- [ ] **AC-5**：配置 `sqlc.yaml` 与查询 SQL，成功执行 `sqlc generate` 产出 `pkg/db/sqlc/` 代码，并通过单元测试校验迁移脚本完整性与约束红线。

### 1.3 架构边界与红线约束
- **MUST DO**：Schema 之间禁止跨 Schema 外键约束；礼物流水强制 `idempotency_key` 唯一索引防止重复扣款入账；余额字段使用整型分（`BIGINT`）并加 `CHECK (balance_cents >= 0)`。
- **MUST NOT**：严禁在业务代码中手写动态拼接 DDL；严禁在迁移中遗漏回滚脚本（`.down.sql`）。

---

## 2. 方案设计（Technical Design）

### 2.1 Schema 划分与表关系
```text
PostgreSQL (video_platform)
├── schema: vod
│   ├── vod.videos            (video_id PK, sha256 UNIQUE, status, audit_status, drm_enabled...)
│   ├── vod.video_profiles    (id PK, video_id -> vod.videos, quality, codec, bitrate_kbps...)
│   └── vod.upload_sessions   (session_id PK, video_id -> vod.videos, raw_object_key, expires_at...)
├── schema: live
│   ├── live.rooms            (room_id PK, anchor_uid, stream_key UNIQUE, status, livekit_room_name...)
│   ├── live.link_mic_sessions(id PK, room_id -> live.rooms, guest_uid, status...)
│   └── live.dvr_records      (id PK, room_id -> live.rooms, file_path, vod_video_id...)
├── schema: billing
│   ├── billing.wallets       (user_uid PK, balance_cents >= 0, version...)
│   └── billing.gift_ledgers  (ledger_id PK, idempotency_key UNIQUE, sender_uid, receiver_uid, total_cents...)
└── schema: interact
    └── interact.moderation_events (id PK, target_type, target_id, action, reason...)
```

### 2.2 测试策略
- `pkg/db/schema_test.go`：
  1. 校验每个 `.up.sql` 均有成对 `.down.sql` 且编号连续；
  2. 静态审计所有 `CREATE TABLE` 语句归属于明确的 `vod.` / `live.` / `billing.` / `interact.` Schema；
  3. 审计不存在跨 Schema `REFERENCES`；
  4. 审计 `billing.wallets` 含非负校验、`billing.gift_ledgers` 含 `idempotency_key` 唯一约束；
  5. 验证 `sqlc` 生成结构体与参数绑定类型编译正常。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- `migrations/postgres/000001_init_schemas.{up,down}.sql`：初始化 `vod`、`live`、`billing`、`interact` 四个物理隔离 Schema。
- `migrations/postgres/000002_vod_tables.{up,down}.sql`：创建 `vod.videos`（含 SHA256 秒传唯一索引）、`vod.video_profiles`、`vod.upload_sessions`。
- `migrations/postgres/000003_live_tables.{up,down}.sql`：创建 `live.rooms`、`live.link_mic_sessions`、`live.dvr_records`。
- `migrations/postgres/000004_interact_billing_tables.{up,down}.sql`：创建 `billing.wallets`（余额非负 CHECK）、`billing.gift_ledgers`（`idempotency_key` 唯一约束）、`interact.moderation_events`。
- `migrations/queries/{vod,live,billing}.sql` & `sqlc.yaml` & `pkg/db/sqlc/`：配置 `sqlc` 并生成 `pgx/v5` 强类型数据访问代码。
- `pkg/db/schema_test.go`：迁移脚本成对校验、Schema 隔离审计、账务约束校验与 `sqlc` 链接测试。

### 3.2 关键实现细节与偏离说明
- 本地无运行中 PostgreSQL 容器时，通过 `sqlc vet` 静态校验语法/Schema 绑定与静态 SQL 审计测试确保迁移脚本与生成代码的一致性。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `pkg/db/schema_test.go`：`TestMigrations_PairedAndSchemaIsolated`、`TestSqlcModels_CompileAndLink` PASS。

### 4.2 回归测试结果
- `sqlc vet`：通过。
- `golangci-lint run ./...`：`0 issues.`。
- `go test -race -v ./...`：4 个测试包（`api/common/v1`、`pkg/config`、`pkg/db`、`pkg/middleware`）全部 PASS。

### 4.3 验收结论
AC-1 ~ AC-5 全部满足，予以验收通过。
