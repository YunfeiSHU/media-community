# 11. 设计张力、权衡取舍与技术债台账

> **文档定位**：本文档记录代码精读与架构评审过程中识别出的**设计张力（Design Tradeoff）**——即「实现与文档表述不一致」「为兼容历史而保留的冗余」「信任边界划分辨证」一类**非缺陷但需要显式决策**的事项。
>
> 与既有治理文档的分工：
>
> | 文档 | 记录对象 | 编号 | 触发条件 |
> | :--- | :--- | :--- | :--- |
> | [docs/delivery](delivery/README.md) | 需求全生命周期交付 | `REQ-X.Y` | 新增/变更功能 |
> | [docs/bugs](bugs/README.md) | 可复现的功能缺陷 | `BUG-XXX` | 行为不符合预期 |
> | **本文档** | **设计权衡与技术债** | **`DT-XXX`** | **实现正确但存在长期成本或边界争议** |
>
> **判定原则**：DT 条目**不要求立即修复**。每条必须给出「设计意图 → 风险面 → 处置选项 → 推荐决策 → 验收标准」，由评审决定是**接受现状（Accept）**、**排期清理（Plan）**还是**立即修正（Fix）**。接受现状的条目同样留档，避免后续评审重复讨论。

---

## 台账总表

| 编号 | 标题 | 类别 | 影响面 | 建议处置 | 状态 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **DT-001** | 前端 TS 契约类型手写维护，未纳入 buf 生成链 | 文档与实现偏差 / 契约漂移风险 | 前后端契约一致性 | Plan（补生成或补校验） | 已关闭(Closed) · [REQ-12.1](delivery/phase-12/REQ-12.1-ci-hardening-and-contract-check.md) |
| **DT-002** | Raw 类型保留 snake_case / camelCase 双写字段 | 历史兼容冗余（已被测试锁定） | 前端类型层可维护性 | Accept → 条件满足后 Plan | 已关闭(Closed) · [REQ-12.2](delivery/phase-12/REQ-12.2-bff-proto-wire-and-doc-sync.md) |
| **DT-003** | `region` / `isp` / `hevc_supported` 由客户端声明，服务端未二次校验 | 信任边界划分辨证 | CDN 调度准确性 / QoE / 成本 | Accept（HEVC）+ Plan（region/isp） | 已关闭(Closed) · [REQ-13.1](delivery/phase-13/REQ-13.1-multi-replica-redis-and-gslb.md) |
| **DT-004** | multipart 归属检查 `ownerUID != "" &&` 为 fail-open | 校验语义瑕疵（当前不可利用） | 上传会话归属校验 | Fix（改为 fail-closed） | 已关闭(Closed) · [REQ-8.1](delivery/phase-8/REQ-8.1-vod-auth-fingerprint-failfast.md) (`8f33c09`) |
| **DT-005** | 秒传命中跨 owner 复用，不区分归属 | 去重收益 vs 归属/隐私 | 存储成本 / 未来私密内容 | Accept + 记录触发条件 | 待评审 |
| **DT-006** | 服务端 Prometheus / OTel 实现缺失，部署侧抓取与告警悬空 | 实现缺口（部署配置先行） | 生产 SLO 告警 / 容灾闭环可观测性 | Plan | 已关闭(Closed) · [REQ-13.2](delivery/phase-13/REQ-13.2-prometheus-otel-observability.md) → [17](17-stage-8-qoe-review.md) |
| **DT-007** | sqlc 生成物存在但零服务引用，与 `02` 选型声明不符 | 文档与实现偏差 | 数据访问层规范 | Accept（修正文档）或 Plan | 已关闭(Closed) · [REQ-12.2](delivery/phase-12/REQ-12.2-bff-proto-wire-and-doc-sync.md) |
| **DT-008** | 转码失败上报与 Temporal 重试语义冲突（FAILED 抖动、回调丢失无补偿） | 状态机 / 重试语义 | 媒资状态准确性 / 算力浪费 | Plan | 已关闭(Closed) · [REQ-8.2](delivery/phase-8/REQ-8.2-vod-moderation-retry-hq-reconcile.md) (`0b23425`) → [13](13-stage-4-vod-pipeline-review.md) |
| **DT-009** | 转码编排三套实现并存，遗留 `WorkerServer` 仍默认启动 | 历史实现累积 | 维护成本 / 行为漂移 | Plan（收敛为单一实现） | 已关闭(Closed) · [REQ-8.3](delivery/phase-8/REQ-8.3-vod-abr-align-shaka-drm-watermark.md) (`6b804a4`) → [13](13-stage-4-vod-pipeline-review.md) |
| **DT-010** | MinIO 凭据缺省值为可用的管理员账号 | 配置 fail-open | 存储安全 | Fix（缺省即启动失败） | 已关闭(Closed) · [REQ-8.1](delivery/phase-8/REQ-8.1-vod-auth-fingerprint-failfast.md) (`8f33c09`) → [13](13-stage-4-vod-pipeline-review.md) |
| **DT-011** | 连麦麦位 check-then-act 无原子性，`SaveRoom` 全量覆盖 | 并发竞态 | 麦位超卖 / 状态丢失更新 | Fix（CAS 或行锁） | 已关闭(Closed) · [REQ-1.4](delivery/phase-1/REQ-1.4-live-bff.md)（全量字段级行锁原子更新 / 并发测试）→ [14](14-stage-5-live-review.md) |
| **DT-012** | Webhook 处理器「永远成功」，持久化失败被忽略 | 容错取舍 | 直播间状态一致性 | Accept + 补偿任务 | 已关闭(Closed) · [REQ-1.4](delivery/phase-1/REQ-1.4-live-bff.md)（`RoomStateReconciler` 漂移对账 + `LiveABRReaper`）→ [14](14-stage-5-live-review.md) |
| **DT-013** | 扣款成功后 Kafka / 广播失败无补偿，且重试被幂等键掩盖 | 分布式事务边界 | 账务完整性 | Fix（outbox 或补偿） | 已关闭(Closed) · [REQ-10.4](delivery/phase-10/REQ-10.4-gift-outbox-reconcile.md) → [15](15-stage-6-interact-review.md) |
| **DT-014** | Redis 主账与 PG 镜像账双写不一致路径 | 双存储一致性 | 对账 / 审计 | Plan | 已关闭(Closed) · [REQ-10.4](delivery/phase-10/REQ-10.4-gift-outbox-reconcile.md) → [15](15-stage-6-interact-review.md) |
| **DT-015** | 进程内状态在多副本下语义退化（聚合器 / QoE 评估器 / GSLB 健康表 / DRM Token 表） | 水平扩展假设 | 10 万并发目标下的正确性 | Plan | 已关闭(Closed) · [REQ-13.1](delivery/phase-13/REQ-13.1-multi-replica-redis-and-gslb.md) → [15](15-stage-6-interact-review.md) |
| **DT-016** | DRM 全链路为模拟实现（内存 Token、确定性密钥、`vip` 字符串判定），无生产闸门 | 范围边界（已知） | 版权保护 | Plan（装配闸门） | 已关闭(Closed · 商用 mTLS KMS 适配器与生产闸门已落地；厂商真机待 Staging 签收) · [REQ-13.4](delivery/phase-13/REQ-13.4-commercial-drm-and-cluster-loadtest.md) → [16](16-stage-7-drm-gslb-review.md) |
| **DT-017** | GSLB 健康状态单样本即时翻转，无滞回与恢复 TTL | 降级策略 | CDN 切流稳定性 | Plan | 已关闭(Closed) · [REQ-13.1](delivery/phase-13/REQ-13.1-multi-replica-redis-and-gslb.md) → [16](16-stage-7-drm-gslb-review.md) |
| **DT-018** | KEDA 触发器引用的 Temporal 队列 / Kafka 主题与代码不一致 | 部署与实现偏差 | GPU 弹性扩缩 | Fix | 已关闭(Closed) · [REQ-8.4](delivery/phase-8/REQ-8.4-vod-keda-alignment-gop-boundary-qc.md) (`c7cdb9b`) → [18](18-stage-9-evolution-deploy-review.md) |
| **DT-019** | GOP 分片独立编码 + concat 流拷贝拼接，与「QP 连贯 / 边界 <20ms」NFR 的达成手段不匹配 | 实现策略 vs NFR | 长视频画质连续性 | Plan（补边界验证） | 已关闭(Closed) · [REQ-8.4](delivery/phase-8/REQ-8.4-vod-keda-alignment-gop-boundary-qc.md) (`c7cdb9b`) → [18](18-stage-9-evolution-deploy-review.md) |
| **DT-020** | 生产 Temporal 转码路径缺 Shaka 双清单 / CBCS 加密 / 暗水印，`DashManifestPath` 以 HLS 充数；DT-009 原表格与 16 附录表述失真（已修正） | 实现缺口 / 文档漂移 | 假 DRM / DASH 不可用 / 溯源缺失 / REQ-1.3、3.1、3.2 验收 | Plan（先迁移能力再退役遗留路径） | 已关闭(Closed) · [REQ-8.3](delivery/phase-8/REQ-8.3-vod-abr-align-shaka-drm-watermark.md) (`6b804a4`) → [13](13-stage-4-vod-pipeline-review.md) |
| **DT-021** | media-vod 有 `DATABASE_URL` 无 `TEMPORAL_ADDR` 时静默回落本地客户端，上传永久卡 TRANSCODING | 配置 fail-open | 生产漏配时转码静默不执行 | Fix（半配置 fail-fast） | 已关闭(Closed) · [REQ-8.1](delivery/phase-8/REQ-8.1-vod-auth-fingerprint-failfast.md) (`8f33c09`) → [13](13-stage-4-vod-pipeline-review.md) |

