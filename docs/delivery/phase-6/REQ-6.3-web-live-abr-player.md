# REQ-6.3：Web 直播端实时 ABR 播放切换与画质控制

- **所属阶段**：阶段 6（本地直播实时 ABR 演进 · 无商用 CDN 闭环）
- **关联主文档**：[09 直播实时 ABR 架构调研与评审](../../09-live-abr-research-and-architecture.md) / [REQ-6.2](REQ-6.2-live-abr-bff-master-manifest.md)
- **状态**：已验收（`deepseek-harness` ACP `78e2e058-0094-4607-8920-a91221b8d430` 编码实现，Antigravity 主控审查终验）
- **Git Commit**：`feat(req-6.3)`（见提交记录）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
目前前端直播间（`LiveRoomPage.tsx`）仅展示单一 `origin` 原画选项，无法利用后端新提供的多档转码子流与动态 `master.m3u8`。本需求在不破坏原有低延迟 HTTP-FLV 能力与点播 ABR 逻辑的前提下，打通直播间**「自动 ABR（HLS Multi-Variant）」与「低延迟手动切档（FLV/HLS）」**双协议协同体验。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（BFF 契约适配与 SRS 衍生流探测）**：
  - `web/apps/portal/src/lib/types.ts`、`adapters.ts`、`sessions.ts` 正确解析 `EnterLiveRoomResponse` 中的 `abrMasterHlsUrl`、`abrProfiles`、`abrMode`；
  - `web/apps/portal/src/lib/srsStreams.ts` 新增 `findSrsAbrStreamsForRoom(streams, room)`，可从 SRS 活跃流中识别主推流与 `<stream>_(720p|480p|360p)` 衍生子流，用于前端展示真实活跃清晰度并避免选到冷启动尚未就绪的 FLV 子流。
- [x] **AC-2（多档直播清晰度构建器）**：
  - `web/apps/portal/src/lib/qualityControl.ts` 扩展 `buildLiveQualityOptions`（保持旧单参签名向后兼容），在存在多档 HLS `levels` 或活跃 ABR 档位时返回：`自动 ABR` + `原画` + 各转码清晰度（`720P / 480P / 360P`，标注分辨率与码率）；无衍生子流时诚实退化为仅展示 `原画 · SRS 源流`。
  - 新增纯函数 `resolveLivePlaybackTarget`：根据当前选择的 `qualityId`、`liveProtocol`、`abrMasterHlsUrl`、`flvUrl`、`hlsUrl` 与 SRS 活跃流，精确计算出实际播放 `url` 与 `streamType`（`hls` / `flv`）。
- [x] **AC-3（直播页双协议协同与无缝切换）**：
  - `web/apps/portal/src/pages/LiveRoomPage.tsx`：
    - 当存在 `abrMasterHlsUrl` 且用户选择「自动 ABR（`auto`）」时，自动使用 `hls` 协议加载 `/api/v1/live/rooms/{roomId}/master.m3u8`，接入 `PlayerStage` 的 `onHlsLevelsChange` 与 `onActiveLevelChange`，右上角动态展示 `自适应 ABR · 720P`；
    - 手动切换具体清晰度时：若当前为 HLS 模式，直接通过 `hls.js` 无缝切 level（不断流不重置）；若当前为低延迟 HTTP-FLV 模式，则切换为对应子流 FLV 地址 `/srs-live/<app>/<stream>_<quality>.flv`（若目标子流暂未活跃则回退到原画或切 HLS Master 并提示）；
    - 冷启动期间可继续流畅播放原画，点击“重新检测流”或自动探测后可平滑刷新可用清晰度列表。
- [x] **AC-4（前端测试与 TypeScript 构建全通过）**：
  - 补充 `srsStreams.test.ts`、`qualityControl.test.ts`、`adapters.test.ts` 等单元测试覆盖所有直播 ABR 逻辑；
  - 运行 `npm test` 与 `npm run build`（`tsc -b && vite build`）全部通过，零回归。

