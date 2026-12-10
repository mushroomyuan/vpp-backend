# 暂缓优化备忘录（Deferred Optimizations）

记录**评审确认合理、但当前不实施**的优化改动（部分条目是待后续服务审查处理的结构性问题）。每条包含：背景、暂缓理由（含当时的结构性前提）、复评触发条件。前提变化（如并发模型改变）时优先复核相关条目。

最近更新：2026-12-10（新增 D-19、D-20）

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
- **现象**：gateway 一个进程、一个端口同时提供机机数据面（`/api/v1/tenants/{t}/telemetry:ingest`，Gateway `keyauth`）与人管控制面（`/api/v1/tenants/{t}/mappings*`，Casdoor OIDC）。APISIX 只做路由，一条路由只能挂一套认证，因此边缘拆成"`/gateway/*` 兜底转发" + "`/gateway/api/v1/tenants/*/mappings*` 高优先级 OIDC"两条路由；服务内用户 PEP 也只挂在 mappings 路由组。**人管与机机的隔离由路径约定保证，不是结构保证。**
- **风险**：① 新增人管接口若路径不落在 mappings 前缀下，会走 `/gateway/*` 兜底路由且 Gateway 不挂用户 PEP（可能匿名可达），或更糟：API Key 持有者可达、绕过用户 RBAC；② 路由表在 APISIX 配置与 Go 路由注册两处独立维护，漏挂 PEP / 漏加 OIDC 路由都不会编译期报错；③ 一个服务内两套身份模型，审计与限流（30 vs 100 rps）也按路径分裂；④ 边界被新代码打破时，表现为"401 缺 API Key"或"机器钥匙越权"，不易第一时间归因。
- **暂缓理由（2026-12-01）**：当前人管面只有 mappings 一组 CRUD，规模小；拆服务或拆监听会增加部署单元与配置面。先记录，待 gateway 服务审查时一并决定（若届时仍只有一组人管接口，护栏方案即可，无需拆分）。
- **若实施，注意**（三档，成本递增）：
  1. **护栏（最小）**：路由注册处显式分组 + 启动校验或单测——mappings 组之外只允许机机路由；`init.sh` 的路由清单与 Go 路由表对齐，新增人管接口必须同时改两处，否则 CI 失败。
  2. **路径收口（中）**：人管接口统一到 `/gateway/admin/*`，APISIX 只用一条 `/gateway/admin/*` 的 OIDC 路由，兜底转发不再覆盖人管命名空间（从"挖洞"变成"分区"）。
  3. **拆分（大）**：`gateway-data`（ingest，API key）与 `gateway-admin`（mappings，OIDC）分进程，或至少分 HTTP 端口/upstream，边界由结构保证；代价是多一个部署单元、一份配置与监控。
- **复评触发**：审查 gateway 服务时；gateway 出现第二类人管接口时；或出现因路由/PEP 漂移导致的 401、越权、审计缺失案例。
- **关联**：与 D-9 同源（调用来源/信任域混在一个入口），层次不同（HTTP 路径 vs gRPC 方法）。

## D-9 北向与东西向 gRPC 共用端口：PEP 无法区分调用来源（已过时）

> 2026-12-03：`trust-proxy-headers` 与 gRPC 用户 PEP 已删除；gRPC 入站改为服务 token 鉴权，北向/东西向不再共用同一套用户 PEP。以下保留为历史记录。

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

> 2026-12-03：`authz` 现在只要 `auth.mode != off` 就启用，目录注册默认执行；下面“暂缓理由”中的 `trust-proxy-headers` 前提已不成立，保留为历史记录。

