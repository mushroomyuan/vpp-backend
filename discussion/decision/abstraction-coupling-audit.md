# decision 服务分层抽象耦合审查报告

> 日期：2026-11-11
> 背景：policy 注册制重构（commit `0b4f9a7`）解决了策略层的类型扩展问题。本报告审查其余两层（Evaluation/Objective、Planning/Execution）中"通用抽象混入具体业务语义"的情况，回答一个问题：**这个服务作为多业务场景框架的骨架是否完备**。
> 结论先行：骨架健康。三个层的扩展模式（接口 + 判别 kind + 注册点/信封）已经贯穿，剩余问题集中在 4 个具体耦合点，均为"该泛化而未泛化"或"业务语义泄漏"，无结构性缺陷。建议按触发条件演进，不建议立即重构。
>
> **2026-11-11 更新：本报告全部 5 个耦合点已在同日重构中解决**（migration `000003`，详见 `docs/AI_CONTEXT.md` §3.8）。§2 保留原始审查证据，§4 演进建议表可作为"框架已完备"的验收记录。

---

## 1. 分层模型与评判标准

### 1.1 三层的抽象维度

| 层 | 抽象维度 | 判别字段 | 含义 |
|---|---|---|---|
| 策略层 Policy | 业务场景 | `policy.Kind` | 不同业务场景 = 不同策略类型（SOC 阈值、功率限制、需量响应…） |
| 评估与目标层 Evaluation/Objective | 调节目标 | `objective.Kind` | 不同业务若**调节目标相同**应复用同一 objective 类型（用户的原话，本报告采纳为核心原则） |
| 规划与执行层 Planning/Execution | 目标→命令的转换 | `planner_id` + objective kind | 与业务无关，只与目标类型和转换算法有关 |

这个分层的价值在于：**业务变化（新场景）应该只动策略层；目标变化才动目标层；算法变化才动规划层**。审查就是检查层间是否守住了这个边界。

### 1.2 耦合点三分类

对每个发现按以下标准归类：

- **A 类 · 合理契约**：服务级的统一约定，所有业务/目标类型都必须遵守（如命令用 canonical MetricID）。不属于问题。
- **B 类 · 该泛化未泛化**：泛化机制（接口/注册表）已存在或同层已有先例，但某处仍用具体类型，通用性不对称。
- **C 类 · 业务语义泄漏**：某层的通用结构里出现了特定业务的语义字段，换业务后该字段失去意义。

---

## 2. 逐层审查结果

### 2.1 策略层（Policy）— 健康

2026-11-09 的注册制重构已解决本层问题，此处仅记录基线：

- `policy.Spec` 接口 + per-kind 实现；`policy.Validate` 校验 spec 与 kind 一致。
- `evaluation.Evaluator` 接口 + `Registry`（构造时注册，重复 kind panic，未注册 kind 报错不静默跳过）。
- `postgres.specStore` per-kind 注册 + 子表（class table inheritance）。
- proto `oneof Spec` 判别联合。

**残留 1 个 C 类问题**（见 2.4，Direction 泄漏到 cooldown，根源在策略层语义）。

### 2.2 评估与目标层（Evaluation / Objective）

本层是本次审查发现最集中的地方。

**发现 1（B 类）— `Outcome.Objective` 持具体类型，`objective.Objective` 接口闲置**

- 位置：`internal/decision/domain/evaluation/soc.go:29`（`Outcome.Objective *objective.PowerObjective`）；`internal/decision/domain/objective/objective.go:53`（`Objective` 接口已定义，注释明确写着 "PowerObjective is the first typed body. Further kinds add a type and constructor"）。
- 现状：泛化机制在上游（objective 包）已设计好，下游（Outcome、SubmitObjective、SaveInput）全部绕过接口直接持 `*PowerObjective`。
- 影响：第二种调节目标（如电量目标 kWh）出现时，`Evaluator` 接口的返回类型需要连带修改——接口解耦了输入和过程，没有解耦输出。

**发现 2（B 类）— 同层内通用性不对称：Planner 用接口，Allocator 用具体类型**

- 位置：`internal/decision/domain/planning/planner.go:18` — `Plan(ctx, objective objective.Objective, dc)` 入参是接口（✅ 已通用）；`internal/decision/domain/allocation/heuristic.go:29` — `Allocate(ctx, obj *objective.PowerObjective, dc)` 入参是具体类型（❌）。
- 影响：新 objective 类型出现时，`ImmediatePlanner` 这个具体实现拒绝非功率目标是对的（类型断言在 `immediate.go:48`），但 `Allocator` 作为与 Planner 同层的抽象点，把"只服务功率目标"写进了接口签名。正确形态应与 Planner 对称：Allocator 是 per-objective-kind 的插件，或由 Planner 内部持有。

