# 暂缓优化备忘录（Deferred Optimizations）

记录**评审确认合理、但当前不实施**的优化改动（部分条目是待后续服务审查处理的结构性问题）。每条包含：背景、暂缓理由（含当时的结构性前提）、复评触发条件。前提变化（如并发模型改变）时优先复核相关条目。

最近更新：2026-12-01

---

## D-1 Scope 缓存锁升级：RWMutex + 锁外克隆

- **位置**：`internal/decision/domain/context/resolver.go`（`CachingScopeResolver.mu sync.Mutex`，`lookup` 在锁内做 `cloneScope`）。
- **内容**：所有查询走独占锁，且深拷贝发生在锁持有期间。数据量大时会拉长锁时间；`sync.RWMutex` 可让并发读共享锁。
- **暂缓理由（2026-11-23）**：该缓存当前**只有一个调用方且严格串行**——`CachingScopeResolver` 仅被 DecisionCycle 持有（`server.go`），`DecisionLoop.tick` 同步执行，cycle 内对租户/策略全是普通 `for` 循环，无 goroutine；执行循环刻意绕过缓存直连 Resource。Mutex 不存在任何竞争者，优化的是不存在的瓶颈。
- **若实施，注意**：可行方案是把 `cloneScope` 挪到 `RLock` 释放后——缓存内的副本存入后永不改动（存入、取出均过克隆），读路径可以安全地先取引用再克隆。
- **复评触发**：DecisionCycle 按租户/策略并行化；或该缓存被第二个并发调用方接入。

## D-2 Scope 缓存防击穿：singleflight

- **位置**：同上，`Resolve` 的"缓存过期 → 同步回源 Resource"段。
- **内容**：TTL 到期时若多个 goroutine 同时回源，会穿透到 Resource（cache stampede）。可用 `golang.org/x/sync/singleflight` 让相同 key 的并发请求共享一次查询。
- **暂缓理由（2026-11-23）**：击穿的前提是同一 key 存在并发请求；当前同一时刻最多一个 in-flight 请求（见 D-1 的串行前提），连并发都不存在。且 singleflight 仅解决单进程内重复（用户评审时已指出）；未来多副本部署时还需跨进程方案配合。现在引入等于为一个无并发场景养一个依赖。
- **复评触发**：与 D-1 相同（cycle 并行化）；多副本部署时应一并评估跨进程防击穿（如回源加随机抖动 / 提前刷新），单进程 singleflight 只是其中一半。

## D-3 Gateway lifecycle_consumer 幂等性验证

- **位置**：`internal/gateway`（消费 `vpp.resource.events` 的 lifecycle consumer）。
- **内容**：resource 服务事件投递改为事务型 outbox 后，语义从 best-effort 变为 **at-least-once**——relay 崩溃回收、MarkPublished 失败重领等路径都可能造成同一事件重复投递（例如重复收到同一条 `resource.deleted` / `resource.lifecycle.changed`）。消费方处理逻辑（disable mapping 等）是否幂等**尚未验证**。
- **暂缓理由（2026-11-25）**：outbox 改造落在 resource 侧，gateway 消费逻辑未动；多数"删除/禁用"类操作天然幂等（重复 disable 同一 mapping 无副作用），风险较低，故先记录后验证。
- **若实施，注意**：逐事件类型过一遍 consumer 的处理分支，确认重放安全；不幂等的分支加去重（如按 event id / resource version 判重）。
- **复评触发**：gateway 消费逻辑改动；或生产/联调环境观察到重复事件造成副作用。

## D-4 resource_event_outbox 表清理任务

- **位置**：`internal/resource`（`resource_event_outbox` 表，migration `000005`）。
- **内容**：outbox 行发布成功后仅标记 `published`，不删除，表会随资源变更持续增长。需要一个定期清理任务（如删除 N 天前的 `published` 行），可挂在 OutboxRelay 的循环里低频执行。
- **暂缓理由（2026-11-25）**：当前事件量低（CRUD 触发，非遥测级频率），短期不会构成存储压力；且保留已发布行对排查"事件到底发没发"有帮助。
- **复评触发**：表行数增长到影响认领查询（`WHERE status='pending'` 走索引，理论上不受 published 行数量影响，但 vacuum/存储成本会上升）；或运维提出归档需求。

