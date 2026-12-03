# AI_CONTEXT — AI 助手的项目上下文笔记

> 用途：跨会话恢复上下文。每次深入探索后**必须更新**本文件，修正错误、补充新知。
> ⚠️ 当前状态：**持续维护中（最近更新 2026-12-01）**。以下内容仅基于目录结构、文档和极少代码抽样，
> 各小节按段标注的可信度使用（未标注者仍是文档/抽样转述），每次探索都应核实并修订对应小节。

## 0. 元信息

- 项目根：`\\wsl$\Ubuntu-22.04\home\yfz\project\vpp-backend`（注意：会话默认工作目录可能是其下空的嵌套目录 `vpp-backend\vpp-backend`，操作时用真实项目根的绝对路径）。
- 项目性质：个人主导的 VPP 后端（公司项目的技术预研 + 个人 Go/微服务实践，见 §0.1），Go 微服务 + 六边形架构，AI 辅助开发，处于"逐服务审查代码 + 整理文档"阶段。
- 代码规模：internal 共 614 个 .go 文件、约 63,000 行（2026-12-01 统计）。

## 0.1 项目背景与目标（2026-12-01 作者补充，可信）

- **真实背景**：公司正在对接一个虚拟电厂项目，但长期停留在概念图/方案演示阶段，尚未落地。作者决定自己搭建一套后端，作为"概念落地"的具体载体。
- **业务取最大公约数**：因不了解甲方具体业务，只做"任何 VPP 场景大概率都需要"的服务——先 resource，后扩展到 telemetry / dispatch / gateway / decision / alarm / forecast / simulator。
- **双重目标**：① 实践 Go 技术栈与微服务架构（学习/技术验证）；② 希望未来真正对接业务时框架不做大改，因此预留很多扩展点、多层抽象，追求健壮与成熟。
- **已知偏差**：不少"超前设计"是在没有真实业务需求时做的；当前阶段正在逐服务审查代码 + 整理文档（见 §5 日志）。
- **评价口径**：评估本项目应同时看"学习/演示价值"与"未来落地成本"，不能只用生产系统 ROI 衡量；但"取最大公约数 + 预留扩展点"的通用性假设本身是最大风险——真实业务到达时，抽象大概率要按第一个具体场景改写，框架边界（服务拆分、事件契约、鉴权）比领域抽象更可能原样保留。

---

## 1. 模块清单与规模

| 模块 | 文件数 | 行数 | 定位（待验证） |
|---|---|---|---|
| resource | 130 | 14,389 | 资源目录服务：CU/Asset/Site、能力约束、ResolveScope |
| decision | 97 | 12,026 | 决策服务：Policy→Objective→Plan→Dispatch |
| dispatch | 55 | 6,462 | 任务/命令状态机，ExecuteCommand→gateway |
| gateway | 62 | 6,436 | EMS/外部系统适配器（非统一业务网关）、canonical binding 翻译 |
| alarm | 60 | 6,104 | 消费 dispatch/SOE 事件的告警中心，纯 HTTP |
| platform | 79 | 6,012 | 共享库：decorator/server/discovery 等手写框架骨架 |
| telemetry | 48 | 5,065 | 遥测权威源：Ingest / GetSnapshots / QueryAggregation |
| forecast | 64 | 5,525 | 批算预测（naive 算法），只读 gRPC |
| simulator | 18 | 2,283 | 模拟外部系统/设备 |

## 2. 全局架构要点（来自 architecture.md / ROADMAP.md，未逐条验证）

