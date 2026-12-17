# REQ-3.3：`gslb-cdn` 多云 CDN 签名、Nacos 热权重与前端自动切流

- **所属阶段**：阶段 3（严格版权保护 + 多云 CDN 智能调度 + 审核合规）
- **关联主文档**：[01 架构设计](../../01-architecture.md) / [03 微服务边界规范](../../03-service-boundaries-and-specs.md) / [04 版权与 Web 兼容规范](../../04-drm-security-and-cdn.md)
- **状态**：已验收（`deepseek-harness` ACP `01779504` 开发，Antigravity 审查验收）
- **Git Commit**：`feat(req-3.3): implement pkg/cdn, gslb-cdn hot-weighted routing and Web CDN failover`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
200 Gbps 峰值带宽下，单一 CDN 厂商区域故障或劫持会造成大面积黑屏。需在后端建设 `pkg/cdn` 多云防盗链签名器与 `app/gslb-cdn` 智能调度微服务（支持 Nacos/HotConfigStore 权重热生效与 QoE 健康度自动摘除），并在前端 `web/packages/player-sdk` 落地 **主/备 CDN 自动故障切换（5s 内恢复）与静默续签**。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：新建 `pkg/cdn/` 多云防盗链签名抽象 `Signer` 及至少 2 家厂商风格签名实现（如 `TypeASigner` 阿里云风格 `?auth_key=ts-rand-uid-md5` 与 `TypeCSigner` 腾讯云风格 `/<hex_ts>/<md5>/<path>`），短时效 5~15 分钟，绑定路径/过期时间戳/随机盐/UID。
- [ ] **AC-2**：新建 `app/gslb-cdn/`（Kratos 四层结构 + `wire` 注入），实现 `DispatchStream`（结合 `Region/ISP` + `HotConfigStore` 热权重表 + `UpdateCdnHealth` 健康状态，每次至少返回主/备 2 条不同 CDN 厂商的签名 URL，并给出 `refresh_before_unix`）；当全部厂商均降级时返回 `ERROR_REASON_CDN_UNAVAILABLE` (503) 或兜底保护策略。
- [ ] **AC-3**：`gslb-cdn` 实现 `UpdateCdnHealth`：当某厂商在某大区 `degraded=true` 或 `stall_rate > 0.05` / `error_rate > 0.02` 时自动下调权重/摘除，并通过 `HotConfigStore` 毫秒级热生效。
- [ ] **AC-4**：在 `web/packages/player-sdk/src/cdn-failover.ts` 实现 `CdnFailoverController`（协同 `UnifiedMediaPlayer` 与 `PlayerUIController`）：
  - 首帧超时（`> 4s`）、连续 2 个分片失败或遇到 `403/5xx` 时自动无缝切换至备用 CDN 线路并触发 `onSwitch` 事件（用于上报 `qoe-ingest`）；
  - 观看接近签名过期（剩余 `<= 2 分钟`）时静默调用 `onRefreshLines` 续签新 URL 避免中途断流。
- [ ] **AC-5**：完善前后端单元测试与全库回归验证。

### 1.3 架构边界与红线约束
- **MUST DO**：严禁在代码或配置中硬编码真实生产 `AuthKey` 或写死单家 CDN 域名；所有签名密钥通过注入配置传入且不打明文日志。
- **MUST NOT**：`gslb-cdn` 严禁直连业务数据库。

---

## 2. 方案设计（Technical Design）

### 2.1 包与服务设计
```text
pkg/cdn/
├── signer.go        # Signer 接口、TypeASigner、TypeCSigner、Registry
└── signer_test.go
app/gslb-cdn/
├── cmd/gslb-cdn/{main,wire,wire_gen}.go
├── internal/
│   ├── server/grpc.go
│   ├── service/gslb.go
│   ├── biz/{gslb,gslb_test}.go  # HotConfigStore 权重表 + 健康度评分 + 主备至少2家选路
│   └── data/gslb_store.go       # HealthStateStore + Nacos/HotConfigStore 初始路由表
web/packages/player-sdk/src/
└── cdn-failover.ts              # 首帧4s超时/连续2次失败/403/5xx自动切备线 + 2min静默续签
```

### 2.2 调度打分公式
- 过滤健康或降权但作为最后兜底的厂商；
- 综合分 = `EffectiveWeight * (regionMatch ? 1.5 : 1.0) * (ispMatch ? 1.2 : 1.0) * (degraded ? 0.01 : 1.0)`；
- 按降序选出不同 Provider 的前 N 条（默认至少 2 条）签名后返回。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单（由 `deepseek-harness` 会话 `01779504-4865-4022-88f2-560adfbbe126` 交付）
- `pkg/cdn/signer.go` & `signer_test.go`：实现防硬编码密钥注入的 `TypeASigner`（阿里云 Type-A 签名）与 `TypeCSigner`（腾讯云 Type-C 签名），绑定路径/过期时间/随机盐/UID，使用 `crypto/subtle` 恒定时间验签。
- `app/gslb-cdn/`：新增 Kratos 四层结构微服务（含 `wire_gen.go`），订阅 `HotConfigStore` `"gslb.providers"` 路由权重表，支持 Region/ISP 加权与 `UpdateCdnHealth` 阈值自动摘除（卡顿 `>5%` / 错误 `>2%`），返回主/备至少 2 家签名线路及 `refresh_before_unix`。
- `web/packages/player-sdk/src/cdn-failover.ts`、`src/index.ts` & `test/cdn-failover.test.ts`：实现 `CdnFailoverController`（4s 首帧超时、连续 2 次失败、403/5xx 自动切备线、过期前 2 分钟静默续签及联动 `PlayerUIController.setRouteLoading`）。

### 3.2 代码审查结论
- 签名密钥全部通过配置注入并防空校验；`HotConfigStore` 校验非法配置自动回滚；前后端无硬编码生产域名或密钥。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试与回归测试结果
- `golangci-lint run ./...`：`0 issues.`。
- `go test -race ./...`：全库 16 个 Go 测试包（含 `pkg/cdn`、`app/gslb-cdn/internal/biz`）全部 PASS。
- `cd web && npm run typecheck && npm test`：16 suites / 101 tests 全部 PASS。

### 4.2 验收结论
AC-1 ~ AC-5 全部满足，予以验收通过。