## D-5 ~~ImportWorker 进程内并发：worker 池化~~（已失效）

- **状态**：❌ 已失效（2026-11 重构）。批量导入已改为同步单事务（见 `internal/resource/docs/DECISIONS.md` ADR-003），ImportWorker / job 表 / 补偿机制整体移除，本条对应的扩容路径随之消失。导入吞吐问题若再出现，应复评 D-7 或直接评估"更大量级的导入通道"（文件上传 + 对象存储 + 异步任务），而不是恢复 worker 池化。

## D-6 Worker 与 API 同进程耦合：部署形态分离（设想）

- **位置**：`internal/resource`（OutboxRelay 与 gRPC/HTTP 同进程）。
- **内容**：relay 嵌在 resource 进程里，导致"扩 relay = 扩整个服务节点"，粒度粗。但**不需要拆成独立 worker 服务**——中间路线是「同一二进制、配置分角色」：加配置项控制某副本是否启动 relay，K8s 部署两个 Deployment 共用同一镜像——一组 api-only（承接流量，可多副本），一组跑 relay。SKIP LOCKED 认领已保证混合部署安全，两组甚至可以共存期滚动。真正拆独立 worker 服务（独立 main/部署/监控）只在 relay 资源画像与 API 差异巨大时才值得，当前大动干戈无必要。
- **暂缓理由（2026-11-26）**：无真实扩缩容需求；relay 负载极低（1s 轮询一张小表）。
- **若实施，注意**：relay 轮询的是共享 outbox 表，只要**至少一个副本在跑 relay** 事件就会投递，api-only 副本照常写 outbox 行（同事务语义不受影响）。
- **复评触发**：outbox 事件量显著增长导致 relay 占用可观资源；或 API 与 relay 的伸缩节奏明显不同步。

## D-7 批量导入 INSERT 形态：逐条 / CreateInBatches → unnest / COPY

- **位置**：`internal/resource/infrastructure/persistent/postgres`（`BatchCreatePoint` 的 `CreateInBatches(500)`；asset/cu adapter 的逐条 `CreateNodeTx` + 扩展表插入）。
- **内容**：point 导入当前是 GORM `CreateInBatches` 分批 multi-row INSERT；asset/cu 导入因要逐条维护 `path`/`depth`，是每行一次 node 插入 + 一次扩展表插入（2N 条语句）。如需进一步压导入耗时，point 侧可改 `unnest` 数组批量插入或 `COPY FROM`；asset/cu 侧可先在内存算好全部 path/depth 再一次性批量插入。
- **暂缓理由（2026-11-28）**：单请求上限 5000 条（ADR-003），该量级下逐条/分批 INSERT 为秒级，远低于网关超时；更复杂的批量形态收益有限且降低可读性。
- **若实施，注意**：path/depth 的计算目前依赖插入时读取父节点路径（`prepareNodePathDepthForInsert`），批量化要保证同批内"父也在本批"的顺序与路径推导正确。
- **复评触发**：单批导入实测耗时接近网关超时；或导入上限需要提高。

## D-8 gateway 数据面/控制面同进程：认证边界靠 APISIX 路由"挖洞"