- 鉴权：三域三凭据——人走 HTTP 用户 JWT（`ginauth`）、内部服务走 gRPC 服务 token（`scope=internal` + `azp` 白名单，`grpcauth`）、外部系统走 HTTP API key（`keyauth`）。验签已收回服务内（APISIX 只做前置验签 + 路由，不再是安全边界），授权由各服务本地 Casbin 决策，分级 fail-closed，当前全部 `auth.mode: observe`。权威文档：`docs/AUTHN_AUTHZ_ARCHITECTURE.md`。
- 消息：Kafka 4 topic —— `vpp.resource.events` / `vpp.command.events` / `vpp.dispatch.events` / `vpp.soe.events`（schema v2，canonical metric_id）。
- 存储：每服务一个 Postgres 库（migrations/ 分目录）；forecast 另用 Redis db=2。
- 部署：本机 kind；resource/gateway/telemetry/dispatch 走 NodePort 接 APISIX；simulator/alarm/decision/forecast 为 ClusterIP。Consul 已移除，服务发现走 Service DNS。
- 关键约定：CUCode = Resource CU UUID；当前值权威源是 Telemetry 快照（Resource 的 Runtime 缓存已删除）；canonical MetricID 是跨服务通用语言（如 `energy.storage.v1`、`electrical.active_power_setpoint.v1`）。
- 明确不做：框架迁移（go-zero/Kratos 等）、真实 EMS 对接、复杂电价预测。

## 3. decision 服务认知（重点梳理对象）

> 2026-10-23 已精读核心代码（decision_loop / decision_cycle / submit_objective /
> plan_execution_loop / soc / policy / planning / heuristic / context / plan /
> resolver / collector / plan_repository / server.go / decision.yaml /
> inbound grpc / dispatch_grpc / metrics），以下内容已验证，可信度高。

### 3.1 入口与装配（server.go）

- gRPC `:5008`：DecisionService 7 个 RPC（Create/Get/List/Update/Delete/Enable/Disable Policy）；HTTP `:8088` 是 grpc-gateway 转发到本机 gRPC + `/healthz`；metrics `:9108`。
- errgroup 并发运行：gRPC / DecisionLoop / PlanExecutionLoop / HTTP / metrics /（可选）authz syncer / signal handler；30s 优雅退出。
- **鉴权（修正浅扫时的疑点 1）**：authz 完整装配（authz.Checker + Syncer + Catalog 注册 + Casdoor 客户端），但 gRPC PEP 拦截器仅在 `trust-proxy-headers: true` 时挂载；`config/decision.yaml` 默认 false → 本地调试态无 PEP。不经 APISIX、ClusterIP 是唯一的边界。→ 仍是已知暴露面，但比"完全没有鉴权代码"准确。
- 三个下游 client（resource/telemetry/dispatch）统一 5s 超时 + gobreaker 熔断（5 连败/最少 10 请求/失败率 0.5/开窗 30s，platform/resilience 拦截器）。

### 3.2 决策链（每 60s 一轮，DecisionLoop → RunDecisionCycle）

1. `ListEnabled` 读启用策略，按租户分组（组内一次批量遥测）。
2. 每策略：`SOCScopeQuery`（要求 capability `energy.storage.v1` + SOC 读绑定 + 有功设定写绑定）→ `CachingScopeResolver.Resolve`（TTL 30s；Resource 故障时 ≤5m 的旧副本可 fallback；再老 → `scope_unavailable` 跳过；precheck 失败不缓存）。
3. 每租户一次 `GetSnapshots`（去重 CU、metric=SOC、staleAge 90s）：CU 快照缺失/stale/质量非 GOOD/超时 → 该策略 `unusable_state` 跳过。
4. `SOCEvaluator.Evaluate`：空 scope→`empty_scope`；CU scope 必须恰好 1 member；member 缺 spec/绑定→`invalid_capability`；SOC 聚合（CU 用自身，asset/site 按 `usable_energy_kwh` 加权）；`soc<=min`→charge(−ChargePowerKW)，`soc>=max`→discharge(+DischargePowerKW)，带内→`in_band`；再查冷却（PG store）→`cooldown`。
5. 产出 `PowerObjective`（幂等键 `policy:direction:now_nano`，带 PolicyID+Version、window=[now, now+60s]）。
6. `SubmitObjectiveHandler`：`ImmediatePlanner`（immediate/v1）→ `HeuristicAllocator` → `PlanRepository.Save` **单事务**写 objectives/power_objectives/plans/steps/commands + 冷却抢占（抢占失败整体回滚 `ErrCooldownHeld`）+ outbox(pending)；rejected 计划只写前 5 表留档。
7. `ApprovalPolicy` 保留未调用（唯一实现是返回 error 的 stub）。

