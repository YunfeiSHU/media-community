# 09. 直播实时 ABR 架构调研、方案设计与优化评审

> **适用范围**：基于当前 `media-project` 已落地的本地直播底座（`SRS 5` + `live-ctrl` + `bff-web` + `gslb-cdn` + `LiveKit` + `Vite` 代理 + `hls.js` / `mpegts.js`），聚焦**直播实时自适应码率（Live ABR）**的工业界对标调研、方案对比评审与纯本地化落地架构设计。  
> **范围边界**：当前阶段**不接入任何商用 CDN**，所有推流、转码、清单聚合、播放切换与联调验证均在本地开发环境全链路闭环完成，同时保持与生产级多云 CDN 架构的平滑演进能力。

---

## 一、工业界调研：推流转码 vs 拉流（按需）转码

### 1.1 核心问题结论

> **“直播转码一般分为推流转码和拉流转码，日常常用拉流（按需）转码节约成本，大型赛事或高优直播才会采用推流转码？”**

**结论：这一判断高度符合工业界主流生产实践，且现代直播云已进一步演进为「按需触发为主 + 头部/赛事预热为辅」的混合分层策略。**

| 对比维度 | 推流转码（Push / Eager Pre-transcoding） | 拉流/按需转码（Pull / Lazy / Trigger Transcoding） |
| :--- | :--- | :--- |
| **触发时机** | 主播推流进入源站/边缘接入点（`on_publish`）后**立刻全量启动**全部 ABR 档位转码 | 主播推流后仅缓存原画流（零转码）；**首位观众进房或请求特定清晰度时才按需触发** |
| **资源回收** | 只要主播不断流，即便直播间 0 观众也会持续消耗 CPU/GPU 算力 | 当房间无观众观看超过空闲宽限期（TTL，如 `60s ~ 300s`）且无强绑定后台任务时**自动停转释放算力** |
| **首播/切档冷启动** | **0 冷启动等待**：观众进房瞬间所有清晰度均已出片，可秒开与秒切 | 首位触发转码的观众有 **2~4 秒冷启动窗口**（工程上通过首播先给原画、就绪后动态升级清单抹平体感） |
| **算力成本（TCO）** | 高（UGC 平台存在大量 0~5 人的长尾直播间，无效转码占比可达 60%~85%） | **极低**（只为真正被观看的房间和档位付费，国内阿里云/腾讯云/火山引擎默认采用该机制） |
| **典型应用场景** | 大型体育赛事、春晚/电竞决赛、头部主播高优房、需强同步多档录制/审核的场次 | 绝大多数 UGC 秀场、泛娱乐、知识/电商长尾直播、本地开发与测试环境 |

### 1.2 头部云厂商与平台实践对标

1. **阿里云直播 / 腾讯云 CSS / 火山引擎（抖音同源）**：
   - 均以**按需触发转码（Trigger / Lazy Transcoding）**作为默认推荐模式：预先绑定转码模板组，主播推流时不产生转码计费；首位观众拉取转码流后缀（如 `_720p`）或 ABR 清单时启动转码，后续观众复用同一路转码流；全部观众退出超过阈值时间（通常 5 分钟）后自动停止。
   - **工程注意**：若对所有流无条件开启云端录制、实时截图或 AI 审核，云端会将其视为“消费者”从而阻止按需转码回收——因此在架构上必须将 **DVR 录制与衍生 ABR 子流解耦**（只录原画主推流，不录衍生子流）。
2. **YouTube Live vs Twitch / Bilibili**：
   - **YouTube Live**：面向海量长尾创作者采用**混合分层（Hybrid Pull/Push）**，长尾房间按需分配转码算力，头部频道预先配置完整 ABR 梯队。
   - **Twitch / Bilibili**：高互动游戏与大型活动（如电竞总决赛、跨年晚会）对瞬时突发并发（Flash Crowd）与低延迟切档极度敏感，对核心频道/大型活动采用**推流预热转码（Push Eager）**，确保开播瞬间与高并发涌入时零等待。

