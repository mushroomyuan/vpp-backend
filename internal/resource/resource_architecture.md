# Resource 内部：资源目录怎么被管理与消费

## 一、服务内部全景

Resource 的业务可以分成三条主链路：**同步 CRUD / 树操作**、**异步批量导入**、**范围解析（ResolveScope）**。
三条链路共享同一套 Application（CQRS）与 Domain，最终都落到 `nodes + 扩展表` 这一套存储上。

```mermaid
flowchart TB
    subgraph Callers["调用方"]
        Admin["管理端<br/>（经 APISIX 北向）"]
        Decision["vpp-decision"]
        Simulator["vpp-simulator"]
    end

    subgraph Resource["vpp-resource 服务内部"]
        subgraph Inbound["Inbound Adapters"]
            HTTP["HTTP :8082<br/>gin + grpc-gateway<br/>AuthMiddleware：<br/>Casdoor userinfo 解析<br/>+ 本地 Casbin PDP 鉴权"]
            GRPC["gRPC :5002<br/>ResourceService"]
        end

        subgraph App["Application（CQRS，handler 统一套 tracing/metrics decorator）"]
            Cmd["Command handlers<br/>CreateXxx / UpdateXxx / DeleteXxx<br/>树操作：Move / BatchMove / Rename<br/>ChangeLifecycle"]
            Qry["Query handlers<br/>GetXxx / ListXxx<br/>GetResourceDetail / ListChildren<br/>GetBreadcrumb / ExportResourceTree"]
            ScopeQ["ResolveScope handler<br/>加载快照 → ResolveSnapshot 分类"]
            Submit["ImportAssets / ImportCUs / ImportPoints<br/>同步校验 → 单事务批量插入"]
        end

        subgraph Domain["Domain（纯领域，不依赖外部）"]
            Model["model：Site / Asset / CU / Point<br/>CUCapability / Node<br/>ResolveSnapshot（范围分类与预检）"]
            Ports["port：XxxRepository<br/>ResourceEventPublisher<br/>OutboxRepository"]
        end

        subgraph Outbound["Outbound Adapters + Infrastructure"]
            PgAdapter["adapter/outbound/postgres<br/>port 实现（领域 ↔ GORM 转换）"]
            Infra["infrastructure/persistent/postgres<br/>GORM 模型 + 多表 JOIN builder"]
            OutboxRepo["outbox 仓储<br/>事件行随业务事务落库"]
            Pub["adapter/outbound/kafka<br/>EventPublisher（无 broker 时降级 log-only）"]
        end

        Relay["OutboxRelay<br/>单 goroutine 轮询（默认 1s）<br/>claim：FOR UPDATE SKIP LOCKED<br/>失败指数退避，卡死自动回收"]

        PG[("PostgreSQL（库 resource）<br/>nodes + sites / assets / cus<br/>points + point_safety_constraints<br/>cu_capabilities<br/>resource_event_outbox")]
    end

    Kafka[("Kafka<br/>topic: vpp.resource.events")]
    Gateway["vpp-gateway<br/>lifecycle_consumer"]

    Admin -->|HTTP REST| HTTP
    Admin -->|gRPC| GRPC
    Decision -->|"ResolveScope（仅 gRPC，无 HTTP 映射）"| GRPC
    Simulator -->|"ListCUs / ListPoints（provider=simulator）"| GRPC

    HTTP -->|进程内转发| GRPC
    GRPC --> Cmd
    GRPC --> Qry
    GRPC --> ScopeQ
    GRPC --> Submit

    Cmd --> Model
    Qry --> Model
    ScopeQ --> Model
    Cmd --> Ports
    Qry --> Ports
    ScopeQ --> Ports
    Ports -.实现.-> PgAdapter
    Ports -.实现.-> Pub
    Ports -.实现.-> OutboxRepo
    PgAdapter --> Infra --> PG
    OutboxRepo --> Infra

    Submit -->|"单事务批量插入（幂等查重跳过）"| PG

    Cmd -->|"变更事件随业务事务写 outbox<br/>（site/asset/cu/point/<br/>deleted/renamed/lifecycle）"| PG
    Submit -->|"import.completed 随导入事务落 outbox"| PG
    Relay -->|"轮询认领 pending 事件"| PG
    Relay -->|"发布成功标记 published"| Pub
    Pub --> Kafka -->|"CU 删除/禁用 → 自动 disable mapping<br/>（CU 创建不自动建 mapping，有意非对称）"| Gateway
```

## 二、批量导入：同步单事务 + 幂等键

大批量 Asset / CU / Point 导入在**请求内同步完成**——VPP 资源拓扑的量级（单次至多几万条，point 是数量主体）单事务批量插入为秒级，远低于网关超时，无需后台队列。原 job 表 / ImportWorker / 补偿机制已移除（复盘见 `docs/LESSON_BATCH_IMPORT_OVERENGINEERING.md`）。

```mermaid
sequenceDiagram
    participant C as 客户端
    participant API as Resource API
    participant DB as PostgreSQL

    C->>API: ImportAssets / ImportCUs / ImportPoints（可选 idempotency_key）
    API->>API: 条数上限检查（≤5000）→ 逐条校验
    alt 有校验失败条目
        API-->>C: 返回错误 + failed_items（不写入任何数据）
    else 全部合法
        API->>DB: 单事务批量插入（幂等键派生确定性 ID，已存在行跳过）<br/>+ import.completed 事件同事务落 resource_event_outbox
        API-->>C: 返回 created_ids + skipped_count
    end

    Note over C: 超时/断连后带相同 idempotency_key 重试：<br/>已创建行全部跳过，不产生重复
```