### 3.3 HeuristicAllocator 分配算法

- 权重 = SOC 余量能量：放电 `usable×SOC%`，充电 `usable×(100−SOC)%`。
- 上限 = min(方向额定功率, binding 安全包络 min/max)。
- 水位法迭代分配（饱和者锁 cap，余量再分）；setpoint 再过 `clampSetpoint`（safety 夹取，夹到 0 的剔除）。
- delivered=0 → infeasible（计划 rejected）；有缺口 → partially_feasible（仍执行，差额记 Plan.UnmetValue，单位由 planner 定义，功率 planner 为 kW）；命令按 CUCode 排序，记 BindingRevision+Safety 快照。

### 3.4 执行链（PlanExecutionLoop，1s 轮询，启动即跑一轮）

- `ClaimDue`：outbox 表乐观锁（lease_token+1，租约 30s，pending/claimed 可领，竞争重试 5 次）；每次领取写一条 execution（attempt 递增，attempt>1 复用首次幂等键 `plan-step:{stepID}`）。
- **执行前实时调 `ResolveScope`（不用缓存）**：比对 resource_revision + 每条命令的 binding enabled/revision/access∈{write,read_write} → 不符 `MarkStale`（plan→stale）。
- `SubmitTask`：TaskType=control、TriggerType=automatic、单 Action parallel 多 Command，PointKey=canonical MetricID。
- 结果：成功 `MarkSubmitted`（plan ready→submitted，commands 记 task_id，outbox done）；不确定错误（超时/非 4xx 类 gRPC 码）`MarkUncertain`（outbox 回 pending，5s 后同键重试）；确定错误 `MarkFailed`。
- 所有收尾写都校验 lease token（`ErrLeaseLost`）——**DB 即协调者，设计上多副本安全**，"replicas:1 无选主"是部署选择而非缺陷（修正浅扫疑点 2 的定性）。

### 3.5 指标（metrics.go）

`decision_cycle_duration_seconds` / `decision_cycle_total{result}` / `decision_plans_total{feasibility}` / `decision_policy_outcomes_total{10 种 result}` / `decision_scope_resolve_total{cache,fresh,fallback,skipped}`。

### 3.6 policy 类型的可扩展性（2026-11-06 验证，2026-11-09 已重构）

- DB 已是 class table inheritance：`decision_policies` 只存信封+kind，spec 存子表 `decision_soc_threshold_specs`（policy_id = PK+FK）。新增 kind = 加枚举值+新建子表，主表列不动；注释明确拒绝 JSONB blob，是有意取舍。
- **已完成注册制重构**（原硬编码点全部消除）：
  - proto：`Policy`/`Create`/`Update` 的 spec 改为 `oneof Spec { SOCThresholdSpec SOCThreshold = …; }`，grpc JSON 字段名从 `SOC` 变为 `SOCThreshold`（breaking，已同步测试）。
  - 领域：`policy.Spec` 接口（Kind/Validate/Clone），`Policy.SOC` → `Policy.Spec`；`Validate` 校验 spec.Kind() 与 kind 一致（替代原 unknown-kind switch）。
  - 评估：`evaluation.Evaluator` 接口（Kind/ScopeQuery/Metrics/Evaluate）+ `evaluation.Registry`（构造时注册，重复 kind panic；未注册 kind 报 error 不静默跳过）。`SOCScopeQuery` 已删，precheck 由 evaluator.ScopeQuery 提供（enable/update 与决策循环同源）。
  - 仓储：`postgres.specStore` per-kind 接口 + 包级注册表（`registerSpecStore`，init 注册），repository 按 kind 分发，批量读按 kind 分组。
  - 决策循环遥测按 kind 分批采集（每 kind 一次 CollectBatch）。
  - 装配：`server.go` 建 `evaluators := evaluation.NewRegistry(soc)`，注入 application.Dependencies 与 CycleDependencies。