---

## 二、当前项目现状盘点（As-Is）

经源码审计，当前 `media-project` 直播链路现状如下：

1. **SRS 源站**（`local-infra/configs/srs.conf`）：仅开启 `gop_cache`、`http_remux`（`.flv`）、`hls`（`.m3u8`）与 `http_hooks`（`on_publish` / `on_unpublish` / `on_dvr`），**无任何实时多画质转码**。
2. **直播控制面**（`app/live-ctrl/internal/biz/live.go`）：`OnSrsPublish` 仅按精确 `app/stream` 查找房间并校验 `stream_key`；若外部回推 `_720p` 子流，会直接返回 `404 room not found` 或触发状态覆盖与重复 DVR。
3. **聚合层与调度层**（`app/bff-web/internal/biz/bff.go`、`app/gslb-cdn`）：`EnterLiveRoom` 仅针对单一路径 `/<app>/<stream>.flv` 和 `.m3u8` 签发线路，没有 Multi-Variant `master.m3u8` 聚合能力。
4. **前端直播页**（`web/apps/portal/src/lib/qualityControl.ts`、`LiveRoomPage.tsx`、`PlayerStage.tsx`）：
   - `buildLiveQualityOptions` 硬编码仅返回单一档位 `origin`（原画 SRS 源流）；
   - 但利好在于：**`PlayerStage.tsx` 已经完整实现了 `hls.js` 的 `MANIFEST_PARSED`、`LEVEL_SWITCHED` 及 `currentLevel / nextLevel = -1` 自动 ABR 切换能力**，可直接复用！

---

## 三、优化方案设计与架构评审（To-Be）

### 3.1 方案选型评审：为什么不直接用 SRS 内置 `transcode`？

| 方案 | 优点 | 核心缺陷 | 评审结论 |
| :--- | :--- | :--- | :--- |
| **方案 A：SRS 内置 `transcode` 引擎** | 配置简单，推流即转 | 1. **不支持拉流/按需触发与无人自动停转**；<br>2. 每档起独立 FFmpeg 进程，重复解码耗 CPU；<br>3. SRS 5 原生 `hls` **不自动生成多码率 `master.m3u8`**；<br>4. 违背项目“媒体转发与转码算力解耦”原则 | ❌ 否决 |
| **方案 B：独立旁路 MOT 转码控制器 + 双模式调度（默认 `pull_on_demand`，支持 `push_eager`）+ BFF 动态 `master.m3u8`** | 1. 完美支持**按需拉流触发 + 空闲 TTL 回收**，又支持赛事房**推流预热**；<br>2. FFmpeg `-filter_complex split` **单次解码多路输出（MOT）**，本地 CPU 占用减半；<br>3. **强制 2s 对齐 GOP** 保证 `hls.js` 无缝切换不花屏；<br>4. 动态生成 `master.m3u8`，冷启动自动降级到 `origin`（0 报错）；<br>5. 100% 本地闭环，零商用 CDN 依赖 | 需要新增转码生命周期管理与内部子流鉴权，工程量略大于方案 A | ✅ **通过（采纳）** |

### 3.2 总体本地闭环拓扑