- **位置**：`internal/platform/authz/wire.go`（`Wiring.Start` 中 `RegisterCatalog` 失败只 `Warn` 并继续）、`internal/platform/authz/catalog.go`（`RegisterCatalog` 遇首个错误即返回）、`internal/platform/authz/metrics.go`（只有 sync / decision 指标）。
- **现象**：目录注册只在服务启动时调用一次；失败后没有重试、没有指标/告警，只能等下次重启补齐。`RegisterCatalog` 逐条 upsert，**部分成功后失败会留下残缺目录**。影响分档：有种子权限的服务（resource / dispatch / gateway / telemetry）基本无感（种子已建对象与绑定）；无种子的（alarm / decision）缺对象 → 所有角色 403（fail-closed，不会误放行）；若 Casdoor 整体不可达，注册与同步同时失败 → 冷启动安全网（仅 `admin`）。注意：**注册成功 ≠ 可用**——`catalog-*` 的 Roles 为空，仍需在 Casdoor 绑定角色并同步下来。
- **暂缓理由（2026-12-01）**：`trust-proxy-headers` 默认 `false`，注册默认根本不执行；已启用场景集中在有种子权限的服务，失败可感度低。修法涉及重试节流、指标与（可选）启动策略，先记录，等鉴权改造（ADR-001 P0–P2）一并处理更合适。
- **若实施，注意**：
  1. 把注册放进 `Syncer` 循环（启动一次 + 低频重试或失败退避），保持"先注册、后同步"的顺序；当前 `RegisterCatalog` 是幂等 upsert，重跑安全。
  2. 加指标：`authz_catalog_register_failures_total{service}`，以及 `authz_catalog_entries{service}` 或 `authz_catalog_last_success_timestamp{service}`。
  3. 部分成功：建议改成"累计错误、返回已处理条数"，或在下一轮重试时补齐；不要让一次失败的 upsert 中断后续条目。
  4. 对无种子权限的服务（alarm / decision）可选 fail-fast：注册失败即拒绝启动（用配置项如 `require-catalog: true` 表达，不要在代码里硬编码服务名）。
- **复评触发**：开启 `trust-proxy-headers` 的服务增多；或出现因目录缺失导致的 403；或部署顺序不稳定（业务服务先于 Casdoor 启动）成为常态。

---

**2026-12-06 认证鉴权评审新增项（D-11 – D-17）**

> 逐项配置审查与“已处理/未处理”清单见 [discussion/AUTHN_AUTHZ_CONFIG_STATUS.md](../discussion/AUTHN_AUTHZ_CONFIG_STATUS.md)（工作记录，非权威）；本备忘录只记录已决定暂缓或明确不做的项。

## D-11 Access token TTL 24h → 30min（建议值，配合 refresh 静默刷新）

- **位置**：`deploy/casdoor/conf/init_data.json`（六个应用块均为 `expireInHours: 24` / `refreshExpireInHours: 168`，例如 :206-207）、`deploy/casdoor/init/build_init_data.py:111`、`deploy/casdoor/init_service_clients.sh:71`。
- **内容**：access token 现在 24h，refresh token 7d。用户-角色绑定、禁用/删除用户都签在 JWT 里；服务本地验签不查 Casdoor，所以这些变更要等 access token 过期才生效，最坏 24h。角色→权限的 policy 变更不受影响，syncer 30s 内生效。
- **暂缓理由（2026-12-06）**：把 `expireInHours` 改成 `0.5` 本身只是配置改动，但**不能只改 TTL**：没有前端 refresh 静默刷新，用户会每 30 分钟被踢回登录页。正确做法是 TTL 与 refresh 契约一起落地；前端尚未开发，现在改没有收益。因此本条不是单纯的配置项，而是需要前端配合的契约。
- **若实施，注意**：
  1. access 30min（管理面可 15min），refresh 保持 7d 并开启轮换；前端在到期前静默刷新，刷新时 Casdoor 重新读取当前角色。
  2. 退出登录/禁用不会撤销已签发的 access token；应急撤销应改角色权限或停用角色（30s 内 policy sync 生效），只解绑用户不生效。
  3. 六个应用块、生成脚本、生成结果要同步改；只改运行中的 Casdoor 会被下一次 init 覆盖。
- **复评触发**：前端登录页开始开发；上生产前；或出现“离职/禁用用户仍可用旧 token”的安全事件。

## D-12 单平台 API audience + 共享 application 的租户登录