- 新增一种策略的改动点：proto 枚举+oneof 成员、新 Spec 类型、新 Evaluator、新 specStore+子表迁移，共 4 处，均为新增而非散弹修改。

### 3.8 目标层/规划层泛化重构（2026-11-11，审查报告 5 个耦合点全部解决）

- 背景：`docs/decision/abstraction-coupling-audit.md`（同日产出）按三层抽象模型审查出 5 个耦合点。用户决策"先把框架做完，业务来了只加不改"，当日全部落地。
- **#1 Outcome/SaveInput 持接口**：`evaluation.Outcome.Objective`、`command.SubmitObjective.Objective`、`plan.SaveInput.Objective` 全部改持 `objective.Objective` 接口（此前持 `*PowerObjective` 具体类型）。持久层信封提取用 `objective.EnvelopeOf(obj)`（按 kind type-switch，接口保持 Kind/Validate 最小集，不加 envelope getter）。
- **#2 Allocator 定位澄清**：注释级——Allocator 是 power planner 的实现协作者而非框架扩展点；框架的规划扩展点是 `planning.Planner`（per-objective-kind）。
- **#3/#5 cooldown Slot 化**：`policy.CooldownKey.Direction`→`Slot CooldownSlot`（opaque 命名类型，框架不解释语义；`DefaultCooldownSlot` 供无子槽 kind 使用）；链路 `decision_cycle→SubmitObjective→SaveInput→writeCooldown→CooldownModel` 全部改名。`policy.Direction` 保留为 SOC 词汇。槽位选择逻辑在 SOC 插件内（soc.go Evaluate），框架无 kind switch——这是注册制的预期形态，勿在中央加 switch。
- **#4 Plan 信封去功率语义**：`Plan.UnmetPowerKW`→`UnmetValue`（单位由 planner 定义）；`validateCommand` 的 metric 校验从"必须可写 kW"放宽为"已注册且 Writable"（kW 专属校验留在 PowerObjective.Validate），Plan 可承载 bool/int/string 命令。
- **DB**：migration `000003_generalize_plan_cooldown`（`unmet_power_kw→unmet_value`、`direction→trigger` + CHECK 替换），initdb/92 同步；`tests/integration/decision_chain_test.go` 的 init 脚本列表已加 000003。
- 验证：decision 模块单测全绿 + tests/integration 全量通过（testcontainers 应用 000001-000003 真实 DDL）。
- **2026-11-27 持久层测试去 SQLite**（CI 假死锁根因）：decision postgres adapter 测试原跑在内存 SQLite 上，CI `-race` 下 shared-cache 表锁把并发写事务报成"database is deadlocked"（SQLITE_LOCKED，busy_timeout 不重试），且 AutoMigrate 假 schema 掩盖了真库外键。现改为 testcontainers 起 `postgres:16-alpine` + 扫描 `migrations/decision/*.up.sql` 真实迁移（`testdb_test.go` TestMain，测试间 `TRUNCATE ... CASCADE` 隔离），cooldown 并发一胜者测试随真库行锁恢复为有效断言；`glebarez/sqlite` 依赖与生产代码里的 SQLite 兼容分支（`isUniqueViolation` 字符串匹配）一并移除。决策：持久层契约测试一律真库，SQLite 仅历史。

