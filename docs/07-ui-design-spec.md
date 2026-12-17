# 07. 前端 UI 设计规范与高保真效果图索引

本文档结合 `design-system/media-platform/` 自动生成的 W3C Design Tokens 与 4 张核心页面高保真效果图，为后续 Figma 精稿设计及前端组件开发提供统一的视觉与交互边界约束。

---

## 1. 高保真效果图资产清单

所有效果图原图存放在 [`design/mockups/`](../design/mockups/) 目录：

| 序号 | 页面 | 效果图文件 | 重点覆盖的架构能力 |
| :--- | :--- | :--- | :--- |
| **01** | PC 端 · 首页发现与直播大厅 | [`01-pc-home-lobby.jpg`](../design/mockups/01-pc-home-lobby.jpg) | 暗黑影院视觉基调、Hero 焦点直播轮播、4K/LIVE 标签体系、4 列自适应卡片网格 |
| **02** | PC 端 · 直播与连麦 PK 房间 | [`02-pc-live-cohost-room.jpg`](../design/mockups/02-pc-live-cohost-room.jpg) | 72/28 双栏剧场、LiveKit 双人分屏 PK 进度条、Canvas 悬浮弹幕、CDN 线路切换、H.265 清晰度、防录屏暗/明水印、礼物栏与申请连麦入口 |
| **03** | PC 端 · 4K 点播影院与选集 | [`03-pc-vod-player.jpg`](../design/mockups/03-pc-vod-player.jpg) | Shaka Player 定制控件、雪碧图悬浮预览、DRM 版权角标、倍速/字幕/清晰度、选集网格与相关推荐 |
| **04** | 移动端 H5 · 竖屏直播 + 点播双屏 | [`04-mobile-h5-showcase.jpg`](../design/mockups/04-mobile-h5-showcase.jpg) | iOS Safari 安全区适配（刘海 + Home Indicator）、竖屏沉浸直播与半透明互动层、吸顶 16:9 点播详情页 |
| **05** | PC 端 · 点播上传与转码工作台 | [`05-pc-vod-upload-studio.jpg`](../design/mockups/05-pc-vod-upload-studio.jpg) | 拖拽分片上传、SHA256 秒传校验、Multi-DRM / 双水印 / H.265 开关、Temporal DAG 4 步转码流水线与媒资库列表 |
| **06** | PC 端 · 主播开播与连麦控台 | [`06-pc-live-anchor-studio.jpg`](../design/mockups/06-pc-live-anchor-studio.jpg) | LiveKit 实时预览与网络遥测、RTMP 推流地址/密钥复制、Egress 混流状态、9 席位连麦审批、PK 与 3s 紧急断流 |
| **07** | PC 端 · 播放质量与多云 CDN 调度中心 | [`07-pc-qoe-cdn-monitor.jpg`](../design/mockups/07-pc-qoe-cdn-monitor.jpg) | 首帧 TTFF / 卡顿率 / HEVC 灰度 / P99 KPI、GSLB 多云权重矩阵与故障自动切流演练、QoE 趋势图与全链路服务健康度 |
| **08** | PC 端 · 点播观看历史（时间轴胶片流） | [`08-pc-vod-watch-history.jpg`](../design/mockups/08-pc-vod-watch-history.jpg) | 按天分组（今天/昨天/更早）时间轴、16:9 封面底部 3px 绯红进度条与断点角标、关键词筛选、仅看未播完、续播跳转与二次确认清空 |

---

## 2. 视觉语言与 Design Tokens

标准 Tokens 已持久化至：
- 主规范：[`design-system/media-platform/MASTER.md`](../design-system/media-platform/MASTER.md)
- CSS 变量：[`design-system/media-platform/tokens.css`](../design-system/media-platform/tokens.css)
- W3C DTCG JSON：[`design-system/media-platform/tokens.json`](../design-system/media-platform/tokens.json)（可直接导入 Figma Tokens Studio 插件）
- 交互式色板预览：[`design-system/media-platform/preview.html`](../design-system/media-platform/preview.html)

### 核心色板（OLED Dark Theater）

