# 20. 直播业务全景指南：专业知识、业务常识、实现链路与工程细节

> **文档定位**：面向后端、前端、音视频与架构师的直播业务全景参考手册。既系统梳理工业界生产级直播平台的完整分层、核心协议与业务常识，也精准映射到本仓库 `media-project` 的真实代码实现（截至策略 C 落地提交 `602c8ec`）及实机验收踩坑复盘。

---

## 一、全局视角：为什么直播不只是「推流、拉流、连麦」？

**推流、拉流、连麦**只是直播系统里最直观的**媒体传输动作（数据面的一半）**。如果只建设这三个功能，充其量是一个局域网音视频 Demo；放到真实业务与大并发生产环境中，会立即暴露出盗播串流、僵尸黑屏房、弱网卡死、回声啸叫、刷礼余额变负、涉黄无法 3 秒掐流、关播无回放、线上卡顿无法定界等致命问题。

工业界成熟的直播系统不会按“动作”平铺，而是按**流量模型、一致性等级、状态属性与成本结构**划分为 **5 个架构平面（Plane）× 10 个核心模块**：

```mermaid
flowchart TB
    subgraph P1["1. 业务控制面 (Control Plane)"]
        M1["① 房间与生命周期控制\n(live-ctrl: FSM/鉴权/对账/强断)"]
        M2["② 无状态聚合网关\n(bff-web: 并发扇出/分级降级)"]
    end

    subgraph P2["2. 媒体数据面 (Media Plane · 占 70%+ 成本)"]
        M3["③ 推流接入与服务端转码\n(SRS Ingest + FFmpeg MOT 策略C)"]
        M4["④ 直播分发与播放器内核\n(FLV 主力 + LL-HLS 兜底 + 保守 ABR)"]
        M5["⑤ 实时连麦与混流旁路\n(LiveKit SFU + 3A/防啸叫 + Egress)"]
    end

    subgraph P3["3. 互动与商业化面 (Interaction & Commerce)"]
        M6["⑥ 高扇出实时信令\n(Centrifugo: P0/P1/P2 分级广播)"]
        M7["⑦ 账务、礼物与贡献榜\n(interact + PG 行锁/幂等流水)"]
    end

    subgraph P4["4. 调度、安全与合规面 (Governance & Delivery)"]
        M8["⑧ 多 CDN 智能调度\n(gslb-cdn: 选路/容灾切线)"]
        M9["⑨ 鉴权、防盗链、DRM 与风控审核\n(drm-license / 水印 / AI 抽帧掐流)"]
    end

    subgraph P5["5. 沉淀与可观测面 (Asset & QoE Plane)"]
        M10A["⑩-A 录制转点播回放\n(OnSrsDvr -> media-vod)"]
        M10B["⑩-B 全链路 QoE 可观测\n(qoe-ingest: TTFF/卡顿/RTP)"]
    end

    M2 --> M1
    M2 --> M6
    M2 --> M8
    M3 <-->|"内网 Webhook / API"| M1
    M3 --> M4
    M5 -.->|"Egress 混流回推"| M3
    M1 --> M5
    M7 --> M6
    M8 --> M4
    M9 --> M1
    M3 -->|"关播归档"| M10A
    M4 -.->|"低频批量上报"| M10B
    M10B -.->|"QoE 驱动切线"| M8
```

### 为什么要按「平面」拆分？

| 架构平面 | 资源/流量特征 | 一致性与 SLA 诉求 | 本项目对应服务/目录 |
| :--- | :--- | :--- | :--- |
| **业务控制面** | 低流量、高并发读（进房峰值） | **强一致状态机**（防串流、防超占麦位）；聚合需**超时熔断与分级降级** | `app/live-ctrl`、`app/bff-web` |
| **媒体数据面** | **极高带宽 + 编解码算力** | 允许偶发丢帧换低延迟，但**首帧秒开、卡顿率、端到端延迟**决定留存 | `SRS 5`、`LiveKit`、`app/transcode-worker`、`web/apps/portal` |
| **互动与商业化面** | 信令**极高扇出写放大**（1 → 10 万）；账务低吞吐但**涉钱零容错** | 信令允许最终一致与背压丢弃；账务必须 **ACID 行锁 + 幂等对账** | `app/interact`、`Centrifugo`、PG `billing` |
| **调度安全合规面** | 边缘鉴权 + AI 抽帧算力 | **合规一票否决**（违规流 1～3 秒内必须掐断）；防盗链防刷带宽账单 | `app/gslb-cdn`、`app/drm-license` |
| **沉淀与可观测面** | 大对象存储 + 高吞吐写多读少日志 | 异步最终一致，**绝不允许反向拖垮看播主链路** | `app/media-vod`、`app/qoe-ingest` |