- **2026-11-16 Outcome 塌缩为单层**（复审后精化）：冷却被确认为框架普遍机制（所有 ready plan 必须 claim，cooldown=0 只用默认值）、per-kind 的只有 Slot 取值——据此 `Result` 接口 / `SOCOutcome` / `Claimant` 探测全部移除（为不存在的形状预付的抽象，Claimant 的可选性在现实中恒真）。最终形态：`Evaluate` 返回具体 `Outcome{Objective, Reason, Claim policy.CooldownKey}`，Claim 字段类型是框架词汇（evaluator 返回其检查过的原键，框架原样抢占），SOC 词汇只在 Slot 值里。若未来出现"框架必须理解的新元数据"，在 Evaluate 返回类型处重新引入接口即可。教训：审查批评应区分"类型错误"（Direction 进框架结构，真缺陷）与"字段该不该存在"（冷却字段属普遍机制，该存在），勿连坐过度抽象。
- **2026-11-16 `unmet_value` 可空化**（用户复审发现 4 的残留）：`NOT NULL` + "feasible 必 0 / partial 必 >0" 仍强制所有 kind 量化残差，开关型目标无法合法表达。改 `*float64`：NULL = 该 kind 不量化残差，`Feasibility` 始终是覆盖判定权威；`allocation.Result.UnmetValue` 保持 float64（功率域内部类型，签名自白）。migration `000004_plan_unmet_nullable`（本地 decision 库已应用到 v4），initdb/92 同步，integration init 脚本列表已加 000004。用户看库时若见 `unmet_power_kw` 是 000002 历史建表语句，000003 已改名。同理 `allocation.Allocator`/`Result` 不算泄露：接口签名收 `*PowerObjective` 且注释声明"非框架扩展点"，框架扩展点是 per-objective-kind 的 `planning.Planner`。

### 3.7 遗留观察点（非结论，待后续专题）

1. `claimOnce` 全表扫 `status IN (pending,claimed)` 后在内存里挑到期行，无 LIMIT——outbox 行数大时有放大（正常流量下行数很小，风险低）。
2. HTTP :8088 绑 127.0.0.1（仅本机），gRPC :5008 绑全网卡——kind ClusterIP 下可接受。
3. DecisionLoop 首轮要等一个 tick（60s）才跑；ExecutionLoop 启动即跑。
4. 旧疑点 4/5 已解决：SOC 阈值逻辑与 OVERVIEW 文档一致，文档无显著漂移。
5. Scope 缓存（`CachingScopeResolver`）的 RWMutex 升级与 singleflight 防击穿已评审确认合理但暂缓——前提是该缓存当前单调用方串行使用；cycle 并行化/多副本时复评。详见 `docs/DEFERRED_OPTIMIZATIONS.md`（D-1/D-2）。

## 4. 文档地图

- `architecture.md`：全局架构、服务调用矩阵、关键架构约定（§3.x）、数据边界、典型数据流、端口表。
- `ROADMAP.md`：阶段路线 + 已知限制表（含金量高）。
- `internal/<svc>/README.md|OVERVIEW.md`：各服务自述。
- `docs/DECISION_FOLLOWUPS.md`：Gateway canonical binding / Alarm SOE 专项验收记录。
- `plans/`：24 份历史方案；`discussion/`：17 份架构讨论记录。
- `docs/presentation/diagrams/`：excalidraw 架构图（03/04 为 decision 相关，维护中）。
- 根目录另有 `ARCHITECTURE_PATTERNS.md`、`microservices_framework.md`、`INTERVIEW_DEEP_DIVE.md`、`AUTHN_AUTHZ.md`（叙述版，权威版在 `docs/AUTHN_AUTHZ_ARCHITECTURE.md`），用途与新鲜度待核实。

## 5. 探索日志

- 2026-10-23：初始浅扫（目录结构 + ROADMAP/architecture/OVERVIEW 文档 + 行数统计），建立本文件。
- 2026-10-23：精读 decision 核心代码约 3500 行（决策链、执行链、分配器、仓储、装配、配置），重写 §3；扩充 `docs/presentation/diagrams/03-decision.excalidraw`（+40 元素：管理面、关键参数、outbox 状态机）和 `04-decision-modules.excalidraw`（+26 元素：代码组件对照、分配算法、单事务清单），原有元素未动。生成脚本在会话工作目录 `vpp-backend/vpp-backend/extend_diagrams.py`（一次性工具，可删）。
- 2026-12-01：新建 `docs/AUTHN_AUTHZ_ARCHITECTURE.md`（认证鉴权权威文档：目录、PEP 映射、降级阈值、配置键）；补 §0.1 项目背景；核对 6 个服务的 catalog / PEP / 阈值与配置默认值。