```mermaid
flowchart LR
    Anchor["OBS / FFmpeg / LiveKit Egress"] -->|"1. 单路原画推流 RTMP\n/live/room_xxx?key=sk_..."| SRS["本地 SRS 5\n(:1935 / :1985 / :8080)"]
    SRS -->|"2. on_publish / on_unpublish / on_dvr"| LiveCtrl["live-ctrl\n(状态机 + LiveABRManager)"]
    LiveCtrl -->|"3. push_eager: 推流即启\npull_on_demand: 等观众触发"| MOT["FFmpeg MOT 转码进程\n(单解多编 + 2s 对齐 GOP)"]
    SRS -->|"4. 拉原画流\nrtmp://127.0.0.1:1935/live/room_xxx"| MOT
    MOT -->|"5. 回推子流 (带 abr_token)\nroom_xxx_720p / 480p / 360p"| SRS

    Viewer["Web 观众端 (Vite :5173)"] -->|"6. EnterLiveRoom"| BFF["bff-web"]
    BFF -->|"7. EnsureLiveABR (触发+续期)"| LiveCtrl
    Viewer -->|"8a. 自动 ABR: 拉取动态 Master\n/api/v1/live/rooms/{id}/master.m3u8"| BFF
    BFF -.->|"实时探测 SRS /api/v1/streams/ 就绪子流"| SRS
    Viewer -->|"8b. 拉 HLS 分片 / FLV 子流\n/srs-live/live/..."| SRS
```

### 3.3 核心机制评审细则

#### 1. 双模式触发与按需回收状态机（成本优化核心）
- **配置项**：`LIVE_ABR_MODE` 支持 `pull_on_demand`（**默认**，拉流/观众进房按需触发）、`push_eager`（大型赛事/重点房推流即转码）、`off`（关闭转码）。同时支持单房间级覆盖（如赛事房间可传 `eager=true`）。
- **单飞去重（Singleflight / Per-Room Lock）**：同一房间同时涌入 100 名观众调用 `EnsureLiveABR`，只会启动**唯一一个** FFmpeg MOT 进程。
- **观看续期与空闲回收（Idle TTL Reaper）**：
  - 每次 `EnterLiveRoom` 或请求 `GET /api/v1/live/rooms/{room_id}/master.m3u8` 都会刷新该房间的 `last_viewer_at` 时间戳；
  - 后台 Reaper 定时扫描 `pull_on_demand` 模式的活跃转码任务，若 `now - last_viewer_at > LIVE_ABR_IDLE_TTL`（默认 `90s`，本地可配更短用于测试），自动优雅停止 FFmpeg 释放本机 CPU/GPU；
  - 主播下播（`OnSrsUnpublish`）或 3 秒强断（`ForceCutoff`）时，**立即强制终止**转码进程并踢掉所有衍生子流，不受 Idle TTL 影响。

#### 2. 只降不升 ABR 梯队与 MOT 2 秒对齐 GOP
- 通过 SRS `GET /api/v1/streams/` 实时探测原画分辨率（`width × height`）与码率：
  - 原画 `>= 1080p`：保留 `origin` + 生成 `720p (2500k)`、`480p (1000k)`、`360p (600k)`；
  - 原画 `720p ~ <1080p`：保留 `origin` + 生成 `480p (1000k)`、`360p (600k)`；
  - 原画 `480p ~ <720p`：保留 `origin` + 生成 `360p (600k)`；
  - 原画 `< 480p`：不启动转码，仅输出 `origin`。
- **MOT 单解多编参数**（与 `srs.conf` `hls_fragment 2` 严格对齐）：
  - `-filter_complex "[0:v]split=N[v0]...;[v0]scale=-2:<h0>[o0]..."`
  - 强制 2s IDR 对齐：`-r 30 -g 60 -keyint_min 60 -sc_threshold 0 -force_key_frames "expr:gte(t,n_forced*2)"`
  - 低延迟编码预设：默认 CPU `libx264 -preset ultrafast -tune zerolatency -profile:v main -pix_fmt yuv420p`；开启 `LIVE_ABR_USE_NVENC=true` 时尝试 `h264_nvenc -preset p1 -tune ull -zerolatency 1`，失败自动回退软编。

#### 3. 衍生子流隔离（防递归 + 防重复 DVR + 3s 强断）
- 命名约定：`<baseStream>_(720p|480p|360p)`，推流参数附带 `?abr_token=<LIVE_ABR_INTERNAL_TOKEN>`。
- `OnSrsPublish` 校验为合法内部衍生流时：直接返回 `code: 0` 放行，记录子流 `client_id`（用于 `ForceCutoff` 同步踢除），**不覆盖房间状态、不递归触发转码**。
- `OnSrsDvr` 过滤衍生子流，仅对原画主推流生成 VOD 回放。