> **条目正文位置**：DT-001~005、DT-007 的正文在本文档；DT-006、DT-008~021 的正文在对应阶段的评审文档（链接见「建议处置」列），本文档总表为其唯一索引，状态以本表为准。DT-020/021 为 2026-12-20 点播链路复审增补，同批缺陷登记见 [BUG-005](bugs/BUG-005-vod-auto-approve-moderation-bypass.md)~[BUG-008](bugs/BUG-008-vod-hq-callback-overwrites-non-ready-status.md)。

---

## DT-001：前端 TS 契约类型手写维护，未纳入 buf 生成链

### 1. 现象与证据

[02 技术栈选型](02-tech-stack.md) 第 2 节「Protobuf 管理」一行声明：

> `bufbuild/buf` + `kratos-cli`：强制统一 Lint、破坏性变更检查，并**一次生成 Go 服务端代码与前端 TS 类型**。

但实际生成配置 [`buf.gen.yaml`](../buf.gen.yaml) 只挂了 4 个 Go 插件，**没有任何 TypeScript 插件**：

```yaml
plugins:
  - local: protoc-gen-go        # *.pb.go
  - local: protoc-gen-go-grpc   # *_grpc.pb.go
  - local: protoc-gen-go-http   # *_http.pb.go
  - local: protoc-gen-go-errors # *_errors.pb.go
```

