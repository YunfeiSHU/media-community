# REQ-2.4：Web 前端 Canvas 高性能弹幕引擎与礼物特效队列

- **所属阶段**：阶段 2（超低延迟连麦 + 高并发弹幕与礼物系统）
- **关联主文档**：[01 架构设计](../../01-architecture.md) / [02 技术栈选型](../../02-tech-stack.md) / [07 UI 设计规范](../../07-ui-design-spec.md)
- **状态**：已验收（`deepseek-harness` ACP `267ec1a6` 开发，Antigravity 审查验收）
- **Git Commit**：`feat(req-2.4): add Canvas danmaku engine and GiftEffectQueue via deepseek-harness`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
根据 `docs/02` 避坑红线与 `docs/07` 堆叠规范，10万+ 在线热门房间严禁使用 DOM 节点渲染弹幕，否则重排会瞬间卡死移动端 H5。需在 `web/packages/danmaku-engine` 中构建基于 Canvas 2D 抽象画布的高性能弹幕轨道调度器与礼物连击特效队列。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：实现 `CanvasDanmakuEngine`（对应 `z-30` 层，`pointer-events: none`）：
  - 支持滚动（scroll）与顶部（top）轨道碰撞检测与无重叠分配（默认覆盖视口上方 `35% ~ 50%` 区域）；
  - **高并发内存与队列上限保护**：有界待发队列（如上限 200 条）与同屏轨道渲染上限，超出时按优先级/丢弃策略平滑丢弃普通弹幕（付费/VIP 弹幕优先保留），避免内存泄漏与掉帧；
  - 支持不透明度、字体大小、区域占比、一键清屏与 `pause()`/`resume()`/`step(nowMs)` 确定性驱动；
  - 使用抽象 `CanvasRenderingContextLike` 接口，无需真实浏览器 DOM 即可全覆盖单元测试。
- [ ] **AC-2**：实现 `GiftEffectQueue`（对应 `z-40` 层）：
  - 支持同送礼人同礼物连击合并（Combo 计数与倒计时刷新，如 `x1 -> x5`）；
  - 支持最大并发展示槽位（如同时最多 3 条横幅 + 1 个全屏高价值特效排队）；
  - **强制支持 `prefers-reduced-motion`**：开启减弱动效或用户关闭特效时，跳过粒子/飞入动画仅展示静态横幅或跳过全屏特效。
- [ ] **AC-3**：遵循 `docs/07-ui-design-spec.md` 与 `design-system/media-platform/tokens.css` 视觉规范（默认弹幕字色 `#F8FAFC`、描边对比度、礼物强调色 `#E11D48` / `#06B6D4`、`tabular-nums` 连击数字标记）。
- [ ] **AC-4**：编写完整单元测试并通过 `npm run typecheck`、`npm test` 及 Go 回归测试。

### 1.3 架构边界与红线约束
- **MUST DO**：严禁创建 DOM 弹幕节点；`CanvasDanmakuEngine` 必须具备队列上限与对象清理机制；礼物数字使用 `tabular-nums` 防抖动标识。
- **MUST NOT**：严禁在单测中强依赖浏览器 `window` / `document` 才能执行。

---

## 2. 方案设计（Technical Design）

### 2.1 包结构
```text
web/packages/danmaku-engine/
├── src/
│   ├── index.ts
│   ├── danmaku-engine.ts   # CanvasDanmakuEngine + 轨道碰撞算法 + 优先级丢弃队列
│   └── gift-queue.ts       # GiftEffectQueue + Combo 连击合并 + reduced-motion 策略
└── test/
    └── danmaku-gift.test.ts
```

### 2.2 核心算法设计
- **滚动弹幕无碰撞分配**：轨道数 `trackCount = floor((viewportHeight * areaRatio) / lineHeight)`。某轨道上一条弹幕右边缘已完全离开屏幕右边界（`prevRight <= viewportWidth - gap`）且当前新弹幕追尾时间不与前一条发生交叉，即分配该轨道。
- **连击聚合 key**：`${senderUid}:${giftId}` 在活跃窗口内累加 `comboCount` 并重置停留倒计时。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单（由 `deepseek-harness` 会话 `267ec1a6-7e62-42e2-84ba-ce11e8763085` 交付）
- `web/packages/danmaku-engine/src/danmaku-engine.ts`：基于 `CanvasRenderingContextLike` 抽象的 `CanvasDanmakuEngine`（`z-30`、`pointerEvents: 'none'`、默认 0.35~0.50 覆盖率、滚动防追尾碰撞 + 顶部轨道调度、200 有界队列优先保 VIP/付费弹幕）。
- `web/packages/danmaku-engine/src/gift-queue.ts`：`GiftEffectQueue`（`z-40`、`#E11D48`/`#06B6D4`、`tabularNums: true`、同人同礼连击聚合、3 横幅 + 1 全屏并发限制、`reducedMotion` 静态降级）。
- `web/packages/danmaku-engine/src/index.ts` & `test/danmaku-gift.test.ts`：统一导出与 13 个核心单元测试用例。

### 3.2 代码审查结论
- 零 DOM 节点堆叠弹幕，严格遵循 `docs/02` 避坑红线与 `docs/07` 视觉规范；全量 81 个 Web 测试与 TypeScript 类型检查全部通过。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `cd web && npm run typecheck`：`tsc -p tsconfig.json --noEmit` 通过（0 错误）。
- `cd web && npm test`：11 suites / 81 tests 全部 PASS（`CanvasDanmakuEngine` 8 用例 + `GiftEffectQueue` 5 用例 + 阶段 1/2 回归 68 用例）。

### 4.2 验收结论
AC-1 ~ AC-4 全部满足，阶段 2 全部闭环验收通过。