---

## 二、十大核心模块：专业知识 × 业务常识 × 实现链路与细节

### 2.1 房间与生命周期控制（Control Plane）

* **专业知识**：
  * 媒体服务器（SRS / Nginx-RTMP）是**无业务语义的哑管道**，只负责收发流；真正的业务房间状态必须由独立控制面以**有限状态机（FSM）**驱动：`IDLE → LIVE ↔ LINK_MIC → IDLE / BANNED`。
  * 推流鉴权必须通过**媒体服务器内网回调（Webhook）**触发控制面完成，不能依赖前端。Webhook 回调端口**严禁暴露公网**，且必须校验来源密钥或 HMAC 签名并限制 Body 大小（防伪造状态流转与内存放大攻击）。
  * 必须配套**状态对账器（Reconciler）**：定时比对数据库 `LIVE` 房间与 SRS 真实活跃流列表，兜底修复主播断网、SRS 宕机导致 `on_unpublish` 回调丢失的“僵尸黑屏房”。
* **业务常识**：
  * `stream_key` 是主播推流凭证，等同密码。开播控台仅对**已认证主播本人**可见；任何观众（包括匿名 guest 或其他登录用户）进房响应中必须彻底脱敏（置空），防止他人拿到密钥抢推涉黄画面。
  * 连麦麦位（`max_mic_seats`）、审批队列必须落数据库并由后端原子抢占/释放，绝不能只保存在前端内存，否则切页面/刷新就丢状态，高并发下还会超卖麦位。
* **实现链路与细节**：
  1. 主播创建房间 → `live-ctrl` 生成随机 `stream_key` 与推流 URL 写入 PostgreSQL `live.rooms`（`ROOM_STATUS_IDLE`）。
  2. OBS/FFmpeg 推 RTMP 至 SRS → SRS 内网回调 `POST :8001/v1/hooks/srs/publish?hook_secret=...` → `WebhookAuthFilter` 校验来源 HMAC/密钥与 1MiB Body 上限 → `OnSrsPublish` 核对 `stream_key` 并原子更新房间状态为 `LIVE`（内部 MOT 衍生子流携带 `abr_token` 直接放行，不覆写房间状态、不递归触发转码）。
  3. 关播 `on_unpublish` 或合规强断 `ForceCutoff` → 立即停止该房 MOT 转码任务、踢除主推流与所有衍生流 `client_id`、将房间状态回迁 `IDLE/BANNED`。
* **本项目代码映射**：`app/live-ctrl/internal/biz/live.go`、`app/live-ctrl/internal/server/webhook_auth.go`、`app/live-ctrl/internal/data/pg_live_repo.go`。

---

### 2.2 无状态聚合网关（BFF）

* **专业知识**：
  * 观众进房是典型的**扇出读（Scatter-Gather）**：一次进房需要房间信息、多线路拉流地址、互动 WebSocket Token、可选清晰度列表与 DRM 配置。串行调用延迟不可控，必须用 **`errgroup` 并发聚合 + 严格总超时（≤ 1.5s）**。
  * 必须明确**依赖分级**：
    * **强依赖（必选）**：`live-ctrl.GetRoom`（房间不存在或封禁直接报错）；
    * **弱依赖（可降级）**：`gslb-cdn`（失败退回兜底源站线路）、`interact`（失败返回空 WS Token，保证观众能看画不断流），并在返回体中显式标记 `degraded_modules` 便于前端提示与告警监控。
* **业务常识**：
  * **BFF 严禁直连任何业务数据库**，必须完全无状态、仅做协议适配、并发编排、字段裁剪（如按 `callerIdentity` 决定是否脱敏 `stream_key`）与鉴权透传，才能独立水平扩容。
* **实现链路与细节**：
  * `EnterLiveRoom` 并发请求 `GSLB(FLV/HLS)` + `interact.IssueWsToken` + **只读探测 SRS 原画分辨率构建可选 `AbrProfiles`**（策略 C 下**零 `EnsureLiveABR` 调用**）；
  * 按需提供 `POST /api/v1/live/rooms/{room_id}/abr/ensure` 与 `GET /api/v1/live/rooms/{room_id}/master.m3u8` 两条轻量无状态转发端点，分别服务 FLV 手动切清晰度与 LL-HLS/自动 ABR 懒触发。
