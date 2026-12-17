# 04. 版权保护（DRM / 水印）、多云 CDN 与 Web 端兼容规范

本项目面向 **PC 浏览器 + 移动端 H5（含 iOS Safari）** 且要求**严格版权保护与 10万+ 高并发成本控制**，本文档固化全端兼容方案、DRM 加密标准、防盗链及多云 CDN 调度规范。

---

## 1. Web 全浏览器（PC / H5）协议与编码兼容矩阵

iOS Safari 不支持传统 `HTTP-FLV`，且强制使用 FairPlay DRM，因此必须按能力矩阵统一封装前端播放器 SDK：

| 终端 / 浏览器 | 点播 / 加密流方案 | 常规直播拉流方案 | 连麦互动方案 | DRM 方案 |
| :--- | :--- | :--- | :--- | :--- |
| **Chrome / Edge / Firefox (PC)** | DASH (`.mpd`) + CMAF (`Shaka Player`) | HTTP-FLV (`mpegts.js`) 或 LL-HLS | WebRTC (`LiveKit SDK`) | **Widevine** |
| **Android 移动端浏览器 / WebView** | DASH (`.mpd`) + CMAF (`Shaka Player`) | LL-HLS (`hls.js`) 或 HTTP-FLV | WebRTC (`LiveKit SDK`) | **Widevine** |
| **macOS / iOS Safari (H5)** | HLS (`.m3u8`) + CMAF (`Shaka` / 原生) | HLS / LL-HLS (fMP4) | WebRTC (`LiveKit SDK`) | **FairPlay (FPS)** |

### 编码降本策略（H.264 兜底 + H.265 优先）
- **H.264 (AVC)**：全量产出，作为所有端和旧浏览器的 100% 兜底基线。
- **H.265 (HEVC)**：针对高热度点播与核心直播间产出 H.265 码流；Web 播放器启动时通过 `MediaCapabilities.decodingInfo()` 探测是否支持硬件解码 H.265，支持（如 Safari、现代 Chrome/Edge）则优先下发 H.265，在 200 Gbps 峰值带宽下可节省 **30%+ CDN 带宽费用**。

---

## 2. 版权保护三层防线（防盗链 + DRM + 双水印）

### 2.1 第一层：传输与 URL 防盗链
- **全站 HTTPS / WSS**：禁止明文 HTTP 播放（EME/DRM 与 WebRTC 均强制安全上下文）。
- **短时效签名 URL**：由 `gslb-cdn` 统一签发，有效期 **5~15 分钟**，签名因子包含：`路径 + 过期时间戳 + 随机盐 + 用户 UID/IP 前缀 + CDN AuthKey`。
- **边缘策略**：CDN 开启 `Referer` 白名单（防第三方站点外链盗播）+ 单 IP 异常高频拉流限流。

### 2.2 第二层：CMAF + CBCS 统一加密（一份切片通吃全端）

> **核心规范**：严禁为 Widevine 和 FairPlay 分别切片存储两份媒体文件！

- **封装标准**：`transcode-worker` 统一调用 `Shaka Packager` 生成 **CMAF（fMP4 切片）**，加密模式必须指定为 **`cbcs`（CENC AES-CBC 采样加密）**。
- **单份存储双清单**：同一份 `.m4s` 加密切片，同时生成一份 DASH `.mpd`（给 Widevine 端）和一份 HLS `.m3u8`（给 FairPlay 端），**直接节省 50% 存储并使 CDN 缓存命中率翻倍**。
- **License 鉴权时序**：

