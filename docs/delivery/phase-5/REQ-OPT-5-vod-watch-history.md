# REQ-OPT-5：点播观看历史记录、时间轴历史页与断点续播

- **所属阶段**：阶段 5（生产演进优化 · 观影体验增强）
- **关联主文档**：[07 前端 UI 设计规范与效果图索引](../../07-ui-design-spec.md) / [03 服务边界规范](../../03-service-boundaries-and-specs.md) / 高保真稿 [`08-pc-vod-watch-history.jpg`](../../../design/mockups/08-pc-vod-watch-history.jpg)
- **状态**：已验收（`deepseek-harness` ACP `24a9ee0e-788b-4570-a100-fc56986388b6` 开发，Antigravity 主控设计 UI、生成 Proto、真库联调修复并终验）
- **Git Commit**：`feat(req-opt-5): add VOD watch history persistence, timeline UI and playback resume via deepseek-harness`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
目前用户在 CINEVAULT 点播影院观看影片时，仅在本地播放器内核中有临时单页进度记忆，缺少跨会话持久化的用户观看历史管理能力，也缺少统一查看“最近看了什么、看到哪一集第几分、一键续播、删除单条或清空历史”的产品闭环。

本需求新增端到端 **点播观看历史记录** 能力：后端基于 PostgreSQL `vod.watch_history` 持久化用户观看进度与断点，BFF 透传标准 REST/HTTP 接口，前端遵循 CINEVAULT OLED Dark Theater 体系提供 **独立观看历史时间轴页 (`/history`)**、**首页「继续观看」快捷横栏** 以及 **点播页自动节流上报与无缝断点续播**。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（PostgreSQL 持久化与配对迁移）**：
  - 新增配对迁移 `migrations/postgres/000006_vod_watch_history.{up,down}.sql`，在 `vod` schema 内创建 `vod.watch_history` 表（主键 `(user_uid, video_id)`，倒序索引 `(user_uid, watched_at DESC)`，含 `episode`、`position_sec`、`duration_sec`、`progress_percent`、`completed`、`title`、`cover_path`、`watched_at`、`updated_at`）；通过 `pkg/db` 隔离性与配对测试。
- [x] **AC-2（Proto 契约、`media-vod` 与 `bff-web` 全链路接口）**：
  - `api/vod/v1/vod.proto` 与 `api/bff/web/v1/bff.proto` 定义并生成 4 个接口：`PUT /api/v1/vod/history/{video_id}`（UPSERT 观看进度，观看进度 `>= 95%` 自动置 `completed = true`）、`GET /api/v1/vod/history`（按最近观看倒序分页，支持 `only_unfinished` 过滤）、`DELETE /api/v1/vod/history/{video_id}`（删除单条）、`DELETE /api/v1/vod/history`（清空当前用户历史）；
  - `media-vod` 在 `PostgresVodRepo` 与 `MemoryVodRepo` 完整实现；`bff-web` 通过 `callerUID(ctx)` 透传当前用户（未登录回退 `guest`）。
- [x] **AC-3（UI 视觉与交互体验，对齐 `08-pc-vod-watch-history.jpg`）**：
  - 顶栏导航新增 `历史`（`/history`）入口，与既有 OLED Dark Theater（`#000000` / `#0C0C0D` / `#181818` / `#E11D48` / `#F8FAFC` / `#94A3B8`）无缝融合；
  - 独立页面 `WatchHistoryPage` 采用「时间轴影院胶片流」按 `今天` / `昨天` / `更早` 分组展示：16:9 封面底边 3px 绯红进度条 + 右下角 `tabular-nums` 时长/已看完角标、标题、集数与断点文案、相对时间、右侧「继续观看 / 重新观看」与单条删除按钮；顶部支持关键词筛选、「仅看未播完」切换及带确认 Modal 的「清空历史」；空状态提供直达点播影院引导；
  - 首页 `HomeLobbyPage` 在存在历史记录时展示紧凑的「继续观看」横栏（最多 4~6 条，右上角「查看全部」跳转 `/history`），无记录时不占用版面。
