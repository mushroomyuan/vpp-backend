# vpp-resource

> 能力与架构简介。接口与联调见 [README.md](./README.md)。服务内部数据流图见 [resource_architecture.md](./resource_architecture.md)。

## 服务定位

Resource 是 VPP 内部资产树的权威：维护 Site → Asset → CU → Point，提供 CRUD / 树操作 / 生命周期，通过 CU 能力模型向 Decision 提供范围解析（ResolveScope），并通过异步任务支持大批量导入。

`CU` 的 UUID 即全平台 `CUCode`（Gateway Mapping、Dispatch 下发、Simulator 加载均对齐此约定）。

## 功能特点

### 1. 四级资源模型，两种存法

```
Site
 └── Asset
      └── CU
           └── Point
```

- Site / Asset / CU 走公共树结构 `nodes`（路径、深度、生命周期、软删、version），各类型扩展表以 `node_id` 为主键关联  
- **Point 是例外**：不落 `nodes` 树。它是 `points` 表中的一条「CU ↔ 标准指标（metric_id）」绑定（external_address、access_mode、scale/offset、enabled、revision），安全约束单独存 `point_safety_constraints`  
- 树操作（删除 / 移动 / 批量移动 / 重命名 / 生命周期 / 面包屑 / 子树导出）作用于 nodes 节点；Point 走自己的 CRUD。**但 Point 的所有权跟着树走**：删除节点（含子树）会在同一事务中级联软删受影响 CU 绑定的全部 points（附 `point.deleted` outbox 事件）；移动 CU 到别的 Asset 下会同步更新其 points 的 `asset_id`；CU 离开 `active` 生命周期时同事务禁用其 points（`enabled=false`，附 `point.updated` 事件），重新激活不自动恢复
- 生命周期：`active` / `disabled` / `decommissioned`（API 枚举；存储映射为 `active` / `disabled` / `archived`）；变更事件先随业务事务写 outbox 表，再由后台 Relay 投递 Kafka

### 2. CU 能力模型（cu_capabilities）

CU 的调度能力不是自由标签，而是**带 schema 校验的能力实例**：

- 每条能力 = `capability_id`（contracts 注册）+ `schema_version` + `spec`(JSONB) + `enabled` + `version`（乐观锁）  
- 写入时经 `contracts.ValidateCapabilitySpec` 校验 spec 合法性，非法配置进不了库  
- 全量 CRUD：`CreateCUCapability` / `GetCUCapability` / `ListCUCapabilities` / `UpdateCUCapability` / `DeleteCUCapability`

### 3. ResolveScope：给 Decision 的范围解析

`ResolveScope`（内部 gRPC，无 HTTP 映射）一次回答「这个 site/asset/cu 范围里哪些 CU 可控」：

1. `ScopeRepository.Load` 一次拉出范围内全部 nodes + 能力 + 指标绑定的快照  
2. `model.ResolveSnapshot` 按 required_capabilities / required_metrics 逐 CU 分类：  
   - **Members**：可控制（激活 + 能力齐备且启用 + spec 合法 + 绑定齐全且方向匹配）  
   - **Exclusions**：留在范围但不控制（`not_active` / `missing_capability` / `capability_disabled`）  
   - **PrecheckFailures**：致命（`invalid_capability_spec` / `missing_metric_binding`）——任一激活 CU 触发即整个 scope 判为不可控，Members 置空  
3. 同时算出 **resource_revision**（由范围内节点/能力/绑定版本号派生）。Decision 缓存解析结果，下发前比对 revision，目录变了即作废重解析——这是资源一致性的锚点

排除是软性的，预检失败是硬性的：宁可整个不控，也不能「以为控了其实没控」。

### 4. 目录与当前值分开

本服务只回答资源树、能力、指标绑定和安全约束。当前测点值在 Telemetry 快照里。Decision 自己做范围展开（经 ResolveScope）和状态采集（Telemetry GetSnapshots）。Resource 不连接 Redis，也不合并运行时字段。

### 5. 异步批量导入（重点）

单条 CRUD 同步完成；大批量 Asset / CU / Point 走 **提交即返回 + 后台 Worker 执行**，避免阻塞 API。

#### 总体流程

