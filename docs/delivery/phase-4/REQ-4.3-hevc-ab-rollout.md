# REQ-4.3：Web 端 H.265/HEVC 硬解能力探测与灰度下发

- **所属阶段**：阶段 4（全链路 QoE、GPU 降本与 10万+ 并发压测上线）
- **关联主文档**：[03 微服务边界规范](../../03-service-boundaries-and-specs.md) / [04 版权与 Web 兼容规范](../../04-drm-security-and-cdn.md) / [06 研发路线图](../../06-local-dev-and-roadmap.md)
- **状态**：已验收（`deepseek-harness` ACP `91df228a` 开发，Antigravity 审查验收）
- **Git Commit**：`feat(req-4.3): implement HEVC hardware probe and hot-configurable BFF gray rollout`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
在 200 Gbps 峰值下行带宽下，对支持硬件解码 H.265 (HEVC) 的现代浏览器（Safari、Chrome/Edge 新版）优先下发 H.265 码流，可节省 **30%+ CDN 带宽费用**；同时必须支持通过 Nacos / `HotConfigStore` 热控制灰度比例与紧急降级开关（一键回切 100% H.264 兜底）。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：在 `web/packages/player-sdk/src/hevc-probe.ts` 实现 `probeHevcHardwareSupport`：
  - 基于注入或标准 `MediaCapabilities.decodingInfo()` 探测 `video/mp4; codecs="hvc1.1.6.L120.90"`（1080p@60fps / 4K），仅当 `supported === true && powerEfficient === true` 时判定为支持硬件解码（避免纯软解耗电发热）；
  - 当浏览器不支持 `MediaCapabilities` 时安全降级返回 `{ hevcSupported: false, reason: ... }` 并导出结果用于传参 `bff-web` 与 `QoeReporter`。
- [ ] **AC-2**：`app/bff-web` 接入 `pkg/config.HotConfigStore` 热配置 `"bff.hevc.policy"`（`enabled: bool`、`gray_rate: 0..100`、`kill_switch: bool`）：
  - `HotConfigStore` 更新后毫秒级热生效；`kill_switch=true` 或 `enabled=false` 时强制返回 `hevc_enabled=false` 并下发 H.264 码流；
  - `GetVodPlayback` 与 `EnterLiveRoom` 结合 `req.HevcSupported && policy.Allowed(uid)` 决定是否向 `gslb-cdn` 请求 H.265 线路并输出灰度统计指标（带宽节省估算比例）。
- [ ] **AC-3**：完善 Go 端（热更新灰度、kill-switch 瞬间全量降级 H.264、按 UID 稳定分桶）与 Web 端（`MediaCapabilities` 硬解 vs 软解识别、异常降级）单测，并通过全库回归。

### 1.3 架构边界与红线约束
- **MUST DO**：灰度与紧急降级开关必须支持运行期热生效（无需重启）；`powerEfficient === false`（纯软解）不得开启 H.265。
- **MUST NOT**：不得破坏已有 `NewBffUsecase` 接口向后兼容性。

---

## 2. 方案设计（Technical Design）

### 2.1 协同链路
```text
Web Player 启动 -> probeHevcHardwareSupport() [MediaCapabilities.decodingInfo]
  └── hevc_supported=true/false -> 请求 bff-web (GetVodPlayback / EnterLiveRoom)
        └── bff-web 订阅 HotConfigStore("bff.hevc.policy")
              ├── kill_switch=true -> 强制 H.264
              └── FNV-1a(uid)%100 < gray_rate -> gslb-cdn(hevc_supported=true)
```

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单（由 `deepseek-harness` 会话 `91df228a-ca3c-4e0c-955a-49625c3f527f` 交付）
- `app/bff-web/internal/biz/{bff,hevc_policy,hevc_test}.go`：实现热更新 `"bff.hevc.policy"`（`Enabled` / `GrayRate` / `KillSwitch`）、FNV-1a UID 稳定分桶、非法配置回滚及 30% 带宽节省估算模型 `EstimateHEVCBandwidthSaving`。
- `web/packages/player-sdk/src/{hevc-probe,index}.ts` & `test/hevc-probe.test.ts`：实现 `probeHevcHardwareSupport`（严格校验 `supported && powerEfficient`，拒绝纯软解与 API 缺失安全降级）及 `selectPreferredCodec`。

### 3.2 代码审查结论
- `NewBffUsecase` 保持向后兼容；`KillSwitch` 秒级一键回切 H.264；纯软解设备不会触发 H.265 下发。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试与回归测试结果
- `golangci-lint run ./...`：`0 issues.`。
- `go test -race ./...`：全库 22 个 Go 测试包全部 PASS。
- `cd web && npm run typecheck && npm test`：19 suites / 116 tests 全部 PASS（含 10 个 `hevc-probe` 用例）。

### 4.2 验收结论
AC-1 ~ AC-3 全部满足，予以验收通过。