- [x] **AC-4（自动上报与无缝断点续播）**：
  - `VodPlayerPage` 在点播播放时每 `5s` 节流上报进度，并在暂停、拖拽结束及页面离开时补发上报，同时写入 `localStorage` 作为离线/弱网兜底与即刻同步；
  - 支持 `/vod/<videoId>?ep=<n>&t=<sec>` 续播跳转，也支持直接打开曾看过的影片时从历史断点自动续播（`completed` 或进度接近末尾则从头播放），并弹出克制的一次性 Toast 提示。

### 1.3 架构边界与红线约束
- **MUST DO**：遵循 `vod` schema 隔离（不跨库外键、不强绑 `vod.videos` 外键以便兼容精选/演示影片及已下架快照）；所有时间/百分比数字使用 `tabular-nums`；图标统一使用 Lucide SVG，禁止 Emoji；支持移动端响应式布局与 `prefers-reduced-motion`；所有文案面向观众，不暴露内部技术术语。
- **MUST NOT**：`bff-web` 禁止直连 PostgreSQL；禁止高频 `timeupdate`（250ms）无节流打爆后端接口；禁止引入新的 Go/npm 第三方依赖。

---

## 2. 方案设计（Technical Design）

### 2.1 UI 视觉与布局规划（对齐 `design/mockups/08-pc-vod-watch-history.jpg`）
- **色板沿用**：画布 `#000000`、一级卡片 `#0C0C0D`、控件面 `#181818`、绯红强调 `#E11D48`、主/次文本 `#F8FAFC` / `#94A3B8`、微边框 `rgba(49, 46, 129, 0.25)`。
- **版式与对齐**：主容器 `max-width: 1180px` 居中左对齐，顶部工具栏左右两端对齐，下方时间轴左侧预留 `84px` 日期锚点轨（`今天` 配绯红节点，其余配冷灰节点），右侧为横向剧场条目流（PC 端单行宽卡 `220×124px` 封面 + 弹性信息区 + 右侧操作区；移动端 `≤ 767px` 自动折行紧凑排版，按钮热区 `≥ 44×44px`）。
- **克制原则**：单条删除按钮平时低对比度静默，hover/focus-visible 清晰显现；清空历史必须经过既有 `Modal` 二次确认，按钮文案与反馈 Toast 保持统一主动动词。

### 2.2 全栈模块拓扑与关键接口
- **数据库**：`migrations/postgres/000006_vod_watch_history.{up,down}.sql`
- **契约**：`api/vod/v1/vod.proto`、`api/bff/web/v1/bff.proto`（由主控执行 `buf generate`）
- **后端**：
  - `app/media-vod/internal/{biz,data,service}/`：新增 `WatchHistoryItem` 领域持久化（PG UPSERT 合并缺失的 `title`/`cover_path` + `LEFT JOIN vod.videos` 自动补全最新片名/封面）
  - `app/bff-web/internal/{biz,service}/`：透传 4 个 HTTP 接口，超时受限于既有 `1500ms` 熔断
- **前端**：
  - `web/apps/portal/src/lib/watchHistory.ts`：纯逻辑模块（本地镜像存储、前后端合并去重、按 `今天/昨天/更早` 分组、进度百分比与续播判定、节流计算，便于 `node --test` 独立单测）
  - `web/apps/portal/src/lib/{routes.ts,types.ts,adapters.ts,api.ts}`：新增 `/history` 路由、`buildVodPath(videoId, ep, positionSec)` 与 4 个 API 方法
  - `web/apps/portal/src/pages/WatchHistoryPage.tsx`：独立时间轴观看历史页
  - `web/apps/portal/src/pages/HomeLobbyPage.tsx`：条件展示「继续观看」横栏
  - `web/apps/portal/src/pages/VodPlayerPage.tsx`：接入自动节流上报与断点续播
  - `web/apps/portal/src/components/TopNav.tsx`、`src/App.tsx`、`src/styles/pages.css`

