# 直播控台与 QoE 分阶段实施记录

2026-12-25 至 2026-12-26 · 基线 `602c8ec` 及已有 Portal 工作树。对应 [后端审查与设计](22-live-studio-qoe-backend-review.md)。本次交付限于仓库代码、迁移、部署模板和本地验收。未向运行中的数据库、集群或商业线路发布变更。

## 交付清单

| 阶段 | 已落地 | 核验与边界 |
|---|---|---|
| 1 · 控制正确性 | 发布时同事务写入房间和活动客户端。断流按客户端条件更新，未匹配不清理 ABR。缺 ID 留给巡检。巡检在探测前一次读取状态与客户端。先封禁再查踢流目标，失败、缺目标或超时不报告已断开。 | [重连回归](../app/live-ctrl/internal/biz/live_test.go)、[断流测试](../app/live-ctrl/internal/biz/cutoff_test.go)。仍以 SRS 客户端 ID 为实例边界，未覆盖跨节点复用、旧发布回调重放。成功指控制调用完成，尚无独立媒体断开确认。 |
| 2 · 直播控台 | [BFF 快照](../app/bff-web/internal/biz/studio.go) 复用 3 秒 SRS 缓存，5 秒轮询，不再获取全量 SRS 列表或调用观众进房。房间状态和媒体实况独立，未探测到服务显示未知。静音只处理麦克风。混流冲突保留先落库任务，对多余任务尝试停止。 | 已登录按主播 UID 校验。匿名创建时签发限本房间路径的 HttpOnly、SameSite=Strict 会话 Cookie，浏览器关闭或旧房间缺 Cookie 时无权读取。快照不含推流密钥。混流补偿仍可能因外部失败而需要人工检查。 |
| 3 · QoE 采集与查询 | [播放器](../web/apps/portal/src/lib/playbackQoe.ts) 每 10 秒上报增量，暂停、拖动和启动等待不计入卡顿，跨周期只计一次。保留本机汇总。入口限制 128 条，先发布后评估，消费者失败时重试当前消息。新增 [查询](../app/qoe-ingest/internal/data/room_quality.go) 和 [页面](../web/apps/portal/src/components/RoomQualityPanel.tsx)。热度候选排除 live:，识别 vod:。 | 截取最近三分钟且不早于最近开播时间，按会话和事件 ID 去重。只读 interval 数据。房间级卡顿比为卡顿时长除以播放加卡顿时长。平均起播是 play 到首次 playing，零值不参与。错误为浏览器媒体错误，不能据此认定 CDN 责任。 |
| 4 · 只读观测 | 普通启动不装配 GSLB 回调。保留显式注入 updater 的隔离回环测试。新增 [ClickHouse 观测视图](../migrations/clickhouse/003_qoe_shadow.sql)，按线路、区域和业务区分过期、覆盖不足和可观察数据。 | 30 秒新鲜度、20 会话和 2 个资源只作覆盖度参考。该 SQL 未在真实 ClickHouse 执行。未启用生产摘线、灰度权重或商业 CDN。 |

## 2026-12-26 追加交付 · 主播结束当前推流

- [直播服务](../app/live-ctrl/internal/biz/stop.go) 在发布时生成独立 publish_id。相同客户端重复发布复用版本。新连接替换版本并重置停播状态。客户端标识缺失时不提供定向停播按钮。
- 主播确认后发起 `POST /api/v1/studio/rooms/{room_id}/stop`，正文为 `{"publishId":"当前快照版本"}`。BFF 校验房间归属，服务端在内存锁或 PostgreSQL 行锁内再次比对主播、版本和状态。非房主返回 403，过期版本返回 409。主播和操作目标均由服务器确定。
- 同一版本 15 秒内只认领一次，重复提交复用等待期限。202 表示等待回调或巡检确认。若外部请求超时，保留短期等待状态，过期后允许再次提交。外部操作在事务提交后执行。若推流软件自动重连，新版本可正常开播。正常停播不封禁、不删除房间、不作永久禁推。
- [控台](../web/apps/portal/src/pages/LiveAnchorStudioPage.tsx) 显示等待确认并暂时禁用按钮。当前实现保存房间级等待期限，尚无持久任务队列，进程在认领后中断需要等待期限结束后重试。切换版本后旧请求不自动重试。
- [集群配置](../deploy/k8s/media-platform/templates/media-edge.yaml) 增加 LiveKit 内部 7880 Service 端口。按同命名空间的 Pod 标签允许 live-ctrl 访问 7880，允许 BFF 和 live-ctrl 访问 SRS 1985。已解析两个 YAML 模板的 29 份资源并核对五个 Service 与容器端口，未部署集群。
- 测试补充：10 个并发请求只调用一次踢流。Playwright 经真实 BFF 和直播服务执行确认对话框，SRS HTTP 替身记录到唯一目标 publisher-b。B 断流回调后房间回到 IDLE，发布 C 成功，旧 B 版本返回 409。第三方浏览器上下文无权停播。该轮 2/2 通过，用时 20.5 秒。

## 接口与运行方式

