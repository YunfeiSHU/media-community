# REQ-13.3 K8s Helm 清单与 Go 服务契约全量对齐与防漂移校验

> **阶段**：Phase 13 · 生产多副本、可观测、部署对齐与压测闭环  
> **状态**：✅ 已验收  
> **目标**：消除 `deploy/k8s/media-platform/templates/` 与 Go 服务二进制、APISIX 路由之间的端口、探针、环境变量漂移，并用语义级 Go 单测锁死契约

---

## 1. 发现并修复的部署漂移清单

| 清单 / 服务 | 历史漂移问题 | 本次修复 |
| :--- | :--- | :--- |
| `bff-web` ([biz-services.yaml](../../../deploy/k8s/media-platform/templates/biz-services.yaml)) | 缺 `APP_ENV=production`、`METRICS_ADDR=:9090` 以及 `VOD_GRPC_ADDR` / `GSLB_GRPC_ADDR` / `DRM_GRPC_ADDR` / `INTERACT_GRPC_ADDR` | 全量补齐并指向真实 K8s Service 端口（`media-vod:9000`、`live-ctrl:9001`、`gslb-cdn:9002`、`drm-license:9003`、`interact:9004`、`qoe-ingest:9006`、`srs-origin:1985`） |
| `media-vod`、`gslb-cdn`、`drm-license`、`interact` ([biz-services.yaml](../../../deploy/k8s/media-platform/templates/biz-services.yaml)) | Service 暴露端口（`9000`/`9002`/`8081+9003`/`9004`）与 Go 默认监听端口不一致且未注入 `*_GRPC_ADDR`/`*_HTTP_ADDR`；同时残留 Go 未读取的 `DB_PASSWORD`/`REDIS_PASSWORD`/`CENTRIFUGO_GRPC_API_KEY`；gRPC 服务配置了 Kratos 未实现的 `grpc` 探针 | 全部对齐 `APP_ENV=production`、`METRICS_ADDR=:9090` 及精确监听变量；移除死变量并改为 Go 真实消费的 `DATABASE_URL`、`REDIS_ADDR`、`KAFKA_BROKERS`、`TEMPORAL_ADDR`、`MINIO_*`、`GSLB_INTERNAL_AUTH_TOKEN`、`DRM_KMS_MODE=real` + `DRM_KMS_PROXY_URL`；统一采用 `:9090/healthz` 与 `/livez` HTTP 探针 |
| `drm-license` & `qoe-ingest` HTTP 探针 ([drm-license/server.go](../../../app/drm-license/internal/server/server.go)、[qoe-ingest/server.go](../../../app/qoe-ingest/internal/server/server.go)) | `drm-license` HTTP 端口未注册 `/healthz`、`/livez`，`qoe-ingest` HTTP 端口缺少 `/livez` | 在业务 HTTP 服务补全 `/healthz` 与 `/livez` 路由并补充单元测试 |
| `transcode-worker` / `worker-fast-cpu` / `worker-hq-gpu` ([gpu-workers-keda.yaml](../../../deploy/k8s/media-platform/templates/gpu-workers-keda.yaml)) | `transcode-worker` 使用错误变量 `TEMPORAL_ADDRESS`（Go 读取 `TEMPORAL_ADDR`）且缺 `MINIO_*`/`VOD_GRPC_ADDR`；`worker-fast-cpu`/`worker-hq-gpu` 的 `VOD_GRPC_ADDR` 指向不存在的 `media-vod:9001`；探针为 `tcpSocket` | 全部去除 `TEMPORAL_ADDRESS`，对齐 `APP_ENV=production`、`METRICS_ADDR=:9090`、`TEMPORAL_ADDR`、`VOD_GRPC_ADDR=media-vod.media-platform.svc.cluster.local:9000` 与 `MINIO_*`；探针切换为 `httpGet /healthz` + `/livez`（端口 `metrics`） |
| `srs-origin` ([media-edge.yaml](../../../deploy/k8s/media-platform/templates/media-edge.yaml)、[values.yaml](../../../deploy/k8s/media-platform/values.yaml)) | APISIX `/live/*` 路由转发至 `srs-origin:8080`，但 `srs-origin` Deployment/Service/NetworkPolicy 均未暴露 `8080` 端口 | 补齐 `http-flv` `8080/TCP` 容器端口、Service 端口及 `srs-internal-control` NetworkPolicy（放行 `apisix-gateway`、`ingress-apisix` 命名空间与 `live-ctrl`） |

---

## 2. 语义防漂移校验加固

新增 [pkg/deploy/parity_test.go](../../../pkg/deploy/parity_test.go)（与既有 [manifest_test.go](../../../pkg/deploy/manifest_test.go) 共同组成 16 项自动化校验）：
1. **`TestK8sEnvVarSemanticParity`**：禁止死变量/拼写错位变量（`TEMPORAL_ADDRESS`、`DB_PASSWORD`、`REDIS_PASSWORD` 等），逐服务白名单核验 Deployment Env 均被 Go 代码消费，且监听环境变量端口与 `containerPort` 精确一致。
2. **`TestK8sServicePortAndCrossServiceWiringParity`**：校验所有 Service `targetPort` → Deployment `containerPort`、跨服务 `*_GRPC_ADDR` / `*_URL` → 真实 Service 端口、以及全部 APISIX `upstream.nodes` → 真实 Service 端口（含 `srs-origin:8080`、`livekit-sfu:7880`）。
3. **`TestK8sProbesMetricsAndSRSMediaPolicyParity`**：强制全部 10 个 Go Deployment 暴露 `metrics:9090` 并配置 `/healthz` + `/livez` HTTP 探针，强制 `srs-internal-control` 放行 `8080` 与 `1985`。

---

## 3. 验证记录

### 3.1 本地已验证项（全部通过）

| 校验项 | 命令 | 结果 |
| :--- | :--- | :--- |
| Go 静态检查与全量竞态单测 | `go vet ./...; go test -race -count=1 ./...` | PASS（含 `pkg/deploy` 16/16 与 `drm-license`/`qoe-ingest` 探针测试） |
| 边缘、Web SDK、Portal 与契约校验 | `node --test app/vod-edge/vod-fallback.test.cjs; npm --prefix web test; npm --prefix web/apps/portal test; node scripts/check-proto-ts-contract.mjs` | PASS |

### 3.2 Staging / 集群环境前置验证项（未在本机伪造）

- 本机 Windows 环境未安装 `helm` CLI 与 Kubernetes 集群；YAML 解析与跨清单语义契约校验已在 `pkg/deploy` 全量通过。
- 上线前需在 CI/Staging 具备 `helm` 与真实 K8s 集群的环境执行 `helm lint deploy/k8s/media-platform`、`helm template` 与 Pod 滚动就绪探针实测。