### 1.3 架构边界与红线约束
- **MUST DO**：不得破坏点播页（`VodPlayerPage.tsx`）既有的 ABR 切换与观看历史功能；不得破坏既有 `buildLiveQualityOptions(meta)` 单参调用测试兼容性。
- **MUST NOT**：不修改 Go 后端代码、不修改 `api/`、`migrations/`、`deploy/`。

---

## 2. 方案设计（Technical Design）

### 2.1 变更文件规划
```text
web/apps/portal/src/
├── lib/
│   ├── types.ts             # LiveRoomSession 新增 abrMasterHlsUrl / abrProfiles / abrMode
│   ├── adapters.ts          # normalizeEnterLiveRoom 解析 ABR 字段
│   ├── sessions.ts          # resolveLiveRoomSession 透传 ABR 字段
│   ├── srsStreams.ts        # findSrsAbrStreamsForRoom、parseDerivedStreamName
│   ├── streamUrl.ts         # resolveLiveQualityFlvUrl / mapLiveMasterHlsUrl
│   └── qualityControl.ts    # buildLiveQualityOptions 升级 + resolveLivePlaybackTarget
├── pages/
│   └── LiveRoomPage.tsx     # 接入 liveHlsLevels / activeLiveHlsLevel、自动 ABR 与 FLV/HLS 切档
└── test/
    ├── srsStreams.test.ts
    ├── qualityControl.test.ts
    ├── adapters.test.ts
    └── streamUrl.test.ts
```

### 2.2 关键行为矩阵
| 用户选择 | 后端存在 `abrMasterHlsUrl` 且有多档 | 后端无 ABR 或仅原画就绪 |
| :--- | :--- | :--- |
| `自动 ABR (auto)` | `hls` 模式加载 `master.m3u8`，`hls.js` 自动 ABR | 降级按当前协议播放原画（FLV 优先，失败切 HLS） |
| 手动 `原画 (origin)` | FLV 模式播 `<stream>.flv`；HLS 模式切最高原画 level | 播放原画流 |
| 手动 `720p/480p/360p` | HLS 模式无缝切对应 level；FLV 模式播 `<stream>_<q>.flv`（未就绪则切 HLS 或回退原画） | 提示档位准备中并保持当前流 |

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- 修改：`web/apps/portal/src/lib/types.ts`、`web/apps/portal/src/lib/adapters.ts`、`web/apps/portal/src/lib/srsStreams.ts`、`web/apps/portal/src/lib/streamUrl.ts`、`web/apps/portal/src/lib/qualityControl.ts`、`web/apps/portal/src/pages/LiveRoomPage.tsx`、`web/apps/portal/src/components/PlayerStage.tsx`、`web/apps/portal/src/test/adapters.test.ts`、`web/apps/portal/src/test/srsStreams.test.ts`、`web/apps/portal/src/test/streamUrl.test.ts`、`web/apps/portal/src/test/qualityControl.test.ts`。

### 3.2 关键实现细节与偏离说明
- DS Harness 会话 `78e2e058-0094-4607-8920-a91221b8d430`（46 次工具调用 0 失败，上下文 155k）单轮完成全部编码与测试。
- `PlayerStage.tsx` 仅新增可选 `qualityStatusLabel` 顶部清晰度状态徽章，不影响点播页既有行为；`buildLiveQualityOptions(meta)` 单参签名 100% 向后兼容。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `web/apps/portal`: `npm test` 全部 103 项通过（0 失败），覆盖 BFF ABR 契约双命名解析、SRS 衍生流识别与过滤、`resolveLiveQualityFlvUrl`、`normalizeLiveMasterHlsUrl`、`buildLiveQualityOptions` 单流兼容与多档 ABR 输出、`resolveLivePlaybackTarget` 双协议全分支矩阵。

### 4.2 回归测试结果
- `npm run typecheck`（`tsc --noEmit`）：通过。
- `npm run build`（`tsc --noEmit && vite build`）：`1731 modules transformed`，生产包构建通过。
- 全仓 Go 回归 `buf lint`、`go vet ./...`、`go test -race -count=1 ./...`：全部通过。

### 4.3 验收结论
AC-1 ~ AC-4 全部满足，阶段 6（`REQ-6.1` ~ `REQ-6.3`）本地直播实时 ABR 闭环全量验收通过。
