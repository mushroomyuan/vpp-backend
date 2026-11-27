# vpp-resource

VPP 平台的**资源管理服务**。负责维护 VPP 内部完整的资产层级（Site → Asset → CU → Point），提供资源配置、CU 能力管理、范围解析（ResolveScope）、生命周期管理与批量导入能力。

---

## 目录

- [服务职责](#服务职责)
- [架构设计](#架构设计)
- [数据存储](#数据存储)
- [API 接口](#api-接口)
- [目录结构](#目录结构)
- [依赖组件](#依赖组件)
- [启动方式](#启动方式)
- [关键设计约定](#关键设计约定)

---

## 服务职责

| 职责 | 说明 |
|---|---|
| **资产树管理** | 维护 Site / Asset / CU 树（公共 `nodes` 表）与 Point 指标绑定，支持创建、更新、删除、移动、重命名 |
| **CU 能力管理** | 维护 `cu_capabilities`（capability_id + schema_version + spec + enabled），写入时按 contracts 注册的 schema 校验 |
| **范围解析** | `ResolveScope`（内部 gRPC）：展开 site/asset/cu 范围，按所需能力与指标做成员/排除/预检分类，并输出 `resource_revision` |
| **生命周期管理** | 资源状态流转（active / inactive / decommissioned），变更时发布 Kafka 事件 |
| **批量导入** | 通过异步 ImportWorker 支持大批量 Asset / CU / Point 的后台导入，带进度跟踪、补偿与重试 |
| **事件发布** | 向 `vpp.resource.events` topic 发布资源变更事件（CU 生命周期事件供 gateway 消费） |

本服务**不负责**：外部设备接入协议、连接状态、当前测点值（属于 telemetry 服务）。

---

## 架构设计

服务采用**六边形架构 + CQRS**，对外暴露 **gRPC + HTTP 双协议**（HTTP 由 grpc-gateway 进程内代理 gRPC 实现）。

```
管理端 / 内部服务
      │ HTTP :8082 (grpc-gateway + AuthMiddleware)
      │ gRPC :5002
      ▼
┌─────────────────────────────────────────────────────┐
│                  Inbound Adapters                    │
│   adapter/inbound/grpc/       adapter/inbound/http/  │
│   · Site/Asset/CU/Point CRUD   · gin + grpc-gateway  │
│   · 能力 CRUD / ResolveScope   · AuthMiddleware：     │
│   · 批量导入 & 任务查询            Casdoor userinfo 解析 │
│                                  + 本地 Casbin PDP   │
└───────────────────────┬─────────────────────────────┘
                        │ Command / Query
                        ▼
┌─────────────────────────────────────────────────────┐
│                 Application Layer (CQRS)             │
│   application/command/   application/query/          │
│   application/batch/     (分片写入 / 补偿辅助)         │
│   application/worker/    (ImportWorker + OutboxRelay) │
└──────────┬──────────────────────────────────────────┘
           │ port.XxxRepository / port.OutboxRepository
           ▼
┌──────────────────────┐  ┌───────────────────────────┐
│  adapter/outbound/   │  │   adapter/outbound/kafka  │
│    postgres/         │  │   vpp.resource.events     │
└──────────┬───────────┘  └───────────▲───────────────┘
           ▼                          │ OutboxRelay 轮询发布
┌──────────────────────┐               │
│   infrastructure/    │───────────────┘
│ persistent/postgres/ │  业务写入 + outbox 事件行（同事务）
│  (GORM + Builder)    │
└──────────┬───────────┘
           ▼
     PostgreSQL
```

### 分层依赖规则

```
domain ← application ← adapter ← infrastructure
```

- `domain`：实体、值对象、领域错误、port 接口定义，不依赖任何其他本模块包
- `application`：CQRS handlers + ImportWorker，只依赖 domain
- `adapter`：port 接口的具体实现，依赖 domain + infrastructure
- `infrastructure`：GORM 模型、原始数据库操作、查询构建器，只依赖外部库

### CQRS + Decorator

所有用例 Handler 通过 `decorator.ApplyCommandDecorators` / `ApplyQueryDecorators` 统一注入 tracing 与 metrics，业务代码零感知：

```
Command → ApplyCommandDecorators[tracing + metrics] → xxxHandler.Handle()
Query   → ApplyQueryDecorators[tracing + metrics]   → xxxHandler.Handle()
```

### 鉴权（北向）

HTTP 入口挂 `AuthMiddleware`：`auth.trust-proxy-headers: true`（APISIX 之后推荐）时要求 `X-Userinfo` 头，做租户解析 + 本地 Casbin PDP 鉴权（策略由 Casdoor B1 同步器拉取，启动时可向 Casdoor 注册权限目录）；`false` 时跳过鉴权，仅供本地直连 `:8082` 调试。`ResolveScope` 等内部接口只暴露 gRPC。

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
| `import_jobs` | 批量导入任务（operation/target、状态机、进度计数、结果 JSONB、attempts / max_attempts 重试控制） |
| `resource_event_outbox` | 事务型 outbox：事件行与业务写入同事务落库，由 OutboxRelay 轮询发布到 Kafka（pending / publishing / published，指数退避重试） |

Site / Asset / CU 以 `nodes` 为公共行（统一树结构 + 扩展表 `node_id` 关联）；**Point 不落 nodes**，是独立的绑定表，直接外键关联 asset 与 CU。当前测点值不在本库，由 Telemetry 快照保存。

---

## API 接口

服务通过 gRPC（`:5002`）对外暴露接口，HTTP（`:8082`）由 grpc-gateway 自动代理为 REST。接口定义见 `api/resource/proto/`。

**北向鉴权（推荐经 APISIX）：**

| 路径 | 说明 |
|------|------|
| `http://127.0.0.1:9080/resource/api/tenants/...` | 需 Casdoor Bearer JWT；APISIX OIDC + 应用内租户/RBAC |
| 直连 `:8082` | 本地调试；`config/resource.yaml` → `auth.trust-proxy-headers: false` 时跳过鉴权 |

详见 [`docs/CASDOOR.md`](../../docs/CASDOOR.md)、[`docs/APISIX.md`](../../docs/APISIX.md) §11.6。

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
| `ChangeResourceLifecycle` | 变更资源生命周期状态（active / inactive / decommissioned），触发 Kafka 事件 |
| `GetResourceDetail` | 获取任意节点的通用详情（含树路径信息） |
| `ListChildren` | 获取指定节点的直接子节点列表（支持分页） |
| `GetBreadcrumb` | 获取从根节点到指定节点的完整祖先链（面包屑导航） |
| `ExportResourceTree` | 按最大深度导出以指定节点为根的子树（扁平列表） |

### 范围解析（内部接口）

| 接口 | 说明 |
|---|---|
| `ResolveScope` | **仅 gRPC，无 HTTP 映射**。展开 site/asset/cu 范围：返回可控制成员（含能力 spec、指标绑定、安全约束）、排除项（not_active / missing_capability / capability_disabled）与预检失败（任一激活 CU spec 非法或缺绑定则整个 scope 不可控），并输出 `resource_revision` 供 Decision 做一致性校验 |

### 批量导入

| 接口 | 说明 |
|---|---|
| `SubmitBatchImport` | 提交批量导入任务（proto oneof：Asset / CU / Point 三种），返回 JobID；校验失败的条目同步返回，其余异步处理 |
| `GetJob` | 查询导入任务状态、进度（total / succeeded / failed_count）及结果详情 |
| `RetryJob` | 将失败任务重置为 pending，由 ImportWorker 重新认领执行（受 max_attempts 限制） |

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
│   │                                   #  CUCapability / Job / Node + ResolveSnapshot）
│   └── port/                           # 仓储接口 + 事件发布接口
├── application/
│   ├── command/                        # 写侧用例 Handler（CreateXxx / UpdateXxx / DeleteXxx 等）
│   ├── query/                          # 读侧用例 Handler（GetXxx / ListXxx / ResolveScope 等）
│   ├── batch/                          # 批量写入与失败补偿的共享辅助逻辑
│   ├── worker/                         # ImportWorker（认领循环）
│   │   └── executors/                  # 执行器：import asset/cu/point
│   ├── types/                          # 跨层共享的 DTO（ImportSpec / Item / Payload / 错误）
│   └── app.go                          # Application 组装（Commands / Queries / Workers）
├── adapter/
│   ├── inbound/
│   │   ├── grpc/                       # gRPC 服务实现（各资源 handler + proto 转换）
│   │   └── http/                       # grpc-gateway 挂载 + AuthMiddleware + authz catalog
│   └── outbound/
│       ├── postgres/                   # port.XxxRepository 实现（依赖 infrastructure）
│       └── kafka/                      # port.ResourceEventPublisher 实现
├── infrastructure/
│   └── persistent/postgres/
│       ├── models.go                   # GORM 模型（XxxModel + TableName）
│       ├── db.go                       # Postgres 连接池封装
│       ├── *_repo.go                   # 原始 GORM 操作（无 domain 感知）
│       └── builder/                    # 多表 JOIN 流式查询构建器
└── docs/                               # 架构决策、编码规范、模块上下文等内部文档
```

---

## 依赖组件

| 组件 | 用途 | 默认地址 |
|---|---|---|
| PostgreSQL | 资源树持久化 | `127.0.0.1:5432`，库 `resource` |
| Kafka | 发布 `vpp.resource.events`（lifecycle 事件） | 配置项 `kafka.brokers` |
| Casdoor | authz 策略同步 + 权限目录注册（`auth.trust-proxy-headers: true` 时启用） | 配置项 `resource.auth.authz.casdoor-url` |
| Consul | 未使用（`consul-addr` 默认空；封装留在 `platform/discovery`） | — |
| Jaeger / OTEL | 分布式 tracing | 配置项 `tracing.endpoint` |
| Prometheus | 指标暴露 `/metrics` | `:9091`（代码默认） |

> Kafka 未配置时（`kafka.brokers` 为空）服务正常启动：发布器降级为 log-only（返回成功），OutboxRelay 会照常把事件行标记为 published，不影响 CRUD 功能。
> tracing 未配置时可降级启动。

---

## 启动方式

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

### 最小配置示例

```yaml
resource:
  grpc-addr: ":5002"
  http-addr: ":8082"
  metrics-addr: ":9091"
  service-name: "vpp-resource"
  worker-poll-interval: "5s"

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

# 可选
tracing:
  endpoint: "http://127.0.0.1:4318"
  insecure: true
```

### 优雅停机

服务在收到 `SIGINT` / `SIGTERM` 后按顺序关闭（30s deadline）：

1. gRPC GracefulStop + HTTP Shutdown（停止接收新流量）
2. 排空后台 worker：ImportWorker 停止认领新任务，**在途任务继续跑到完成**（执行跑在与轮询解耦的 context 上）；超过 `worker-shutdown-grace`（默认 20s）未完成才强制中断——被中断的 Job 停留在 `running`，重启后由 stuck 回收（`job-stuck-timeout`，默认 10m）重新认领。OutboxRelay 停轮询后进程会等它退出，避免向已关闭的 Kafka writer 发布
3. Flush Kafka 缓冲消息并关闭 writer
4. 停止 Prometheus metrics server

> 已落 outbox 但未发布的事件行不会丢：重启后 OutboxRelay 会继续投递（含卡在 `publishing` 的行，超过 2 分钟自动回收重领）。

---

## 关键设计约定

### CU UUID = gateway CUCode

resource 服务分配的 **CU UUID 必须作为 gateway `DeviceMapping.CUCode`** 使用。这是 lifecycle sync 的基础：CU 被删除或禁用时，gateway 的 `lifecycle_consumer` 通过 `ResourceID`（= CU UUID）查找并自动 disable 对应 mapping。

### Point 是指标绑定，不是树节点

Point 表达「某 CU 实例绑定了平台标准指标 `metric_id`，外部地址是 X，读写方向是 access_mode」。它不落 `nodes` 表（树操作不管它），有自己的 UUID、`revision` 乐观锁与独立的 `point_safety_constraints` 安全约束表。同一 `(tenant, cu, metric_id)` 与同一 `(tenant, cu, external_address)` 在未删除记录中唯一。

Point 虽在树外，所有权仍跟着树走：`DeleteResource` 删除节点（含 `include_descendants` 子树）时，受影响 CU 绑定的全部 points 会在**同一事务**中级联软删（附 `point.deleted` outbox 事件）；`MoveResource` / `BatchMoveResources` 把 CU 移到别的 Asset 下时会同步更新其 points 的 `asset_id`；`ChangeResourceLifecycle` 把 CU 置为非 `active`（disabled / decommissioned）时，会同事务把其 points 置为 `enabled=false`（附 `point.updated` 事件）——重新激活 CU **不会**自动恢复 points，需显式逐点启用。

### resource_revision：目录一致性锚点

`ResolveScope` 返回的 `resource_revision` 由范围内节点、能力、绑定的版本号派生（`contracts.ResourceRevision`）。Decision 缓存解析结果，下发控制命令前重新比对 revision，不一致即作废本次计划——保证「规划时看到的目录」与「执行时的目录」一致。

### ImportWorker：单 goroutine + DB 行级锁

ImportWorker 使用 `SELECT FOR UPDATE SKIP LOCKED` 从 `import_jobs` 表认领任务，保证多节点部署下同一任务只被一个 worker 执行，无需 Redis 分布式锁。Worker 主循环是单 goroutine，不在 `processNext` 内部开新 goroutine。执行器按 `(operation, target)` 注册到 ExecutorRegistry，当前只有 `import+asset/cu/point` 三种（原 `delete+point` 预注册执行器已移除，Point 清理由 `DeleteResource` 同步级联承担）。

停机排空：任务执行与轮询 ctx 解耦，停机只停止认领新任务，在途任务给到 `worker-shutdown-grace`（默认 20s）跑到完成，超时才 `Interrupt` 强制取消；被中断的 Job 留在 `running`，超过 `job-stuck-timeout`（默认 10m）后由其它实例回收重跑，可自愈。

### 当前值不在本服务

功率、SOC 和连接诊断不进 Resource。当前测点值查 Telemetry。`cus.conn_status` 已由 `migrations/resource/000004_drop_cu_conn_status.up.sql` 删除。

### 事件发布走事务型 outbox

资源事件**不在业务事务里直接发 Kafka**。Command handler（以及 ImportWorker 的任务完成路径）把事件行写入 `resource_event_outbox` 表——与业务写入**同一个数据库事务**，因此「库改了但事件丢了」在提交层面不可能发生。进程内的 OutboxRelay（单 goroutine，默认 1s 轮询，可配 `outbox-poll-interval` / `outbox-batch-size`）用 `FOR UPDATE SKIP LOCKED` 批量认领 pending 行，发布成功后标记 `published`；发布失败按指数退避（上限约 4 分钟）重试并记录 `last_error`；卡在 `publishing` 超过 2 分钟的行会被自动回收重领（relay 崩溃恢复）。

语义从 best-effort 变为 **at-least-once**：极端情况下（发布成功但标记失败、回收重领）消费者可能收到重复事件，消费方需保持幂等。

### Kafka 事件为非对称设计

```
CU 删除 / 禁用  → 发布 Kafka 事件 → gateway 自动 disable mapping   ✅
CU 创建        → 不发布自动关联事件                                  ✅ 有意设计
```

创建 mapping 需要 `ExternalSystem` 和 `ExternalID`，这些信息在 CU 创建时未知，因此 Onboarding 流程由管理端**显式调用** `resource.CreateCU` + `gateway.CreateMapping` 两步完成，两个服务互不感知。

### 多租户与乐观锁

所有表带 `tenant_id`，仓储查询按租户隔离；树操作走 `FOR UPDATE` 行锁串行化。修订与乐观锁：`nodes.version` 是单调递增的修订号（参与 `resource_revision` 计算），`cu_capabilities.version`、`points.revision`、`point_safety_constraints.version` 做 CAS 乐观锁，更新冲突返回 `ErrVersionConflict`。