* **本项目代码映射**：`app/bff-web/internal/biz/bff.go`、`app/bff-web/internal/biz/live_abr.go`、`app/bff-web/internal/server/http.go`。

---

### 2.3 推流接入与服务端转码（Ingest & Transcode · 含策略 A/B/C 对比）

* **专业知识**：
  * **先区分两个常被混淆的正交概念**：
    * **多档转码（Transcode）**：把 `1080P` 重编码为 `720P / 480P / 360P`，**极耗 CPU/GPU**；
    * **协议封装（Remux / Packaging）**：把同一路 H.264/AAC 流打包为 `.flv` 或切分成 `.m3u8 + .ts`，**几乎零编解码算力，但写 `.ts` 有磁盘 I/O**。
  * **推流协议选型**：
    * **RTMP（TCP）**：OBS 生态最好，但弱网下 TCP 队头阻塞易致延迟堆积；
    * **SRT / WHIP（UDP + ARQ/FEC）**：抗弱网丢包能力强，正成为跨国/移动上行主流。
  * **固定 GOP 对齐（ABR 无缝切档的底层前提）**：
    * 所有转码档位必须严格锁定相同固定 GOP（例如 **2 秒一个 IDR 帧**，关闭场景切换检测 `scenecut=0` / `-sc_threshold 0` / `-bf 0` / `-force_key_frames "expr:gte(t,n_forced*2)"`），并与 HLS 切片时长（`hls_fragment 2`）对齐；
    * 若 GOP 不对齐，播放器切档时必须等待下一个随机关键帧，会导致 **3～5 秒黑屏/卡顿**。
  * **MOT（单次解码多路输出）**：利用 FFmpeg `-filter_complex "[0:v]split=3[s0][s1][s2];..."` 只解码一次原画、并行缩放编码 `720p / 480p / 360p`，相比每档起独立进程省下近半 CPU；并严格遵守**只降不升梯队**（`≥1080p → 720p/480p/360p`；`≥720p → 480p/360p`；`≥480p → 360p`；`<480p → 仅 origin`）。
* **业务常识：三种转码触发策略对比**：

| 策略 | 触发时机 | 回收时机 | 优缺点与适用场景 |
| :--- | :--- | :--- | :--- |
| **策略 A：仅 LL-HLS 兜底才转** | 仅 FLV 失败降级或拉 `master.m3u8` 时起转码 | 无人拉 HLS 后回收 | 最省算力，但 **FLV 观众无法切 720P/480P/360P**；仅适合纯原画极简项目 |
| **策略 B：进房即全档位转码** | 0 观众不转；第 1 个观众进房（即使看原画 FLV）就起转码 | 房间无人看后回收 | 切档零等待，但如果全场只看 1080P 原画 FLV 会白烧转码算力 |
| **策略 C：按子流/HLS 真实请求懒触发 + 衍生流感知回收（工业标准 · 本项目已落地）** | 进房看原画 FLV **0 转码**；仅当有人切 `720P/480P/360P`、切「自动 ABR / HLS」或 FLV 降级 LL-HLS 时触发（赛事房保留 `push_eager` 预热） | **仅衍生子流活跃或客户端非原画/HLS 保活续期才保留**；切回原画 FLV 超 `IdleTTL` 自动停转回收 | **成本与体验最优解**：全员原画 FLV = 0 转码；FLV 与 HLS 共享同一份转码子流（不重复花钱）；冷启动 2～4s 由“保持原画播放 + 就绪自动切入”无痛掩盖 |

* **实现链路与细节**：
  * `LiveABRManager` 使用 **Per-Room Singleflight 单飞锁**：100 个观众同时点击 `720P` 只会启动唯一 1 个 FFmpeg MOT 进程；
  * `ReapIdle` 定时扫描 `pull_on_demand` 任务，通过 `roomHasActiveDerivedViewers` **仅检查 `_720p / _480p / _360p` 衍生流 `Clients > 1`**（原画流观众绝不续命），并配合前端仅在非原画/HLS 时每 30 秒发送保活续期，做到“看低画质绝不误杀，回原画 FLV 准时回收”。
