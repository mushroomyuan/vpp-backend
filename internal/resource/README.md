# vpp-resource

VPP 平台的**资源管理服务**。负责维护 VPP 内部完整的资产层级（Site → Asset → CU → Point），提供资源配置、CU 能力管理、范围解析（ResolveScope）、生命周期管理与批量导入能力。

---

## 目录

- [服务职责](#服务职责)
- [资源模型](#资源模型)
- [架构设计](#架构设计)
- [与其它服务的关系](#与其它服务的关系)
- [数据存储](#数据存储)
- [API 接口](#api-接口)
- [范围解析（ResolveScope）](#范围解析resolvescope)
- [事件与 Outbox](#事件与-outbox)
- [批量导入](#批量导入)
- [目录结构](#目录结构)
- [依赖组件](#依赖组件)
- [启动与关停](#启动与关停)
- [关键设计约定](#关键设计约定)

---

## 服务职责

| 职责 | 说明 |
|---|---|
| **资产树管理** | 维护 Site / Asset / CU 树（公共 `nodes` 表）与 Point 指标绑定，支持创建、更新、删除、移动、重命名 |
| **CU 能力管理** | 维护 `cu_capabilities`（capability_id + schema_version + spec + enabled），写入时按 contracts 注册的 schema 校验 |
| **范围解析** | `ResolveScope`（内部 gRPC）：展开 site/asset/cu 范围，按所需能力与指标做成员/排除/预检分类，并输出 `resource_revision` |
| **生命周期管理** | 资源状态流转（active / disabled / decommissioned），变更时发布 Kafka 事件 |
| **批量导入** | 同步、单事务批量导入 Asset / CU / Point（单请求上限 5000 条），可选幂等键保证重试安全 |
| **事件发布** | 向 `vpp.resource.events` topic 发布资源变更事件（CU 生命周期事件供 gateway 消费） |

---

## 资源模型

```
Site
 └── Asset
      └── CU
           └── Point
```

- **Site / Asset / CU 走公共树结构**：`nodes` 表保存 parent / path / depth、生命周期、软删、version 等公共字段，各类型扩展表（`sites` / `assets` / `cus`）以 `node_id` 关联。
- **Point 是例外**：不落 `nodes` 树。它是 `points` 表中的一条「CU ↔ 标准指标 `metric_id`」绑定（external_address、access_mode、scale/offset、enabled、revision），安全约束单独存 `point_safety_constraints`。
- **树操作只管 nodes**：删除 / 移动 / 批量移动 / 重命名 / 生命周期 / 面包屑 / 子树导出均作用于 nodes 节点，Point 走自己的 CRUD。**但 Point 的所有权跟着树走**：删除节点（含子树）会在同一事务中级联软删受影响 CU 绑定的全部 points（附 `point.deleted` outbox 事件）；移动 CU 到别的 Asset 下会同步更新其 points 的 `asset_id`；CU 离开 `active` 生命周期时同事务禁用其 points（`enabled=false`，附 `point.updated` 事件），**重新激活不会自动恢复**。
- **生命周期枚举**：API 为 `active` / `disabled` / `decommissioned`，存储映射为 `active` / `disabled` / `archived`（另有内部 `draft` / `deleted`，不对外暴露）。变更事件先随业务事务写 outbox 表，再由 OutboxRelay 投递 Kafka。

---

## 架构设计

服务采用**六边形架构 + CQRS**，对外暴露 **gRPC + HTTP 双协议**（HTTP 由 grpc-gateway 进程内代理 gRPC 实现）。

![image-20261129225159198](C:\Users\YFZ\AppData\Roaming\Typora\typora-user-images\image-20261129225159198.png)



## 与其它服务的关系

```mermaid
flowchart LR
    Admin["管理端"] -->|"CRUD / 导入 / 能力管理"| Res["vpp-resource"]
    Admin -->|"CreateMapping（显式第二步）"| GW["vpp-gateway"]
    Res -.->|"vpp.resource.events"| GW
    Dec["vpp-decision"] -->|"ResolveScope（带缓存 ttl/maxAge）"| Res
    Sim["vpp-simulator"] -->|"只读拉取 provider=simulator 的 CU/Point"| Res
    Tel["vpp-telemetry"] -.->|"不直连；当前值各自走<br/>Telemetry.GetSnapshots"| Dec
```

| 服务 | 关系 |
|---|---|
| **Gateway** | 只通过 Kafka 事件感知 CU 生命周期：删除 / 禁用自动 disable mapping，创建**不**自动建 mapping（Onboarding 由管理端显式两步完成）。两服务互不 RPC |
| **Decision** | 只调 `ResolveScope`（内部 gRPC，带 ttl/maxAge 缓存），靠 `resource_revision` 做下发前一致性校验；当前值走 Telemetry `GetSnapshots` |
| **Simulator** | 只读拉取 `provider=simulator` 的 CU / Point，作为虚拟设备配置 |
| **Telemetry / Dispatch** | 不直连 Resource；通过 CU UUID（= 全平台 CUCode）间接对齐资产身份，当前值在 Telemetry |

---

## 数据存储

### PostgreSQL（持久化）

| 表 | 职责 |
|---|---|
| `nodes` | 资源树公共字段（ID、租户、父节点、路径、深度、类型、生命周期状态、version、软删除） |
| `sites` | Site 扩展字段（运营状态、地理位置 JSONB），以 `node_id` 关联 |
| `assets` | Asset 扩展字段（调度状态、调度模式、额定容量、能源类型、市场参与标志），以 `node_id` 关联 |
| `cus` | CU 扩展字段（provider、external_id、协议、协议配置 JSONB、连接配置 JSONB），以 `node_id` 关联 |
| `points` | 测点绑定（CU ↔ 标准 metric_id、外部地址、access_mode、scale/offset、enabled、revision、软删） |
| `point_safety_constraints` | 测点安全约束（min/max、max_change_per_second、version），以 `point_id` 关联 |
| `cu_capabilities` | CU 能力实例（capability_id、schema_version、spec JSONB、enabled、version 乐观锁） |
| `resource_event_outbox` | 事务型 outbox：事件行与业务写入同事务落库，由 OutboxRelay 轮询投递 Kafka |

当前测点值不在本库，由 Telemetry 快照保存。

---

## API 接口

服务通过 gRPC（`:5002`）对外暴露接口，HTTP（`:8082`）由 grpc-gateway 自动代理为 REST。接口定义见 `api/resource/proto/`。

### Site 管理

| 接口 | 说明 |
|---|---|
| `CreateSite` | 创建站点，指定名称、地理位置、描述 |
| `GetSite` | 按 ID 获取站点详情 |
| `ListSites` | 列表查询，支持按名称模糊搜索、状态过滤、分页 |
| `UpdateSite` | 更新站点名称、位置、描述 |

### Asset 管理

| 接口 | 说明 |
|---|---|
| `CreateAsset` | 在指定 Site 下创建资产（支持子类型、额定容量、能源类型等） |
| `GetAsset` | 按 ID 获取资产详情 |
| `ListAssets` | 列表查询，支持按 SiteID、类型、名称、分页过滤 |
| `UpdateAsset` | 更新资产属性（名称、调度状态、额定容量、市场参与等） |

### CU 管理

| 接口 | 说明 |
|---|---|
| `CreateCU` | 在指定 Asset 下创建控制单元 |
| `GetCU` | 按 ID 获取 CU 详情 |
| `ListCUs` | 列表查询，支持按 AssetID、名称、分页过滤 |
| `UpdateCU` | 更新 CU 属性（名称、协议配置、连接配置等） |

### CU 能力管理

| 接口 | 说明 |
|---|---|
| `CreateCUCapability` | 为 CU 注册能力实例（capability_id + schema_version + spec），spec 按 contracts 注册的 schema 校验 |
| `GetCUCapability` | 按 ID 获取能力详情 |
| `ListCUCapabilities` | 按 CU 列出能力实例 |
| `UpdateCUCapability` | 更新能力 spec / 启停，支持 expected_version 乐观锁，version 自增 |
| `DeleteCUCapability` | 删除能力实例 |

### Point 管理

| 接口 | 说明 |
|---|---|
| `CreatePoint` | 创建测点绑定：CU ↔ 标准 metric_id，含外部地址、access_mode、scale/offset、安全约束 |
| `GetPoint` | 按 ID 获取测点绑定 |
| `ListPoints` | 列表查询，支持按 SiteID、CUID、metric_id、access_mode、enabled、分页过滤 |
| `UpdatePoint` | 更新测点属性（外部地址、access_mode、安全阈值等），revision 自增 |
| `DeletePoint` | 删除测点（软删除） |

### 资源树操作（通用，作用于 nodes 节点）

| 接口 | 说明 |
|---|---|
| `DeleteResource` | 删除任意节点，可选 `include_descendants` 级联删除子树；受影响 CU 绑定的 points 同事务级联软删 |
| `MoveResource` | 将节点迁移至新的父节点下 |
| `BatchMoveResources` | 批量将多个节点迁移至同一新父节点 |
| `RenameResource` | 重命名任意节点 |
| `ChangeResourceLifecycle` | 变更资源生命周期状态（active / disabled / decommissioned），触发 Kafka 事件 |
| `GetResourceDetail` | 获取任意节点的通用详情（含树路径信息） |
| `ListChildren` | 获取指定节点的直接子节点列表（支持分页） |
| `GetBreadcrumb` | 获取从根节点到指定节点的完整祖先链（面包屑导航） |
| `ExportResourceTree` | 按最大深度导出以指定节点为根的子树（扁平列表） |

### 批量导入

| 接口 | 说明 |
|---|---|
| `ImportAssets` | 同步批量导入 Asset，单事务提交；返回 created_ids 与 skipped_count；校验失败的条目同步返回且不写入任何数据。可选 idempotency_key 保证重试不重复 |
| `ImportCUs` | 同步批量导入 CU，语义同 ImportAssets；item 未带 parent 时以请求级 AssetID 为默认父节点 |
| `ImportPoints` | 同步批量导入 Point，语义同 ImportAssets（scope 为 asset + CU） |

### 范围解析（内部接口）

| 接口 | 说明 |
|---|---|
| `ResolveScope` | **仅 gRPC，无 HTTP 映射**。详见下文 [范围解析](#范围解析resolvescope) |

---

## 范围解析（ResolveScope）

Decision 评估前需要知道：范围内哪些 CU 可控、各自绑了什么指标、目录版本是多少。Resource 用一次快照回答，不含任何运行时值（当前值在 Telemetry）。

```mermaid
flowchart TD
    Q["ScopeQuery<br/>scope_type + scope_id<br/>required_capabilities + required_metrics"]
    Load["ScopeRepository.Load<br/>一次快照：nodes + cu_capabilities + 指标绑定"]
    Rev["contracts.ResourceRevision<br/>nodes / capabilities / bindings 的 version"]

    CU{"逐 CU 判定"}
    Life{"lifecycle == active ?"}
    Cap{"required_capabilities<br/>是否都存在 ?"}
    CapOn{"是否都 enabled ?"}
    Pre["预检（两项独立，可同时触发）<br/>① 每个能力 spec 通过 ValidateCapabilitySpec<br/>② 每个所需指标绑定存在、启用、方向匹配"]

    X1["Exclusion<br/>not_active"]
    X2["Exclusion<br/>missing_capability"]
    X3["Exclusion<br/>capability_disabled"]
    F1["PrecheckFailure<br/>invalid_capability_spec"]
    F2["PrecheckFailure<br/>missing_metric_binding"]
    Pass["该 CU 记为 member"]

    Gate{"本 scope 存在<br/>任意 PrecheckFailure ?"}
    Ok["PrecheckOK = true"]
    No["PrecheckOK = false<br/>Members 置空（整个 scope 不可控）"]
    Out["ResolvedScope<br/>Members / Exclusions / PrecheckFailures<br/>+ resource_revision"]

    Q --> Load
    Load --> CU
    Load --> Rev
    CU --> Life
    Life -->|否| X1
    Life -->|是| Cap
    Cap -->|否| X2
    Cap -->|是| CapOn
    CapOn -->|否| X3
    CapOn -->|是| Pre
    Pre -->|spec 不合法| F1
    Pre -->|绑定不满足| F2
    Pre -->|全部通过| Pass
    Pass --> Gate
    F1 --> Gate
    F2 --> Gate
    X1 --> Out
    X2 --> Out
    X3 --> Out
    Gate -->|有| No
    Gate -->|无| Ok
    Ok --> Out
    No --> Out
    Rev --> Out
```

**判定顺序**（`classifyScopeCU`）：生命周期 → 能力是否存在 → 能力是否启用 → 预检。前三步命中即**短路**，该 CU 只记一条排除项，不再往下判；预检的两项独立评估，同一 CU 可能同时报 `invalid_capability_spec` 与 `missing_metric_binding`。

**软硬边界**：排除是软性的——CU 仍留在范围内，只是不参与控制；预检失败是硬性的——任一 CU 触发，整个 scope 判为不可控、Members 置空。宁可整个不控，也不能「以为控了其实没控」。

**revision 与筛选无关**：`resource_revision` 覆盖范围内**全部** CU、能力与绑定（含被排除的），与 `required_capabilities` 无关，因此同一时刻同一 scope 恒定。Decision 缓存解析结果，下发前比对，不一致即作废本次计划。

---

## 事件与 Outbox

### 事务型 outbox

资源事件**不在业务事务里直接发 Kafka**。Command handler 把事件行写入 `resource_event_outbox` 表——与业务写入**同一个数据库事务**，因此「库改了但事件丢了」在提交层面不可能发生。

进程内的 OutboxRelay（单 goroutine，默认 1s 轮询，可配 `outbox-poll-interval` / `outbox-batch-size`）用 `FOR UPDATE SKIP LOCKED` 批量认领 pending 行，把整批事件放在同一次 produce 请求里**同步发布**，收到 broker ack 后才标记 `published`；发布失败按指数退避（上限约 4 分钟）重试并记录 `last_error`；卡在 `publishing` 超过 2 分钟的行会被自动回收重领（relay 崩溃恢复）。

发布是**同步确认**的（`Async=false` + acks=all，writer 由 `platform/kafka` 统一构造）：`Publish` 返回 nil 才代表 leader 与 ISR 都已落盘，所以 `published` 就是「真的送达」，不存在「异步缓冲里丢了、库里却记成功」的窗口；kafka-go 自身的重试被压到 3 次，重试交给 outbox（跨重启、有退避、可观测）。事件行只有四种状态：`pending` → `publishing` → `published`，以及 `dropped`。`dropped` 只用于**永远发不出去**的事件（payload 无法序列化、单条超过 Kafka 消息上限），避免一条毒消息无限重试把后面的积压饿死；它带 `last_error` 与 `dropped_at`，与 `published` 严格区分——「送达」和「放弃」不再共用一个状态。

语义是 **at-least-once**：极端情况下（发布成功但标记失败、回收重领）消费者可能收到重复事件，消费方需保持幂等。

事件以 Envelope 包装，按 `tenant:resource` hash 分区，保证单资源有序。生命周期/删除/重命名事件额外携带 `subject_version`（= 变更后的 `nodes.version`；写入同事务、`UPDATE ... RETURNING version` 取得），消费方据此拒绝比已应用版本更旧的重放；`0` 表示未知（老事件或只做缓存失效的事件），按旧行为处理。

**Kafka 未配置时（`kafka.brokers` 为空）**：服务正常启动、CRUD 不受影响，但 relay **不认领任何行**——事件留在 `pending`，配置好 brokers 重启后自动补发（不丢、也不伪造成功）。`APP_ENV` 不是 dev|local|test|ci 时，brokers 为空会直接启动失败，避免生产环境悄悄攒一个永远发不出去的 outbox。

backlog 每 30s 采样一次并暴露为指标：`app_outbox_pending_rows` 与 `app_outbox_oldest_pending_age_seconds` 持续增长就说明事件发不出去；另有 `app_outbox_claimed_total` / `app_outbox_published_total` / `app_outbox_publish_failed_total` / `app_outbox_dropped_total`。pending 行会一直保留（这正是「不丢」的代价），dev 环境长期不配 Kafka 时按需清理：`DELETE FROM resource_event_outbox WHERE status = 'pending' AND created_at < now() - interval '30 days';`。

> **topic 要先存在。** 即使 producer 开了 `AllowAutoTopicCreation`，Kafka 建 topic 是异步的：首次发布可能拿到 `Unknown Topic Or Partition`，此时事件按 outbox 重试，等 topic 就绪后自动成功——不会丢，但表现为一段时间 backlog 增长。生产/新环境请预先创建 `vpp.resource.events`（compose 初始化已建）。

### 事件类型

常量统一定义在 `internal/platform/event/resource/topic.go`，禁止硬编码：

| 事件类型 | 触发 |
|---|---|
| `resource.site.created` / `resource.site.updated` | Site 创建 / 更新 |
| `resource.asset.created` / `resource.asset.updated` | Asset 创建 / 更新 |
| `resource.cu.created` / `resource.cu.updated` | CU 创建 / 更新（Gateway 消费） |
| `resource.point.created` / `resource.point.updated` / `resource.point.deleted` | Point 变更 |
| `resource.deleted` | 任意节点删除（DeleteResource） |
| `resource.renamed` | 任意节点重命名 |
| `resource.lifecycle.changed` | 生命周期变更 |
| `resource.import.completed` | 批量导入完成 |

### 与 Gateway 的非对称约定

```
CU 删除 / 禁用  → 发布 Kafka 事件 → gateway 自动 disable mapping   ✅
CU 创建        → 不发布自动关联事件                                  ✅ 有意设计
```

创建 mapping 需要 `ExternalSystem` 和 `ExternalID`，这些信息在 CU 创建时未知，因此 Onboarding 流程由管理端**显式调用** `resource.CreateCU` + `gateway.CreateMapping` 两步完成，两个服务互不感知。

---

## 批量导入

单条 CRUD 同步完成；批量导入同样在**请求内同步完成**（单事务），不引入后台队列。

```
客户端                Resource API              Postgres
  │  ImportAssets/CUs/Points │                      │
  │────────────────────────▶│ 逐条校验               │
  │                         │ 构建模型（ID 派生）     │
  │                         │ 单事务批量插入          │
  │                         │（含 outbox 事件）      ──▶│
  │◀──── created_ids ───────│                       │
```

### 语义

导入按资源拆为三个 RPC——`ImportAssets` / `ImportCUs` / `ImportPoints`，语义完全一致：

1. **条数上限**：单次最多 `MaxImportItems = 5000` 条，超限返回 InvalidArgument，由客户端自行分批；
2. **逐条校验**：不合法条目进入 `failed_items` 同步返回，**不写入任何数据**；
3. **单事务插入**：全部合法 → 构建 domain 模型 → 单事务批量插入，任何失败整体回滚（原子性由数据库提供，无应用层补偿）；
4. **返回** `created_ids` 与 `skipped_count`。

权限按资源映射（导入 asset 需要 `resource:assets` 的 write，其余同理）；`ImportCUs` 的 item 未带 parent 时以请求级 AssetID 为默认父节点。

### 幂等重试

请求可携带可选的 `idempotency_key`：实体 ID 由 `(tenant|key|item index)` 确定性派生（UUID v5，SHA-1），插入前按 ID 查重，已存在的行跳过并计入 `skipped_count`（只跳过 PK 冲突；point 的业务唯一索引冲突如重复 metric 仍报错）。客户端超时后带相同 key 重试不会产生重复数据。不传 key 时使用随机 UUID，无幂等保护。

### 事件

成功（实际插入 > 0 行）时，`resource.import.completed` 事件随插入事务写入 outbox 表，由 OutboxRelay 异步投递（at-least-once）。payload 含 `tenant_id / target_type / total / succeeded`。

### 设计取舍

- **量级决定架构**：单次导入至多几万条（point 是数量主体），批量 INSERT 万级行/秒，单事务秒级完成，远低于网关超时，无需分片与后台队列
- **幂等键而非撤销**：重试安全由确定性 ID + 查重跳过提供，替代原先不可靠的「补偿删除」
- **校验前置**：明显脏数据直接同步拒绝

> 曾经有过 `delete+point` 异步批量删除执行器（无提交入口的预注册半成品），已随级联删除落地移除——Point 清理由 `DeleteResource` 同步级联承担，大批量删除是单条集合 UPDATE，不需要异步队列。异步 job / Worker / 补偿机制同样已移除，改造原因见 [`docs/LESSON_BATCH_IMPORT_OVERENGINEERING.md`](../../docs/LESSON_BATCH_IMPORT_OVERENGINEERING.md)。

---

## 目录结构

```
internal/resource/
├── cmd/main.go                         # 可执行入口（thin main）
├── app.go                              # cobra + viper 配置加载
├── run.go                              # 初始化 tracing，调用 createServer
├── server.go                           # 组装 wiring（createServer：各层组件装配）
├── lifecycle.go                        # 生命周期编排（启动顺序 + graceful shutdown）
├── config/config.go                    # Options → Config（内部配置）
├── options/options.go                  # 外部输入 Options（viper 绑定）
├── domain/
│   ├── errors.go                       # 领域哨兵错误（ErrXxxNotFound 等）
│   ├── model/                          # 实体 & 值对象（Site / Asset / CU / Point /
│   │                                   #  CUCapability / Node + ResolveSnapshot）
│   └── port/                           # 仓储接口 + 事件发布接口
├── application/
│   ├── command/                        # 写侧用例 Handler（CreateXxx / UpdateXxx / DeleteXxx 等，
│   │                                   #  含同步批量导入 ImportAssets/CUs/Points 与 import_shared.go）
│   ├── query/                          # 读侧用例 Handler（GetXxx / ListXxx / ResolveScope 等）
│   ├── worker/                         # OutboxRelay（事务型 outbox 发布循环）
│   └── app.go                          # Application 组装（Commands / Queries / Workers）
├── adapter/
│   ├── inbound/
│   │   ├── grpc/                       # gRPC 服务实现（各资源 handler + proto 转换）
│   │   └── http/                       # grpc-gateway 挂载 + AuthMiddleware + authz catalog
│   └── outbound/
│       ├── postgres/                   # port.XxxRepository 实现（依赖 infrastructure）
│       └── kafka/                      # port.ResourceEventPublisher 实现
└── infrastructure/
    └── persistent/postgres/
        ├── models.go                   # GORM 模型（XxxModel + TableName）
        ├── db.go                       # Postgres 连接池封装
        ├── *_repo.go                   # 原始 GORM 操作（无 domain 感知）
        └── builder/                    # 多表 JOIN 流式查询构建器
```

---

## 依赖组件

| 组件 | 用途 | 默认地址 |
|---|---|---|
| PostgreSQL | 资源树持久化 | `127.0.0.1:5432`，库 `resource` |
| Kafka | 发布 `vpp.resource.events`（生命周期事件） | `kafka.brokers`（空 = 不投递，事件留在 outbox）、`kafka.allow-auto-topic-creation`、`kafka.max-message-bytes` |
| Casdoor | authz 策略同步 + 权限目录注册（`auth.trust-proxy-headers: true` 时启用） | 配置项 `resource.auth.authz.casdoor-url` |
| Jaeger / OTEL | 分布式 tracing | 配置项 `tracing.endpoint` |
| Prometheus | 指标暴露 `/metrics` | 配置项 `resource.metrics-addr`（仓库配置 `127.0.0.1:9102`，代码默认 `:9091`） |

> Kafka、tracing 均未配置时可降级启动：前者不认领 outbox（事件留在 pending，配置后补发；生产环境直接启动失败），后者跳过 tracing 初始化。

---

## 启动与关停

### 启动

**推荐在模块根目录运行**（路径与 CI 一致）：

```bash
cd internal/resource
go run ./cmd/ -c /path/to/resource.yaml
```

**构建二进制：**

```bash
go build -o bin/vpp-resource ./cmd/
./bin/vpp-resource -c /path/to/resource.yaml
```

**配置文件搜索顺序**（未指定 `-c` 时）：`./config/resource.yaml` → `../../config/resource.yaml` → 当前目录 → 仅用默认值 + 环境变量。

#### 最小配置示例

```yaml
resource:
  service-name: "resource"
  grpc-addr: "127.0.0.1:5002"
  http-addr: "127.0.0.1:8082"
  metrics-addr: "127.0.0.1:9102"
  outbox-poll-interval: "1s"
  outbox-batch-size: 100
  auth:
    # true：APISIX 之后要求 X-Userinfo + 租户/Casbin 鉴权；false：本地直连 :8082 调试
    trust-proxy-headers: false

database:
  driver: postgres
  host: 127.0.0.1
  port: 5432
  user: postgres
  password: postgres
  dbname: resource
  params:
    sslmode: disable
    TimeZone: Asia/Shanghai

# 可选；不配置则事件仅打印日志
kafka:
  brokers:
    - "127.0.0.1:9092"
  topic: "vpp.resource.events"
  # 本地建 topic 便利开关；生产保持 false，topic 需预创建
  allow-auto-topic-creation: true
  # 单条事件上限，需 ≤ broker 的 message.max.bytes
  max-message-bytes: 983040

# 可选
tracing:
  endpoint: "http://127.0.0.1:4318"
  insecure: true
```

### 优雅停机

整个服务包含三类角色：

| 角色 | 内容 |
|---|---|
| **被监督的服务** | errgroup 成员：gRPC、HTTP、metrics server、信号监视、authz syncer。任意一个出错都会触发整个服务关停并进入清理 |
| **后台 worker** | OutboxRelay |
| **关停协调器** | shutdown coordinator，触发后按顺序执行清理动作 |

接收 `SIGINT` / `SIGTERM` 后按序关闭（30s deadline）：

1. gRPC GracefulStop + HTTP Shutdown（停止接收新流量）
2. 排空 OutboxRelay：停轮询后进程等它退出，避免向已关闭的 Kafka writer 发布
3. 关闭 Kafka writer（同步发布模式下没有内存缓冲，`Close` 只释放连接与 transport）
4. 停止 Prometheus metrics server

> 已落 outbox 但未发布的事件行不会丢：重启后 OutboxRelay 会继续投递（含卡在 `publishing` 的行，超过 2 分钟自动回收重领）。

**为什么需要独立的 shutdown coordinator？**

核心矛盾是：gRPC / HTTP 的关停函数（`GracefulStop`、`Shutdown`）必须显式调用，被监督的服务才会退出；而 `eg.Wait()` 又要等这些服务全部退出后才返回。两者不能串行书写，必须让一个独立的 goroutine 并发地执行清理。

**为什么 OutboxRelay 故意不放 errgroup？**

1. 它的「错误」（轮询 outbox 表失败、发布失败）是**可重试的日常**，不应该像 server 崩溃那样触发整个进程关停；
2. 它的停机语义和 server 不同——server 是「被要求停就得停」，relay 是「先停止轮询、等 goroutine 完全退出后才能关 Kafka writer」。这套等待逻辑放在协调器里用 `relayDone` channel 编排，比塞进 errgroup 的「一刀切取消」更精确。

---

## 关键设计约定

### CU UUID = gateway CUCode

resource 服务分配的 **CU UUID 必须作为 gateway `DeviceMapping.CUCode`** 使用。这是 lifecycle sync 的基础：CU 被删除或禁用时，gateway 的 `lifecycle_consumer` 通过 `ResourceID`（= CU UUID）查找并自动 disable 对应 mapping。

### Point 是指标绑定，不是树节点

Point 表达「某 CU 实例绑定了平台标准指标 `metric_id`，外部地址是 X，读写方向是 access_mode」。它有自己的 UUID、`revision` 乐观锁与独立的安全约束表。同一 `(tenant, cu, metric_id)` 与同一 `(tenant, cu, external_address)` 在未删除记录中唯一。

### resource_revision：目录一致性锚点

`ResolveScope` 返回的 `resource_revision` 由范围内节点、能力、绑定的版本号派生（`contracts.ResourceRevision`）。Decision 缓存解析结果，下发控制命令前重新比对 revision，不一致即作废本次计划——保证「规划时看到的目录」与「执行时的目录」一致。

### 当前值不在本服务

功率、SOC 和连接诊断不进 Resource。当前测点值查 Telemetry。`cus.conn_status` 已由 `migrations/resource/000004_drop_cu_conn_status.up.sql` 删除。

### 多租户与乐观锁

所有表带 `tenant_id`，仓储查询按租户隔离；树操作走 `FOR UPDATE` 行锁串行化。修订与乐观锁：`nodes.version` 是单调递增的修订号（参与 `resource_revision` 计算），`cu_capabilities.version`、`points.revision`、`point_safety_constraints.version` 做 CAS 乐观锁，更新冲突返回 `ErrVersionConflict`。