**设计取舍**：原子性由数据库事务提供，不做应用层补偿；重试安全由确定性 ID + 查重跳过提供，而非"删除式撤销"；校验前置，明显脏数据直接同步拒绝。

## 三、ResolveScope：Decision 的资源视图

Decision 做策略评估前，需要知道「这个范围里有哪些 CU 可控、各绑定了什么指标、目录版本是多少」。Resource 用一次快照查询回答，且**不含任何运行时当前值**（当前值在 Telemetry）。

```mermaid
flowchart LR
    subgraph Input["输入"]
        Q["ScopeQuery<br/>scope(site/asset/cu) + scope_id<br/>required_capabilities<br/>required_metrics(metric_id + read/write)"]
    end

    subgraph Resource["resource 内部"]
        Load["ScopeRepository.Load<br/>一次拉出范围内全部<br/>nodes + cu_capabilities + points 绑定"]
        Classify["model.ResolveSnapshot<br/>逐 CU 分类"]
        Rev["contracts.ResourceRevision<br/>由节点/能力/绑定版本算出<br/>（Decision 下发前比对，变了即作废）"]
    end

    subgraph Output["输出 ResolvedScope"]
        Members["Members：可控制 CU<br/>（含能力 spec 与绑定、安全约束）"]
        Excl["Exclusions：留在范围但不控制<br/>not_active / missing_capability /<br/>capability_disabled"]
        Fail["PrecheckFailures：致命，整个范围不可用<br/>invalid_capability_spec /<br/>missing_metric_binding<br/>（此时 Members 置空）"]
    end

    Q --> Load --> Classify --> Members
    Load --> Rev
    Classify --> Excl
    Classify --> Fail
```

**要点**：排除（exclusion）是软性的——CU 留在范围内只是不控；预检失败（precheck failure）是硬性的——任何一个激活 CU 能力 spec 非法或缺指标绑定，整个 scope 判为不可控，Members 直接置空，避免「以为控了其实没控」。

## 四、关键机制便签

| 机制 | 说明 |
|---|---|
| **四级模型，两种存法** | Site / Asset / CU 走 `nodes` 公共树（path、depth、lifecycle、软删、version）+ 扩展表 `node_id` 关联；**Point 例外**：不落 nodes，是 `points` 表里的「CU ↔ 标准指标」绑定（external_address、access_mode、scale/offset、enabled、revision），安全约束单独存 `point_safety_constraints` |
| **Point 所有权跟随树** | Point 虽在树外，删除节点（含子树）会同事务级联软删受影响 CU 的全部 points（附 `point.deleted` outbox 事件）；Move/BatchMove 移动 CU 时同步更新其 points 的 `asset_id`；CU 离开 active 生命周期时同事务禁用其 points（附 `point.updated` 事件），重新激活不自动恢复。删除是集合 UPDATE，因此不需要异步批量删除队列 |
| **CU 能力模型** | `cu_capabilities`：capability_id + schema_version + spec(JSONB) + enabled + version，写入时用 `contracts.ValidateCapabilitySpec` 按注册 schema 校验 |
| **resource_revision** | 由范围内 nodes/capabilities/bindings 的版本号算出，Decision 缓存解析结果并在下发前比对，目录变了即拒绝执行，是资源一致性的锚点 |
| **批量导入** | 同步单事务：单请求上限 5000 条（`MaxImportItems`），可选 idempotency_key 派生确定性 ID（UUID v5），已存在行查重跳过（skipped_count），超时重试不产生重复；失败整体回滚，无补偿机制 |
| **事件非对称（与 Gateway 的约定）** | CU 删除/禁用 → 发事件，Gateway 自动 disable mapping；CU 创建 → 不自动建 mapping（创建时还不知道 ExternalSystem/ExternalID，Onboarding 由管理端显式两步走） |
| **事务型 outbox** | 所有变更事件（含 import.completed）与业务写入在**同一事务**落 `resource_event_outbox`，OutboxRelay 轮询 claim（`FOR UPDATE SKIP LOCKED`）后投递 Kafka，失败指数退避、卡死（publishing 超 2 分钟）自动回收；语义 at-least-once，消费方需幂等 |
| **优雅降级** | Kafka 未配置 → log-only 发布器，relay 照常标记 published，不影响 CRUD；`auth.trust-proxy-headers: false` → 本地直连 :8082 跳过鉴权（仅供调试） |
| **优雅停机** | SIGINT/SIGTERM → 先停 gRPC/HTTP 新流量 → 等 OutboxRelay 退出 → flush Kafka → 最后停 metrics（30s deadline）；未投递的 outbox 行重启后由 relay 续投 |

## 五、与其它服务的边界

```mermaid
flowchart LR
    Admin["管理端"] -->|"CRUD / 导入 / 能力管理"| Res["vpp-resource"]
    Admin -->|"CreateMapping（显式第二步）"| GW["vpp-gateway"]
    Res -.->|"vpp.resource.events"| GW
    Dec["vpp-decision"] -->|"ResolveScope（带缓存，ttl/maxAge）"| Res
    Sim["vpp-simulator"] -->|"只读拉取 provider=simulator 的 CU/Point"| Res
    Tel["vpp-telemetry"] -.->|"不直连；当前值各自走<br/>Telemetry.GetSnapshots"| Dec
```

| 服务 | 边界 |
|---|---|
| Gateway | 只通过 Kafka 事件感知 CU 生命周期；两服务互不 RPC |
| Decision | 只调 `ResolveScope`（内部 gRPC，无 HTTP 映射）；当前值走 Telemetry |
| Simulator | 只读消费资源目录作为虚拟设备配置 |
| Telemetry / Dispatch | 不直连 Resource；通过 CU UUID（= 全平台 CUCode）间接对齐资产身份 |
