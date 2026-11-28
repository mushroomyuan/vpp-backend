# 暂缓优化备忘录（Deferred Optimizations）

记录**评审确认合理、但当前不实施**的优化改动。每条包含：背景、暂缓理由（含当时的结构性前提）、复评触发条件。前提变化（如并发模型改变）时优先复核相关条目。

最近更新：2026-11-28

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
