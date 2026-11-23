# 暂缓优化备忘录（Deferred Optimizations）

记录**评审确认合理、但当前不实施**的优化改动。每条包含：背景、暂缓理由（含当时的结构性前提）、复评触发条件。前提变化（如并发模型改变）时优先复核相关条目。

最近更新：2026-11-23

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
