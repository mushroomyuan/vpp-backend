# 暂缓优化备忘录（Deferred Optimizations）

记录**评审确认合理、但当前不实施**的优化改动。每条包含：背景、暂缓理由（含当时的结构性前提）、复评触发条件。前提变化（如并发模型改变）时优先复核相关条目。

最近更新：2026-11-25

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

## D-5 ImportWorker 进程内并发：worker 池化

- **位置**：`internal/resource/application/worker/import_worker.go`（单 goroutine 轮询，每 tick 认领 1 个 job 并同步执行完）。
- **内容**：job 级并行度当前 = 副本数 × 1。若导入变频繁，进程内扩容路径已预留：Start 循环改为「信号量（buffered channel，容量 N）占坑 → ClaimPending → 丢给池 goroutine 执行」，原 processNext 后半段变成 `executeJob(job)`。配套改动两处：① `Interrupt` 从单槽位 `execCancel` 改为 worker 级共享 `runCtx`（`WithCancel(WithoutCancel(ctx))` 派生所有 job 执行 ctx，`Interrupt()` = 一次 `runCancel()` 取消全部在途）；② 排空从"Start 返回即在途结束"改为 `sync.WaitGroup` 等待全部在途任务——server 侧 `drainWorkers` 语义不变、不用改。新增配置 `worker-concurrency`（默认 1 = 现状）。
- **为什么安全**：并发安全由 SQL 层保证而非 Go 层——`FOR UPDATE SKIP LOCKED` 保证 N 个并发执行的一定是 N 个不同 job；executor 无跨调用状态，GORM/prometheus 均并发安全；outbox 事件随各自 job 事务落库，job 间本无顺序假设。行锁、执行器、outbox 三层都不用动。
- **暂缓理由（2026-11-26）**：MVP 阶段导入是低频管理端操作，job 级无并行的取舍已在文档中声明；无真实吞吐需求。
- **若实施，注意**：联动检查 `database.max-open-conns`（每并发执行占连接）；进程崩溃时最多 N 个 job 同时留 `running` 等 stuck 回收，监控告警口径要考虑。
- **复评触发**：导入任务出现排队延迟（pending 积压）；或副本数受成本限制无法横向扩。

## D-6 Worker 与 API 同进程耦合：部署形态分离（设想）

- **位置**：`internal/resource`（ImportWorker/OutboxRelay 与 gRPC/HTTP 同进程）。
- **内容**：worker 嵌在 resource 进程里，导致"扩 worker = 扩整个服务节点"，粒度粗。但**不需要拆成独立 worker 服务**——中间路线是「同一二进制、配置分角色」：加配置项（如 `worker.enabled: false`）控制某副本是否启动 worker，K8s 部署两个 Deployment 共用同一镜像——一组 api-only（承接流量，可多副本），一组 worker-only（按导入负载独立伸缩）。行锁（SKIP LOCKED）已保证混合部署安全，两组甚至可以共存期滚动。真正拆独立 worker 服务（独立 main/部署/监控）只在 worker 资源画像与 API 差异巨大时才值得，当前大动干戈无必要。
- **暂缓理由（2026-11-26）**：无真实扩缩容需求；且 D-5（进程内池化）落地前，worker 吞吐 = 副本数 × 1，多数场景多副本已够。
- **若实施，注意**：`worker.enabled` 建议同时控制 ImportWorker 与 OutboxRelay；relay 轮询的是共享 outbox 表，只要**至少一个副本在跑 relay** 事件就会投递，api-only 副本照常写 outbox 行（同事务语义不受影响）。
- **复评触发**：D-5 实施后仍不满足吞吐；或导入负载与 API 负载的伸缩节奏明显不同步。