全仓库检索 `ts-proto` / `protoc-gen-ts` / `openapi` / `swagger` 均无命中（仅 `typescript` 编译器依赖）。前端契约类型为**纯手写**：

- [`web/apps/portal/src/lib/types.ts`](../web/apps/portal/src/lib/types.ts)：459 行，`Raw*` wire 类型 + Domain 归一化模型全部手工声明；
- [`web/apps/portal/src/lib/adapters.ts`](../web/apps/portal/src/lib/adapters.ts)：手工归一化逻辑；
- 兜底手段为 [`src/test/adapters.test.ts`](../web/apps/portal/src/test/adapters.test.ts)（约 23 KB）与 `api.test.ts`。

### 2. 设计意图分析

手写类型层并非疏漏，而是有明确收益的主动选择：

1. **protojson 的三个特性需要人工抹平**：camelCase 字段名、`int64` 序列化为字符串、enum 输出符号名。生成器直出的类型无法表达「同一字段可能是 `string | number`」这种宽口径 wire 形态，仍需人工包一层。
2. **前端需要叠加 wire 上不存在的自有语义**：如 `LiveRoomSession.source: 'backend' | 'created' | 'demo'`（`types.ts:313`）、`requestedRoomId`，用于降级来源标记与 UI 角标，生成器无法产出。
3. **Domain 模型比 proto 更严格**：proto 字段全可选，Domain 层收敛为必填 + 精确枚举（`VideoStatus` / `LiveRoomStatus`），这是生成器默认不做的收窄。

因此「三层类型隔离」（Raw → adapters → Domain）本身是**正确且值得保留的设计**，问题只在于 **Raw 层与 proto 之间缺少机械化的同步保障**。

### 3. 风险与影响面

| 风险 | 说明 | 当前缓解 |
| :--- | :--- | :--- |
| **契约漂移静默发生** | 后端 proto 增删字段后，前端 `tsc --noEmit` 不会报错（Raw 字段全可选，缺字段只是 `undefined`） | 仅靠 `adapters.test.ts` 用例覆盖 |
| **新增字段易漏接** | 新字段若未写进 Raw 类型与 adapter，前端静默丢弃，表现为「功能没生效」而非报错 | 无 |
| **文档误导新人** | 读者按 02 文档预期存在 TS 生成链，实际找不到，浪费排查时间 | 本文档留档 |
| **CI 无法拦截** | `buf breaking` 只保护 Go 侧契约，前端不在保护范围 | 无 |

> 注：CI 中 `buf breaking --against ... || true`（[`.github/workflows/ci.yml`](../.github/workflows/ci.yml)）使破坏性变更检查的退出码被吞掉，**Go 侧红线同样未真正生效**。该问题属独立事项，建议另立条目跟踪，不与 DT-001 合并。

### 4. 处置选项

- **选项 A（推荐）：补「契约一致性校验」而非补生成器。**
  保留手写三层结构，新增一个 CI 步骤：从 `api/**/*.proto` 提取 message 字段集合，与 `types.ts` 中对应 `Raw*` 接口字段做差集比对，缺失即失败。成本低、不破坏现有防御性设计。
- **选项 B：引入 `ts-proto` / `protoc-gen-ts` 生成 Raw 层。**
  Raw 层改为生成物（`*.pb.ts`），adapters 与 Domain 仍手写。收益是彻底消除漂移，代价是生成类型与现有宽口径（`Int64Like`、`string | number`）不一致，需要额外映射层，且 snake_case 兼容（见 DT-002）需重新设计。
- **选项 C：仅修正文档。**
  把 02 文档表述改为「Go 侧由 buf 生成；前端 TS 类型手写维护，由 adapters 单测保障」，承认现状。零代码成本，但漂移风险仍在。

**推荐组合：A + C**（先修正文档表述消除误导，再补一致性校验把风险关进 CI）。

### 5. 验收标准

- [ ] **AC-1**：02 文档表述与 `buf.gen.yaml` 实际能力一致，不再承诺未实现的 TS 生成。
- [ ] **AC-2**：存在一个可执行校验（脚本或 CI job），当 proto 新增字段而 `types.ts` 未同步时**失败并指出字段名**。
- [ ] **AC-3**：故意在 `vod.proto` 增加一个字段做反向验证，校验能拦截；补全 `types.ts` 后通过。
- [ ] **AC-4**：`web` 侧 `npm test` 与 `npm run typecheck` 全绿，现有三层结构不被破坏。

### 6. 关联

[02 技术栈](02-tech-stack.md) · [03 边界规范 §3.2](03-service-boundaries-and-specs.md) · [REQ-1.1 Monorepo 与 CI](delivery/phase-1/REQ-1.1-monorepo-ci.md) · [REQ-1.5 Web 播放器 SDK](delivery/phase-1/REQ-1.5-web-player-sdk.md)

---

## DT-002：Raw 类型保留 snake_case / camelCase 双写字段

### 1. 现象与证据

`types.ts` 中同一语义字段同时声明两种拼法，共 **36 处 snake_case 兼容字段，分布在 10 个 `Raw*` 接口**：

```ts
// types.ts:57-62
abrMasterHlsUrl?: string;
abr_master_hls_url?: string;   // 同一字段两种拼法
abrProfiles?: RawMediaProfile[];
abr_profiles?: RawMediaProfile[];
abrMode?: string;
abr_mode?: string;
```

分布清单（按接口）：

