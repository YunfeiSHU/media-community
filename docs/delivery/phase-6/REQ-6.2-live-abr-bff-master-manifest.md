# REQ-6.2：BFF 动态 Multi-Variant `master.m3u8` 聚合与本地无 CDN 契约

- **所属阶段**：阶段 6（本地直播实时 ABR 演进 · 无商用 CDN 闭环）
- **关联主文档**：[09 直播实时 ABR 架构调研与评审](../../09-live-abr-research-and-architecture.md) / [REQ-6.1](REQ-6.1-live-abr-transcoder.md)
- **状态**：已验收（`deepseek-harness` ACP `743c4e7d-1ae4-4f99-85bc-1497d7eec5ae` 编码实现，Antigravity 主控审查终验）
- **Git Commit**：`feat(req-6.2)`（见提交记录）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
SRS 5 原生不会把原画流与转码衍生子流聚合成 RFC-8216 Multi-Variant `master.m3u8`。本需求在 `bff-web` 实现**按需拉流触发联动**与**实时动态 `master.m3u8` 渲染端点**，在不依赖任何商用 CDN 的前提下，让本地浏览器（经 Vite 代理）直接通过标准 HLS Master Playlist 获得无感 ABR 与冷启动降级体验。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（BFF Protobuf 契约向后兼容扩展）**：
  - `api/bff/web/v1/bff.proto` 的 `EnterLiveRoomResponse` 新增：
    - `string abr_master_hls_url = 6;`
    - `repeated common.v1.MediaProfile abr_profiles = 7;`
    - `string abr_mode = 8;`
  - 执行 `buf lint && buf generate`，保持所有既有字段编号与 JSON 映射不变。
- [x] **AC-2（`EnterLiveRoom` 按需触发与优雅降级）**：
  - `BffUsecase.EnterLiveRoom` 在房间处于 `LIVE` 或 `LINK_MIC` 状态时，在既有 `1.5s` 聚合超时内并发调用 `live-ctrl.EnsureLiveABR` 触发/续期按需转码；
  - 若 `EnsureLiveABR` 失败或未配置，记录 `degraded_modules: "live-abr"` 并优雅降级返回单原画兜底，绝不阻塞进房。
  - 返回的 `abr_master_hls_url` 为 `/api/v1/live/rooms/{room_id}/master.m3u8`。
- [x] **AC-3（动态 `master.m3u8` HTTP 端点与冷启动零 404）**：
  - `app/bff-web/internal/server/http.go` 注册原生 HTTP 路由 `GET /api/v1/live/rooms/{room_id}/master.m3u8`；
  - 每次请求响应头设置 `Content-Type: application/vnd.apple.mpegurl; charset=utf-8` 与 `Cache-Control: no-cache, no-store, must-revalidate`；
  - 处理流程：
    1. 校验房间存在且未被封禁（封禁返回 `403`，不存在返回 `404`）；
    2. 调用 `live-ctrl.EnsureLiveABR` 触发并刷新观众续期（保持按需转码活跃）；
    3. 结合 SRS 活跃流探测结果（`pkg/media/srs.Client.ListActiveStreams`），只把**当前在 SRS 中真实活跃**的 `origin` 主推流及 `_720p / _480p / _360p` 衍生子流写入 `#EXT-X-STREAM-INF`；
    4. Variant URI 使用本地同源代理路径 `/srs-live/<app>/<stream>.m3u8`（支持环境变量 `LIVE_HLS_PUBLIC_PREFIX` 覆盖，默认 `/srs-live`），按带宽从高到低排序；
    5. 冷启动期若子流尚未推上 SRS，清单仍包含合法的 `origin` 变体，确保 `hls.js` 零 404 立刻起播。
- [x] **AC-4（单元测试与回归全通过）**：
  - 覆盖纯函数 `RenderLiveMasterPlaylist`（多档排序、CODECS 标注、带宽估算、空流处理）、冷启动仅原画降级、全档位就绪多变体输出、封禁房间 403、`EnterLiveRoom` 优雅降级等单测。