```mermaid
sequenceDiagram
    participant Player as Web 播放器 (Shaka)
    participant BFF as bff-web
    participant CDN as 商用 CDN
    participant DRM as drm-license (Go)
    participant KMS as Multi-DRM KMS (Widevine/FairPlay)

    Player->>BFF: 1. 请求播放信息 (带用户 JWT)
    BFF-->>Player: 2. 返回多线路签名播放 URL + 短期一次性 DRM PlayToken + 水印参数
    Player->>CDN: 3. 拉取 .mpd / .m3u8 清单与首个加密分片 (带防盗链签名)
    CDN-->>Player: 4. 返回加密分片与 KeyID (PSSH / EXT-X-KEY)
    Player->>DRM: 5. 发起 License Challenge (Header 带一次性 PlayToken)
    DRM->>DRM: 6. 校验 PlayToken 有效性、会员/付费权限、防并发多端共享
    DRM->>KMS: 7. 代理转发 Challenge 获取授权 License
    KMS-->>DRM: 8. 返回加密 License
    DRM-->>Player: 9. 下发 License 给浏览器 CDM 硬件/软件解密模块
    Player->>Player: 10. 安全解密渲染 + 叠加 Canvas 动态防录屏水印
```

### 2.3 第三层：防录屏双水印（暗水印 + 动态明水印）
1. **视频暗水印（盲水印）**：高价值付费内容在 `transcode-worker` 转码或 `LiveKit Egress` 混流阶段嵌入不可见数字盲水印，发生盗录外泄时可通过算法提取溯源批次/来源。
2. **前端动态明水印**：由 `drm-license` 下发配置，Web 播放器在视频画面上方叠加独立 **Canvas 图层**，以低透明度随机漂移显示 `脱敏 UID + 时间戳`；同时挂载 `MutationObserver` 守护节点，一旦检测到用户通过开发者工具隐藏/删除水印节点，立即暂停播放并上报风控。

---

## 3. 多云 CDN 调度与容灾规范（`gslb-cdn`）

在 10万+ 并发规模下，单一 CDN 厂商的区域故障或劫持会直接导致大面积黑屏，必须固化以下调度规范：

1. **多厂商接入**：同时接入 **2~3 家** 商用 CDN（主线路 + 备线路 + 溢出线路），每家均配置统一风格的防盗链算法与 CORS 响应头。
2. **回源保护（Origin Shield）**：
   - 直播场景严禁让全国数百个 CDN 边缘节点直接穿透回源 SRS Origin；必须启用 CDN 厂商的 **回源合并 / 二级中心缓存（L2 Shield）**，并在自建侧保留 SRS Edge Shield 缓冲层。
   - 点播场景开启 Range 回源，禁止边缘节点反复拉取整片源视频。
3. **动态调度与无感切流**：
   - `gslb-cdn` 根据 `客户端 IP 归属地/运营商 + Nacos 实时权重表 + ClickHouse 实时 QoE 健康度`，每次进房至少返回 **主/备 2 条不同 CDN 厂商的签名 URL**；
   - Web 播放器 SDK 内置故障自愈：当主线路首帧超时（`> 4s`）、连续 2 个分片拉取失败或返回 `403/5xx` 时，**前端自动无缝切换至备用 CDN URL**，并向 `qoe-ingest` 上报切换事件。
4. **防盗链签名刷新**：直播长时间观看超过签名有效期时，播放器在剩余 2 分钟前静默调用 `bff-web` 续签新 URL（或仅对 `.m3u8` / 建连鉴权，避免播放中途因签名过期断流）。

---

## 4. 内容安全与实时合规约束

- **点播审核**：上传转码完成后必须经过“视频抽帧鉴黄/鉴暴 + 音频 ASR 违禁词检测”，审核状态为 `APPROVED` 后方可对外分发。
- **直播审核**：SRS 按固定间隔（如普通房 10~30s、新开播/高风险房 3~5s）抽帧送审；一旦命中高危违规，`live-ctrl` 需在 **3 秒内** 调用 SRS/LiveKit 强制断流 API 并通过 Centrifugo `room_sys` 频道通知所有观众封禁关房。
- **弹幕审核**：`interact` 对所有聊天与弹幕文本做本地敏感词 Trie 树初筛 + 异步/同步内容安全复检，命中违规词禁止广播并触发用户禁言风控。
