# REQ-1.5：Web 统一播放器 SDK（Shaka / mpegts.js / hls.js）

- **所属阶段**：阶段 1（工程骨架 + 点播与常规直播 MVP 闭环）
- **关联主文档**：[04 版权与 Web 兼容规范](../../04-drm-security-and-cdn.md) / [06 研发路线图](../../06-local-dev-and-roadmap.md) / [07 UI 设计规范](../../07-ui-design-spec.md)
- **状态**：已验收（`deepseek-harness` ACP `6bef27c7` 开发，Antigravity 审查验收）
- **Git Commit**：`feat(req-1.5): implement unified Web player SDK via deepseek-harness`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
Web 全端（PC Chrome/Edge/Firefox、Android H5、macOS/iOS Safari）对流媒体协议和 DRM 存在显著差异（如 iOS Safari 不支持传统 HTTP-FLV 且点播使用 HLS + FairPlay，PC 直播低延迟优先 HTTP-FLV `mpegts.js`）。需在 `web/packages/player-sdk` 中封装一层强类型统一的 `UnifiedMediaPlayer`，对外屏蔽内核差异。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：初始化 `web/` TypeScript 工程与单元测试运行脚本（`npm test`、`npm run typecheck`）。
- [ ] **AC-2**：实现终端/浏览器环境探测与内核路由矩阵 `selectPlayerKernel(env, streamKind, capabilities)`：
  - 点播（VOD）：PC/Android 优先 `shaka` (DASH `.mpd`)，iOS Safari 优先 `shaka` / 原生 HLS (`.m3u8`)；
  - 直播（Live）：PC Chrome/Edge/Firefox 优先 `mpegts` (`HTTP-FLV`) 或 `hls` (`LL-HLS`)；iOS/macOS Safari 强制 `hls` / 原生 HLS（禁止选择 `mpegts`）。
- [ ] **AC-3**：实现 `UnifiedMediaPlayer` 状态机（`idle -> loading -> playing -> paused -> buffering -> switching -> error -> destroyed`），支持内核适配器插件接口（`KernelAdapter`）、清晰度切换、错误事件派发与销毁清理。
- [ ] **AC-4**：实现符合 `docs/07-ui-design-spec.md` 的播放器容器 Z-Index 规范常量（`z-10` 视频层 ~ `z-60` 浮层）与控件自动隐藏（3s 无操作）状态控制器 `PlayerUIController`。
- [ ] **AC-5**：具备完整单元测试（内核路由全排列、状态机、UI 自动隐藏定时器、错误恢复）并通过 TypeScript 类型检查与回归测试。

### 1.3 架构边界与红线约束
- **MUST DO**：严格禁止依赖全局 DOM 才能跑单测（内核适配器通过接口注入，便于 Node/Vitest 独立单测）；iOS Safari 绝不路由到 `mpegts.js`；遵循 `docs/07` 6 层 Z-Index 约定与 `prefers-reduced-motion` 支持。
- **MUST NOT**：严禁使用已废弃的 `flv.js`；严禁在 SDK 中硬编码生产 CDN 域名或密钥。

---

## 2. 方案设计（Technical Design）

### 2.1 目录结构
```text
web/
├── package.json
├── tsconfig.json
└── packages/
    └── player-sdk/
        ├── src/
        │   ├── index.ts
        │   ├── types.ts              # 协议类型、Z-Index 常量、状态机与事件定义
        │   ├── matrix.ts             # 浏览器能力探测与内核路由矩阵
        │   ├── adapters.ts           # Shaka / mpegts.js / hls.js 抽象适配器接口与工厂
        │   ├── ui-controller.ts      # 控件显隐、3s 自动隐藏、清晰度切换 Loading 状态
        │   └── player.ts             # UnifiedMediaPlayer 主类
        └── test/
            └── player-sdk.test.ts    # 全面单测
```

### 2.2 核心接口契约
- `detectBrowserPlatform(userAgent, maxTouchPoints)` -> `'pc-chromium' | 'pc-firefox' | 'safari-macos' | 'safari-ios' | 'android-webview'`
- `selectPlayerKernel(platform, mode: 'vod' | 'live', availableFormats)` -> `{ kernel: 'shaka' | 'mpegts' | 'hls' | 'native-hls', format: 'dash' | 'flv' | 'hls', drmSystem: 'widevine' | 'fairplay' | 'none' }`
- `UnifiedMediaPlayer`：`load(source)`、`play()`、`pause()`、`switchQuality(quality)`、`destroy()`、`on(event, listener)`。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单（由 `deepseek-harness` 会话 `6bef27c7-a157-4537-a00d-266d9f4a5cb8` 交付）
- `web/package.json`、`web/tsconfig.json`、`web/package-lock.json`、`web/.gitignore`：初始化 TypeScript 5.9 + Node 24 原生测试工程（同时在 `web/.gitignore` 中显式放行 `*.ts` 并忽略 `node_modules/` 与 `.npm-tmp/`）。
- `web/packages/player-sdk/src/types.ts`：播放器 8 态状态机与转移矩阵、错误码 `PlayerSDKError`、及对齐 `docs/07` 第 3 节的 6 层 `Z_INDEX`（`z-10` ~ `z-60`）。
- `web/packages/player-sdk/src/matrix.ts`：全平台环境探测（含 iPadOS touch 识别、iOS WebKit 识别）与协议路由矩阵 `selectPlayerKernel`（Safari 严禁路由到 `mpegts`）。
- `web/packages/player-sdk/src/adapters.ts`：无 DOM 强耦合的 `KernelAdapter` / `KernelDriver` 抽象与 Shaka / mpegts.js / hls.js / Native HLS 适配器实现。
- `web/packages/player-sdk/src/ui-controller.ts`：`PlayerUIController`（3 秒无操作自动隐藏、清晰度/线路切换 Loading 锁定、`prefers-reduced-motion` 支持）。
- `web/packages/player-sdk/src/player.ts` & `src/index.ts`：`UnifiedMediaPlayer` 主类与重试切线、状态广播、销毁清理。
- `web/packages/player-sdk/test/player-sdk.test.ts`：覆盖 6 大测试套件共 48 个测试用例。

### 3.2 代码审查结论
- 无 `flv.js` 违规依赖、无硬编码生产域名、无全局变量/定时器泄漏，Z-Index 层级与浏览器兼容矩阵完全符合 `docs/04` 与 `docs/07` 规范。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `cd web && npm run typecheck`：`tsc -p tsconfig.json --noEmit` 通过（0 错误）。
- `cd web && npm test`：6 suites / 48 tests 全部 PASS（0 fail，耗时 87ms）。

### 4.2 回归测试结果
- `go test -race ./...`：Go 全库 9 个测试包全部 PASS。

### 4.3 验收结论
AC-1 ~ AC-5 全部满足，阶段 1 全部闭环验收通过。