**发现 3（C 类）— `Outcome.Direction` 是 SOC 业务语义**

- 位置：`evaluation/soc.go:29-33`（`Outcome.Direction policy.Direction`）；`policy.Direction` 定义为 `charge/discharge`（`policy.go:27-30`）。
- 现状：决策循环用 `Direction` 做两件事——冷却抢占键（`decision_cycle.go` 传入 `SubmitObjective`）和日志。charge/discharge 是储能业务的语义；一个"功率上限"策略的触发没有方向概念。
- 注意：`Direction` 定义在 policy 包，名义上属于策略层，这没错——但它是**通过 Outcome 泄漏到了目标层和规划层**（`plan.SaveInput.Direction`，见发现 5）。

**正面基线（A 类）— objective 层的泛化设计本身是好的**

`objective.Objective` 接口 + `Kind` 判别 + DB 信封表 `decision_objectives` + 子表 `decision_power_objectives`（`migrations/decision/000002_plan_execution.up.sql:35-41`），与 policy 层模式完全同构，DB 层无需改动即可支持第二种目标类型。

**可接受的特化（A 类）— context 包的能力解析 helper**

`context/storage.go` 的 `EnergyStorageSpec`、`ActivePowerSetpointBinding` 是 SOC evaluator 的专用工具，但它们是"读能力契约"的纯函数，不是层间契约的一部分。新策略类型写自己的 helper 即可，不构成耦合。

### 2.3 规划与执行层（Planning / Execution）

**发现 4（C 类）— `Plan` 结构体的功率语义字段**

- 位置：`internal/decision/domain/plan/plan.go:71`（`UnmetPowerKW float64`）；`plan.go:254-256`（`validateCommand` 强制 metric 为 "writable kW setpoint"）；DB `decision_plans.unmet_power_kw` 列（`000002_plan_execution.up.sql:54`）。
- 这是用户自己发现的点，确认成立：`Plan` 是所有 Planner 实现必须返回的统一结构，却携带功率业务的缺口字段。电量目标类 plan 的"缺口"不是 kW。
- 缓解事实：`Feasibility`（feasible/partially_feasible/infeasible）本身是通用枚举，缺口信息有通用表达的基础；执行命令层（`PlannedCommand` 的 `MetricID` + `CommandValue` 四类型 value_kind + safety envelope）完全通用，是 A 类契约。

**正面基线（A 类）— 执行链路已通用**

`PlanExecutionLoop` 提交的 Task 只认 canonical MetricID + 类型化 value + binding revision + safety，不理解 SOC/功率业务（`plan_execution_loop.go`，Dispatch 侧同为 metric 无关）。outbox claim/lease 状态机与业务完全无关。

### 2.4 跨层泄漏：cooldown 的 Direction

**发现 5（C 类，跨层）— 冷却键携带业务语义并固化到 DB**

- 位置：`policy.CooldownKey{TenantID, PolicyID, Direction}`（policy 包 cooldown.go）；`plan.SaveInput.Direction`（`plan/repository.go:17`）；DB `decision_policy_cooldowns.direction` CHECK `IN ('charge','discharge')`（`000002:141-143`）。
- 现状："冷却按方向独立跟踪"是 SOC 的业务规则（充电冷却不应抑制放电），但它作为框架机制沉到了仓储层和 DB 约束。新策略类型若没有方向概念，要么被迫伪造一个值，要么改框架。
- 评估：这是全部发现中最"结构性"的一个，因为它有 DB 约束背书，改动成本最高（migration）。

---

## 3. 评估结论

### 3.1 总体判断

**框架骨架是健康的。** 三个层各自都有正确的扩展模式，且模式同构（这很难得，说明设计意图一致）：

```
Policy 层:   Spec 接口 ── Kind 判别 ── Registry/specStore 注册 ── 信封+子表
Objective 层: Objective 接口 ── Kind 判别 ── 信封+子表（注册点待用）
Planning 层: Planner 接口 ── planner_id/version 判别 ── 可插拔 allocator
```

用户问的"未来真实业务到来时能否灵活适配"：**能，但要在下列触发条件满足时补齐对应的泛化**。当前不做也不会阻碍第一种新业务的接入——以下每个耦合点都只在自己对应的新类型出现时才会成为阻碍：

