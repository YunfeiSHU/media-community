# BUG-003：SRS / LiveKit Webhook 未校验来源签名，已注入的 `SRS_HOOK_SECRET` 无代码消费

- **状态**：待评审 / 待修复
- **严重级别**：P1（内网任意来源可伪造关播 / DVR 事件，篡改直播间状态；需能访问 `live-ctrl` webhook 端口）
- **模块**：`live-ctrl`（`OnSrsPublish` / `OnSrsUnpublish` / `OnSrsDvr` / `OnLiveKitWebhook`）、`deploy/k8s`（NetworkPolicy、Secret 注入）
- **发现日期**：2026-12-19
- **关联需求**：REQ-1.4 常规直播与聚合层、REQ-2.1 LiveKit 连麦管理
- **违反的红线**：[03 边界规范 §3.1](../03-service-boundaries-and-specs.md)「SRS / LiveKit → live-ctrl：K8s 内网 HTTP POST Webhook，**必须校验共享签名 Secret 或仅限内网 NetworkPolicy 访问**」

---

## 1. 现象

`live-ctrl` 的四个 Webhook 处理器均不校验请求来源：

- `OnSrsUnpublish`：任何能访问 webhook 端口的请求体只要带 `{app, stream}` 即可把对应房间置为 `IDLE`；
- `OnSrsDvr`：任何请求只要带 `{app, stream, file}` 即可触发对该房间 DVR 文件的点播转码；
- `OnSrsPublish`：需要正确的 `stream_key`，但这是**业务密钥**而非 Webhook 来源签名；Webhook 本身仍可被任意方投递（猜测 key 的尝试不受限）；
- `OnLiveKitWebhook`：未校验 LiveKit 事件签名。

部署侧已为该红线准备了材料，但代码侧未使用：

```yaml
# deploy/k8s/media-platform/templates/biz-services.yaml:430-433
- name: SRS_HOOK_SECRET
  valueFrom:
    secretKeyRef:
      name: "{{ .Values.secrets.appSecretName }}"
      key: srs-hook-secret
```

```go
// 全仓库检索 SRS_HOOK_SECRET / srs-hook-secret / HookSecret：Go 代码零命中
```

## 2. 预期行为

- Webhook 请求携带共享签名（如 `X-Srs-Hook-Signature: hex(hmac_sha256(secret, body))` 或 SRS 原生 `on_publish` 参数中的 token），`live-ctrl` 用 `SRS_HOOK_SECRET` 常量时间比较校验，不匹配即拒绝；
- 或（作为纵深防御）`live-ctrl` 的 `webhook-internal` 端口仅允许 `srs-origin` / `livekit-sfu` Pod 访问的 NetworkPolicy；
- 二者至少落实其一，建议同时落实。

## 3. 复现路径

1. 本地启动 SRS 与 `live-ctrl`（webhook 端口 `:8001`），以正常流程开一个直播间 `room_demo` 并推流，确认状态为 `LIVE`；
2. 不经 SRS，直接向 `live-ctrl` 投递伪造的关播事件：
   ```http
   POST http://127.0.0.1:8001/v1/hooks/srs/unpublish
   Content-Type: application/json

   {"app": "live", "stream": "room_demo"}
   ```
3. 查询房间状态：已变为 `IDLE`，而 SRS 侧推流仍在进行。

## 4. 代码线索与根因

### 4.1 处理器直接按业务字段处理，无来源校验

```go
// app/live-ctrl/internal/biz/live.go:181-198
func (uc *LiveUsecase) OnSrsUnpublish(ctx context.Context, req *livev1.OnSrsUnpublishRequest) (*livev1.OnSrsUnpublishResponse, error) {
    ...
    room, err := uc.repo.GetRoomByStream(ctx, req.GetApp(), req.GetStream())
    ...
    if room.GetStatus() != livev1.RoomStatus_ROOM_STATUS_BANNED {
        room.Status = livev1.RoomStatus_ROOM_STATUS_IDLE
    }
    _ = uc.repo.SaveRoom(ctx, room)
    return &livev1.OnSrsUnpublishResponse{Code: 0, Message: "ok"}, nil
}
```

```go
// app/live-ctrl/internal/biz/live.go:201-217
func (uc *LiveUsecase) OnSrsDvr(ctx context.Context, req *livev1.OnSrsDvrRequest) (*livev1.OnSrsDvrResponse, error) {
    ...
    vodID, err = uc.vodTrigger.CreateVodFromDVR(ctx, room.GetAnchorUid(), room.GetTitle()+" - 回放", req.GetFile())
```