* **本项目代码映射**：`app/live-ctrl/internal/biz/abr.go`、`app/live-ctrl/internal/data/abr_runner.go`、`docs/09-live-abr-research-and-architecture.md`。

---

### 2.4 直播分发协议与播放器内核（CDN Delivery & Player）

* **专业知识**：
  * **三大拉流协议权衡**：
    * **HTTP-FLV（默认主力）**：延迟 **1.5～3 秒**，复用标准 HTTP CDN 成本最低，支持 PC/Android MSE；缺点是 iOS Safari 原生不支持 MSE。
    * **LL-HLS / HLS（全端兜底 + 自动 ABR）**：延迟 **2～4 秒**（LL-HLS）或 6～10 秒（标准 2s 切片 HLS），iOS/全端兼容性最好，原生支持 Multi-Variant `master.m3u8` 自适应码率。
    * **WebRTC 拉流（WHEP / 快直播）**：延迟 **300～800ms**，但 CDN 成本是 FLV 的 **3～10 倍**，仅用于强互动/答题/竞拍/VIP 房。
  * **首帧秒开（GOP Cache）**：SRS / CDN 边缘节点缓存最近 1 个完整 GOP（从最新 IDR 帧开始），新进房观众立收 IDR 帧即可解码出画，首帧时间从 ~2.5s 压到 **< 500ms**。
  * **保守 ABR 滞回算法（防乒乓切换）**：
    * **降级快**：实测带宽跌破当前码率 `0.95x` 或前向缓冲 `< 1.2s` → 立刻降到可承载的最高低档保流畅；
    * **升级慢**：必须连续 **3 个稳定切片**同时满足带宽 `≥ 1.35x` 下一档码率且缓冲 `≥ 2.0s` 才允许单级升档，彻底消灭在 720P/480P 之间来回抖动。
  * **直播暂停/恢复与 Live Edge 追帧**：
    * 直播不是点播。点击暂停后旧流缓冲必须丢弃，再次点击播放时不能从几分钟前的旧位置续播，而是**重建拉流/Seek 到最新直播边缘（Live Edge）**；
    * 轻微卡顿导致延迟漂移时，通过平滑追帧与恢复机制拉回最新切片。
  * **HTTP/2 + 差异化缓存头 + 内存态封装（tmpfs / JIT）**：
    * `.m3u8` 索引设置极短缓存：`Cache-Control: public, max-age=1, s-maxage=1, stale-while-revalidate=1` + `Link: <firstVariant>; rel=preload; as=fetch; crossorigin` + `Vary: Accept-Encoding`；
    * `.ts / .m4s` 不可变切片设置长缓存：`Cache-Control: public, max-age=60, immutable`；
    * `.flv` 实时流：`Cache-Control: no-store`；
    * 边缘/SRS HLS 切片目录使用 **Linux 内存盘 `tmpfs`** 或商用 CDN **JIT（Just-in-Time）实时打包**，避免全员看 FLV 时持续磨损硬盘与阻塞媒体进程 I/O。
* **业务常识**：
  * 生产默认策略一定是 **「HTTP-FLV 为主，FLV 不兼容或拉流失败时自动无缝降级 LL-HLS」**，兼顾 PC/Android 1.5s 低延迟与 iOS 全端可用性。
  * 热门赛事开播前需触发 **CDN 预热（Prewarm）**，提前把多档清单/首片拉到边缘节点，避免冷门清晰度回源毛刺。
* **本项目代码映射**：`web/apps/portal/src/pages/LiveRoomPage.tsx`、`web/apps/portal/src/utils/liveAbrPolicy.ts`、`web/apps/portal/src/lib/qualityControl.ts`、`web/apps/portal/src/lib/liveAbrStrategy.ts`、`web/apps/portal/vite.config.ts`。

---

### 2.5 实时连麦与混流旁路（RTC / Link-Mic & Egress）

