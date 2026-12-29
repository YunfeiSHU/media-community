# QoE 播放质检审查与优化方案

审查基线为本地工作树（HEAD `602c8ec`），范围覆盖 Portal 直播、点播、SDK、接入、存储、判定、告警和 GSLB 接口。本文的质检指用户实际播放体验。商用 CDN 的节点质量、回源和切换耗时未实测。本文只提出设计，不改变运行配置。

## 1. 结论与决策

**暂不具备以 QoE 自动摘除生产线路的条件。** 当前无法从监控页判断真实用户是否在卡顿。页面可在无人播放时生成正常样本，真实播放却缺少同一条上报链路。即使接上播放器，现有统计也会重复计算卡顿、低估首帧耗时。建议先隔离演示流量和调度写入，再验证真实采集及入库，最后做只记录决策的影子评估。

当前路径如下。两条后端分支按图中顺序执行，存储结果不参与实时判定。

```text
LiveRoomPage / VodPlayerPage → PlayerStage → video    （缺 QoE 绑定）
QoeMonitorPage → QoeReporter → POST /qoe/v1/report → 清洗
  ① 进程内滑窗 → 状态变化 → GSLB gRPC 或仅本地记录
  ② Kafka 或内存 → 配齐 Kafka + ClickHouse 才消费入库 → 分钟视图
Portal 曲线来自常量      Grafana / 告警依赖未导出的 Prometheus 指标
```

下表的 P0 表示接通真实流量或启用控制前必须解决，P1 表示生产验收前必须解决。风险来自代码审查和局部实验，未据此推断线上已发生事故。

## 2. 关键问题及证据