- 新策略类型（仍是功率目标）→ **现有框架已可接入**，零改动（policy 层注册制就是为这个做的）。
- 新调节目标类型（非功率目标）→ 需要先补发现 1、2、4。
- 无方向概念的策略 → 需要先补发现 3、5（或接受伪造 direction 的过渡方案）。

### 3.2 与 policy 层重构的关系

本次发现与 2026-11-09 重构是**同一模式在下游的重复**：接口和判别机制在某处被设计好（objective.Objective、Planner.Plan 的签名），但没有贯穿到所有消费点。原因也相同——单一实现下具体类型是最简写法。这提示一个流程性的教训：**在这个代码库里，泛化意图如果没有被消费方使用，就会在下一次增量开发中被绕过**。审查或重构时应以"接口是否被全部消费方引用"为完成标准，而不是"接口是否存在"。

---

## 4. 演进建议（按触发条件，非立即执行）

> **状态更新（2026-11-11）：下表已全部落地**，比原计划的"触发条件驱动"提前执行——用户决策是"先把框架做完，业务来了只加不改"。落地形态与下表方向一致，细节以代码为准。原文保留作为决策记录。
>
> **状态更新（2026-11-16）：`unmet_value` 进一步放宽为可空**。发现 4 落地后 `Plan.UnmetValue` 虽改为 planner 定义单位，但仍是 `NOT NULL` + "feasible 必须 0 / partial 必须 >0"的强制校验——这仍把"缺口可量化为标量"当成了所有 kind 的必备能力。开关型目标等无量化残差的 kind 无法合法表达。现改为 `*float64`：NULL 表示"该 kind 不量化残差"，`Feasibility` 始终是覆盖判定的权威。migration `000004_plan_unmet_nullable`（本地库已应用，decision=4）；该决策不挡未来把残差移入 per-kind 明细表的方向。

原则延续上次重构的结论：**注册机制的引入时机是"第二种类型立项时"，之前做就是投机抽象**。下表给出每处的触发条件和方向：

| # | 耦合点 | 触发条件 | 演进方向 | 成本 |
|---|---|---|---|---|
| 1 | `Outcome.Objective` 具体类型 | 第二种 objective 类型立项 | `Outcome.Objective` 改持 `objective.Objective` 接口；`SubmitObjective`、`SaveInput` 同步；类型断言下沉到 power planner 内部 | 小（纯 Go，无 DB） |
| 2 | `Allocator` 入参具体类型 | 同 1（一起做） | Allocator 改为 per-objective-kind 插件（与 Evaluator 对称的注册结构），或由 Planner 持有具体 allocator | 小 |
| 3 | `Outcome.Direction` | 出现无方向概念的策略类型 | 策略在 spec 中声明自己的 cooldown 维度（见 #5），Outcome 返回策略定义的 trigger key 而非框架枚举 | 中 |
| 4 | `Plan.UnmetPowerKW` + kW 命令校验 | 同 1 | Plan 信封只留通用字段；缺口量改为随 feasibility 表达的 typed detail（或 objective-kind 关联的子结构）；`validateCommand` 的 kW 限制移到 power planner 的产出校验 | 中（含 migration：`unmet_power_kw` 列语义化或移出主表） |
| 5 | cooldown `direction` 固化到 DB | 同 3 | 框架把 cooldown 子键抽象为策略自定义的 trigger key（opaque string，框架不解释语义）；DB CHECK 放宽或按 kind 分表 | 中（migration） |

**不建议现在做的**：单独把 `Outcome.Objective` 改成接口而下游不动——那只移动类型断言的位置，制造"看起来通用"的假象；没有第二种类型时无法验证泛化是否正确。

**过渡期可接受的折中**：接入无方向策略时，先以常量 direction（如 `"default"`）满足现有 CHECK 约束，把 #3/#5 的真实重构推迟到该类策略 confirmed 之后——DB 改动留给真实需求，符合本项目 migration 的谨慎风格。

---

## 5. 附：审查方法说明

- 所有引用均为审查时逐文件精读确认（文件路径 + 行号见正文）。
- 评判基于用户提出的三层模型和"同目标同 objective"原则；A/B/C 三分类是本报告的归纳，便于后续跟踪。
- 未审查范围：dispatch/gateway 服务（其 command 已按 canonical metric 设计，从 decision 侧看是 A 类契约的下游）、forecast/solver/approval 端口（stub 状态，无实现可审）。