| Raw 接口 | snake_case 兼容字段数 | 行号区间 |
| :--- | :--- | :--- |
| `RawEnterLiveRoomResponse` | 3 | 58 / 60 / 62 |
| `RawMediaProfile` | 2 | 70 / 73 |
| `RawWatchHistoryItem` | 7 | 128–143 |
| `RawListVodWatchHistoryResponse.page` | 1 | 155 |
| `RawClearVodWatchHistoryResponse` | 1 | 166 |
| `RawUploadedPart` | 2 | 171 / 174 |
| `RawSignedUploadPart` | 3 | 179–183 |
| `RawCreateVodUploadResponse` | 11 | 188–209 |
| `RawSignVodUploadPartsResponse` | 2 | 214 / 216 |
| `RawListVodUploadPartsResponse` | 4 | 222–228 |

读取侧统一走「camelCase 优先、snake_case 兜底」的两个 helper（`adapters.ts:392-407`）：

```ts
function pickRawText(primary: unknown, fallback: unknown): string {
  if (typeof primary === 'string') return primary;
  if (typeof fallback === 'string') return fallback;
  return '';
}
function pickRawValue(primary: unknown, fallback: unknown): unknown {
  if (primary !== undefined && primary !== null) return primary;
  return fallback;
}
```

调用点遍布 `adapters.ts:259 / 264-265 / 277 / 301 / 303 / 411-427 / 540-560`，以及 [`multipartUpload.ts:153-162`](../web/apps/portal/src/lib/multipartUpload.ts)（`raw.partNumber ?? raw.part_number`）。

### 2. 设计意图分析（关键修正）

**这不是无人认领的意外冗余，而是被测试显式锁定的兼容契约。** `adapters.test.ts` 有三个专门用例同时喂两种拼法并断言归一化结果一致：

- `adapters.test.ts:350` — `watch history adapters accept camelCase and snake_case payloads with safe defaults`
- `adapters.test.ts:456` — `normalizeEnterLiveRoomResponse parses live ABR camelCase and snake_case fields`
- `adapters.test.ts:551` — `normalizeUploadSession supports multipart fields in camelCase and snake_case`

推测成因：phase-5（观看历史）与 phase-6/7（直播 ABR、分片上传）迭代期间，部分响应曾以 snake_case 形态出现（手写路由或早期适配），前端以双写 + 兜底保证不回退。**当前 Kratos protojson 响应已统一 camelCase**，双写进入「保留但不再被触发」状态。

### 3. 风险与影响面

| 维度 | 评估 |
| :--- | :--- |
| **运行时正确性** | 无风险。camelCase 优先，snake_case 仅兜底，二者不会冲突 |
| **可维护性成本** | 中。36 处冗余声明 + 每个 adapter 双参调用，新增字段需记得写两遍，认知负担与漏写概率上升 |
| **类型表达力** | 轻微负面。双写使「哪个是权威拼法」不明确，新人易误用 snake_case 写新代码 |
| **清理风险** | **中偏高**。直接删除 snake_case 分支会导致上述 3 个测试失败；且需先确认所有响应路径确实只出 camelCase |

### 4. 重要边界：snake_case 并非全局非法

**「后端已统一 camelCase」仅对 BFF 的 protojson 响应成立，不能推广到全部接口。** 反例：

[`api.ts:138-153`](../web/apps/portal/src/lib/api.ts) 的 QoE 上报**请求体**合法使用 snake_case：

```ts
export interface QoeReportEvent {
  session_id: string;
  resource_id: string;
  cdn_provider: string;
  ttff_ms: number;
  ...
}
```

对应 [`api/qoe/v1/qoe.proto`](../api/qoe/v1/qoe.proto) 的 `QoeEvent` 字段本就是 snake_case，且 protojson **入参方向同时接受原始名与 camelCase**。因此：

> **清理范围必须限定为「BFF 响应的 Raw 类型双写」，严禁顺手把 QoE 上报请求体改成 camelCase**——那属于另一条契约，改动需单独评审 `qoe-ingest` 的解析路径。

### 5. 处置选项

- **选项 A（推荐，分两步）：先 Accept，条件满足后 Plan。**
  - 第一步（现在）：在 `types.ts` 双写字段处补注释，标注「兼容兜底，权威拼法为 camelCase，清理见 DT-002」，消除歧义；
  - 第二步（触发条件满足后）：删除 snake_case 声明与 `pickRaw*` 兜底分支，同步改写 3 个测试为「仅 camelCase + 缺字段安全默认值」。
  - **触发条件**：① 确认 BFF 全部响应路径（含手写 `master.m3u8` 路由之外的 JSON 端点）均经 protojson 输出；② 无外部消费者依赖 snake_case；③ 与 DT-001 的一致性校验落地后再动，避免同时改两处失去保护。
- **选项 B：立即清理。** 不推荐——在 DT-001 校验缺位时删除兼容层，等于同时移除两道保护。
- **选项 C：永久保留。** 可接受但需明确记录为「有意保留的兼容层」，否则每轮评审都会被重新提出。

### 6. 验收标准（若执行清理）

- [ ] **AC-1**：`types.ts` 中 BFF 响应相关 `Raw*` 接口不再含 snake_case 字段；QoE 请求体 `QoeReportEvent` **保持不变**。
- [ ] **AC-2**：`adapters.ts` / `multipartUpload.ts` 的 `pickRaw*` 双参调用收敛为单参，helper 简化或删除。
- [ ] **AC-3**：3 个 snake_case 测试改写为 camelCase + 缺字段默认值断言，`npm test` 全绿。
- [ ] **AC-4**：`npm run typecheck` 与 `npm run build` 通过；播放页 / 上传页 / 历史页 / 直播间手工回归无字段丢失。

### 7. 关联

