# REQ-4.2：K8s 三类节点池、GPU NVENC + KEDA 弹性扩缩与监控配置

- **所属阶段**：阶段 4（全链路 QoE、GPU 降本与 10万+ 并发压测上线）
- **关联主文档**：[03 微服务边界规范](../../03-service-boundaries-and-specs.md) / [05 生产配置清单](../../05-provisioning-checklist.md) / [06 研发路线图](../../06-local-dev-and-roadmap.md)
- **状态**：已验收（`deepseek-harness` ACP `230c11d8` 开发，Antigravity 审查验收）
- **Git Commit**：`feat(req-4.2): add K8s three-pool Helm manifests, KEDA GPU autoscaling, APISIX and NVENC support`

---

## 1. 需求评审（Requirement Review）

### 1.1 背景与目标
根据 `docs/03` 和 `docs/05` 生产基建清单，需将 Kubernetes 部署编排固化入库 `deploy/` 目录：覆盖三类计算节点池（通用 CPU、双可用区高网络吞吐、NVIDIA L4/T4 GPU 弹性节点池）、KEDA 自动扩缩容、APISIX 路由与 Prometheus/Grafana 告警大盘，同时在 `transcode-worker` 中完善 NVIDIA NVENC GPU 硬件编码参数支持（`h264_nvenc` / `hevc_nvenc`）。

### 1.2 需求清单与验收标准（AC）
- [ ] **AC-1**：新建 `deploy/k8s/` Helm Chart 与核心部署清单：
  - `deploy/k8s/media-platform/Chart.yaml` & `values.yaml`（三类节点池 `nodeSelector`/`tolerations` 配置、`terminationGracePeriodSeconds`: 业务服务 `30s`、`transcode-worker` `300s`）；
  - 通用 CPU 业务服务 Deployment + HPA（`bff-web`、`media-vod`、`live-ctrl`、`gslb-cdn`、`drm-license`、`interact`、`qoe-ingest`）；
  - 双可用区高网络吞吐 Deployment（`srs-origin`、`livekit-sfu` 含端口段 `1935/tcp`, `10080/udp`, `7881/tcp`, `50000-60000/udp` 与反亲和性）；
  - GPU 弹性节点池配置（`nvidia.com/gpu: 1`、L4/T4 节点亲和性与 KEDA `ScaledObject` 按 Temporal/Kafka 任务队列自动扩缩容）。
- [ ] **AC-2**：新建 `deploy/apisix/routes.yaml`（`/api/* -> bff-web`、`/drm/* -> drm-license`、`/qoe/* -> qoe-ingest`、CORS、JWT/限流插件）与 `deploy/monitoring/`（Prometheus 告警规则 `alerts.yaml` 含卡顿 `>5%` / 错误 `>2%` / BBR 拒绝率告警 + Grafana 大盘定义 JSON）。
- [ ] **AC-3**：增强 `app/transcode-worker` 支持 `UseNVENC` 选项（自动切换 `h264_nvenc` / `hevc_nvenc` + `-preset p4` GPU 硬编参数，无 GPU 时平滑回落软编 `libx264`/`libx265`），补充单测覆盖 NVENC 参数构建。
- [ ] **AC-4**：编写 `pkg/deploy/manifest_test.go`（使用 `gopkg.in/yaml.v3` 解析审计所有 YAML/JSON 合法性、三类节点池亲和性、优雅停机 `terminationGracePeriodSeconds >= 300` 及无明文 Secret 泄漏红线），通过全库 `golangci-lint` 与 `go test -race ./...`。

### 1.3 架构边界与红线约束
- **MUST DO**：所有密钥/密码/证书必须使用 `secretKeyRef` 引用 K8s Secret，严禁明文写入 YAML；`transcode-worker` `terminationGracePeriodSeconds >= 300`。
- **MUST NOT**：严禁把 Webhook 内网端口暴露到 APISIX 公网路由。

---

## 2. 方案设计（Technical Design）

### 2.1 `deploy/` 目录拓扑
```text
deploy/
├── k8s/media-platform/
│   ├── Chart.yaml
│   ├── values.yaml
│   └── templates/
│       ├── biz-services.yaml       # CPU 节点池 + HPA + terminationGracePeriodSeconds: 30
│       ├── media-edge.yaml         # 双可用区高网络节点池 (SRS + LiveKit)
│       └── gpu-workers-keda.yaml   # NVIDIA L4/T4 GPU + KEDA ScaledObject + 300s 优雅停机
├── apisix/
│   └── routes.yaml
└── monitoring/
    ├── alerts.yaml
    └── grafana-qoe-dashboard.json
```

---

## 3. 开发实现记录（Implementation Record）

### 3.1 变更文件清单（由 `deepseek-harness` 会话 `230c11d8-6a3c-43c2-acfb-b4cdbe558761` 交付）
- `deploy/k8s/media-platform/`（`Chart.yaml`、`values.yaml`、`templates/{biz-services,media-edge,gpu-workers-keda}.yaml`）：固化通用 CPU（30s 优雅停机 + HPA）、双可用区高网络吞吐（SRS/LiveKit 端口段 + 反亲和性）、NVIDIA L4/T4 GPU + KEDA 弹性扩缩（300s 优雅停机）。
- `deploy/apisix/routes.yaml` & `deploy/monitoring/{alerts.yaml,grafana-qoe-dashboard.json}`：公网路由隔离（严禁暴露 `/v1/hooks/*`）、Prometheus 告警与 Grafana 大盘。
- `app/transcode-worker/internal/{biz/pipeline,data/ffmpeg_packager,data/ffmpeg_packager_test}.go`：增加 `UseNVENC` 硬件加速参数及无 GPU 回退软编能力。
- `pkg/deploy/{doc.go,manifest_test.go}` & `go.mod`/`go.sum`：使用 `gopkg.in/yaml.v3` 与 `encoding/json` 全面审计 YAML/JSON 语法、三类节点池亲和性、KEDA、路由暴露与零明文密钥红线。

### 3.2 代码审查结论
- 全部密钥通过 `secretKeyRef` 引用；APISIX 路由仅暴露 `/api/*`、`/drm/*`、`/qoe/*`；`transcode-worker` `terminationGracePeriodSeconds: 300`；`NVENC` 自动回落软编平滑。

---

## 4. 测试与验收（Test & Acceptance）

### 4.1 单元测试与回归测试结果
- `pkg/deploy`：8 个清单审计测试全部 PASS。
- `app/transcode-worker/internal/{biz,data}`：NVENC 参数构建与软编回落测试全部 PASS。
- `golangci-lint run ./...`：`0 issues.`；`go test -race ./...`：全库 22 个 Go 测试包全部 PASS。

### 4.2 验收结论
AC-1 ~ AC-4 全部满足，予以验收通过。
