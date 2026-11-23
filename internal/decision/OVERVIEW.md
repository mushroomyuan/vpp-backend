# vpp-decision

> 能力与架构简介。策略 API、决策循环和执行循环的装配见 `server.go` 与 [`config/decision.yaml`](../../config/decision.yaml)。内部流程图见同目录 `decision-2025-08-28-1517.excalidraw`（含同名 PNG 导出）。

## 服务定位

Decision 是自动决策引擎：周期性评估启用的策略，结合资源目录与遥测状态判断是否触发；触发后把调节目标规划成可执行计划（Plan），经持久化、冷却管理与下发前复验，交给 Dispatch 执行。

它决定"为了目标应如何控制"，不直接下发命令。一条自动策略必须经过 Policy → Objective → Plan → 执行循环；评估不直接产出 Dispatch 命令，人工即时命令也不经本服务。

gRPC `:5008` 提供 Policy CRUD、Enable、Disable。HTTP `:8088` 是同一套 RPC 的 grpc-gateway 与 `/healthz`。不经 APISIX。metrics `:9108`。

## 功能亮点

### 1. 三层抽象按 kind 判别，全部插件化

策略层（`policy.Spec`）、评估层（`evaluation.Evaluator`）、规划层（`planning.Planner`）各自定义接口 + 注册表，新增策略类型只加实现不动框架：proto `oneof Spec` 加成员、`policy.Spec` 新实现、`evaluation.NewRegistry` 注册 evaluator、`postgres.specStore` 注册子表存取。未注册 kind 的策略在周期里报错跳过，不静默丢弃。Objective 层同构：接口 + `EnvelopeOf` 信封提取。当前注册了 `soc_threshold` 一种策略、immediate 一种 planner。

### 2. 通用信封承载，业务语义内聚

跨类型的共享结构（Policy 信封、Outcome、Plan）只持有框架词汇；业务私有语义收进对应实现——SOC 的充放电方向是 `CooldownKey.Slot` 的取值（cooldown 键为 `(tenant_id, policy_id, slot)`，无子槽的类型用 `default`），功率缺口是可选的 `Plan.UnmetValue`（单位由 planner 定义，无量化残差的目标置空），kW 校验留在 `PowerObjective.Validate`。

### 3. 范围解析带 last-known-good 缓存

`ScopeResolver` 调 `ResolveScope`：CU 返回自身，Asset 返回其 CU，Site 按 node path 展开嵌套 CU；SOC 策略只选带 `energy.storage.v1` 的 CU，其余设备记为排除。成功结果按 TTL 缓存（时间戳记于数据到手时刻）；Resource 故障时在 MaxAge 内沿用旧副本，过期则跳过该策略。执行下发不复用这份缓存——授权以实时目录为准。

### 4. 状态批采集，质量不合格整条跳过

每个租户按 kind 分批采集遥测：任一关键 metric 缺失、陈旧或质量非 GOOD，整条策略跳过，不做部分猜测。Asset/Site 的 SOC 按 `usable_energy_kwh` 加权聚合。

### 5. Plan → Step → Command 三级计划模型

Step 间有序（Ordinal 1..n）、Step 内命令并行，存储、序约束、outbox、幂等键全是 per-step 的——多步时序计划（削峰→填谷、调度曲线）的骨架已就位，将来由新 planner 产出，执行循环不用动。当前 ImmediatePlanner 只产单步；不可行时产出 `rejected` 计划：留档、不占冷却、不写 outbox，执行循环结构性领不到。

### 6. 事务化落库 + outbox 执行，崩溃安全

Objective、Plan、Step、Command、冷却抢占、outbox 在同一事务写入；冷却抢占失败整单回滚（`ErrCooldownHeld`）。执行循环用 CAS 乐观锁（`lease_token`）认领到期行，租约过期自动回收，worker 崩溃/僵死后的迟到写入被三件套（OutboxID+WorkerID+LeaseToken）校验拒绝。下发前复验资源修订与绑定——不一致记 `stale` 作废。结果分四态审计（submitted/uncertain/failed/stale），结果不确定的重试用同一幂等键（`plan-step:<stepID>`），Dispatch 不会建重复任务。

### 7. 预留端口就位，不预付实现

`ForecastProvider`（planner 的前瞻输入协作者）、`Solver`（分配的数学优化候选）、`ApprovalPolicy`（plan 落库前的放行闸门）均已定义接口并装配到接线位，当前 SOC 路径不调用。形状等第一个真实消费者立项时定。