[REQ-OPT-5 观看历史](delivery/phase-5/REQ-OPT-5-vod-watch-history.md) · [REQ-6.2 直播 master manifest](delivery/phase-6/REQ-6.2-live-abr-bff-master-manifest.md) · [REQ-7.2 分片上传 BFF API](delivery/phase-7/REQ-7.2-vod-multipart-bff-api.md) · DT-001

---

## DT-003：`region` / `isp` / `hevc_supported` 由客户端声明，服务端未二次校验

### 1. 现象与证据

对外契约中这三个字段由前端直接上报（[`api/bff/web/v1/bff.proto:84-89`](../api/bff/web/v1/bff.proto)）：

```protobuf
message GetVodPlaybackRequest {
  string video_id = 1;
  string region = 2;          // 前端传
  string isp = 3;             // 前端传
  bool hevc_supported = 4;    // 前端传
}
```

`EnterLiveRoomRequest`（`bff.proto:158-163`）同构。BFF 原样透传给 GSLB（[`bff.go:356-357 / 376-377 / 488-489 / 508-509`](../app/bff-web/internal/biz/bff.go)）：

```go
Region: req.GetRegion(),
Isp:    req.GetIsp(),
```

GSLB 侧仅做 `TrimSpace`，**无来源校验、无 IP 反查、无枚举白名单**（[`gslb.go:240-241`](../app/gslb-cdn/internal/biz/gslb.go)），随后直接参与降级判定与打分：

```go
region := strings.TrimSpace(req.GetRegion())
isp := strings.TrimSpace(req.GetIsp())
...
if uc.isDegraded(provider.Name, region) { continue }   // :258
score := scoreProvider(provider, region, isp)          // :261
```

入口网关 [`deploy/apisix/routes.yaml`](../deploy/apisix/routes.yaml) 的 `bff-web-api` 路由只配置了 `cors` / `jwt-auth` / `limit-count`，**没有 geo/ISP 注入类插件**（无 `proxy-rewrite` 注入 header、无 real-ip + IP 库解析）。即端到端全程信任客户端声明。

### 2. 对照：身份字段为何被严格削掉

同一份 BFF 契约里，`owner_uid` / `user_uid` **一律不允许前端传**，由服务端从 JWT 派生：

```go
// bff.go:73-78
func callerUID(ctx context.Context) (string, bool) {
    if c, ok := middleware.UserClaimsFromContext(ctx); ok && c.UserID != "" {
        return c.UserID, c.IsVIP
    }
    return "guest", false
}
// bff.go:87-89  注入而非透传
uid, _ := callerUID(ctx)
resp, err := uc.clients.Vod.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
    OwnerUid: uid, ...
})
```

**于是形成一条清晰的信任边界原则**：

> **影响「是谁 / 能做什么」的字段 → 服务端派生；影响「体验偏好 / 环境能力」的字段 → 客户端声明。**

`region` / `isp` / `hevc_supported` 被划入后者。这个划分**在安全意义上是成立的**——伪造它们无法越权、无法读取他人数据、无法绕过 DRM 授权。

### 3. 风险分级（三个字段的性质并不相同）

#### 3.1 `hevc_supported`：风险已被服务端兜底，建议 Accept

BFF 的最终决策是**「客户端能力声明」与「服务端灰度策略」的逻辑与**（[`bff.go:66-71`](../app/bff-web/internal/biz/bff.go)）：

```go
func (uc *BffUsecase) isHEVCAllowed(userUID string, clientSupported bool) bool {
    if !clientSupported {
        return false
    }
    return uc.CurrentHEVCPolicy().Allowed(userUID)
}
```

灰度分桶用 **FNV-1a 对 UID 哈希**，不依赖任何客户端输入（[`hevc_policy.go:35-50`](../app/bff-web/internal/biz/hevc_policy.go)）：

```go
func (p HEVCPolicy) Allowed(userUID string) bool {
    if !p.Enabled || p.KillSwitch || p.GrayRate <= 0 { return false }
    if p.GrayRate >= 100 { return true }
    return hevcBucket(userUID) < p.GrayRate   // 稳定分桶，同一用户体验一致
}
```

因此伪造的后果是**自损而非越权**：

| 伪造方向 | 后果 | 性质 |
| :--- | :--- | :--- |
| 谎报 `true`（设备实际不支持） | 仅当该 UID 命中灰度桶才下发 H.265 → 自身播放失败 | QoE 自损，可被 `KillSwitch` 一键止血 |
| 谎报 `false` | 拿不到 H.265 → 损失约 30% 带宽降本收益 | 成本侧轻微负面 |

**结论：设计正确，接受现状。** 服务端保留最终决策权 + 稳定分桶 + 热更新 kill switch，已构成充分兜底。唯一可改进点是「设备能力」本质上是**可探测事实**而非偏好，长期可由服务端侧证据（QoE 上报的 `codec` 与实际解码成功率）反向校正，但非必需。

#### 3.2 `region` / `isp`：影响调度正确性，建议 Plan

这两个字段**没有任何服务端兜底**，直接进入降级判定与权重打分。风险：

| 风险 | 说明 |
| :--- | :--- |
| **调度失准** | 伪造 region/isp 可拿到非最优线路，首帧与卡顿率劣化 |
| **污染 QoE 归因** | QoE 打点同样携带客户端上报的 region/isp（`qoe.proto:14-15`），伪造会污染 ClickHouse 分地域/分运营商聚合 |
| **干扰自动切流闭环** | [01 架构 §5](01-architecture.md) 的「某大区卡顿率 > 5% 自动降权」依赖地域维度准确性；脏数据可能触发错误降权或掩盖真实故障 |
| **绕过地域降级** | `isDegraded(provider, region)` 按客户端声明的 region 判定，谎报健康大区可绕开已被摘除的线路 |