* **专业知识**：
  * **为什么万人直播间不能全员进 WebRTC？**
    * WebRTC SFU（如 LiveKit）受限于房间扇出与 UDP 带宽成本，单房间并发远低于 CDN；工业界标准解法是 **「小圈子 SFU + 大盘 CDN 旁路」**：
      1. 仅主播 + 连麦嘉宾（2～9 人）进入 LiveKit SFU，享 **< 300ms** 双向音视频；
      2. 其余 10 万普通观众继续拉低成本 HTTP-FLV / LL-HLS；
      3. 通过 **LiveKit Egress（服务端混流旁路）**把 SFU 多路音视频合流为一路 RTMP 推回 SRS → CDN，让大盘观众听到/看到连麦画面。
  * **端侧音频 3A 与防啸叫/防回声**：
    * 开启 WebRTC 3A：`echoCancellation`（AEC 回声消除）、`noiseSuppression`（NS 降噪）、`autoGainControl`（AGC 自动增益）；
    * **防啸叫**：麦克风开启时**默认关闭本地耳返**（仅戴耳机用户手动开启，且闭麦时立即将耳返增益归零）；
    * **CDN-RTC 跨链路防重音**：上麦成功瞬间必须静音或切离 2～3 秒延迟的 CDN 播放器，只听 RTC 声音，防止 CDN 延迟声回采进麦克风；
    * **浏览器 Autoplay Policy 音频解锁**：远端音轨附加到 `<audio>` 后，浏览器可能拦截自动播放。必须监听 `RoomEvent.AudioPlaybackStatusChanged`，在用户点击“一键上麦并接入语音”或“解锁音频”手势内同步调用 `room.startAudio()` / `AudioContext.resume()`，并通过 WebRTC `getRTCStatsReport()` 观测真实 `inboundAudioPackets / outboundAudioPackets` 验证声音链路通畅。
* **业务常识**：
  * **界面解耦**：直播看播（视频 + 弹幕 + 送礼）与语音连麦测试/控制台应拆分为独立视图（如 `/live/:roomId` 与 `/link-mic/:roomId`），避免互动面板臃肿、连麦状态误干扰普通看播，并支持一键生成直达连麦室的访客测试链接（`?micUid=guest_xxx`）。
  * **双窗口匿名身份安全**：仅在开发环境 `optionalAuth` 且请求无 `Authorization` JWT 时，才接受严格匹配 `^guest(_[a-zA-Z0-9-]{1,32})?$` 的 `X-LinkMic-Guest-ID`，绝不允许伪造 `anchor_*` 等认证身份。
* **本项目代码映射**：`web/apps/portal/src/pages/LinkMicStudioPage.tsx`、`web/apps/portal/src/lib/linkMicRtc.ts`、`pkg/middleware/middleware.go`、`docs/delivery/phase-2/REQ-2.1-livekit-egress.md`。

---

### 2.6 高扇出互动信令（IM / 弹幕 / 点赞）

* **专业知识**：
  * **写放大与消息分级背压**：10 万人房间每秒 500 条弹幕 = 每秒 5000 万次下行推送，必须由专用长连接网关（如 Centrifugo）承载，并在业务层执行 **P0/P1/P2 三级策略**：
    * **P0（绝不丢弃）**：礼物特效、禁言/踢人、关播指令、连麦状态变化；
    * **P1（窗口聚合）**：点赞数、在线人数（服务端按 1～2s 合并广播增量）；
    * **P2（过载采样丢弃）**：高峰期普通文本弹幕与进房飘屏，保护连接网关不被打崩。
  * **消息去重与真实在线人数**：端侧维护滑动去重窗口防重连重复渲染；在线人数取 SRS 活跃拉流客户端数（减推流端）或长连接在线订阅数，**严禁前端写死假人数或定时刷假弹幕**。
* **业务常识**：
  * 互动连接失败（Centrifugo 短暂抖动）绝不能阻塞看播画面，前端应静默重连并展示连接状态徽标。
* **本项目代码映射**：`app/interact`、`web/apps/portal/src/lib/centrifugo.ts`、`web/apps/portal/src/lib/srsStreams.ts`、`docs/15-stage-6-interact-review.md`。

---

### 2.7 账务、礼物与贡献榜（Wallet & Billing）

* **专业知识**：
  * 任何涉钱逻辑（充值、送礼扣款）必须满足 **ACID 强一致 + 幂等防重放 + 可对账流水**：
    * PostgreSQL 事务内 `SELECT ... FROM billing.wallets WHERE user_uid = $1 FOR UPDATE` 悲观行锁校验余额并原子扣减；
    * 写入 `billing.gift_ledgers` 凭 `idempotency_key` 唯一索引防止网络超时重试导致重复扣款；
    * 同步写入房间贡献汇总表供排行榜实时查询；
    * **事务与广播解耦**：数据库事务提交成功后再异步推送 Centrifugo 礼物广播，绝不把外部网络 I/O 放进数据库长事务里。
