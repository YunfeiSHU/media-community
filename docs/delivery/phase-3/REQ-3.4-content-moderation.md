# REQ-3.4：音视频/弹幕内容审核与高危直播 3s 强制断流

- **所属阶段**：阶段 3（严格版权保护 + 多云 CDN 智能调度 + 审核合规）
- **关联主文档**：[04 版权与 Web 兼容规范](../../04-drm-security-and-cdn.md) / [06 研发路线图](../../06-local-dev-and-roadmap.md)
- **状态**：已验收（`deepseek-harness` ACP `8bf8eea7` 开发，Antigravity 审查验收）
- **Git Commit**：`feat(req-3.4): add Trie moderation, VOD/danmaku audit and <=3s live ForceCutoff`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
根据 `docs/04` 第 4 节内容安全与实时合规约束：
- **点播审核**：转码后需经过视频抽帧鉴黄/鉴暴 + 音频 ASR 违禁词检测，仅 `APPROVED` 可上架分发；
- **直播审核**：SRS 定时抽帧送审；一旦命中高危违规，`live-ctrl` 必须在 **3 秒内** 调用 SRS/LiveKit 强制断流 API 并通过 Centrifugo `room_sys` 通知所有观众封禁关房；
- **弹幕审核**：`interact` 对弹幕文本做本地敏感词 **Trie 树**初筛 + 内容安全复检，命中禁止广播并触发用户禁言风控。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：新建 `pkg/moderation/`：
  - 高性能 Unicode/Rune **Trie 树**敏感词过滤器 `TrieFilter`（支持热加载词库、大小写/空格归一化匹配、命中返回词条与替换）；
  - `ContentAuditor` 接口及实现（视频抽帧 + 音频 ASR 审核聚合，返回 `APPROVED` / `REJECTED` 与风险标签）。
- [ ] **AC-2**：`app/interact` 接入 `TrieFilter` 与禁言风控：
  - 在 `SendDanmaku` 中先于限流/广播执行敏感词审核，命中违规词返回 `accepted=false, moderated=true`，记录违规计数并在达到阈值（如连续 3 次）时自动禁言用户（写入禁言期，后续弹幕直接拦截）并记录审计事件。
- [ ] **AC-3**：`app/live-ctrl` 完整实现 `ForceCutoff`（高危直播强制断流）：
  - 并发调用 `StreamController.KickSRSClient`（若存在活跃 SRS `client_id`）+ 若处于连麦状态调用 `RTCController.RemoveParticipant` / `StopEgress`；
  - 将房间置为 `ROOM_STATUS_BANNED`；
  - 通过注入的 `SystemNotifier`（对接 `interact` / Centrifugo `room_sys:<room_id>`）广播 `room_banned` 系统关房信令；
  - 显式施加 `<= 3s` 硬超时保护并统计 `elapsed_ms`，确保整个链路在 3 秒内完成。
- [ ] **AC-4**：`app/media-vod` 增加 `SubmitForModeration(ctx, videoID, framePaths, audioTranscript)` 自动调用 `ContentAuditor` 并应用审核结果（仅 `APPROVED` 进入 `READY`，`REJECTED` 置为 `BLOCKED`）。
- [ ] **AC-5**：编写全面单测与耗时压测断言（`ForceCutoff` 3s 硬超时/并发踢流+关房信令、Trie 敏感词与自动禁言、VOD 审核门禁），全库 `golangci-lint` 与 `go test -race ./...` 通过。

### 1.3 架构边界与红线约束
- **MUST DO**：违规弹幕严禁进入 Centrifugo 广播；`ForceCutoff` 并发断流+通知严禁超 3s 阻塞；仅 `APPROVED` 的点播视频可进入 `READY`。
- **MUST NOT**：严禁绕过敏感词初筛直接广播普通弹幕；严禁在被封禁房间允许重新 `OnSrsPublish` 推流。

---

## 2. 方案设计（Technical Design）

### 2.1 模块变更
- `pkg/moderation/{trie.go,auditor.go,moderation_test.go}`
- `app/interact/internal/biz/interact.go`（注入可选 `TextModerator` / `MuteStore`，兼容已有 `NewInteractUsecase` 签名并提供 `WithModeration`）
- `app/live-ctrl/internal/biz/linkmic.go` & `live.go` & `internal/service/live.go`（实现 `ForceCutoff` 并发断流 + `room_sys` 通知）
- `app/media-vod/internal/biz/vod.go`（`SubmitForModeration` 自动串联 `ContentAuditor` 与 `ApplyModerationResult`）

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单（由 `deepseek-harness` 会话 `8bf8eea7-d4a0-4088-9125-478beb4e92a0` 交付）
- `pkg/moderation/{trie,auditor,moderation_test}.go`：实现无锁 `atomic.Pointer` 热更新 Unicode Trie 树敏感词过滤器（防空白/特殊字符/大小写绕过）与视频抽帧+ASR 文本组合审核器。
- `app/interact/internal/biz/{interact,moderation,moderation_test}.go`：弹幕广播前接入 Trie 敏感词初筛，命中拦截广播并累积违规计数，达阈值自动禁言。
- `app/live-ctrl/internal/{biz/linkmic,biz/live,biz/cutoff_test,data/notifier,service/live,service/live_test}.go` & `cmd/live-ctrl/{wire,wire_gen}.go`：实现 `ForceCutoff`（硬 `<= 3s` 超时并发踢出 SRS 推流、停止 LiveKit Egress/连麦嘉宾、封禁房间禁止重推并向 Centrifugo `room_sys` 广播关房信令）。
- `app/media-vod/internal/biz/{vod,moderation_test}.go`：实现 `SubmitForModeration` 自动串联内容审核门禁，仅 `APPROVED` 上架 `READY`。

### 3.2 代码审查结论
- 审核顺序严格先于限流与广播，违规内容绝不外泄；`ForceCutoff` 并发踢流与 `room_sys` 通知在 3s 硬超时内安全收口。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试与回归测试结果
- `golangci-lint run ./...`：`0 issues.`。
- `go test -race ./...`：全库 18 个 Go 测试包（含 `pkg/moderation`、`app/interact/internal/biz`、`app/live-ctrl/internal/{biz,service}`、`app/media-vod/internal/biz`）全部 PASS。

### 4.2 验收结论
AC-1 ~ AC-5 全部满足，阶段 3 全部闭环验收通过。