注意最后一条**不构成安全漏洞**（绕开的只是「体验降级」，不是权限），但会**削弱容灾闭环的有效性**，属于可用性风险。

### 4. 处置选项（针对 region / isp）

- **选项 A（推荐）：网关侧注入权威地域信息。**
  在 APISIX `bff-web-api` 路由增加 real-ip + IP 库解析，将结果以 header（如 `X-Geo-Region` / `X-Geo-Isp`）注入；BFF 优先采信 header，客户端字段降级为「无 header 时的兜底」。与 `owner_uid` 的处理范式一致：**权威值由基础设施派生，客户端值仅作补充**。
- **选项 B：BFF 侧白名单 + 兜底。**
  对 region/isp 做枚举校验，非法值回落到默认大区。成本低，但无法解决「合法但虚假」的伪造。
- **选项 C：Accept 现状。**
  若判定当前阶段（本地/测试联调为主，未接真实多 CDN）风险可接受，则显式记录为「已知限制」，并在接入商用 CDN 前重新评审。

**推荐：现阶段 Accept + 记录触发条件；接入真实多云 CDN 与自动切流闭环前必须执行选项 A。**

### 5. 验收标准（若执行选项 A）

- [ ] **AC-1**：APISIX 路由注入权威 region/isp header，且 header 不可被客户端覆盖（网关强制重写）。
- [ ] **AC-2**：BFF 优先使用 header 值；缺失时回落客户端声明并记录降级标记。
- [ ] **AC-3**：新增单测覆盖「客户端谎报 region 但 header 存在 → 以 header 为准」。
- [ ] **AC-4**：QoE 上报的地域维度改由服务端补全或校验，ClickHouse 聚合不再被客户端脏数据污染。
- [ ] **AC-5**：`TestChaos_QoeTriggersGslbFailoverEndToEnd` 仍通过，自动切流闭环行为不回退。

### 6. 关联

[01 架构 §5 容灾闭环](01-architecture.md) · [03 边界规范 §4](03-service-boundaries-and-specs.md) · [04 DRM 与 CDN](04-drm-security-and-cdn.md) · [REQ-3.3 GSLB 多云调度](delivery/phase-3/REQ-3.3-gslb-cdn.md) · [REQ-4.1 QoE 自动降权](delivery/phase-4/REQ-4.1-qoe-autoscale.md) · [REQ-4.3 HEVC 灰度](delivery/phase-4/REQ-4.3-hevc-ab-rollout.md)

---

## DT-004：multipart 归属检查 `ownerUID != "" &&` 为 fail-open

> 来源：阶段 3 归属校验深挖（[12 §4.3](12-code-reading-roadmap-and-stage-review.md)）。与 [BUG-002](bugs/BUG-002-vod-complete-upload-missing-ownership-check.md) 同一次审查发现，但性质不同：本条当前不可利用。

### 1. 现象与证据

`app/media-vod/internal/biz/multipart.go` 四处归属检查形状完全一致：

```go
// :356（SignUploadParts） / :430（ListUploadParts） / :471、:485（AbortUpload）
if ownerUID != "" && session.OwnerUID != ownerUID {
    return nil, commonv1.ErrorErrorReasonForbidden("upload session does not belong to owner")
}
```

**owner 为空时整个条件短路，校验被跳过**。对照同函数对其他字段的处理是 fail-closed：

```go
// multipart.go:365
if session.UploadID != uploadID {
    return nil, commonv1.ErrorErrorReasonInvalidArgument("upload_id does not match upload session")
}
```

### 2. 设计意图分析

推测意图是「兼容不传 owner 的内部调用方」（例如运维工具或测试直接调 media-vod）。这与阶段 3 总结的「可选能力断言」模式一脉相承——对缺失输入宽容。但归属校验与「能力探测」不同：**能力缺失只是功能不生效，归属缺失是授权失效**，二者不应采用同一种宽容策略。

### 3. 风险与影响面