- **位置**：`internal/gateway/adapter/inbound/http/router.go`（PEP 只挂 mappings 组，ingest 不挂）；`deploy/apisix/init.sh`（`gateway-proxy` priority 0 + `gateway-mappings` priority 100）；`deploy/apisix/routes/gateway.yaml` / `gateway-mappings.yaml`。
- **现象**：gateway 一个进程、一个端口同时提供机机数据面（`/api/v1/tenants/{t}/telemetry:ingest`，APISIX `key-auth`）与人管控制面（`/api/v1/tenants/{t}/mappings*`，Casdoor OIDC）。APISIX 一条路由只能挂一套认证，因此边缘拆成"`/gateway/*` 兜底 key-auth" + "`/gateway/api/v1/tenants/*/mappings*` 高优先级 OIDC"两条路由；服务内 PEP 也只挂在 mappings 路由组。**人管与机机的隔离由路径约定保证，不是结构保证。**
- **风险**：① 新增人管接口若路径不落在 mappings 前缀下，会被 key-auth 兜底吃掉（缺 API Key → 401），或更糟：API Key 持有者可达、绕过用户 RBAC；② 路由表在 APISIX 配置与 Go 路由注册两处独立维护，漏挂 PEP / 漏加 OIDC 路由都不会编译期报错；③ 一个服务内两套身份模型，审计与限流（30 vs 100 rps）也按路径分裂；④ 边界被新代码打破时，表现为"401 缺 API Key"或"机器钥匙越权"，不易第一时间归因。
- **暂缓理由（2026-12-01）**：当前人管面只有 mappings 一组 CRUD，规模小；拆服务或拆监听会增加部署单元与配置面。先记录，待 gateway 服务审查时一并决定（若届时仍只有一组人管接口，护栏方案即可，无需拆分）。
- **若实施，注意**（三档，成本递增）：
  1. **护栏（最小）**：路由注册处显式分组 + 启动校验或单测——mappings 组之外只允许机机路由；`init.sh` 的路由清单与 Go 路由表对齐，新增人管接口必须同时改两处，否则 CI 失败。
  2. **路径收口（中）**：人管接口统一到 `/gateway/admin/*`，APISIX 只用一条 `/gateway/admin/*` 的 OIDC 路由，key-auth 兜底不再覆盖人管命名空间（从"挖洞"变成"分区"）。
  3. **拆分（大）**：`gateway-data`（ingest，key-auth）与 `gateway-admin`（mappings，OIDC）分进程，或至少分 HTTP 端口/upstream，边界由结构保证；代价是多一个部署单元、一份配置与监控。
- **复评触发**：审查 gateway 服务时；gateway 出现第二类人管接口时；或出现因路由/PEP 漂移导致的 401、越权、审计缺失案例。
- **关联**：与 D-9 同源（调用来源/信任域混在一个入口），层次不同（HTTP 路径 vs gRPC 方法）。

## D-9 北向与东西向 gRPC 共用端口：PEP 无法区分调用来源

- **位置**：`internal/dispatch/server.go`、`internal/telemetry/server.go`（`grpcauth` 挂载）；`deploy/apisix/init.sh`（`:9081` gRPC 路由）；`internal/decision/adapter/outbound/{dispatch,telemetry,resource}_grpc`（出站 client）。
- **现象**：`DispatchService.SubmitTask` 这类方法**既被 decision 直连调用**（ClusterIP，**不带任何身份 metadata**），**又在 APISIX `/dispatchpb.DispatchService/*` 路由内**（北向带 `x-userinfo`），方法级旁路不成立；`TelemetryService.GetSnapshots` 则是**只被 decision 调用**（不在 APISIX 的 4 条读 RPC 路由里），但 PEP 对全方法生效、无 bypass 名单，开启后同样会被拦；telemetry 侧的同类例子还有 `QueryAggregation`——它在 4 条北向路由内，同时被 forecast 直连调用。`WithMachineBypass` 只对 `IngestTelemetry` 做了方法级旁路，上述场景都不覆盖。服务侧 PEP 是进程级拦截器，无法区分"经 APISIX 来的人"与"直连来的服务"；**注意：东西向调用根本不经过 APISIX（直连 ClusterIP），所以挡住它们的是服务侧 PEP，不是边缘网关；网关的 OIDC 只作用于北向。**
- **风险**：一旦把 dispatch / telemetry 的 `trust-proxy-headers` 置 `true`，decision→dispatch `SubmitTask`、decision→telemetry `GetSnapshots` 会返回 `Unauthenticated`，决策链整体停摆。默认 `false` 掩盖了这个冲突；全仓没有出站 `x-userinfo` 透传（只有 `gate0client` 测试工具伪造），可证实内部调用不带身份。
- **暂缓理由（2026-12-01）**：当前所有服务默认 `false`，联调只走 APISIX 的人员调用，决策链未在"开启 PEP"的环境下验证。先记录；等真正需要统一开启（生产或联调统一入口）时再定方案，避免现在就为一个未启用的开关加机制。
- **若实施，注意**（候选方案，成本递增）：
  1. **来源标记**：APISIX 注入不可伪造的内部标记（如 `x-vpp-ingress: apisix`），PEP 只校验带标记的请求，东西向直连无标记则跳过。改动最小，但把"内部可信"固化成约定，前提是业务端口不可被外部直达。
  2. **服务身份**：东西向加 mTLS 或内部 token（自签/SPIFFE），PEP 按调用方身份放行。成本高，需要证书轮换与运维配套。
  3. **端口/监听分离**：北向单独 listener（例如内部 `:5006`、北向 `:6006`），PEP 只挂北向 listener，APISIX 指向北向端口。结构最清晰，改动中等。
  4. **proto 方法拆分**：用户入口与内部入口拆成不同方法（如 `SubmitTask` / `SubmitTaskInternal`），方法级旁路才成立。API 面积变大，契约更啰嗦。