#### 4. 动态 `master.m3u8` 与冷启动无痛体验（解决拉流转码痛点）
- `bff-web` 提供 `GET /api/v1/live/rooms/{room_id}/master.m3u8`（`Cache-Control: no-cache, no-store`）：
  1. 调用 `live-ctrl.EnsureLiveABR` 触发（若未启动）并续期；
  2. 实时查询 SRS 活跃流列表（过滤出主推流 + 已就绪的衍生子流）；
  3. **冷启动前 2~3 秒**：衍生子流尚未推上 SRS 时，清单仅包含 `origin` 原画（零 404，观众立刻起播）；
  4. **子流就绪后**：清单自动包含 `origin + 720p + 480p + 360p`，各 Variant URI 为同源路径 `/srs-live/live/<stream>.m3u8`（走 Vite 本地代理，零跨域、无商用 CDN 依赖）。

#### 5. 前端双协议协同（HLS 自动 ABR + FLV 低延迟手动切档）
- **选「自动 ABR」**（默认推荐）：切换至 HLS 协议加载 `/api/v1/live/rooms/{room_id}/master.m3u8`，直接由 `hls.js` 根据实测网速自动升降清晰度，右上角状态实时显示 `自适应 ABR · 720P`。
- **选具体清晰度（原画 / 720P / 480P / 360P）**：
  - 当前为 HLS 时：直接执行 `hls.currentLevel / nextLevel` 无感切档（不黑屏、不断流）；
  - 当前为 HTTP-FLV 时：切换拉流地址为 `/srs-live/live/<stream>.flv` 或 `/srs-live/live/<stream>_<quality>.flv`，兼顾 ~1.5s 超低延迟与手动降画质。

---

## 四、需求拆解路线（阶段 6）

本方案拆解为 3 个独立可测、可单独提交的工程切片，统一归档于 `docs/delivery/phase-6/`：

| 需求编号 | 切片名称 | 涉及模块 | 核心交付 |
| :--- | :--- | :--- | :--- |
| **REQ-6.1** | 直播实时 ABR 转码引擎与按需生命周期管理 | `pkg/media/srs`、`api/live/v1`、`app/live-ctrl`、`local-infra/configs/srs.conf` | SRS 流探测客户端、`LiveABRManager`（`pull_on_demand` / `push_eager`、MOT FFmpeg、Idle TTL 回收）、Webhook 防递归/防重复 DVR、`ForceCutoff` 3s 联动、`EnsureLiveABR` RPC |
| **REQ-6.2** | BFF 动态 Multi-Variant `master.m3u8` 聚合与本地无 CDN 契约 | `api/bff/web/v1`、`app/bff-web` | `EnterLiveRoomResponse` ABR 字段扩展、按需触发联动、`GET /api/v1/live/rooms/{room_id}/master.m3u8` 动态清单渲染与冷启动降级 |
| **REQ-6.3** | Web 直播端实时 ABR 播放切换与画质控制 | `web/apps/portal` | 多档直播清晰度选项、`自动 ABR (HLS)` ↔ `低延迟 (FLV)` 双协议协同切换、冷启动/单流兜底与完整前端单元测试 |

---

## 五、评审结论

- **评审结论**：✅ **通过**。方案准确平衡了工业界「拉流按需转码降本」与「大型赛事推流预热」两类场景，复用仓库现有 `SRS 5`、`Kratos`、`hls.js` 与 `MOT` 技术积累，零商用 CDN 依赖即可在本地完成全链路端到端验证。
- **下一步**：按 `REQ-6.1 → REQ-6.2 → REQ-6.3` 依次固化需求与详细设计文档，由主控委派 `DS Harness` 逐切片编码实现并严格评审验收。
