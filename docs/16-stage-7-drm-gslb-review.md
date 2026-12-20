# 16. 阶段评审：版权保护、多云调度与内容审核（DRM → GSLB → 审核 → 双水印）

> **文档定位**：[12 路线图](12-code-reading-roadmap-and-stage-review.md)**阶段 7** 的执行记录与设计评审，条目形式同 [11](11-design-tradeoffs-and-tech-debt.md)。本阶段 `DT-016~017` 正文在此。
>
> - **阶段目标**：读通「PlayToken 签发 → 许可证代理 → CMAF+CBCS 加密产物」与「QoE 健康度 → GSLB 降级 → 多 CDN 签名下发 → 前端自动切流」，以及审核与双水印的信任边界。
> - **状态**：已执行（2026-12-19）。

---

## 本阶段台账总表

| 编号 | 标题 | 类别 | 建议处置 | 状态 |
| :--- | :--- | :--- | :--- | :--- |
| **DT-016** | DRM 全链路为模拟实现（内存 Token、确定性密钥、`vip` 字符串判定、Token 不绑定资源），无生产装配闸门 | 范围边界（已知）+ 授权设计缺口 | Plan（装配闸门 + Token 绑定） | 待评审 |
| **DT-017** | GSLB 健康状态单样本即时翻转，无滞回与恢复 TTL；空 region 回落为全局降级 | 降级策略 / 爆炸半径 | Plan | 待评审 |
| 观察 O-8 | 审核为本地规则引擎（Trie + 帧标签），非 `02`/`08` 描述的云端内容安全 API | 范围简化 | 记录 | 记录 |
| 观察 O-9 | 审计日志经 `SanitizeAuditFields` 脱敏后再输出（`drm.go:169-170`） | 符合 03 §4.4 | Accept | 记录 |
| 观察 O-10 | `AcquireLicense` 先消费一次性 Token 再请求 KMS，KMS 失败即 Token 作废 | fail-closed，代价是用户需重新取 token | Accept | 记录 |
| 关联 | [DT-003](11-design-tradeoffs-and-tech-debt.md) `region`/`isp` 由客户端声明（本阶段 `scoreProvider`/`isDegraded` 为其落点） | 信任边界 | 待评审 | 待评审 |

---

## DT-016：DRM 全链路为模拟实现且无生产装配闸门，PlayToken 未绑定资源

### 1. 现象与证据

#### 1.1 装配固定为内存 + 模拟 KMS

```go
// app/drm-license/cmd/drm-license/wire.go:16-18
data.NewMemoryPlayTokenStore,
wire.Bind(new(biz.PlayTokenStore), new(*data.MemoryPlayTokenStore)),
data.NewLocalKMSClient,
```

与 `media-vod` / `live-ctrl` / `interact` / `qoe-ingest` 的 `factory.go`「环境变量驱动双模式」不同，`drm-license` **没有真实中间件装配路径**（无 Redis Token 存储、无商用 KMS 适配器）。

#### 1.2 内容密钥由 `video_id` 确定性派生

```go
// app/drm-license/internal/data/kms_repo.go:128-129
keyID := sha256.Sum256([]byte("drm-key-id:" + videoID))
contentKey := sha256.Sum256([]byte("drm-content-key:" + videoID))
```

知道 `video_id` 即可复算密钥；对 CMAF+CBCS 产物而言这等同于明文。

#### 1.3 VIP 判定基于 ID 子串

```go
// app/drm-license/internal/biz/drm.go:182-185
func requiresVIP(videoID string) bool {
    return strings.Contains(strings.ToLower(videoID), "vip")
}
```

#### 1.4 一次性 Token 未绑定资源（授权设计缺口）

```go
// drm.go:109  签发：只保存 token 本身，未记录 video_id / user_uid
if err := uc.tokens.SaveOneTimeToken(ctx, token, ttl); err != nil { ... }

// drm.go:142-150  消费：按请求中任意 video_id 换许可证
consumed, err := uc.tokens.ConsumeOneTimeToken(ctx, req.GetPlayToken())
...
license, keyID, err := uc.kms.RequestLicense(ctx, req.GetScheme(), req.GetVideoId(), req.GetChallenge())
```

