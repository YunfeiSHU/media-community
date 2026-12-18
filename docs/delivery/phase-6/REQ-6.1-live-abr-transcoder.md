# REQ-6.1：直播实时 ABR 转码引擎与按需生命周期管理

- **所属阶段**：阶段 6（本地直播实时 ABR 演进 · 无商用 CDN 闭环）
- **关联主文档**：[09 直播实时 ABR 架构调研与评审](../../09-live-abr-research-and-architecture.md) / [03 服务边界与规范](../../03-service-boundaries-and-specs.md)
- **状态**：已验收（`deepseek-harness` ACP `27108f21-dc70-4f33-b3dd-b6a9f112b41a` 编码实现，Antigravity 主控审查终验）
- **Git Commit**：`feat(req-6.1)`（见提交记录）

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
当前直播链路（`SRS 5` + `live-ctrl`）仅透传单路原画流，既无法适配弱网观众，也缺乏按需转码的成本控制能力。本需求在本地开发环境下落地工业界标准的**按需拉流触发转码（`pull_on_demand`，默认）+ 赛事/高优房推流即转码（`push_eager`）**双模直播实时 ABR 引擎，做到零商用 CDN 依赖、只降不升、2s 对齐 GOP、防递归钩子、无人自动回收及 3s 强断联动。

### 1.2 需求清单与验收标准（AC）
- [x] **AC-1（SRS 活跃流探测与衍生流解析）**：
  - `pkg/media/srs` 新增 `ListActiveStreams(ctx)` 调用 SRS `GET /api/v1/streams/`，解析活跃流的 `app`、`name`、`client_id`、`width`、`height`、`bitrate_kbps`、`video_codec`、`audio_codec`；
  - 新增纯函数 `ParseDerivedStreamName(stream string) (baseStream, quality string, ok bool)` 与 `ExtractQueryParam(param, key string) string`，准确识别 `<base>_(720p|480p|360p)` 衍生子流。
- [x] **AC-2（FFmpeg MOT 实时转码与梯队纯算法）**：
  - `app/live-ctrl/internal/biz/abr.go` 实现只降不升梯队计算 `BuildLiveABRLadder(srcWidth, srcHeight int32) []LiveABRRung`（`>=1080p → 720p/480p/360p`、`>=720p → 480p/360p`、`>=480p → 360p`、`<480p → 空`）；
  - 实现 MOT 单解多编 FFmpeg 参数构造 `BuildLiveMOTArgs(inputURL string, targets []LiveABRTarget, useNVENC bool) []string`，包含 `-filter_complex split`、`-r 30 -g 60 -keyint_min 60 -sc_threshold 0 -force_key_frames "expr:gte(t,n_forced*2)"`、低延迟 preset（CPU `ultrafast/zerolatency`、NVENC `p1/ull/zerolatency`），支持硬件编码失败自动回退软编。
- [x] **AC-3（双模按需生命周期与空闲 TTL 回收）**：
  - 新增 `LiveABRManager`（支持 `pull_on_demand` / `push_eager` / `off`，环境变量 `LIVE_ABR_MODE` 默认 `pull_on_demand`、`LIVE_ABR_IDLE_TTL` 默认 `90s`、`LIVE_ABR_INTERNAL_TOKEN`、`LIVE_ABR_USE_NVENC`）；
  - 同一房间并发调用 `EnsureRoomABR` 幂等单飞，仅启动 1 个转码任务并刷新 `lastViewerAt`；
  - `pull_on_demand` 模式下超过 `IdleTTL` 无观众续期自动停止转码释放资源；`push_eager` 模式随推流立即启动，随断流停止。
- [x] **AC-4（Webhook 隔离与 3s 强断联动）**：
  - `OnSrsPublish` 识别合法 `abr_token` 的衍生子流 `<stream>_(720p|480p|360p)`，返回 `code: 0` 放行，不修改房间状态、不递归启动转码，并记录衍生流 `client_id`；伪造 token 的衍生流返回 `code: 403`；
  - `OnSrsUnpublish` 主流断流时立即停止房间 ABR 转码；衍生子流断流不将直播间置为 `IDLE`；
  - `OnSrsDvr` 忽略衍生子流，仅对原画主推流触发回放；
  - `ForceCutoff` 并发调用 `StopRoomABR` 并踢除主推流与所有衍生子流 `client_id`，严格满足 `<= 3s` SLA。
- [x] **AC-5（Proto 契约与本地 SRS 配置）**：
  - `api/live/v1/live.proto` 向后兼容新增 `EnsureLiveABR(EnsureLiveABRRequest) returns (EnsureLiveABRResponse)` RPC（供 `bff-web` 拉流触发与续期），并通过 `buf lint && buf generate`；
  - `local-infra/configs/srs.conf` 补充 `hls_cleanup on;` 与明确 `hls_fragment 2` / `hls_window 10`。

### 1.3 架构边界与红线约束
- **MUST DO**：转码执行器抽象为 `LiveTranscodeRunner` 接口（业务层与 `os/exec` 解耦），保证全部单元测试可在无真实 SRS/FFmpeg 进程下毫秒级 `-race` 通过；所有 goroutine 与子进程必须支持 `context` 取消与进程退出清理，禁止僵尸进程泄露。
- **MUST NOT**：不得破坏 `api/live/v1` 既有 RPC/字段兼容性；不得修改 `web/`、`app/bff-web/`、`migrations/`、`deploy/`；严禁在 `OnSrsPublish` 中同步阻塞等待 FFmpeg 启动完成。

---

## 2. 方案设计（Technical Design）