| 维度 | 评估 |
| :--- | :--- |
| 当前可利用性 | **否**。唯一调用方 BFF 在三个接口都显式注入 `callerUID`（`bff.go:151-154 / 179-182 / 206+`），匿名时为 `"guest"`（非空），条件恒不短路 |
| 未来风险 | 任何新增内部调用方漏传 `OwnerUid`，校验静默失效，**无测试会报警** |
| 一致性 | 与 `owner_uid` 被严格削去的信任边界原则（[附录 A](#附录-abff-对外契约信任边界总表)）相悖 |

### 4. 处置选项

- **选项 A（推荐）：改为 fail-closed。** `ownerUID == ""` 直接返回 `InvalidArgument("owner_uid is required")`。四处同改，补单测「空 owner 必须拒绝」。
- **选项 B：保持现状，补充契约注释与测试。** 明确记录「空 owner 仅限受信内部调用」，并在 BFF 侧加测试确保三个接口永远注入非空 uid。
- **选项 C：与 BUG-002 修复合并。** 为 `CompleteUploadRequest` 增加 `owner_uid` 时，统一把五个上传接口的归属校验收敛为一个 helper，一次修正语义。

**推荐 A（可并入 C 一次完成）。**

### 5. 验收标准

- [ ] **AC-1**：四个 multipart 接口在 `owner_uid` 为空时均返回 `INVALID_ARGUMENT`。
- [ ] **AC-2**：`owner_uid` 与会话归属不一致时仍返回 `FORBIDDEN`（现有行为不回退）。
- [ ] **AC-3**：新增单测覆盖「空 owner 拒绝」与「他人 owner 拒绝」两条路径；`go test ./app/media-vod/...` 全绿。
- [ ] **AC-4**：`grep -n 'ownerUID != "" &&' app/media-vod/internal/biz/multipart.go` 无结果。

### 6. 关联

[BUG-002](bugs/BUG-002-vod-complete-upload-missing-ownership-check.md) · [12 §4.3](12-code-reading-roadmap-and-stage-review.md) · [REQ-7.1](delivery/phase-7/REQ-7.1-vod-multipart-engine.md)

---

## DT-005：秒传命中跨 owner 复用，不区分归属

> 来源：阶段 3 归属校验深挖。经核实播放侧后，定性为**权衡而非缺陷**。

### 1. 现象与证据

```go
// app/media-vod/internal/biz/vod.go:132-139
if req.GetSha256() != "" {
    if existing, err := uc.repo.FindReadyBySHA256(ctx, req.GetSha256()); err == nil && existing != nil {
        return &vodv1.CreateUploadSessionResponse{VideoId: existing.GetVideoId(), InstantHit: true}, nil
    }
}
```

`FindReadyBySHA256`（`pg_vod_repo.go:80-98`）只按 `sha256 AND status = READY` 查询，**不比较 `owner_uid`**；对应部分唯一索引：

```sql
-- migrations/postgres/000002_vod_tables.up.sql:20-21
CREATE UNIQUE INDEX idx_vod_videos_sha256_ready ON vod.videos (sha256) WHERE status = 4;
```

播放侧 `GetVodPlayback`（`bff.go:323-424`）只按 `video_id` 取流，不校验 owner；首页以 `onlyReady=true` 列出全部 READY 视频（`HomeLobbyPage.tsx:143`）。即 **READY 视频在本系统定位里是公开内容**。

### 2. 设计意图分析

零拷贝去重是对象存储场景的标准收益（`docs/08` 对标 ByteDance 的「Zero-Copy 对象引用复用」）。索引按 `sha256` 全局唯一而非 `(owner_uid, sha256)` 是刻意选择：同一内容只保留一份转码产物，节省存储与算力。

### 3. 风险与影响面

| 风险 | 说明 | 当前影响 |
| :--- | :--- | :--- |
| 存在性泄露 | 上传者得知「相同内容已被他人上传」并拿到他人 `video_id` | 低：内容本身公开 |
| 归属错位 | 上传者以为「上传成功」，实际拿到的是他人资产，无管理权 | 低：系统当前无删除/管理接口 |
| 引用悬空 | 原作者删除资产后，秒传复用者失效 | 暂无：无删除接口 |
| 私密内容失效 | 若未来引入「仅自己可见」视频，秒传会绕过可见性 | **触发条件** |

### 4. 处置选项

- **选项 A（推荐）：Accept，记录触发条件。** 保持现状；在引入下列任一能力前必须重新设计：(1) 私密 / 仅自己可见视频；(2) 删除视频接口；(3) 按归属的播放鉴权。
- **选项 B：改为 owner-scoped 去重。** 索引改为 `(owner_uid, sha256) WHERE status = 4`。牺牲跨用户去重收益，换取归属清晰。
- **选项 C：保留全局去重 + 引用计数。** 为删除场景预留，当前过度设计。

### 5. 验收标准（触发条件成立时的重设计门槛）

- [ ] **AC-1**：引入私密视频时，秒传查询增加可见性过滤，且单测覆盖「他人私密 READY 视频不可被秒传命中」。
- [ ] **AC-2**：引入删除接口时，存在引用计数或等价机制，单测覆盖「被秒传引用的资产删除后复用者仍可播放或得到明确错误」。

### 6. 关联

[BUG-002](bugs/BUG-002-vod-complete-upload-missing-ownership-check.md)（真正给出他人写权限的是该缺陷，非本条） · [08 §1](08-production-evolution-and-benchmarking.md) · [REQ-1.3](delivery/phase-1/REQ-1.3-vod-pipeline.md)

---

## DT-007：sqlc 生成物存在但零服务引用

> 来源：阶段 3 精读。

### 1. 现象与证据

[02 技术栈](02-tech-stack.md) §2 声明：

> 数据库访问：`gorm` + `sqlc` —— `media-vod`/`live-ctrl` 常规 CRUD 用 `gorm`；`interact` 礼物流水/高频查询用 `sqlc`。

实际：

- `sqlc.yaml` 配置完整，`pkg/db/sqlc/` 下生成了 `vod.sql.go` / `live.sql.go` / `billing.sql.go` / `models.go` / `querier.go`；
- 全仓库 **无任何服务 import `pkg/db/sqlc` 或 gorm**；唯一引用是 `pkg/db/schema_test.go:84` 的编译期形状断言；
- `media-vod`（`pg_vod_repo.go`）、`live-ctrl`（`pg_live_repo.go`）、`interact`（`gift_ledger_consumer.go`）全部手写 pgx SQL。

### 2. 设计意图分析

sqlc 链路在 REQ-1.2 搭骨架时建立，意图是「查询集中定义、类型安全生成」。后续各服务的 repo 在实现时选择了手写 SQL——可能因为事务编排（`FOR UPDATE` + 多语句）与 sqlc 的单查询模型不贴合，或团队更习惯直接写 SQL。生成物因此停留在「编译通过」状态。

### 3. 风险与影响面

- **双重真相**：`migrations/queries/*.sql` 的查询与 repo 中手写 SQL 可能语义漂移，读者不知以哪个为准。
- **维护负担**：`make proto` 之外的 sqlc 再生成步骤无人执行，`models.go` 与迁移脚本可能脱节（目前有 `schema_test.go` 兜底）。
- **文档误导**：新人按 `02` 预期去找 gorm/sqlc 用法，找不到。

### 4. 处置选项

- **选项 A（推荐）：Accept + 修正文档。** 承认「repo 手写 pgx SQL，sqlc 仅用于 schema 形状校验」的现状；删除 `02` 中的 gorm/sqlc 使用边界表述，或改为「sqlc 作为可选的查询生成工具」。
- **选项 B：真正落地 sqlc。** 把高频简单查询（`GetVideo`、`ListVideos`、`FindReadyBySHA256`）迁到 `pkg/db/sqlc`，事务类保留手写。收益是部分类型安全，成本是一次性迁移。
- **选项 C：移除 sqlc。** 删除 `sqlc.yaml`、`migrations/queries`、`pkg/db/sqlc`，减少认知负担；但失去 schema 形状测试。

### 5. 验收标准（选项 A）

- [ ] **AC-1**：`02` 文档的数据访问层表述与实际一致。
- [ ] **AC-2**：`sqlc.yaml` 头部或 `pkg/db/README` 注明生成物的实际用途（schema 形状校验）。

### 6. 关联

[DT-001](#dt-001前端-ts-契约类型手写维护未纳入-buf-生成链)（同类：文档承诺的生成链未落地） · [REQ-1.2](delivery/phase-1/REQ-1.2-postgres-schema.md)

---

## 附录 A：BFF 对外契约信任边界总表

精读 DT-003 时沉淀的字段级信任模型，供后续新增接口时对照：

| 字段类别 | 示例 | 来源 | 服务端是否二次校验 | 依据 |
| :--- | :--- | :--- | :--- | :--- |
| **身份 / 授权** | `owner_uid`、`user_uid` | JWT claims 派生（`callerUID`） | 是（中间件验签 + 业务层授权） | `bff.go:73-78` |
| **幂等键** | `idempotency_key` | 客户端生成 | 是（Redis 原子去重） | `interact/biz/wallet.go` |
| **业务输入** | `title`、`content`、`gift_id`、`quantity` | 客户端 | 是（参数校验 + 内容审核 + 账务校验） | `pkg/moderation`、`interact` |
| **环境能力声明** | `hevc_supported` | 客户端探测 | 部分（与服务端灰度策略取逻辑与） | `bff.go:66-71` |
| **网络位置声明** | `region`、`isp` | 客户端 | **否**（DT-003） | `gslb.go:240-241` |
| **资源标识** | `video_id`、`room_id` | 客户端 | 是（存在性 + 归属校验） | 各领域 biz；**例外见 BUG-002（`CompleteUpload` 未校验归属）** |
| **计价参数** | `unit_price_cents` | 客户端 | **否**（BUG-004） | `bff.go:632`、`wallet.go:91-98` |

> **新增接口自检**：凡新字段落入「身份/授权」或「资源标识」类，**必须**服务端派生或校验；落入「环境/位置声明」类，需在评审中显式说明伪造后果与兜底手段。

## 附录 B：未纳入本台账的相邻观察

以下事项在精读中被提及，但性质不属于「设计权衡」，建议另行跟踪，避免与本台账混淆：

| 观察 | 性质 | 建议归属 |
| :--- | :--- | :--- |
| CI 中 `buf breaking ... \|\| true` 吞掉退出码，破坏性变更红线未生效 | 工程缺陷 | 建议立 `BUG-XXX` 或并入 REQ-1.1 回归 |
| `bff-web` 手工装配，未使用 wire（其余 7 服务均有 `wire_gen.go`） | 规范一致性偏差 | 建议并入 03 规范评审 |
| 各服务默认端口与 BFF 期望下游端口不一致（gslb `:9005` vs 期望 `9003`；interact `:9003` vs 期望 `9005`；bff `:8000` vs vite 代理 `18080`） | 本地开发体验问题 | 建议补统一 `.env` 样例或启动脚本 |
| `callerUID` 在 JWT 缺失时回落 `"guest"`，写操作归属 guest | 需确认是否符合预期 | 建议评审确认（游客可写是否为有意设计） |

---

## 维护约定

1. **编号递增**：新条目使用 `DT-XXX`，不复用已占用编号。
2. **必填结构**：现象与证据（含 `file:line`）→ 设计意图分析 → 风险与影响面 → 处置选项 → 推荐决策 → 验收标准 → 关联文档。**证据必须可追溯到具体代码行**，禁止只写结论。
3. **状态流转**：`待评审 → 已接受(Accept) / 已排期(Plan) / 修复中(Fix) → 已关闭(Closed)`。被接受的条目**保留不删**，并在总表标注接受理由与重新评审的触发条件。
4. **与其他台账联动**：DT 转为实际修复工作时，创建对应 `REQ-X.Y` 交付文档并双向链接；若评审认定属缺陷，转 `BUG-XXX`。
5. **修正优先于追加**：若后续精读推翻本文档某条结论（例如 DT-002 的「纯技术债」定性已被测试证据修正），**直接修订原文并保留修正说明**，不另开重复条目。
6. **正文与索引分离（自 DT-006 起）**：由分阶段代码评审（[12](12-code-reading-roadmap-and-stage-review.md)）产生的条目，其七段式正文写入对应阶段评审文档（`docs/13~18`），本文档总表登记编号、标题、类别、影响面、建议处置、状态与链接。**编号全局唯一、状态只在本表维护**，阶段文档不得单独变更状态。