* **业务常识**：
  * 直播商业化的核心闭环是「余额充值 → 送礼扣费 → 贡献榜实时刷新 → 全房广播特效」，数据必须 100% 真实落库、刷新页面不丢失。
* **本项目代码映射**：`app/interact/internal/data/postgres_wallet.go`、`app/interact/internal/data/contribution_store.go`。

---

### 2.8 智能调度（GSLB）、防盗链、DRM 与内容安全合规

* **专业知识**：
  * **多 CDN 调度（GSLB）**：直播绝不能单点依赖一家 CDN。GSLB 按用户地域/运营商 + 各家 CDN 实时 QoE 卡顿率 + 带宽单价下发主备多条签名线路（如阿里云 + 腾讯云），前端一键切线或播放失败自动容灾切换。
  * **内容安全防线**：
    * **URL 动态时效签名**：防静态 URL 被盗链白嫖高额 CDN 流量；
    * **明/暗水印**：画面叠加脱敏 UID + 实时时间戳，震慑与溯源录屏盗播；
    * **DRM（Widevine/FairPlay/ClearKey）**：体育赛事、付费演出等高价值版权直播必选；
    * **实时内容审核（合规生命线）**：旁路按 1～5 秒抽关键帧 + 音频 ASR 送审 AI 涉黄/涉政/暴恐模型与人工复核，一旦违规立刻调用 `live-ctrl.ForceCutoff` 实现 **≤ 3 秒全链路强断**（踢原画 + 踢衍生子流 + 封房 + 广播下线）。
* **本项目代码映射**：`app/gslb-cdn`、`app/drm-license`、`docs/04-drm-security-and-cdn.md`、`docs/16-stage-7-drm-gslb-review.md`。

---

### 2.9 直播转点播（DVR → VOD）与 2.10 全链路 QoE 可观测

* **DVR → VOD 链路复用**：
  * 关播时 SRS 触发 `OnSrsDvr` 回调，将录制文件交给 `media-vod` 异步转码切片沉淀为点播回放；
  * **关键细节**：`OnSrsDvr` 必须过滤掉 MOT 衍生子流（`_720p/_480p/_360p`），**只录制原画主推流**，避免同一场直播生成 4 份重复回放并浪费存储与转码费。
* **全链路 QoE 监控**：
  * 核心体验指标：**TTFF（首帧耗时 < 1s）**、**Rebuffer Ratio（卡顿率）**、**Playback Error Rate（播放失败率）**、**Glass-to-Glass Latency（端到端延迟）**、**WebRTC RTP `packetsLost / jitter / RTT`**；
  * 端侧必须内存聚合、低频批量上报，**上报失败直接丢弃（严禁重试风暴）**，服务端异步写入时序分析库（如 Kafka → ClickHouse），并反向驱动 GSLB 熔断故障 CDN 节点。
* **本项目代码映射**：`app/media-vod`、`app/qoe-ingest`、`docs/17-stage-8-qoe-review.md`。

---

## 三、核心端到端实现链路

### 链路 1：策略 C 全生命周期（原画 FLV 零转码 → 按需懒触发 → 平滑冷启动 → 自动回收）

```mermaid
sequenceDiagram
    autonumber
    actor Anchor as "主播 (OBS/FFmpeg)"
    participant SRS as "SRS 5 (tmpfs 内存盘)"
    participant LiveCtrl as "live-ctrl (FSM + LiveABRManager)"
    participant BFF as "bff-web (无状态聚合)"
    actor Viewer as "Web 观众端 (Portal)"

    Anchor->>SRS: RTMP 推原画流 /live/room_x?key=sk_...
    SRS->>LiveCtrl: 内网 on_publish Webhook (hook_secret/HMAC)
    LiveCtrl-->>SRS: 校验通过，房间置 LIVE (pull_on_demand: 0 转码)

    Viewer->>BFF: GET /api/v1/live/rooms/room_x/enter
    BFF->>LiveCtrl: GetRoom (强依赖)
    BFF->>SRS: 只读探测原画分辨率 (0 EnsureLiveABR 调用)
    BFF-->>Viewer: 返回 FLV/HLS 线路 + 可选档位 [origin,720p,480p,360p]
    Viewer->>SRS: 默认拉取 /srs-live/live/room_x.flv (原画 1080P · 零转码)

    Note over Viewer,SRS: 观众点击切换 720P (或切自动 ABR / FLV 降级 LL-HLS)
    Viewer->>BFF: POST /api/v1/live/rooms/room_x/abr/ensure (或 GET master.m3u8)
    BFF->>LiveCtrl: EnsureLiveABR (Per-Room Singleflight 单飞锁)
    LiveCtrl->>SRS: 启动唯一 FFmpeg MOT 进程 (2s 固定 GOP, scenecut=0)
    Note over Viewer: 冷启动 2~4s 保持原画播放不断流，每秒轮询 SRS 活跃流
    SRS-->>Viewer: 探测到 room_x_720p 就绪 -> 自动切入低延迟 _720p.flv
    loop 每 30s (仅非原画/HLS 播放期间)
        Viewer->>BFF: POST /abr/ensure 续期 lastViewerAt
    end

    Note over Viewer,LiveCtrl: 观众切回「原画 FLV」-> 前端立即停止续期
    LiveCtrl->>SRS: Reaper 扫描超过 IdleTTL，检查衍生流 Clients == 1
    LiveCtrl->>SRS: 优雅终止 FFmpeg MOT 进程，回收全部转码算力
```