- `GET /api/v1/studio/rooms/{room_id}/snapshot` 返回业务状态、媒体状态、探测时间、流参数和麦位。未授权返回 403，禁止缓存。SRS 不可达仍返回可用的房间数据。
- `GET /api/v1/studio/rooms/{room_id}/quality` 由 BFF 调用内部 RoomQuality RPC。未配置读取端时显示不可用，空窗口显示暂无样本。控台按当前房间读取，质检页按浏览器最近创建的房间读取，点播筛选隐藏直播面板。
- `POST /qoe/v1/report` 保留原协议并新增 kind、event_id、play_ms。仅在设置 VITE_QOE_REPORT_REGION 且能识别供应商时发往服务端。accepted 仅确认接收端，浏览器不保证关页送达。内存模式最多保留 4096 批，重启清空，适合单实例本地验收。生产查询走 ClickHouse。永久坏消息会阻塞当前消费者，应监控积压，核查失败分区和位点，不能直接越过。

## 验收留痕

| 项目 | 结果 |
|---|---|
| Go 包回归 | live-ctrl、qoe-ingest、bff-web、gslb-cdn、media-vod/internal/data、pkg/media/livekit、pkg/media/srs 通过。未开启 RUN_INTEGRATION_TESTS |
| 故障注入 | 踢流报错、旧断流、同会话重复 20 次、缺生产者、ClickHouse HTTP 首次 503 均有用例。消费顺序为 1、1、2，提交顺序为 1、2 |
| 本地调度 | TestChaos_QoeTriggersGslbFailoverEndToEnd 通过。仅证明本地合成样本可改变后续返回的线路 |
| Portal | 类型检查通过，216 项 Node 测试通过。含跨周期卡顿、暂停、拖动和销毁 |
| [Playwright 专项](../web/apps/portal/e2e/studio-quality.spec.ts) | 2 项通过。真实启动 Vite、BFF、live-ctrl、qoe-ingest，使用内存仓库。真实 HTTP 回调 A 发布、B 发布、A 断流仍 LIVE，B 断流转 IDLE。另一浏览器上下文查询返回 403。无 SRS 时媒体状态为 unknown |
| 质检页面 | 构造 9200 ms 播放、800 ms 卡顿、320 ms 起播，重复投递并混入其他房间，仍显示 1 个会话与 8.0%。390 px 页面无横向溢出。模拟查询 503 后旧数值清除 |
| 浏览器采集 | Chromium 播放本地 Canvas 视频流，播放未结束时观察到首个 10 秒增量。该案例直接绑定采集器，前一案例通过 HTTP 注入确定性样本。没有用真实 CDN 推流，也没有把两项结果当作商业链路实测 |

[Playwright 结果摘要](acceptance/studio-qoe/playwright-summary.json) · [控台面板截图](acceptance/studio-qoe/studio-panel.png) · [移动端质检页截图](acceptance/studio-qoe/quality-mobile.png)

### 复跑

使用 Go 1.26、Node 24、已安装依赖的 Portal 和 Chromium。在仓库根目录执行以下 PowerShell 命令。独立测试服务使用本机端口 15173、19800、19801、19803、19902、19906，19989 为本地 SRS HTTP 替身，流列表返回 503 验证未知态，断流接口记录目标并返回成功。

```powershell
go test -buildvcs=false ./app/live-ctrl/... ./app/qoe-ingest/... ./app/bff-web/... ./app/gslb-cdn/... ./app/media-vod/internal/data ./pkg/media/livekit ./pkg/media/srs
go test -buildvcs=false ./test/integration -run '^TestChaos_QoeTriggersGslbFailoverEndToEnd$'
New-Item -ItemType Directory -Force .playwright-cli | Out-Null
go build -buildvcs=false -o .playwright-cli/ ./app/bff-web/cmd/bff-web ./app/live-ctrl/cmd/live-ctrl ./app/qoe-ingest/cmd/qoe-ingest
$env:STUDIO_EVIDENCE_DIR = "$PWD/docs/acceptance/studio-qoe"
Set-Location web/apps/portal
npm.cmd run typecheck
npm.cmd test
node node_modules/@playwright/test/cli.js test --config playwright.studio.config.ts
```

## 发布和回滚

1. 依次执行 [PG 000009](../migrations/postgres/000009_live_publisher.up.sql) 和 [PG 000010](../migrations/postgres/000010_live_stop.up.sql)，再在原有 001 基础上执行 ClickHouse 002 和 003。旧活动连接没有新列数据，切换前先核对在播房间，安排重连或巡检。不要让旧版本继续处理断流回调。
2. 按 [模板](../deploy/k8s/media-platform/templates/biz-services.yaml) 补齐 live-database-url、srs-rtmp-url、kafka-brokers、clickhouse-http-url、clickhouse-user、clickhouse-password。核对真实 SRS 节点覆盖、LiveKit 地址、Kafka 鉴权及 ClickHouse 时区。模板未在集群渲染和部署。生产环境缺 DSN 或 Kafka 地址会拒绝启动。
3. 依次发布直播与 QoE 服务、BFF 和 Portal，确认探针、权限和事件入库。首轮保持观测，核对真实数据后再讨论调度。回滚先撤 Portal 和 BFF，再撤服务。保留兼容新增列；需要删除 PG 列时，待全部新实例退出后先执行 [000010 down](../migrations/postgres/000010_live_stop.down.sql)，再执行 [000009 down](../migrations/postgres/000009_live_publisher.down.sql)。
4. 后续工程仍包括跨节点场次与代次、超时停播的持久命令重试、DVR 文件导入、可信播放票据、坏消息隔离、多副本调度决策与恢复，以及真实中间件和商业灰度验证。当前读接口只提供房间汇总，未交付全站运营查询。