`IssuePlayToken` 对含 `vip` 的视频要求 `IsVip`（`:85-94`），但 `AcquireLicense` 只校验 token 有效，**不校验 token 是否为该 `video_id` 签发**。非 VIP 用户可为任意免费视频取得 token，再用于 VIP 视频的许可证请求。

### 2. 设计意图分析

`docs/08` 开篇已明确「暂不包含商业 DRM KMS（Widevine/FairPlay）实体接入」，模拟实现是**有意的范围边界**，本条不对此追责。问题在于：(1) 模拟路径没有闸门，与其它服务的双模式装配不一致，生产环境没有「未配置真实 KMS 即拒绝启动」的保护；(2) 1.4 的 Token 绑定缺失是**授权模型层面的缺口**，接入真实 KMS 后会原样暴露——它不是模拟带来的，而是真实逻辑。

### 3. 风险与影响面

| 风险 | 当前（模拟 KMS） | 接入真实 KMS 后 |
| :--- | :--- | :--- |
| 密钥可复算 | 演示环境无实际损失 | 若派生逻辑被沿用，等同无加密 |
| Token 不绑定资源 | 许可证本就对所有人发放，无差异 | **非 VIP 可获取 VIP 内容许可证**（越权） |
| Token 表进程内 | 多副本下 token 跨 Pod 失败（见 DT-015） | 同左 |
| 无装配闸门 | — | 漏配 KMS 时静默降级为模拟实现而非启动失败 |

### 4. 处置选项

- **选项 A（推荐）：闸门 + 绑定，两步走。**
  1. **装配闸门**：新增 `DRM_KMS_MODE=local|real`；`real` 下未配置商用 KMS 端点/凭据即启动失败；`local` 仅允许 `APP_ENV=local` 或显式 `DRM_INSECURE_LOCAL=true`。同时提供 `PlayTokenStore` 的 Redis 实现（与 DT-015 共用）。
  2. **Token 绑定资源**：`SaveOneTimeToken` 改为 `SaveOneTimeToken(ctx, token, videoID, userUID, ttl)`（或存储值为 `{video_id,user_uid}` 的哈希）；`AcquireLicense` 消费时校验 `video_id` 与 `user_uid` 匹配，不匹配返回 `DRM_FORBIDDEN` 并审计。
  3. **VIP 判定数据化**：`requiresVIP` 改为读取 `media-vod` 的媒资属性（新增 `vod.v1.VideoAsset.vip_required` 或查询接口），不再依赖 ID 子串。
- **选项 B：仅做闸门。** 绑定缺口留到接入真实 KMS 时再修，风险是届时容易遗漏。
- **选项 C：Accept。** 与 04 文档对 DRM 的承诺不符，不建议。

### 5. 验收标准

- [ ] **AC-1**：`DRM_KMS_MODE=real` 且 KMS 未配置时服务启动失败；`local` 模式在非本地环境需显式开关。
- [ ] **AC-2**：为视频 X 签发的 token 用于视频 Y 的许可证请求时返回 `DRM_FORBIDDEN`，审计记录 `reason=token_resource_mismatch`。
- [ ] **AC-3**：非 VIP 用户无法通过「免费视频 token → VIP 视频许可证」路径取得许可证（新增集成测试）。
- [ ] **AC-4**：VIP 判定不再依赖 `video_id` 子串（删除 `requiresVIP` 的字符串匹配实现）。
- [ ] **AC-5**：`go test ./app/drm-license/...` 全绿；`buf breaking` 通过。

### 6. 关联

[04 DRM 与 CDN](04-drm-security-and-cdn.md) · [08 范围边界](08-production-evolution-and-benchmarking.md) · [REQ-3.1](delivery/phase-3/REQ-3.1-drm-cbcs.md) · [DT-015](15-stage-6-interact-review.md)