### 4.2 Secret 已注入但无消费者

`biz-services.yaml:430-433` 注入 `SRS_HOOK_SECRET`，`media-edge.yaml:105` 亦把同一 secret 挂给 SRS；`app/live-ctrl` 下无任何读取该变量的代码。`live-ctrl` 的装配（`cmd/live-ctrl/factory.go`、`wire.go`）也未提供 webhook 鉴权中间件的挂载点。

### 4.3 NetworkPolicy 未覆盖 webhook 端口

```yaml
# deploy/k8s/media-platform/templates/media-edge.yaml:352-372（节选）
kind: NetworkPolicy
metadata:
  name: media-edge-ingress
spec:
  podSelector:
    matchExpressions:
      - key: app.kubernetes.io/name
        operator: In
        values:
          - srs-origin
          - livekit-sfu      # 只保护媒体边缘 Pod 的入站
```

该策略的 `podSelector` 只选中 `srs-origin` / `livekit-sfu`，**没有任何 NetworkPolicy 限制访问 `live-ctrl` 的 `webhook-internal`（容器端口 8090）**。APISIX 公网路由未注册 `/v1/hooks/*`（`routes.yaml:4` 注释），这是当前唯一有效的隔离——它只挡公网，不挡集群内其他工作负载。

### 4.4 本地开发放大面

`local-infra/configs/srs.conf` 的 `http_hooks` 指向 `host.docker.internal:8001`，本地 `live-ctrl` 默认监听 `:8001`（`cmd/live-ctrl/main.go:16-18`）且绑定所有接口，同网段主机可直达。

## 5. 排查建议

- 在 `live-ctrl` 日志中检索 `unpublish` / `dvr` 事件的来源 IP，确认是否仅来自 SRS / LiveKit Pod；
- 核对 `srs.conf` 与 `livekit.yaml` 是否已配置签名参数（SRS `http_hooks` 支持自定义 query / header 透传；LiveKit webhook 支持 `Authorization` JWT）；
- 评审 [DT-012](../14-stage-5-live-review.md)（处理器「永远成功」策略）时一并考虑拒绝路径的返回码约定（SRS 以 `code != 0` 视为拒绝）。

## 6. 修复方向

1. **签名校验（首选）**：
   - SRS：在 `http_hooks` 的 URL 上追加固定 token 或由 SRS 侧注入 header；`live-ctrl` 新增中间件 `WebhookSignatureGuard(secret string)`，对 body 做 HMAC-SHA256 并 `hmac.Equal` 常量时间比较；SRS 不支持原生签名时，退化为「URL token + 内网 NetworkPolicy」组合。
   - LiveKit：使用其 webhook 的 `Authorization: <JWT(api_key)>` 校验（`livekit` SDK 已有 `webhook.ReceiveWebhookEvent`）。
2. **网络隔离（纵深）**：新增 NetworkPolicy，`podSelector` 选中 `live-ctrl`，`ingress` 仅允许 `srs-origin` / `livekit-sfu` Pod 访问 `8090`。
3. **装配**：`factory.go` / `wire.go` 读取 `SRS_HOOK_SECRET` / `LIVEKIT_API_KEY`，secret 为空时在非本地模式下**启动失败**（fail-closed），本地模式允许显式 `LIVE_WEBHOOK_INSECURE=true` 旁路并打印告警。
4. **单测**：缺少/错误签名 → 拒绝；正确签名 → 通过；`hmac.Equal` 防时序。

## 7. 验收标准

- [ ] **AC-1**：无签名或错误签名的 `/v1/hooks/srs/unpublish`、`/v1/hooks/srs/dvr`、`/v1/hooks/livekit` 请求被拒绝（HTTP 401/403），房间状态不变。
- [ ] **AC-2**：SRS / LiveKit 正常配置下，真实事件全部通过校验，开/关播与 DVR 流程不回退（本地冒烟 + `test/integration` 回归）。
- [ ] **AC-3**：`SRS_HOOK_SECRET` 在非本地装配下缺失时服务启动失败。
- [ ] **AC-4**：集群内任意非 `srs-origin` / `livekit-sfu` Pod 访问 `live-ctrl:8090` 被 NetworkPolicy 拒绝（`kubectl exec` 验证或 `pkg/deploy/manifest_test.go` 增加断言）。
- [ ] **AC-5**：`docs/03 §3.1` 红线在 `docs/delivery/REQ-1.4` 验收记录中引用本缺陷单，证明已闭环。