| 优先级 | 发现与影响 | 代码定位和建议 |
|---|---|---|
| P0 | 直播和点播共用的播放组件未创建上报器。唯一的 Web 业务实例在监控页，挂载即发送固定房间、用户、east、HEVC 和 412 ms，之后每 10 秒继续发送。请求被接受时会污染相同维度的统计。页面曲线、权重和故障演练均为本地状态，HTTP 成功就显示成功，未核对 accepted。 | [监控页 41–52、134–249、307–365](../web/apps/portal/src/pages/QoeMonitorPage.tsx#L185)，[直播 1929](../web/apps/portal/src/pages/LiveRoomPage.tsx#L1929)，[点播 854](../web/apps/portal/src/pages/VodPlayerPage.tsx#L854)。监控默认只读，演示走独立环境，生产无数据时明确显示缺失。 |
| P0 | 单次缓冲可产生两条卡顿记录。心跳、即时事件、销毁尾批均进分母，暂停时定时器继续跑。长卡顿到恢复或销毁才结算时长。单会话即可凑满门槛。 | [SDK 379–414、451–513、590–638](../web/packages/player-sdk/src/qoe-reporter.ts#L468)，[评估器](../app/qoe-ingest/internal/biz/qoe.go#L176)。按实际时间分段，计次和时长分开，按独立会话设门槛。 |
| P0 | 清洗仅要求资源和供应商非空，允许空会话、空区域、任意未来时间和重复记录。窗口只裁下界。空区域在 GSLB 映射为全局，调度会跳过异常供应商。20 条中 1 条错误即 5%，一次批量上报即可触发，影响可能跨区域。 | [清洗和评估](../app/qoe-ingest/internal/biz/qoe.go#L335)，[GSLB 258、336–375](../app/gslb-cdn/internal/biz/gslb.go#L336)。网关已有 JWT 和按 IP 限流，仍需服务端核验播放会话及线路归属。未知区域、来源或时钟异常样本禁止参与调度。 |
| P0 | 模板的 HTTP 服务、探针和 APISIX 上游指向 8082，只设置 PORT。程序读 QOE_HTTP_ADDR，默认 8003，未见注册 /healthz。模板也未注入 Kafka 地址、ClickHouse URL 或 GSLB 地址。按仓内默认值可能无法就绪，即使打通端口也可能仅存内存。 | [部署模板 1141–1203](../deploy/k8s/media-platform/templates/biz-services.yaml#L1141)，[入口](../app/qoe-ingest/cmd/qoe-ingest/main.go#L13)，[工厂](../app/qoe-ingest/cmd/qoe-ingest/factory.go#L29)，[路由](../app/qoe-ingest/internal/server/server.go#L37)。显式绑定端口、实现探针，区分本地、影子、控制模式。核验集群覆盖值。 |
| P0 | ClickHouse 插入失败后休眠再 Fetch 下一条，同分区后续成功提交会越过失败 offset。写成功、提交前退出也可能重复入库。原表 MergeTree 和分钟视图没有事件幂等。 | [消费循环 233–254](../app/qoe-ingest/internal/data/clickhouse_consumer.go#L233)，本机 kafka-go v0.4.51 reader.go 871–874。修正 [旧评审 O-13](17-stage-8-qoe-review.md) 的保证范围，先写后提交不足以保证失败重放。 |
| P1 | SDK 从 loaded 到首次正 timeupdate 计时，遗漏加载过程，可能包含用户等待，续播位置也会误导。首帧值发送后清零，分钟视图把后续零值全部纳入均值和 P95。 | [SDK](../web/packages/player-sdk/src/qoe-reporter.ts#L451)，[SQL](../migrations/clickhouse/001_qoe_metrics.sql#L54)。一次 500 ms 加 19 次零值，均值仅 25 ms。单独记录首帧事件和失败启动。 |
| P1 | 当前为最近 3 分钟内事件占比，达到 20 条立即判断，严格大于 5% 或 2%。告警使用全局时长比或错误数/心跳数，另有持续 3 分钟条件。图表和规则引用的指标未在服务导出。 | [规则](../deploy/monitoring/alerts.yaml#L14)，[看板](../deploy/monitoring/grafana-qoe-dashboard.json#L98)，[评估器](../app/qoe-ingest/internal/biz/qoe.go#L201)。区分窗口长度与持续时间，统一按供应商、区域计算，缺数单独告警。 |
| P1 | 全局锁内扫描窗口并发起 RPC，且评估早于同步 Kafka WriteMessages。可能已摘线却发布失败，重试再次计数。各副本独立判断，只有新事件才裁剪和恢复。摘线后无流量可能长期无法恢复。 | [业务层](../app/qoe-ingest/internal/biz/qoe.go#L159)，[生产者](../app/qoe-ingest/internal/data/real_kafka_producer.go#L156)，[回调](../app/qoe-ingest/internal/data/qoe_repo.go#L141)。先可靠接收，再异步聚合并定期对账。生产关闭无限追加的请求历史和内存批次。 |
| P1 | SDK 发送前清空指标，失败仅通知 onError，串行队列无显式超时。播放器 destroy 事件只 flush，外层仍需主动销毁 reporter。切源时既有资源和编码可能沿用，切线后旧线路卡顿可能归给新线路。 | [SDK 495–618](../web/packages/player-sdk/src/qoe-reporter.ts#L495)。按资源生命周期创建和销毁实例，切线前封账，重试保留同一事件 ID，限制队列长度与存活时间。 |

## 3. 本次验证

在仓库根目录使用 Node v24.16.0、Go 1.26.0 执行。未使用商业账号或改动外部线路。

| 检查 | 本次结果 | 能证明的范围 |
|---|---|---|
| `node --test web/packages/player-sdk/test/qoe-reporter.test.ts` | 5/5 通过 | 注入时钟和事件源下的心跳、异常上报和销毁等行为 |
| `go test -count=1 ./app/qoe-ingest/... ./app/gslb-cdn/...` | 通过 | 清洗、阈值、恢复、HTTP 写入模拟、DDL 文本等。RUN_INTEGRATION_TESTS 未开启，[两项真实中间件测试](../app/qoe-ingest/internal/data/qoe_data_test.go#L181)跳过 |
| `go test -count=1 -v ./test/integration -run '^TestChaos_QoeTriggersGslbFailoverEndToEnd$'` | 通过，aliyun → tencent | 本地 HTTP 注入 20 条合成样本，经 gRPC 后再次进房，FLV/HLS 返回线路变化。未拉取商业流，未验证在播切换 |

**复现一次卡顿被计算两次。** 以下 Node 脚本使用 SDK 实现和内存传输，手动补足 20 条记录以隔离统计问题。没有发送网络请求。

```js
import { QoeReporter } from './web/packages/player-sdk/src/qoe-reporter.ts'
let t = 1000
const handlers = {}, rows = []
const r = new QoeReporter({
  resourceId: 'local', cdnProvider: 'local', now: () => t,
  player: { on: (k, f) => { handlers[k] = f; return () => {} } },
  transport: (_, p) => rows.push(...p.events)
})
handlers.buffering({ buffering: true })
t += 800
handlers.buffering({ buffering: false })
await r.flush()
for (let i = 0; i < 18; i++) await r.flush()
console.log(rows.length, rows.filter(e => e.stall_count || e.stall_duration_ms)
  .map(e => [e.stall_count, e.stall_duration_ms]))
await r.destroy()
```

实测输出 `20 [[1,0],[0,800]]`。按 Go 和 SQL 的 OR 条件推算为 2/20 = 10%，超过 5%。这里的 10% 是记录占比，无法推算真实卡顿时长比。现有 [回环测试](../test/integration/chaos_e2e_test.go#L316) 人工把次数和时长放在同一条，无法发现这一偏差。

## 4. 建议的落地顺序

### 第一步 · 隔离和接入

- 默认关闭调度写入，保留影子结果。监控页去掉自动 POST，演练使用独立 topic、库和只记录请求的 updater。测试身份由服务端指定，禁止通过客户端字段自行升级为生产样本。已混入历史数据的时间段标记为不可用于基线。
- 在 [PlayerStage 真实媒体绑定处](../web/apps/portal/src/components/PlayerStage.tsx#L652) 接入共享采集器，排除 demo 流。直播使用房间及流实例，点播保留原 video_id 并增加业务类型，避免影响 [热度查询](../app/media-vod/internal/data/heat_clickhouse.go#L85)。切资源换会话，切线路保留会话并新建线路段，卸载、结束和 pagehide 幂等结算。
- 增量扩展 [协议](../api/qoe/v1/qoe.proto)，保留旧字段编号。新增 schema_version、event_id、seq、kind、media_type、line_id、play_ms、stall_ms、error_class、fatal。服务端补 received_at、可信区域及来源。旧版单独展示，不混入新分母。用户标识按需脱敏，不记录签名 URL。
- 明确最大批量、字段长度、时间偏差和每会话速率。响应提供接收、重复、拒绝数量和可重试原因。SDK 使用现有登录态，验证 APISIX JWT 和访客路径，超时或临时失败有限退避。生产配置缺失时拒绝就绪，展示实际存储模式及最近入库时间。

### 第二步 · 建立统一口径

| 指标 | 采集和计算 | 排除或单列 |
|---|---|---|
| 首帧 TTFF | 单调时钟从有效起播请求到首次视频帧回调，每次启动一条。降级使用 playing 并标记精度。只对成功样本算 P50/P95 | 自动播放被拒、用户取消、超时和启动失败分开统计，缺失不填零 |
| 卡顿 | 首帧后有播放意图才进入缓冲，waiting 与 stalled 合并，确认画面停止推进。恢复、切线、退出时结算，跨心跳按区间切分毫秒，开始只计一次 | 排除暂停、拖动、主动换清晰度等待。公式为 Σstall_ms / Σ(play_ms + stall_ms)，两段互斥，分母为零显示无数据 |
| 错误 | 同窗口、同供应商、同区域发生致命分发错误的去重会话数 / 有播放尝试的去重会话数，包含首帧前失败 | 解码、DRM、鉴权、用户中止、单资源源站故障单列，未知原因只观察。另报全因启动失败率 |
| 切线 | 独立记录旧线、新线、原因、触发时间和新线首帧。成功以恢复出帧确认 | 旧线故障归旧线，控制器发出 switch 不能代表恢复成功 |

新增 v2 表和查询视图，UTC 统一时间，按事件 ID 去重后再做分钟汇总。跨分钟按时长求和、按会话集合合并、按首帧分位状态合并，禁止平均各分钟比例或 P95。旧表缺少播放时长，不能回填真实时长比。Portal、Grafana 和告警读取同一版本的汇总结果，显示样本数、时间范围、数据延迟和缺测状态。

### 第三步 · 可靠存储和决策

1. 接入层等待 Kafka 持久确认后返回 accepted，明确其含义仅到 Kafka。消费侧按分区有序处理，临时失败重试原消息，永久坏消息确认写入隔离队列后才能越过。提交连续成功位点。重放按 event_id 去重，避免只在原表后台合并而分钟视图已累加。监测接收、拒绝、消费滞后、隔离和入库差额。
2. 独立评估任务读取已完成且数据新鲜的窗口，每个供应商和区域由一个持租约的实例写决策。落库记录窗口、分子分母、独立会话数、规则版本、目标状态和回调结果。回调带版本、超时与幂等重试，定期对账，移出接入锁。
3. 建议影子试验每 30 秒看最近 3 分钟，同时要求独立会话数、播放时长和多资源覆盖达标。连续异常才进入降级候选，恢复阈值低于触发阈值，设冷却期和小流量探测。样本不足或消费停滞进入未知态，冻结新摘线并告警。两条线路同时异常时保留最后可用线路，转人工排查源站。
4. 5% 和 2% 仅保留为旧版对照。新阈值、最小样本量和持续时间需用真实基线、故障回放和误报成本校准。GSLB 当前也按旧阈值自行判断，启用前统一决策权。现有布尔摘除接口若要支持比例降权和探测流量，需扩展权重和过期语义。回滚时关闭写入，核对并撤销本策略已下发的状态，保留人工禁用项。

## 5. 验收矩阵

以下为待执行方案。前五组均可脱离商用 CDN 完成。

| 场景 | 操作 | 通过条件 |
|---|---|---|
| 浏览器真实播放 | 本地双源提供同一 HLS，分别通过直播和点播入口播放。记录浏览器帧、网络日志和服务端事件。只打开监控页作对照 | 每次有效启动仅一个首帧，资源、线路一致。监控页零播放事件，暂停不增长时长 |
| 可控故障 | 延迟分片直至缓存耗尽，跨两次心跳后恢复。再测 seek、暂停、403、404、解码失败、切源和关页 | 缓冲一次，累计时长与实测停帧区间一致，不能直接拿网络延迟当卡顿。非分发故障不触发摘线，尾批不重复 |
| 数据链路 | 独立 Kafka 与 ClickHouse 应用迁移后开启 RUN_INTEGRATION_TESTS=1，运行 `go test -count=1 -v ./app/qoe-ingest/internal/data -run Integration`。另验同分区 A 写失败、B 成功及写后提交前重启 | A 能恢复或有隔离记录，A/B 各贡献一次。核对原表、分钟视图、看板。现有测试使用新组从最早位置消费并清理测试行，勿指向共享生产库 |
| 口径和控制 | 固定时钟输入 9.2 秒播放和 0.8 秒卡顿，另测 1 个 500 ms 首帧加 19 次心跳。重放同一事件、空区域、未来时间、单会话错误风暴 | 卡顿比 8%，一次卡顿，首帧均值和 P95 均为 500 ms。异常输入不产生全局控制，缺数不显示健康 |
| 部署与容灾 | 渲染模板，经网关验证认证、探针和指标抓取。多副本分摊同一批数据，模拟重启、RPC 超时、无流量和恢复 | 与单副本决策一致，每次状态变更只生效一次。失败可见、可重试，无样本不自动宣告恢复 |
| 商用联调 | 获得真实域名、鉴权、区域及运营商测试条件后做小流量灰度 | 分别验证新进房选线、在播恢复出帧、切换耗时、恢复放量和回滚。未完成前维持影子模式 |