| 语义角色 | Hex 色值 | CSS 变量 | 典型用途 |
| :--- | :--- | :--- | :--- |
| **画布底色** | `#000000` | `--color-background` | 全局页面底色、OLED 影院背景、视频画布黑边 |
| **一级面板 / 卡片** | `#0C0C0D` | `--color-card` | 顶栏导航、右侧聊天室、选集面板、内容卡片底色 |
| **二级控件 / 悬浮态** | `#181818` | `--color-muted` | 搜索框、未选中分类/选集标签、聊天输入框 |
| **品牌深靛辅助** | `#0F0F23` / `#1E1B4B` | `--color-primary` / `--color-secondary` | 品牌氛围渐变、VIP / 礼物卡片底色 |
| **主强调色（影院绯红）** | `#E11D48` | `--color-accent` | `LIVE` 角标、播放进度条、主按钮（开播/关注/送礼/当前选集） |
| **PK 对手辅色** | `#06B6D4` | `--color-pk-away`（扩展） | 连麦 PK 右侧阵营能量条与状态光效 |
| **主文本 / 次文本** | `#F8FAFC` / `#94A3B8` | `--color-foreground` / `--color-muted-foreground` | 标题、正文、时间戳、在线人数、辅助说明 |
| **微边框** | `#312E81` (20~35% 透明) | `--color-border` | 面板分割线、卡片 1px 描边 |

### 字体与排版约束
- **西文与数字**：`Inter`（在线人数、PK 倒计时、播放时间戳、礼物价格**强制开启 `font-variant-numeric: tabular-nums`** 防止数字跳动）。
- **中文回退栈**：`'Inter', 'PingFang SC', 'Hiragino Sans GB', 'Microsoft YaHei', 'Noto Sans SC', sans-serif`。
- **字号层级**：正文基准 `14px~16px`（移动端不低于 `12px`），行高 `1.5`；所有正文对比度严格满足 WCAG AA `≥ 4.5:1`。

---

## 3. 播放器与互动层 Z-Index 堆叠规范（工程对齐）

为了确保前端 UI 稿与底层媒体/版权/弹幕技术方案无缝对接，播放器容器内严格固定以下 6 层堆叠顺序：

| Z-Index 层级 | 图层名称 | 技术实现与交互约束 |
| :--- | :--- | :--- |
| `z-10` | **视频渲染层** | `<video>` 元素（Shaka / mpegts / hls / LiveKit 轨道），严禁任何外层 overflow 裁剪全屏 |
| `z-20` | **防录屏动态明水印层** | 独立 `<canvas>`（`pointer-events: none`），低透明度随机漂移 `UID + 时间戳`，挂 `MutationObserver` 守护 |
| `z-30` | **高性能弹幕渲染层** | 独立 `<canvas>` / WebGL 引擎（`pointer-events: none`），默认覆盖画面上方 35%~50% 区域，**严禁 DOM 节点堆叠** |
| `z-40` | **连麦 PK / 礼物特效层** | 顶部 PK 能量进度条与倒计时、全屏/局部礼物动效（支持用户一键关闭特效与 `prefers-reduced-motion`） |
| `z-50` | **播放器交互控件层** | 顶部 `DRM / 4K` 角标 + 底部渐变控制条（进度条+雪碧图预览、CDN 线路切换、清晰度、弹幕开关、全屏）；静止 3s 自动隐藏 |
| `z-60` | **弹窗与切换菜单层** | 清晰度/CDN 线路选择浮层、连麦申请确认 Modal、画质切换提示 Toast |

---

## 4. 响应式断点与移动端 H5 安全区约束

- **核心断点**：
  - `≥ 1440px`（宽屏 PC）：首页 4 列网格；直播/点播页 `72% / 28%` 双栏固定剧场布局。
  - `1024px ~ 1439px`（标准笔记本）：首页 3~4 列；直播页右侧聊天栏收窄至 `320px`。
  - `≤ 767px`（移动端 H5，基准 `375px`）：
    - **直播间**：全屏竖屏沉浸布局（`100dvh`，禁止使用会受 Safari 地址栏跳动影响的 `100vh`）；
    - **点播页**：顶部 `16:9` 播放器吸顶固定（`position: sticky; top: 0`），下方单栏滚动详情/选集/推荐；
    - **iOS 安全区**：顶栏与底部输入框必须使用 `env(safe-area-inset-top)` 与 `env(safe-area-inset-bottom)` 留白；
    - **触控热区**：所有按钮与图标最小点击区域 `44×44px`，相邻按钮间距 `≥ 8px`。

---

## 5. UI 交付前自检红线

- [ ] 图标统一使用线面一致的 SVG 图标库（如 **Lucide** 或 **Heroicons**），**禁止使用 Emoji 充当功能图标**。
- [ ] 所有可点击元素带 `cursor: pointer` 与 `150~300ms` 平滑过渡；悬停缩放不得引发布局抖动（CLS `< 0.1`）。
- [ ] 清晰度与线路切换胶囊必须提供显式 Loading 状态与切线失败 Toast 反馈。
- [ ] 键盘聚焦态（`focus-visible`）可见，关键图标按钮配齐 `aria-label`。
- [ ] 全站支持 `prefers-reduced-motion`（关闭非必要呼吸发光与礼物飞入动效）。