### 2.1 模块与目录设计
```text
pkg/media/srs/
├── client.go           # 新增 StreamInfo、ListActiveStreams、ParseDerivedStreamName、ExtractQueryParam
└── client_test.go      # 覆盖流列表解析、衍生流解析、token 提取

api/live/v1/
└── live.proto          # 新增 LiveAbrProfile、EnsureLiveABRRequest/Response、EnsureLiveABR RPC

app/live-ctrl/
├── internal/
│   ├── biz/
│   │   ├── abr.go          # LiveABRMode、LiveABRRung、BuildLiveABRLadder、BuildLiveMOTArgs、LiveABRManager
│   │   ├── abr_test.go     # 梯队、MOT参数、单飞幂等、Idle TTL回收、双模式、NVENC回退单测
│   │   ├── live.go         # 注入可选 LiveABRController；OnSrsPublish/Unpublish/Dvr 衍生流隔离
│   │   ├── linkmic.go      # ForceCutoff 并发停止 ABR 并踢除衍生子流 client_id
│   │   └── live_abr_hook_test.go # Webhook防递归、伪造token拒绝、防重复DVR、3s强断联动单测
│   ├── data/
│   │   ├── abr_runner.go   # 真实 FFmpeg MOT 进程执行器（含 NVENC 回退软编）+ SRS StreamProber 适配器
│   │   └── live_repo.go    # （保持接口兼容；衍生 client_id 由内存映射或管理器追踪）
│   └── service/
│       └── live.go         # 实现 EnsureLiveABR gRPC 方法
└── cmd/live-ctrl/
    └── factory.go          # 装配 LiveABRManager 与 Reaper 优雅启停

local-infra/configs/srs.conf # 补全 hls_cleanup on 等本地低延迟 HLS 配置
```

### 2.2 关键接口与数据结构
- `api/live/v1/live.proto` 新增（`import "common/v1/common.proto";`）：
  - `EnsureLiveABRRequest { string room_id = 1; bool force_eager = 2; }`
  - `EnsureLiveABRResponse { string mode = 1; bool transcoding_active = 2; string master_stream = 3; string srs_app = 4; repeated common.v1.MediaProfile profiles = 5; }`
  - 注：沿用 `common.v1.MediaProfile`（含 `quality`, `width`, `height`, `bitrate_kbps`, `codec`, `playlist_path`），避免重复造轮子。
- `biz.LiveABRController`（可选挂载至 `LiveUsecase`，保持现有 `NewLiveUsecase` / `wire.go` 向后兼容）：
  - `Mode() LiveABRMode`
  - `InternalToken() string`
  - `OnOriginPublished(ctx, room) error`（`push_eager` 时异步启转，`pull_on_demand` 时仅登记/不启转）
  - `EnsureRoomABR(ctx, room, forceEager) (*livev1.EnsureLiveABRResponse, error)`（拉流/进房按需触发+续期+返回当前就绪/目标梯队）
  - `StopRoomABR(ctx, roomID) error`
  - `TrackDerivedClient(roomID, clientID string)` / `PopDerivedClients(roomID string) []string`
  - `ReapIdle(now time.Time) int`

### 2.3 容错、降级与测试策略
- **降级**：SRS HTTP API 探测失败时默认按 `1080p` 原画或直接降级返回仅 `origin` 档位，不阻断正常观看；FFmpeg 二进制缺失或 NVENC 报错时自动降级软编或仅保留原画。
- **测试**：`go test -race -count=1 ./pkg/media/srs/... ./app/live-ctrl/...` + `buf lint` + `go vet ./...`。

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单
- 修改：`pkg/media/srs/client.go`、`pkg/media/srs/client_test.go`、`api/live/v1/live.proto`、`api/live/v1/live.pb.go`、`api/live/v1/live_grpc.pb.go`、`app/live-ctrl/internal/biz/live.go`、`app/live-ctrl/internal/biz/linkmic.go`、`app/live-ctrl/internal/service/live.go`、`app/live-ctrl/cmd/live-ctrl/factory.go`、`local-infra/configs/srs.conf`。
- 新增：`app/live-ctrl/internal/biz/abr.go`、`app/live-ctrl/internal/biz/abr_test.go`、`app/live-ctrl/internal/biz/live_abr_hook_test.go`、`app/live-ctrl/internal/data/abr_runner.go`。

### 3.2 关键实现细节与偏离说明
- DS Harness 会话 `27108f21-dc70-4f33-b3dd-b6a9f112b41a`（56 次工具调用 0 失败，上下文 132k）单轮完成全部核心编码与测试。
- 主控验收阶段在 `golangci-lint` 中清理了 6 处新增文件风格/错误检查提示（`abr_runner.go` `waitCh` 显式丢弃、`abr.go` 改用 `fmt.Fprintf`、`abr_test.go` 精简单分支 `select`），保证零新增告警。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试结果
- `go test -race -count=1 ./pkg/media/srs/... ./app/live-ctrl/...`：全部通过（覆盖 SRS 流探测、衍生流名解析、只降不升梯队、MOT 2s 对齐 GOP 参数、双模触发、单飞并发幂等、Idle TTL 回收与续期、Webhook 防递归/403/防重复 DVR、3s `ForceCutoff` 联动及 `EnsureLiveABR`）。

### 4.2 回归测试结果
- `buf lint`：通过。
- `go vet ./...`：通过。
- `golangci-lint run ./pkg/media/srs/... ./app/live-ctrl/internal/biz/... ./app/live-ctrl/internal/service/... ./app/live-ctrl/cmd/...`：`0 issues`。
- 跨模块回归 `go test -race -count=1 ./app/bff-web/...`：全部通过。

### 4.3 验收结论
AC-1 ~ AC-5 全部满足，代码边界合规、零竞态、零新增 lint 告警，准予合入并推进 `REQ-6.2`。