### 链路 2：高并发送礼扣款 + 贡献榜 + 实时广播

```mermaid
sequenceDiagram
    autonumber
    actor Viewer as "观众端"
    participant BFF as "bff-web"
    participant Interact as "interact"
    participant PG as "PostgreSQL (billing)"
    participant Cent as "Centrifugo"

    Viewer->>BFF: POST /api/v1/interact/gifts (含 idempotency_key)
    BFF->>Interact: SendGift gRPC (透传 callerIdentity)
    Interact->>PG: BEGIN; SELECT balance FROM billing.wallets FOR UPDATE
    alt 幂等键已存在
        PG-->>Interact: 返回历史成功流水 (不重复扣款)
    else 余额足够
        Interact->>PG: UPDATE wallets 扣款 + INSERT gift_ledgers + UPSERT 贡献榜
        Interact->>PG: COMMIT
        Interact-->>Cent: 异步发布 P0 礼物广播到房间频道
        Cent-->>Viewer: 全房实时渲染礼物特效 + 更新贡献榜
    else 余额不足
        Interact->>PG: ROLLBACK
        Interact-->>BFF: 返回业务错误码 (余额不足)
    end
```

---

## 四、实机踩坑与工程红线复盘（本项目真实沉淀）

以下 8 条问题均在本项目真实服务与 Playwright 零 Mock 实机验收中亲手触发并根治，具有极高的生产复现概率：