---

## DT-017：GSLB 健康状态单样本即时翻转，无滞回与恢复 TTL

### 1. 现象与证据

```go
// app/gslb-cdn/internal/biz/gslb.go:325-364
func (uc *GslbUsecase) UpdateCdnHealth(_ context.Context, req *gslbv1.UpdateCdnHealthRequest) (...) {
    provider := strings.TrimSpace(req.GetProvider())
    region := strings.TrimSpace(req.GetRegion())
    if region == "" {
        region = globalHealthRegionKey           // 空 region → 全局
    }
    degraded, reason := evaluateHealth(req)      // 单次请求即判定
    uc.health.RecordHealthEvent(HealthEvent{..., Degraded: degraded, Reason: reason})
    return &gslbv1.UpdateCdnHealthResponse{Accepted: true}, nil
}

func evaluateHealth(req *gslbv1.UpdateCdnHealthRequest) (bool, string) {
    switch {
    case req.GetDegraded():                           return true, degradeReasonFlag
    case req.GetStallRate() > DegradeStallRateThreshold: return true, degradeReasonStall
    case req.GetErrorRate() > DegradeErrorRateThreshold: return true, degradeReasonError
    default:                                          return false, degradeReasonHealthy
    }
}
```

`isDegraded`（`:366-376`）对每次 `DispatchStream` 查表，命中即剔除该 CDN。GSLB 自身不做窗口、不做连续次数、不做最小样本，**完全信任调用方的瞬时判定**；「连续 3 分钟」的滑窗在 `qoe-ingest` 的 `QoeHealthEvaluator`（`qoe.go:66-72`）里实现，GSLB 只是它的执行器。

### 2. 设计意图分析

把 GSLB 设计成「无状态决策执行器」简化了职责边界（`docs/03` 规定它只负责签名与调度），把复杂的健康判定留在 QoE 侧，这在单一调用方、单副本时是干净的分层。两个后果在横向扩展与攻击面下显现：调用方按 Pod 独立判定（DT-015），以及 `region` 来自客户端（DT-003）。

### 3. 风险与影响面

| 风险 | 触发 | 后果 |
| :--- | :--- | :--- |
| **抖动 / 雪崩** | 某线路在阈值附近波动 | 每个样本都在切换剔除/恢复，签名结果频繁变化，客户端缓存与连接被反复打断 |
| **全局误杀** | 健康事件缺少 `region` | 落到 `globalHealthRegionKey`，该 CDN 在**所有地域**被剔除，剩余线路承接全部流量 |
| **伪造降级** | 结合 [BUG-003](bugs/BUG-003-live-webhook-missing-source-auth.md) 同类的内网信任：`UpdateCdnHealth` 为 gRPC 内部接口，无调用方鉴权 | 任意内部调用方可把所有 CDN 标为降级，`DispatchStream` 返回 `CDN_UNAVAILABLE` |
| **跨 Pod 不一致** | 多副本 | 见 DT-015 |

### 4. 处置选项

- **选项 A（推荐）：在 GSLB 存储层加最小滞回。** `RecordHealthEvent` 维护「降级需连续 M 个事件、恢复需连续 K 个事件或超过 TTL」的状态机，并在 `globalHealthRegionKey` 写入时要求调用方显式传 `scope=global`（缺省 region 回落为拒绝而非全局）。
- **选项 B：对 `UpdateCdnHealth` 增加调用方鉴权。** 仅允许 `qoe-ingest` 的服务账号（mTLS 或内部 JWT）。可与 A 并行。
- **选项 C：Accept。** 依赖 QoE 侧的滑窗；在 DT-015 未解决前不建议。

### 5. 验收标准（选项 A）

- [ ] **AC-1**：单次超阈值事件不触发剔除；连续 M 次后剔除；恢复需连续 K 次健康事件。
- [ ] **AC-2**：`region` 为空的健康事件被拒绝或需显式 `scope=global`，不再默认全局。
- [ ] **AC-3**：`TestChaos_QoeTriggersGslbFailoverEndToEnd` 在新的滞回参数下仍通过（必要时调整测试中的样本数）。
- [ ] **AC-4**：`UpdateCdnHealth` 对未授权调用方返回 `UNAUTHORIZED`（若实施选项 B）。