```
客户端                Resource API              import_jobs              ImportWorker
  │  SubmitBatchImport      │                       │                         │
  │────────────────────────▶│ 校验条目               │                         │
  │                         │ 写 Job(pending)       │                         │
  │◀──── JobID ─────────────│──────────────────────▶│                         │
  │                         │                       │  轮询 ClaimPending       │
  │  GetJob（查进度）        │◀──────────────────────│◀── FOR UPDATE SKIP LOCKED
  │────────────────────────▶│                       │     running + 执行       │
  │                         │                       │     分片写入 / 更新进度   │
  │                         │                       │     success / failed     │
```

#### 提交阶段（同步）

`SubmitBatchImport` 一次只提交一种目标（Asset / CU / Point，proto oneof）：

1. **逐条校验** payload；不合法条目进入 `FailedItems`  
2. 若有校验失败 → **不建 Job**，同步返回错误与失败明细  
3. 全部合法 → 落库 `import_jobs`（`pending`），返回 `JobID`  

请求里的 `BatchSize` 写入 payload，控制执行期每批写入条数（0 = 执行器默认值）。

#### 执行阶段（异步）

进程内 **ImportWorker**（单 goroutine，默认 5s 轮询，可配 `worker-poll-interval`）：

1. `ClaimPending`：原子认领一条可执行任务（`SELECT … FOR UPDATE SKIP LOCKED`）  
   - 多副本下同一 Job 只会被一个实例抢走，无需 Redis 分布式锁  
   - 可认领：`pending` 且 `next_retry_at` 已到（或为空）；或超过 `job-stuck-timeout`（默认 10m）未更新的 `running`（崩溃回收）  
2. 按 `JobKind(operation, target)` 从 **ExecutorRegistry** 取执行器  
3. Executor：反序列化 payload → **按 BatchSize 分片写库** → 每片后 `UpdateProgress` 落库（`GetJob` 可见中间进度）  
4. 成功 → `Complete`（`result_json` 含创建 ID 等），`resource.import.completed` 事件随这次 Save **同事务写入 outbox 表**；失败 → 对已写入分片做 **补偿删除** 后 `Fail`（错误信息入库），`RetryJob` 可安全重跑  

**停机语义**：任务执行跑在与轮询 ctx 解耦的 context 上（`context.WithoutCancel`）。收到停机信号后 worker 停止认领新任务，但在途任务继续跑到完成（结果正常落库）；超过 `worker-shutdown-grace`（默认 20s）仍未完成才由 server 调 `Interrupt()` 强制取消——此时 Job 停留在 `running`，重启后靠 stuck 回收重跑。

当前注册的执行器：

| Operation | Target | Executor | 提交入口 |
|-----------|--------|----------|---------|
| `import` | `asset` / `cu` / `point` | 批量创建 | `SubmitBatchImport` |

> 曾经有过 `delete+point` 异步批量删除执行器（无提交入口的预注册半成品），已随级联删除落地移除——Point 清理由 `DeleteResource` 同步级联承担，大批量删除是单条集合 UPDATE，不需要异步队列。

`resource.import.completed` 与 Job 完成状态在同一事务落库（outbox），由 OutboxRelay 异步投递，Job 成功即事件必达（at-least-once）。

#### 状态与重试

```
pending → running → success
                  ↘ failed
```

| 项 | 行为 |
|----|------|
| 进度字段 | `total` / `succeeded` / `failed_count`；执行中可更新 |
| `MaxAttempts` | 默认 3（`import_jobs.max_attempts`）；认领时 `attempts++` |
| 失败后 | 状态 `failed`；`RetryJob` 将任务 `ResetForRetry` → `pending`，由 Worker 再次认领 |
| 卡住任务 | `running` 超时未结束可被其他/本实例重新认领 |

客户端侧：提交后轮询 `GetJob`，或依赖后续事件；失败时调 `RetryJob`（在未超次数时）。

#### 设计取舍（为何这样）

- **API 与重活解耦**：大批量不拖垮 gRPC/HTTP 超时  
- **单 Worker + 行锁**：MVP 规模够用，多节点安全，避免进程内并发池复杂度  
- **分片写入**：控制单次事务/内存；进度可观测  
- **校验前置**：明显脏数据不同步进队列  

### 6. 生命周期事件（对 Gateway）