| # | 真实故障现象 | 底层根因 | 根治方案与工程红线 |
| :--- | :--- | :--- | :--- |
| **1** | 4 路并发切片时，SRS `:1985` HTTP API 间歇超时 `context deadline exceeded`，导致拉流与对账失败 | **SRS 5 为单线程协程（State-Threads）模型**；将 Windows NTFS 目录跨 WSL2 9P 绑定挂载给 SRS 写 `.ts` 切片时，内核同步文件 I/O 会阻塞整个 SRS 事件循环数秒 | 将 SRS HLS 输出目录挂载为**原生 Linux 内存盘 `tmpfs`（如 256MB）**（生产使用边缘 JIT 内存打包），写延迟降至微秒级，同时零硬盘损耗、不占宿主机 C 盘 |
| **2** | Go 服务定时调 SRS `:1985/api/v1/streams/` 偶发卡死至超时 | Go 默认 `http.Transport` 复用 HTTP/1.1 Keep-Alive 连接，经容器端口转发访问 SRS 轻量 `http_api` 时容易踩中对端已关闭的半开连接 | 在 `pkg/media/srs/client.go` 克隆默认 Transport 并显式设置 **`DisableKeepAlives: true`** |
| **3** | 策略 C 下切回原画 FLV 后转码永不回收；或观看 HLS 切档期间转码被突然杀掉 | ① `ReapIdle` 把原画流 `Clients > 1` 也算作续期依据；② 前端 30s 保活 `useEffect` 依赖 `qualityId`，每次切档重置计时器导致续期饿死撞上 `IdleTTL` | ① 收紧为 **`roomHasActiveDerivedViewers`**（仅衍生子流 `Clients > 1` 续期）；② 用 `useRef` 持有当前清晰度不重置 30s 定时器 + 切 HLS 档位时立即续期 + `IdleTTL ≥ 2× 保活间隔` |
| **4** | `1080P` 切 `720P` 正常，但切 `480P` 长时间卡死、切档延迟大 | 非固定 GOP（场景切帧不对齐）+ `master.m3u8` 中 `480p` `CODECS` 元数据与编码 Profile 不一致 | 所有 MOT 输出强制 **`-bf 0 -sc_threshold 0 -x264-params keyint=60:min-keyint=60:scenecut=0:open_gop=0 -force_key_frames "expr:gte(t,n_forced*2)"`**，并规范对齐 `CODECS` |
| **5** | 直播点击暂停几秒后再点播放，仍从旧画面续播 | 播放器未清理暂停期间堆积的旧缓冲，恢复时继续消费历史时间轴 | 暂停恢复时主动丢弃过期旧缓冲并重建拉流 / Seek 至 **Live Edge**；卡顿恢复同步对齐最新切片 |
| **6** | 连麦房间信令与 LiveKit 均显示已连接，但测试账号实际听不到远端声音 | ① 邀请链接落到普通看播页导致未连接 LiveKit；② 浏览器 Autoplay Policy 静默拒绝 `<audio>.play()` | 拆分独立连麦室 `/link-mic/:roomId`；监听 `RoomEvent.AudioPlaybackStatusChanged`，在用户点击手势内同步调用 `startAudio()` / `AudioContext.resume()`，并用 `getRTCStatsReport()` 校验真实 `inboundAudioPackets > 0` |
| **7** | 同机双窗口测试连麦时两个匿名访客互相顶号 | 两个窗口默认同为 `guest`，且若无校验接受任意 header 会有越权伪造主播风险 | 仅在 `optionalAuth` 且无 JWT 时接受严格正则 `^guest(_[a-zA-Z0-9-]{1,32})?$` 的 `X-LinkMic-Guest-ID`，永不覆盖已认证 JWT |
| **8** | 前端看起来“很热闹”，实则全是假在线人数、假弹幕、假余额，掩盖后端断链 | 早期原型残留硬编码假数据，测试中若使用路由 Mock 会让真实集成故障逃逸 | **零假数据 + 零 Mock E2E 红线**：彻底剥离所有前端 seed/mock，用真实 PG + SRS + LiveKit + Centrifugo + Playwright 校验刷新后数据持久化与真实音视频帧/RTP 包推进 |

---

## 五、当前项目落地度与生产演进清单

| 能力域 | 当前仓库落地状态 | 生产环境进一步演进建议 |
| :--- | :--- | :--- |
| 控制面 FSM + 内网 Webhook 鉴权 + 巡检对账 | ✅ 已闭环（PG 持久化 + 集成测试 + E2E） | 生产启用 TLS/mTLS 内网隔离、多副本分布式锁防对账重复扫描 |
| BFF 并发聚合 + 分级降级 + 无状态红线 | ✅ 已闭环（`≤1.5s` 超时 + `degraded_modules`） | 接入生产级限流熔断配置中心与 OpenTelemetry 链路追踪 |
| 推流/拉流 + 策略 C 懒触发转码 + 内存盘 `tmpfs` | ✅ 已闭环（默认 FLV + LL-HLS 兜底 + 策略 C + 2s 固定 GOP + 保守 ABR） | 转码算力迁至独立 GPU/NVENC 池（`transcode-worker` 扩容）+ 商用 CDN 边缘 JIT 封装 |
| 实时连麦（3A/设备切换/解锁/独立测试室） | ✅ 已闭环（LiveKit SFU 双向语音 + RTP 遥测） | 接入 **LiveKit Egress 混流旁路**（`REQ-2.1`）推回 SRS，实现大盘观众收听连麦 |
| 真实互动信令 + 强一致账务/礼物/贡献榜 | ✅ 已闭环（Centrifugo + PG `FOR UPDATE` 行锁 + 幂等流水） | 万人大房补齐服务端 P1 点赞聚合与 P2 弹幕过载丢弃限流 |
| 多 CDN 调度 + DRM + 水印 + 合规风控 | ✅ GSLB/DRM/明水印/3 秒强断已落地 | 补齐旁路定时抽帧 + 音频 ASR 接入 AI 内容审核与人工高危复核台 |
| 关播 DVR 转 VOD + QoE 采集 | ✅ 链路与服务底座已落地 | 生产接入对象存储生命周期自动沉降 + Kafka → ClickHouse 大盘 + QoE 自动驱动 GSLB 熔断 |