### 1.3 架构边界与红线约束
- **MUST DO**：严禁 `bff-web` 直连 PostgreSQL/Redis；SRS 活跃流探测必须设短超时（`<= 800ms`），失败时自动回退为仅包含 `origin` 的单变体清单。
- **MUST NOT**：不修改 `web/`、`migrations/`、`deploy/`；不引入任何商用 CDN 域名硬编码。

---

## 2. 方案设计（Technical Design）

### 2.1 模块与目录设计
```text
api/bff/web/v1/
└── bff.proto                 # EnterLiveRoomResponse 新增 abr_master_hls_url / abr_profiles / abr_mode

app/bff-web/
├── internal/
│   ├── biz/
│   │   ├── bff.go            # EnterLiveRoom 并发调用 EnsureLiveABR + 降级封装
│   │   ├── live_abr.go       # LiveStreamProber 接口、BuildLiveMasterPlaylist(ctx, roomID)、RenderLiveMasterPlaylist
│   │   └── live_abr_test.go  # 完整单测覆盖
│   ├── server/
│   │   ├── http.go           # 注册 GET /api/v1/live/rooms/{room_id}/master.m3u8 原始 M3U8 处理器
│   │   └── http_test.go      # HTTP 路由、Content-Type、Cache-Control、403/404/200 测试
│   └── service/
│       └── bff.go            # 透传 MasterPlaylist 构建入口
└── cmd/bff-web/main.go       # 注入 SRS HTTP API 客户端（SRS_API_URL 默认 http://127.0.0.1:1985）
```

### 2.2 关键数据结构与渲染格式
```m3u8
#EXTM3U
#EXT-X-VERSION:3
#EXT-X-INDEPENDENT-SEGMENTS
#EXT-X-STREAM-INF:BANDWIDTH=5000000,RESOLUTION=1920x1080,CODECS="avc1.640028,mp4a.40.2",NAME="origin"
/srs-live/live/room_882941.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=2628000,RESOLUTION=1280x720,CODECS="avc1.4d401f,mp4a.40.2",NAME="720p"
/srs-live/live/room_882941_720p.m3u8
```

### 2.3 容错、降级与测试策略
- `EnsureLiveABR` 与 SRS 探测均采用有界超时与降级兜底；
- 运行 `buf lint`、`go vet ./...`、`go test -race -count=1 ./app/bff-web/...`。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- 修改：`api/bff/web/v1/bff.proto`、`api/bff/web/v1/bff.pb.go`、`app/bff-web/internal/biz/bff.go`、`app/bff-web/internal/biz/bff_test.go`、`app/bff-web/internal/service/bff.go`、`app/bff-web/internal/server/http.go`、`app/bff-web/internal/server/http_test.go`、`app/bff-web/cmd/bff-web/main.go`。
- 新增：`app/bff-web/internal/biz/live_abr.go`、`app/bff-web/internal/biz/live_abr_test.go`。

### 3.2 关键实现细节与偏离说明
- DS Harness 会话 `743c4e7d-1ae4-4f99-85bc-1497d7eec5ae`（上下文 126k）一次性完成全部编码、自修 2 处 `staticcheck` 告警并全绿通过。
- `ensureLiveABRSafe` 对嵌入未实现 `EnsureLiveABR` 的测试桩增加 panic recover 降级保护，确保所有历史测试无缝向后兼容。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `go test -race -count=1 ./app/bff-web/...`：全部通过（覆盖 `RenderLiveMasterPlaylist`、冷启动仅 `origin`、全档位降序排列、SRS 探测超时/错误降级、封禁 403 / 不存在 404 / HTTP 响应头、`EnterLiveRoom` 并发按需触发与降级）。

### 4.2 回归测试结果
- `buf lint`：通过。
- `go vet ./...`：通过。
- `golangci-lint run ./app/bff-web/...`：`0 issues`。
- 跨模块回归 `go test -race -count=1 ./app/live-ctrl/...`：全部通过。

### 4.3 验收结论
AC-1 ~ AC-4 全部满足，零竞态、零 lint 告警、无商用 CDN 硬编码，准予合入并推进 `REQ-6.3`。
