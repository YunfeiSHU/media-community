# 直播控台与 QoE 质检后端审查及优化设计

基线为 HEAD `602c8ec` 和当前 Portal 工作树。本文复核 [上一轮 QoE 报告](21-qoe-quality-audit.md) 后的变化。P0 表示影响生产控制正确性或基本可用性，P1 表示生产验收前需要补齐。以下接口、表和状态为建议设计。

## 一、决策摘要

建议先处理三个可直接影响业务的结果：旧推流回调结束了新直播，断开失败仍向调用方报告已断开，QoE 未成功接收的样本参与线路摘除。三者分别需要推流实例、命令回执、可靠事件记录作为判断依据。控台应把房间业务状态、媒体实况、观众体验分开呈现，允许任一项显示未知。

**与上一轮的差异**　当前 [PlayerStage](../web/apps/portal/src/components/PlayerStage.tsx#L466) 已绑定真实媒体事件。[采集器](../web/apps/portal/src/lib/playbackQoe.ts#L30) 在结束、错误或清理时生成单条汇总，有供应商且配置 VITE_QOE_REPORT_REGION 才提交。新 [监控页](../web/apps/portal/src/pages/QoeMonitorPage.tsx#L16) 读取本机最近 50 条样本，已移除原来自动发模拟心跳的路径。旧报告的 SDK 卡顿双计实验只适用于使用该 SDK 的客户端。当前问题是后端无法区别两种上报口径，且没有全站或单房间质量查询。

## 二、直播控台

| 级别 | 证据和影响 | 修复方向 |
|---|---|---|
| P0 | [发布和断流](../app/live-ctrl/internal/biz/live.go#L183) 分别写房间和活动客户端，后者失败被忽略。unpublish 已有 client_id 却仅按流名查房，先停整房 ABR 再转 IDLE。[PG 事务](../app/live-ctrl/internal/data/pg_live_repo.go#L310) 保护封禁和麦位更新，但未比对推流实例。旧回调能关闭新会话。重复发布还会改写 started_at。 | 同一事务保存当前实例和版本，先条件更新再清理该实例的任务。活动客户端以 PG 为准，Redis 只缓存。 |
| P0 | [巡检](../app/live-ctrl/internal/biz/live.go#L234) 遇探测错误会跳过，这是正确保护。但成功返回的列表只按 app/stream 比对，单次缺失且超出开播宽限期就清理。快照之后的重连仍有竞争。默认 [30 秒轮询、15 秒宽限](../app/live-ctrl/internal/server/reconciler.go#L16)。 | 保留探测失败保护，记录节点、快照时间、完整性和连续缺失次数。执行前复核当前实例；探测过期或不完整时保持未知。 |
| P0 | [ForceCutoff](../app/live-ctrl/internal/biz/linkmic.go#L213) 先封禁，再并行踢流、停混流、清麦和通知。读取客户端失败会跳过踢流，外部执行错误被丢弃，超时仍构造 disconnected=true。[gRPC 入口](../app/live-ctrl/internal/server/server.go#L55) 默认 500 ms，业务上限 3 秒不能延长上游期限。 | 区分禁止重推与现有连接已断开。封禁事务内持久化清理命令，异步确认源流、派生流和混流均已停止。通知失败独立重试。 |
| P0 | [部署模板](../deploy/k8s/media-platform/templates/biz-services.yaml#L405) 声明 9001/8090，[程序](../app/live-ctrl/cmd/live-ctrl/main.go#L12) 默认 9002/8001。模板只提供数据库等密码，未见 DATABASE_URL、REDIS_ADDR 等地址。[工厂](../app/live-ctrl/cmd/live-ctrl/factory.go#L36) 缺 DSN 时用进程内房间。多副本下可能出现创建成功、回调找不到房间。 | 显式设置监听地址、Service、探针和依赖，生产禁止回退内存。需核对实际部署覆盖值，本文未检查线上集群。 |
| P1 | [控台](../web/apps/portal/src/pages/LiveAnchorStudioPage.tsx#L52) 每 5 秒查 SRS 流列表，每 10 秒调 [EnterLiveRoom](../app/bff-web/internal/biz/bff.go#L480) 取麦位。依赖齐全时每分钟每个标签页额外触发 12 次 GSLB、6 次 WS 令牌请求和 6 次 ABR 探测。主播进房响应还可带推流密钥。 | 增加主播专属只读快照，服务端共享 SRS 探测，凭证单独获取。当前进房不启动转码，保留该行为。 |
| P1 | [创建房间](../app/live-ctrl/internal/biz/live.go#L105) 每次生成新房间，超时重试可能多建。控台从本地记忆恢复，缺服务端按主播查询、正常结束和凭证更新的完整流程。 | 创建支持幂等键和服务端房间列表。正常停播只结束本场，封禁仅供有权限的治理流程。 |
| P1 | [StartLinkMic](../app/live-ctrl/internal/biz/linkmic.go#L23) 读取状态后先启动外部 Egress，再签令牌和写库。并发请求可能启动多个任务，写库失败无补偿。混流输出复用原推流地址，有同名发布和回调混淆风险。最后一人退出时先停 Egress 再检查空位，期间新加入可能失去混流。 | 预占启动或停止版本，按操作号认领唯一任务，输出使用独立流名和角色。过期任务补偿停止。重入时重查期望状态。 |
| P1 | [静音](../pkg/media/livekit/client.go#L340) 只读取轨道 SID，对所有轨道发送静音，未找到参与者也返回 nil。[业务层](../app/live-ctrl/internal/biz/linkmic.go#L127) 未保存 muted，回包只有麦位名单。占位后签发令牌也不能证明 RTC 已连接。 | 默认仅处理麦克风音轨。分开存储期望和观测静音状态，区分预留、已连接和过期。无轨道明确返回未生效，重新发布后复核。 |
| P1 | [DVR 回调](../app/live-ctrl/internal/biz/live.go#L323) 忽略记录失败。[VOD 适配器](../app/live-ctrl/internal/data/live_repo.go#L423) 无客户端时返回固定 ID，有客户端时创建上传会话后直接完成，没有搬运文件。[VOD](../app/media-vod/internal/biz/vod.go#L482) 优先使用会话对象键，启用存在性检查时可能找不到对象。 | 按场次和录制文件去重，先导入对象并校验，再提交转码。回放按片段和任务状态查询，READY 后才展示可播放。 |

保留已有的 BFF 调用者身份透传、观众响应清除推流密钥、主播或本人下麦校验、麦位事务锁及封禁保护。普通结束、重连、巡检回收和治理封禁应复用同一套清理流程，区别在于是否允许新实例发布。

## 三、QoE 后端

| 级别 | 当前行为及影响 | 改造目标 |
|---|---|---|
| P0 | [ReportQoeBatch](../app/qoe-ingest/internal/biz/qoe.go#L335) 先评估再检查生产者并写 Kafka。单个会话的重复记录可凑齐 20 条。RPC 在滑窗全局锁内执行。一次接收失败可导致无可靠记录的调度变更。 | 关闭接入侧控制回调。先可靠提交，后去重、聚合、判定，异步下发。 |
| P0 | [清洗和窗口](../app/qoe-ingest/internal/biz/qoe.go#L176) 允许空会话、任意正时间戳和客户端自报区域。[GSLB](../app/gslb-cdn/internal/biz/gslb.go#L336) 把空区域视为全局，超过阈值直接排除线路。前端环境变量仅避免部分误报。 | 后端校验播放凭据与资源、供应商、区域的绑定。空区域、通配区域、未知线路、时钟异常、本地源和模拟样本只供诊断。限批量、字节数和会话频率。 |
| P0 | [消费循环](../app/qoe-ingest/internal/data/clickhouse_consumer.go#L233) 插入失败后取下一条，同分区更高位点提交会越过失败消息。写后提交前重启又可能重复。[分钟视图](../migrations/clickhouse/001_qoe_metrics.sql#L54) 直接累加，原表事后去重无法修复已聚合的值。 | 每分区只提交连续完成的位点。原消息重试或持久隔离后再推进，对去重后的事件重算受影响分钟。 |
| P0 | [工厂](../app/qoe-ingest/cmd/qoe-ingest/factory.go#L29) 缺 Kafka 时可用内存，只有 Kafka 和 ClickHouse 同时配置才消费。缺 GSLB 地址时回调仅本地记录。[模板](../deploy/k8s/media-platform/templates/biz-services.yaml#L1144) 与 [入口](../app/qoe-ingest/cmd/qoe-ingest/main.go#L12) 仍存在 8082/8003 差异，未见 /healthz。 | 按接入、消费、评估角色校验依赖，缺必要配置不就绪。区分已接收、已入库、已纳入统计和调度已应用。 |
| P1 | 当前 Portal 的整段汇总使用结束时刻。若观看 60 分钟且仅第 1 分钟卡顿，前 59 分钟没有这条记录，结束时反而进入最近 3 分钟。SDK 心跳与汇总共用 [v1 协议](../api/qoe/v1/qoe.proto)，窗口混算。 | v1 汇总保留作历史诊断。v2 使用起播、固定区间增量、错误、切线和结束事件，按事件发生区间统计。 |
| P1 | 按事件计算的卡顿占比与 [告警时长比](../deploy/monitoring/alerts.yaml#L14) 不一致。TTFF 零值混入均值和分位数。所有错误均可能归因于 CDN，直播、点播和单一房间事故影响相同区域。 | 建立房间和区域两套视图，先归因再控制。没有有效样本返回 null 和原因。 |
| P1 | 评估器和 [GSLB 健康存储](../app/gslb-cdn/internal/data/gslb_store.go#L197) 均在进程内。回调成功只更新命中的副本。GSLB 重启后状态丢失，评估器状态未变化就不会再发。 | 共享版本化决策，所有调度副本加载快照、订阅更新并定期校对。按区域建立单一决策写入者。 |
| P1 | [点播页](../web/apps/portal/src/pages/VodPlayerPage.tsx#L855) 上报 vod: 前缀，[热度查询](../app/media-vod/internal/data/heat_clickhouse.go#L86) 直接把 resource_id 当作 video_id，[升档](../app/media-vod/internal/biz/heat_escalation.go#L126) 原样认领。带前缀值无法匹配裸视频 ID，直播记录也进入候选。 | 独立保存 media_type 和原始业务 ID。兼容层识别明确前缀，热度只处理已确认的 VOD，历史裸 ID 经资产核验后归类。 |

## 四、后端目标设计

### 4.1 场次、推流实例和控制命令

在现有 live.rooms 上增加 current_broadcast_id、active_publish_id 和 version。新建以下记录，避免把同一房间不同场次的观众质量混在一起。

| 记录 | 标识和职责 |
|---|---|
| live.broadcasts | 一场直播一个 broadcast_id，保留起止时间、结束原因和房间 ID。短线重连可延续本场 |
| live.publishes | 每次真实推流一个 publish_id，保存节点、vhost、app、stream、client_id、角色和代次。源流、混流、转码流分别管理 |
| live.commands | command_id、操作者、幂等键、目标实例、期望版本、执行阶段、错误和下次重试时间。按操作者、动作和幂等键唯一 |
| live.outbox | 与业务状态同事务写入，工作进程领取任务并执行媒体操作。执行前复查作用范围，外部调用不持有数据库行锁 |

发布时校验凭据和封禁状态，重复实例直接返回原结果。切换实例由服务端分配新代次，已结束实例的迟到发布不复活。断流或巡检使用 `WHERE room_id = ? AND active_publish_id = ? AND version = ? AND status IN (LIVE, LINK_MIC)` 条件更新。零行命中只记审计，不能停止新实例的 ABR。缺少可靠客户端标识时转入待核实，不能按流名直接清场。正常停播保留重新开播能力，治理封禁独立保存并立即拒绝后续发布。旧版 disconnected 仅在媒体确认后为真。

### 4.2 建议的 BFF 契约

| 接口 | 语义与边界 |
|---|---|
| GET /api/v1/studio/rooms | 从登录身份查询本人房间和最近场次。创建接口增加 Idempotency-Key，重复请求返回原结果 |
| GET /api/v1/studio/rooms/{id}/snapshot | 一次返回房间状态、场次、推流观测、分辨率、入站码率、ABR、麦位及命令状态。每项带 observed_at 和 freshness。无可用观测返回 unknown。禁止附带密钥、观众令牌和签名播放地址 |
| POST /api/v1/studio/rooms/{id}/stop | 携带 broadcast_id、期望版本和幂等键。返回 202 和命令号。过期版本返回 409，避免旧页面关闭新场次 |
| GET /api/v1/studio/commands/{id} | 展示 pending、running、confirmed、partial、failed 和分项结果。所有读取均校验所属主播或明确授权 |
| GET /api/v1/studio/rooms/{id}/quality | 限定本人场次和时间范围，返回分钟序列、覆盖会话数、样本时间、延迟、异常原因和质量状态。禁止暴露用户明细 |
| GET /api/v1/ops/qoe/summary | 仅运营角色可跨房间查询，支持业务、区域、供应商筛选。返回策略版本、影子判断、实际生效状态和数据新鲜度 |

直播服务按节点共享探测结果，建议先按 5 秒采样，超过两个周期显示过期。BFF 读取快照，不再调用观众进房。质量查询走独立读服务，超时仅标记质量未知。SRS 连接数不直接当作在线人数。控台查看推流凭据需独立授权、禁止缓存并记录审计。

### 4.3 质检数据流与控制条件

1. BFF 在真实播放授权时绑定 playback_session_id、业务 ID、broadcast_id、允许线路和服务端区域。v2 增加 event_id、seq、kind、line_id、区间起止、play_ms、stall_ms、error_class 和 fatal。建议 10 秒一次增量，异常立即发送，重试复用事件 ID。切线不换播放会话，换场必须重新绑定。
2. 接入验证后写 Kafka，收到持久确认才计入 accepted。对无法确认的超时允许同 ID 重试。消费按分区保持顺序，坏消息记录原位点和原因，隔离失败则不提交。ClickHouse 保存原始事件和去重分钟快照，按版本替换迟到窗口。接入层不直接操作调度。
3. 卡顿时长比为 Σstall_ms / Σ(play_ms + stall_ms)，只算有播放意图且出过首帧的互斥区间。首帧分位只取成功首帧，每次启动一次。启动失败单列。致命分发错误率按去重异常会话数除以有播放尝试的去重会话数。跨分钟重新合并会话集合和分位状态。不得平均分钟百分比。
4. 房间侧优先比对源流、混流、转码档和播放器事件。源流缺失且多线路同时异常，优先排查推流。单档异常排查转码。仅同供应商同区域、多独立资源同时异常且对照线路正常，才生成区域降级候选。缺少对照时报警并等待核查。无观众、上报中断、入库延迟和真实正常分开显示。
5. 第一阶段只记录影子结果。按 30 秒周期观察最近 3 分钟，独立会话数、覆盖资源数、有效时长、连续异常窗口和恢复阈值由回放校准。旧 5%/2% 不直接移植。启用控制前统一 GSLB 和评估器判定权，保护最后可用线路，保留人工覆盖、冷却期和小流量恢复探测。回滚时关闭自动写入，只撤销本策略持有的决策，逐副本核对版本。

## 五、验证记录与交付顺序

执行 `go test -count=1 ./app/live-ctrl/... ./app/bff-web/... ./app/qoe-ingest/... ./app/gslb-cdn/... ./pkg/media/livekit ./pkg/media/srs`，整体退出码 0。另用临时 Go 测试直接调用业务层，以下记录是当前行为，临时文件已删除。未启动真实 PostgreSQL、Redis、SRS、LiveKit、Kafka、ClickHouse 或商业 CDN。

| 实验步骤 | 本次观察 | 修复后的回归断言 |
|---|---|---|
| 内存仓库建房，依次发布 A、发布 B、收到 A 的断流 | 房间变为 ROOM_STATUS_IDLE | B 保持活动，B 的转码和麦位不受影响。重复 A 断流无副作用 |
| 发布 C，注入返回错误的 KickSRSClient，调用 ForceCutoff | 确认执行踢流并报错，业务返回 disconnected=true、err=nil | 已封禁但断开未确认，有可追踪重试记录，探测确认后才完成 |
| 无生产者、无外部 updater，提交同一个会话同一错误记录 20 次 | 接口报错，本地 Samples=20、Degraded=true。未向真实 GSLB 下发 | 发布失败不进入判定。成功重试同一事件仅计一次，单会话不能摘线 |

**建议按以下顺序交付，每步独立验收。**

1. **先修控制正确性。** 将上述三组实验固化为回归测试，补 PG 事务并发、重复回调、旧巡检和超时重试。对齐服务配置、探针和存储模式。生产默认禁用 QoE 自动写入。
2. **再接主播快照。** 使用本地 SRS、LiveKit 和双端推拉流，验证重连、正常停播、封禁、音视频分轨静音、并发混流和 DVR 对象导入。刷新快照时 GSLB 调度、WS 签发、转码启动次数均为零。
3. **接通质检查询。** 隔离 Kafka 和 ClickHouse，验证分区前条失败、提交前宕机、重复、乱序及重算。10 分钟直播在未退出时已有连续样本，前 1 分钟卡顿不能挪到第 10 分钟。9.2 秒播放加 0.8 秒卡顿应得到 8%。单房间源流故障不得触发区域摘线。
4. **最后灰度调度。** 本地验证两副本重启收敛、影子回放、人工覆盖和回滚。商用环境另验新进房选线、在播恢复出帧和区域恢复放量。未完成联调前不以回环通过作为自动摘线依据。