### 6. 关联

[DT-003](11-design-tradeoffs-and-tech-debt.md) · [DT-015](15-stage-6-interact-review.md) · [01 §5.3 自动切流闭环](01-architecture.md) · [REQ-3.3](delivery/phase-3/REQ-3.3-gslb-cdn.md) · [REQ-4.1](delivery/phase-4/REQ-4.1-qoe-autoscale.md)

---

## 附录 A：本阶段覆盖文件与结论

| 环节 | 文件 | 结论 |
| :--- | :--- | :--- |
| PlayToken | `app/drm-license/internal/biz/drm.go:79-129` | 60s 一次性 token；VIP 内容要求 `IsVip`；审计脱敏 |
| 许可证代理 | `drm.go:132-161` | 先消费 token（fail-closed）再请求 KMS；失败即 token 作废 |
| KMS 模拟 | `data/kms_repo.go:128-139` | 密钥由 `video_id` 派生；Widevine/FairPlay 走同一模拟 |
| CDN 签名 | `pkg/cdn/signer.go` | 多云签名器抽象，按 `provider.Name` 选择实现；严禁硬编码单家（03 红线） |
| 调度打分 | `app/gslb-cdn/internal/biz/gslb.go:225-304` | 剔除禁用/降级 → `scoreProvider`（权重 × 地域 × ISP）→ 取前 N 条签名；HEVC 路径选择 |
| 健康状态 | `gslb.go:325-376`、`data/gslb_store.go:197-249` | 内存健康表，单样本即时生效 |
| 热配置 | `pkg/config/hot_config.go` | `config.Watch` 毫秒级生效（CDN 权重、`interact.policy`、`bff.hevc.policy` 共用） |
| 内容审核 | `pkg/moderation/trie.go`、`auditor.go` | 本地规则引擎：Trie 敏感词（支持混淆变体、热替换）+ 帧标签规则；审核失败 fail-closed（视频停留 AUDITING）——**仅限 `SubmitForModeration` 路径；生产转码回调目前无条件自动过审、引擎未接线，见 [BUG-005](bugs/BUG-005-vod-auto-approve-moderation-bypass.md)（2026-12-20 复审核实）** |
| 双水印 | `app/transcode-worker/internal/biz/watermark.go`、`web/packages/player-sdk/src/watermark.ts` | 服务端暗水印种子由 `uid/video/device` 派生；前端明水印漂移 + `MutationObserver` 守护 |
| 前端切流 | `web/packages/player-sdk/src/cdn-failover.ts`、`hevc-probe.ts` | 主备线路自动故障切换；HEVC 硬解能力探测 |

## 附录 B：本阶段沉淀的模式与自检

**模式**
1. **执行器与判定器分离**：GSLB 不做判定，只执行 QoE 侧结论——分层清晰，但需要滞回兜底（DT-017）。
2. **一次性凭证**：Token 消费与业务请求在同一流程内完成，重放即拒绝；但凭证必须绑定资源（DT-016）。
3. **审计先脱敏**：`SanitizeAuditFields` 在写日志前统一掩码，调用方无需逐处处理。

**自检问题**
1. 一个为免费视频签发的 PlayToken 能否用于 VIP 视频？代码里哪一行决定了答案？
2. 某 CDN 在「华东」卡顿率超阈值，哪个 Pod 的决定会生效？另一个 Pod 会怎样？
3. 若健康事件不携带 `region`，影响范围是什么？

## 关联

[11 设计张力台账](11-design-tradeoffs-and-tech-debt.md) · [12 路线图与评审](12-code-reading-roadmap-and-stage-review.md) · [04 DRM 与 CDN](04-drm-security-and-cdn.md) · [docs/delivery/phase-3](delivery/README.md)