### 2.3 容错、降级与测试策略
- **弱网/离线降级**：上报历史失败静默保留在 `localStorage` 中不打断播放；列表页后端不可达时自动回退展示本地历史记录并支持删除/清空。
- **测试覆盖**：Go 覆盖 PG/Memory UPSERT/分页/过滤/删除/清空、并发 `-race`、BFF 透传与参数校验；前端覆盖 `watchHistory.test.ts`（分组、进度计算、`>=95%` 完播判断、本地与远端合并去重）、`routes.test.ts`、类型检查与全量单测。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- **UI 资产与设计文档**：`design/mockups/08-pc-vod-watch-history.jpg`、`docs/07-ui-design-spec.md`、`docs/delivery/phase-5/REQ-OPT-5-vod-watch-history.md`、`docs/delivery/README.md`。
- **契约与代码生成**：`api/vod/v1/{vod.proto,vod.pb.go,vod_grpc.pb.go}`、`api/bff/web/v1/{bff.proto,bff.pb.go,bff_grpc.pb.go,bff_http.pb.go}`（`buf lint && buf generate`）。
- **数据库迁移与校验**：`migrations/postgres/000006_vod_watch_history.{up,down}.sql`、`pkg/db/watch_history_migration_test.go`。
- **Go 后端**：
  - `app/media-vod/internal/biz/watch_history{,_test}.go`
  - `app/media-vod/internal/data/{pg_watch_history.go,memory_watch_history.go,vod_repo.go,watch_history_repo_test.go}`
  - `app/media-vod/internal/service/vod.go`
  - `app/bff-web/internal/biz/{bff.go,bff_test.go,watch_history_test.go}`、`app/bff-web/internal/service/bff.go`
- **Web Portal 前端**：
  - `web/apps/portal/src/lib/{watchHistory.ts,routes.ts,types.ts,adapters.ts,api.ts}`
  - `web/apps/portal/src/pages/{WatchHistoryPage.tsx,HomeLobbyPage.tsx,VodPlayerPage.tsx}`
  - `web/apps/portal/src/components/{TopNav.tsx,PlayerStage.tsx}`、`src/App.tsx`、`src/styles/pages.css`
  - `web/apps/portal/src/test/{watchHistory.test.ts,routes.test.ts,adapters.test.ts,api.test.ts}`

### 3.2 关键实现细节与实机修复说明
- 在主控针对真实 PostgreSQL 16 执行端到端 `PUT /api/v1/vod/history/{video_id}` 冒烟测试时，发现 `upsertWatchHistorySQL` 中 `$2`/`$8`/`$9` 在 `VARCHAR` 列写入与 `<> ''`/`=` 比较之间存在 PostgreSQL 参数类型推导冲突（`SQLSTATE 42P08`）；主控补充显式 `::text` 类型转换后重编热更，真库 UPSERT、快照保留、完播标记与删除全链路验证通过。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- Go 单元测试（含 `-race`）：`pkg/db`、`app/media-vod/...`、`app/bff-web/...` 全部通过。
- 前端单元测试：`web` SDK `116/116` 通过；`web/apps/portal` `94/94` 通过（含 `watchHistory.test.ts`、`routes.test.ts`、`adapters.test.ts`、`api.test.ts` 新增用例）。

### 4.2 回归测试与真机端到端冒烟结果
- 全仓库 `go vet ./...` 与 `go test -race ./...`：全部包通过（含 `test/integration`）。
- `golangci-lint run ./pkg/db/... ./app/media-vod/... ./app/bff-web/...`：0 issues。
- 前端 `npm run typecheck`（SDK + Portal）：0 error。
- **真实 PostgreSQL + `media-vod` + `bff-web` + Vite 代理端到端冒烟**：
  - `PUT /api/v1/vod/history/vid_smoke_test`（120/600s）→ `200 OK`，`progressPercent=20, completed=false`；
  - `GET /api/v1/vod/history` → 返回 `1` 条；
  - `PUT /api/v1/vod/history/vid_smoke_test`（580/600s，未传 title）→ 自动保留原 `title` 快照并标记 `progressPercent=97, completed=true`；
  - `GET /api/v1/vod/history?only_unfinished=true` → 返回 `0` 条；
  - `DELETE /api/v1/vod/history/vid_smoke_test` → `{"deleted":true}`。

### 4.3 验收结论
AC-1 ~ AC-4 全部满足，且实机前后端已热更上线，验收通过。