- **复评触发**：计划在任一环境统一开启 `trust-proxy-headers: true`；或 decision / 其他服务新增对 dispatch、telemetry 的直连调用。
- **关联**：与 D-8 同源（调用来源/信任域混在一个入口），层次不同（gRPC 方法 vs HTTP 路径）。
- **方案**：见 [ADR-001](../discussion/2026-12-01-ADR-001-认证鉴权演进.md)（P0–P3 阶梯与备选方案）。

## D-10 权限目录注册：一次性执行、失败不重试、无指标

- **位置**：`internal/platform/authz/wire.go`（`Wiring.Start` 中 `RegisterCatalog` 失败只 `Warn` 并继续）、`internal/platform/authz/catalog.go`（`RegisterCatalog` 遇首个错误即返回）、`internal/platform/authz/metrics.go`（只有 sync / decision 指标）。
- **现象**：目录注册只在服务启动时调用一次；失败后没有重试、没有指标/告警，只能等下次重启补齐。`RegisterCatalog` 逐条 upsert，**部分成功后失败会留下残缺目录**。影响分档：有种子权限的服务（resource / dispatch / gateway / telemetry）基本无感（种子已建对象与绑定）；无种子的（alarm / decision）缺对象 → 所有角色 403（fail-closed，不会误放行）；若 Casdoor 整体不可达，注册与同步同时失败 → 冷启动安全网（仅 `admin`）。注意：**注册成功 ≠ 可用**——`catalog-*` 的 Roles 为空，仍需在 Casdoor 绑定角色并同步下来。
- **暂缓理由（2026-12-01）**：`trust-proxy-headers` 默认 `false`，注册默认根本不执行；已启用场景集中在有种子权限的服务，失败可感度低。修法涉及重试节流、指标与（可选）启动策略，先记录，等鉴权改造（ADR-001 P0–P2）一并处理更合适。
- **若实施，注意**：
  1. 把注册放进 `Syncer` 循环（启动一次 + 低频重试或失败退避），保持"先注册、后同步"的顺序；当前 `RegisterCatalog` 是幂等 upsert，重跑安全。
  2. 加指标：`authz_catalog_register_failures_total{service}`，以及 `authz_catalog_entries{service}` 或 `authz_catalog_last_success_timestamp{service}`。
  3. 部分成功：建议改成"累计错误、返回已处理条数"，或在下一轮重试时补齐；不要让一次失败的 upsert 中断后续条目。
  4. 对无种子权限的服务（alarm / decision）可选 fail-fast：注册失败即拒绝启动（用配置项如 `require-catalog: true` 表达，不要在代码里硬编码服务名）。
- **复评触发**：开启 `trust-proxy-headers` 的服务增多；或出现因目录缺失导致的 403；或部署顺序不稳定（业务服务先于 Casdoor 启动）成为常态。