- **决策（2026-12-06）**：
  1. 北向用户 API 只用一个平台级 `aud`，六个服务共用，不按微服务拆；`aud` 是信任边界/API 标识，不是部署单元。
  2. 前端一个 Web 应用，Casdoor 用**共享 application**：一个应用实例服务所有租户 org，某租户的 clientId 为 `<clientId>-org-<org>`（shared app 只能由 `built-in` 组织创建；规则见 [Casdoor Shared Application](https://casdoor.ai/docs/application/shared-application/)）。
  3. 租户仍以 Casdoor org 为身份投影：`owner` claim = 租户；`aud` = 平台 API；`roles` = 权限；路径 `{tenant}` 必须等于 `owner`。
- **现状**：用户 verifier 只支持单值 `auth.user.audience`；Casdoor 应用 `vpp-resource` 绑 `default` org；`deploy/casdoor/token.sh` 走 password grant；Casdoor 3.125.0 的 password grant 忽略 `resource`，token 的 `aud` 等于 clientId（共享应用则是 `-org-` 后缀的 clientId），不是 API 标识。
- **暂缓理由（2026-12-06）**：前端未开发，当前只有一个租户 `default`；现在把 `auth.user.audience` 切成 API 标识会让现有 password-grant token 全部 401。落地前提是前端改用授权码 + PKCE 并在 authorize/token 请求带 `resource`，这属于前端工作。
- **若实施，注意**：
  1. 定值：生产 `https://api.vpp.example.com`（换成真实域名），开发可用 APISIX 地址或继续用 clientId；六个服务 `auth.user.audience` 一致，靠 env 覆盖区分环境。
  2. 前端登录：授权码 + PKCE，`resource` 在 authorize 与 token 两处一致；租户从子域名/企业代码解析，选 `<clientId>-org-<tenant>` 登录。
  3. 后端：单值 aud 够用，不改代码；若过渡期 password grant 必须与前端共存，再加 `auth.user.audiences` 列表（两个值），否则不要加。
  4. APISIX `openid-connect` 默认不校验 `aud == client_id`；上线前用带 `resource` 的 token 实测 `set_userinfo_header`，必要时调 `claim_validator`。
  5. shared app 的 `-org-` 后缀只影响登录 clientId，不影响 token 的 `aud`（有 `resource` 时）。
- **复评触发**：前端登录页开发；第二个租户开通；APISIX 开启 aud 校验；Casdoor 升级后 password grant 支持 `resource`（届时可简化前端流程）。

## D-13 策略同步：规则 hash 无变化时跳过快照写盘

- **位置**：`internal/platform/authz/syncer.go`（每次成功同步都写 `snapshot-path`）、`snapshot.go`。
- **内容**：30s 全量拉取后，即使规则集没变也会原子写一次快照文件；多副本时写放大更明显。可对规范化后的规则集算 hash，与上次比较，相同则跳过写盘（内存策略仍可替换/保持）。
- **暂缓理由（2026-12-06）**：当前规则量小、租户少，30s 一次写盘成本可忽略；hash 的规范化（排序、字段裁剪）如果做错，可能导致该写的没写，反而增加一致性风险。先记录，等规则量或多副本压力出现再做。
- **若实施，注意**：hash 输入必须是稳定排序后的 `(ptype, subject, object, action, ...)`；首次启动/快照缺失时必须写；同步失败不能更新 hash。
- **复评触发**：规则数达到数千；多副本生产部署；快照写盘 I/O 或 Casdoor 拉取成为可观测瓶颈。

## D-14 策略同步 jitter：避免多副本同时打 Casdoor

- **位置**：`internal/platform/authz/syncer.go`（固定 `sync-interval`，所有副本同一节奏）。
- **内容**：多副本会在同一时刻全量拉取策略，形成周期性尖峰；可给每个副本的间隔加 ±10–20% 随机抖动，或启动错峰。
- **暂缓理由（2026-12-06）**：当前单副本/低规则量，Casdoor 压力可忽略；抖动会让“策略变更最坏生效时间”从固定 30s 变成 30s + 抖动，需要同步更新文档里的时效承诺。
- **若实施，注意**：抖动只加在 sleep 上，不要改变首次启动同步；指标/日志记录实际间隔；对 `stale-after` 的判定留足余量。
- **复评触发**：多副本生产；Casdoor 出现周期性 CPU/DB 尖峰；策略量增大导致单次同步变慢。

## D-15 权限目录注册改成一次性 Job（U2b）

- **位置**：`internal/platform/authz/wire.go`（每个 Pod 启动都 `RegisterCatalog`）、`catalog.go`；六个服务 `cmd/main.go` / `app.go`；K8s `deploy/k8s/base/*/kustomization.yaml`。
- **现状**：`Wiring.Start` 在进程启动时调用 `RegisterCatalog`，每个 Pod 每次启动执行一次；K8s 清单目前全部 `replicas: 1`，所以暂时只是每个服务每次启动一次，尚未放大。`RegisterCatalog` 幂等（先 fetch，再 add/update/skip），重复执行不会写坏数据；但多副本滚动会重复读/写 Casdoor，并可能并发 `Add` 同一条权限（失败只 WARN）。
- **目标**：把注册从常驻服务启动流程拆成一次性 Job。每个服务一个 Job（各自 catalog 不同），Job 用同一镜像的 `register-catalog` 子命令，成功后退出；Deployment 只保留 syncer，配置 `register-catalog: false`。
- **暂缓理由（2026-12-07）**：当前 `replicas: 1`，没有多副本放大；改 Job 需要新增注册入口、六个 Job 清单、Job 重建/顺序处理，收益与复杂度不匹配。D-10 已记录注册失败不重试/无指标；本条只解决执行位置。
- **若实施，注意**：
  1. 代码：六个服务加 `register-catalog` 子命令（加载配置 → 构造 `AuthzCatalog` → `authz.RegisterCatalog` → 退出）；可抽 `RegisterCatalogOnce` 复用 client。不能直接调 `Wiring.Start`（会进入 Syncer 常驻）。
  2. K8s：每个服务一个 Job（`restartPolicy: Never`、`backoffLimit`、`ttlSecondsAfterFinished`），同一镜像，`args` 指定子命令；Deployment 的 ConfigMap 设 `register-catalog: false`。
  3. 顺序：`kubectl apply -k` 不保证 Job 先于 Deployment；可接受短暂 403（fail-closed），或用 initContainer/标记/Helm hook 等；Job 的 pod template 不可变，`apply` 前要删旧 Job 或用版本化名字。
  4. 不要用 InitContainer 替代 Job：InitContainer 每个 Pod 都跑，不能解决多副本重复注册。
- **复评触发**：任一服务 `replicas > 1`；滚动/重启频繁导致 Casdoor 重复写或审计噪声；Casdoor 管理员凭据需要从业务 Pod 移除。

## D-16 租户自定义角色：暂不做，角色词表保持平台统一

- **位置**：`authz.policy.owner` / `policy.model`（平台策略组织 `default/vpp-rbac`）、Casdoor 各租户 org 的角色桩。
- **现状**：角色由平台管理员在平台策略组织定义，权限（`p` 规则）只存在于平台策略；租户 org 里的同名角色只是绑定用的桩，不带权限；租户管理员只做“用户 ↔ 角色”绑定。角色名是全局词表。
- **暂缓理由（2026-12-06）**：业务还没出现“租户要自己定义角色/权限”的需求；一旦支持，就要么多组织策略同步、要么把 tenant 作为 Casbin domain 引入，正是当前明确不做的方向。先保持平台统一角色，避免提前复杂化。
- **若实施，注意**：需要每租户策略组织/模型，或 Casbin `dom` 模型；还要解决角色名冲突、平台角色与租户角色优先级、迁移与回滚。
- **复评触发**：租户提出自定义角色/权限；平台角色词表无法覆盖业务；租户管理员需要改权限而不只是绑定。

## D-17 明确不做（除非触发条件出现）

| 方向 | 结论 | 原因 | 触发条件 |
| --- | --- | --- | --- |
| 多组织策略同步 | 不做 | 只同步平台策略组织；租户 org 只放角色桩。多组织会让策略来源和冲突解决复杂化 | 租户自定义角色（D-16） |
| tenant 进 Casbin | 不做 | 租户隔离由路径 `{tenant}` + JWT `owner` 前置校验保证；Casbin 只做角色→权限 | 需要跨租户策略或租户级权限 |
| 每请求打 Casdoor（introspection/userinfo） | 不做 | 本地 JWT 验签 + 30s policy sync 已够；每请求打 IdP 把 Casdoor 变成硬依赖和延迟瓶颈 | 需要秒级撤销且 TTL 方案不可接受；届时优先 token version/denylist，而不是每请求 introspection |

> 这些不是“以后一定做”，而是当前明确不选；触发条件出现时重新评估，不要因为顺手就加。

## D-18 授权快照跨 Pod 持久化 / readiness gate（U11）

- **位置**：`authz.snapshot-path`（K8s 落在 `/tmp` 的 emptyDir，见各服务 configmap）；`platform/server/http.go` 的 `/healthz`；`platform/authz/syncer.go` 的同步循环。
- **现状**：快照只用于同一 Pod 内容器重启；Pod 重建 / 滚动 / 驱逐后丢失，新 Pod 冷启动要重新拉 Casdoor。若此时 Casdoor 不可达，`TierInvalid` 只放行 safety-net 角色（admin），而 `/healthz` 仍返回 200，Pod 会 Ready 并接流量。Syncer 失败后只按固定 `sync-interval`（30s）重试，没有退避。
- **候选方案**：
  1. **readiness gate（推荐）**：新增 `/readyz`，判据是“本地已有策略缓存”（`HasPolicies()`）；K8s `readinessProbe` 指向它，`livenessProbe` 继续用 `/healthz`。判据不要用 `tier != Invalid`——否则 Casdoor 长故障会把所有副本摘出 endpoints，把“部分降级”放大成“全站 503”。
  2. **同步退避**：首次 / 失败同步按 1s→2s→…→30s 指数退避，成功后重置；让 Casdoor 短暂重启后能更快恢复，而不是等满一个 `sync-interval`。
  3. **PVC**：给 `/tmp` 挂 RWO PVC，只对单副本有意义；多副本各写各的快照，共享卷有 last-writer 问题，且要引入 StorageClass / 备份 / 调度约束。
- **暂缓理由（2026-12-07）**：当前只有 dev / kind 单副本试点，快照丢失的后果是冷启动多一次 Casdoor 拉取，不是数据丢失；readiness 方案要改 `platform/server` 的探针注册接口、六个 deployment 和 syncer 循环，收益要等真集群才体现。PVC 更不是首选。
- **复评触发**：上多副本 / 生产集群；出现“Casdoor 故障 + Pod 重建”导致的拒绝服务；或 readiness 误判造成排障成本。

## D-19 认证接缝两侧不对称：`ginauth.UserVerifier` vs `grpcauth` 的具体 Verifier

- **位置**：`internal/platform/middleware/ginauth/auth.go`（`UserVerifier` 接口）、`internal/platform/middleware/grpcauth/service_auth.go`（`ServiceIdentityResolver` + `NewJWTServiceResolver`）、六个服务的 `server.go`（各自 `jwt.NewVerifier`）。
- **现状**：两侧是同一种 Go 惯用法（consumer-defined seam），只是深度不同——`ginauth` 的接缝在**凭据验证**（`Verify(ctx, raw) (MapClaims, error)`），`grpcauth` 的接缝在**调用方身份解析**（`ServiceIdentityResolver`），`*jwt.Verifier` 只出现在 JWT 专用工厂的签名里。`grpcauth` 的接缝更靠上，因此才敢在注释里写"将来可能是 mTLS SAN"。
- **结论（2026-12-10）**：**不统一成同一个接口**。把 gRPC 侧改成吃 `Verify` 接口是倒退：会把"读 `authorization` metadata、必须是 JWT、取 `azp`"重新固化进中间件，丢掉换凭据类型的能力。要统一只能反向——把 `ginauth` 改成 `PrincipalResolver`（`authn.ParseClaims` 下沉到工厂），HTTP 侧才能换 cookie/mTLS。
- **本次已做**：给 `NewJWTServiceResolver` 加了不导出的 `serviceTokenVerifier` 接口和 `resolver_test.go`，覆盖此前零覆盖的 `metadata → bearer → Verify → azp` 分支（缺 token、验签失败、无 `azp`、非 Bearer scheme）。这只补测试缝，不改变两侧接缝的层次。
- **暂缓理由**：HTTP 侧目前只有一种凭据（用户 JWT），上游还有 APISIX OIDC；改成 `PrincipalResolver` 要动 6 个服务装配与现有测试，收益为零。`UserVerifier` 返回 `gjwt.MapClaims` 确实泄漏了 IdP wire 形状，但只此一处，等 HTTP 真要第二种凭据时再改。
- **复评触发**：HTTP 侧要支持第二种凭据（cookie / mTLS / 外部 OIDC）；或 claim→`Principal` 的映射需要在服务间差异化。

## D-20 每服务两个 `jwt.Verifier` 实例：JWKS 缓存与 key 材料重复

- **位置**：`internal/platform/authn/jwt/verifier.go`（缓存内嵌在 `Verifier` 里：`keys` / `fetchedAt`）；`internal/dispatch|gateway|resource|telemetry/server.go`（同一进程分别构造 `Kind=user` 与 `Kind=service` 两个实例）。
- **现状**：两个 Verifier 指向同一个 `jwks-url`，各自按 `jwks-refresh`（默认 15m）拉一次、各存一份 `kid → *rsa.PublicKey`。一个服务因此每 15m 多一次 HTTP GET、多一份 key 材料。功能无影响：aud 策略本来就该分开，`Kind` 只影响指标标签。
- **结论**：**不做**"复用同一实例"的简化——`Config` 里 `Audience` 与 `AllowedAudiences` 互斥，合并会同时抹掉用户/服务 token 的 aud 边界与指标标签。若要做，正确形态是把 KeySet 缓存从 `Verifier` 中拆出成可共享对象（如 `jwks.Provider`），两个"策略 + 缓存引用"的 Verifier 共用它。
- **暂缓理由（2026-12-10）**：成本是每 15m 一次 GET 与几 KB 内存，无拥塞风险；拆分要改 `jwt.NewVerifier` 签名、四个服务的装配，并重新设计共享缓存的并发语义（当前实例内 mutex 不够用），还要保证 key 轮换时两个实例读到的版本一致。
- **复评触发**：JWKS 端点成为可观测瓶颈或被限流；副本数放大到缓存成本可感知；Casdoor 提高 key 轮换频率、需要集中刷新。