向 `vpp.resource.events` 发布资源变更（Envelope 包装，按 `tenant:resource` hash 分区保证单资源有序）。发布走**事务型 outbox**：事件行与业务写入在同一事务落 `resource_event_outbox` 表，后台 **OutboxRelay** 轮询认领（`FOR UPDATE SKIP LOCKED`）后投递 Kafka，失败按指数退避重试——语义为 **at-least-once**，消费方需幂等。Kafka 未配置时降级 log-only（relay 照常标记 published），不影响 CRUD。与 Gateway 约定为**非对称**：

| 事件 | Gateway |
|------|---------|
| CU 删除 / 禁用等 | 可自动 disable mapping |
| CU 创建 | **不**自动建 mapping（需管理端显式 `CreateMapping`） |

当前事件类型（常量统一定义在 `internal/platform/event/resource/topic.go`，禁止硬编码）：

| 事件类型 | 触发 |
|---------|------|
| `resource.site.created` / `resource.site.updated` | Site 创建 / 更新 |
| `resource.asset.created` / `resource.asset.updated` | Asset 创建 / 更新 |
| `resource.cu.created` / `resource.cu.updated` | CU 创建 / 更新（Gateway 消费） |
| `resource.point.created` / `resource.point.updated` / `resource.point.deleted` | Point 变更 |
| `resource.deleted` | 任意节点删除（DeleteResource） |
| `resource.renamed` | 任意节点重命名 |
| `resource.lifecycle.changed` | 生命周期变更 |
| `resource.import.completed` | 批量导入任务完成 |

## 架构概览

```mermaid
flowchart TB
    subgraph Clients["调用方"]
        Admin["管理端 / 内部服务"]
        Dec["vpp-decision"]
    end

    subgraph Resource["vpp-resource"]
        HTTP["HTTP :8082<br/>grpc-gateway + AuthMiddleware<br/>（Casdoor userinfo + Casbin PDP）"]
        GRPC["gRPC :5002"]
        App["Application（CQRS）<br/>CRUD · 树操作 · 能力 · Job"]
        ScopeQ["ResolveScope<br/>快照 + 分类 + revision"]
        Worker["ImportWorker"]
        Exec["Executors<br/>import asset/cu/point"]
        Dom["Domain<br/>Site · Asset · CU · Point<br/>CUCapability · Job · ResolveSnapshot"]
        PG[("Postgres<br/>nodes + 扩展表<br/>points / cu_capabilities<br/>point_safety_constraints / import_jobs<br/>resource_event_outbox")]
        Relay["OutboxRelay<br/>轮询 claim → 发布<br/>失败指数退避"]
        Pub["Event Publisher"]
    end

    subgraph Peers["协作"]
        Kafka[("Kafka<br/>vpp.resource.events")]
        GW["vpp-gateway"]
        Sim["vpp-simulator"]
    end

    Admin --> HTTP
    Admin --> GRPC
    HTTP --> GRPC
    GRPC --> App
    App --> Dom
    App -->|业务写入 + 事件同事务落 outbox| PG
    Relay -->|claim（SKIP LOCKED）| PG
    Relay --> Pub
    Pub --> Kafka
    Kafka --> GW

    Dec -->|"ResolveScope（仅 gRPC）"| GRPC
    GRPC --> ScopeQ
    ScopeQ --> Dom
    ScopeQ --> PG

    App -->|SubmitBatchImport| PG
    Worker -->|ClaimPending| PG
    Worker --> Exec
    Exec -->|分片写入| PG
    Worker -->|完成时 import.completed<br/>随 Save 落 outbox| PG

    Sim -.->|List CU/Point| GRPC
```

## 与其它服务的关系

```mermaid
flowchart LR
    Admin[管理端] -->|CRUD / 导入 / 能力管理| Res[Resource]
    Res -.->|resource.events| GW[Gateway]
    Admin -->|CreateMapping| GW
    Sim[Simulator] -->|加载 CU| Res
    Dec[Decision] -->|ResolveScope| Res
```

| 服务 | 关系 |
|------|------|
| **Gateway** | 消费生命周期事件清理 mapping；Onboarding 与 Resource 分步、互不 RPC |
| **Simulator** | 只读拉取 `provider=simulator` 的 CU/Point 作为虚拟设备配置 |
| **Telemetry / Dispatch** | 不直连 Resource；通过 CUCode 间接对齐资产身份。当前值在 Telemetry |
| **Decision** | 只调用 `ResolveScope`（带 ttl/maxAge 缓存），靠 `resource_revision` 做下发前一致性校验。当前值走 Telemetry `GetSnapshots` |
