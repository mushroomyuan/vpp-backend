# vpp-telemetry

VPP 平台的**时序遥测服务**。接收已归一到内部身份（`TenantID + CUCode`）的量测数据，持久化到时序库，维护每台 CU 的实时快照，并向 Kafka 发布 canonical SOE（离散变位、质量异常、陈旧与恢复）。

本服务只认 `(TenantID, CUCode)`，不查 Resource 目录、不做外部设备 ID 映射（由 Gateway 完成后再调用）。**当前测点值的权威源是本服务的快照**，Decision 的实时状态判断与 Forecast 的历史聚合均依赖本服务。

---

## 目录

- [服务职责](#服务职责)
- [核心模型与契约](#核心模型与契约)
- [架构设计](#架构设计)
- [与其它服务的关系](#与其它服务的关系)
- [写入链路与失败语义](#写入链路与失败语义)
- [快照与 SOE 状态机](#快照与-soe-状态机)
- [查询链路](#查询链路)
- [数据存储](#数据存储)
- [API 接口](#api-接口)
- [目录结构](#目录结构)
- [依赖组件](#依赖组件)
- [已知限制与设计取舍](#已知限制与设计取舍)

---

## 服务职责

| 职责 | 说明 |
|---|---|
| **遥测写入** | 校验 canonical 指标并将 `GOOD` 样本写入 TimescaleDB 超表；更新 Redis 实时快照；按状态迁移向 Kafka 发布 SOE |
| **原始查询** | 按租户 / CU / 可选指标 / 时间范围查询历史原始记录（窗口 ≤ 30 天） |
| **实时快照** | 提供单 CU、显式 CU 列表批量、租户全量三种实时状态读取（数据源为 Redis） |
| **聚合查询** | 对历史数据做参数化降采样（`AVG` / `MAX` / `MIN` / `SUM` / `COUNT` / `LAST`），步长由调用方指定（窗口 ≤ 30 天） |
| **SOE 发布** | 向 `vpp.soe.events` 发布 `discrete_change` / `quality_bad` / `quality_uncertain` / `stale` / `recovery` 五类状态迁移事实 |

---

## 核心模型与契约

- **Canonical 指标约束**：所有写入与查询入口通过 `contracts.RequireNumericMetricID` 校验——只接受已在 `api/contracts` 注册且 `ValueKind == float64` 的标准指标 ID，拒绝厂商原始点名；`bool` / `int` / `enum` 指标尚未进入本服务。
- **质量语义（IEC 60870-5 / OPC-UA）**：样本质量分为 `GOOD` / `BAD` / `UNCERTAIN`。`BAD` 与 `UNCERTAIN` 样本不写入 TimescaleDB 历史表，但会覆盖 Redis 快照对应指标并触发 SOE，避免旧的 `GOOD` 值掩盖当前故障。
- **两类 Stale 区分**：
  - **CU 级心跳陈旧（`Snapshot.Stale`）**：基于 `Snapshot.UpdatedAt`，默认阈值 5 分钟（可通过查询参数 `StaleAgeSeconds` 覆盖）。
  - **单指标样本陈旧（SOE `stale`）**：基于 `MetricState.ObservedAt`，由 `metric-stale-age` 控制（默认 90s），采用懒检测。

---

## 架构设计

服务采用**六边形架构 + CQRS**，对外提供 **gRPC + HTTP 双协议**（HTTP 由进程内 grpc-gateway 代理，仅暴露读接口，屏蔽写入路径）。内部严格遵循 `domain ← application ← adapter` 依赖方向。

```mermaid
flowchart TB
    subgraph Callers["调用方"]
        GW["vpp-gateway<br/>（唯一常规写入方）"]
        DEC["vpp-decision<br/>（批量快照）"]
        FC["vpp-forecast<br/>（历史聚合）"]
        USER["管理端 / 用户<br/>（北向 HTTP 读）"]
    end

    subgraph Svc["vpp-telemetry"]
        GRPC["gRPC :5003<br/>ServiceAuth 拦截器<br/>（服务 token + 方法白名单）"]
        HTTP["HTTP :8090（grpc-gateway）<br/>ginauth（用户 JWT + 租户绑定 + Casbin）<br/>仅读接口，屏蔽 :ingest"]

        subgraph App["Application（CQRS + decorator）"]
            CMD["Command: IngestTelemetry<br/>（可选令牌桶限流）"]
            QRY["Queries: QueryTelemetry · GetSnapshot<br/>GetSnapshots · GetFleetSnapshot<br/>QueryAggregation（部分可选限流）"]
        end

        subgraph Dom["Domain"]
            MODEL["TelemetryRecord · Metric<br/>Snapshot · SOEEvent · AggregationQuery"]
            APPLY["Snapshot.Apply<br/>质量迁移 · 陈旧检测 · 离散变位"]
        end

        subgraph Out["Outbound Adapters"]
            TS["timescaledb<br/>TelemetryStore + AggregationStore"]
            RD["redis<br/>SnapshotStore"]
            KF["kafka<br/>EventPublisher（async, acks=all）"]
        end
    end

    TSDB[("TimescaleDB<br/>库 telemetry")]
    REDIS[("Redis db=1<br/>CU 快照 v2")]
    KAFKA[("Kafka<br/>vpp.soe.events")]
    ALARM["vpp-alarm"]

    GW -->|"gRPC IngestTelemetry"| GRPC
    DEC -->|"gRPC GetSnapshots"| GRPC
    FC -->|"gRPC QueryAggregation"| GRPC
    USER -->|"HTTP GET /api/tenants/..."| HTTP
    HTTP -->|进程内调用| GRPC

    GRPC --> CMD
    GRPC --> QRY
    CMD --> MODEL
    QRY --> MODEL
    MODEL --> APPLY

    CMD -->|SaveBatch| TS
    CMD -->|Find / Save| RD
    CMD -->|PublishSOE| KF
    QRY -->|Query / Agg| TS
    QRY -->|Find / FindByCUs / FindAll| RD

    TS --> TSDB
    RD --> REDIS
    KF --> KAFKA
    KAFKA -.->|消费 SOE| ALARM
```

### 鉴权、限流与横切

- **东西向（gRPC `:5003`）**：通过 `grpcauth.ServiceAuthUnaryServerInterceptor` 校验服务 token 并按方法白名单放行（默认配置：`IngestTelemetry` ← `vpp-gateway-svc`、`GetSnapshots` ← `vpp-decision-svc`、`QueryAggregation` ← `vpp-forecast-svc`）。gRPC Reflection 仅用于本地调试，不经 APISIX 暴露。
- **南北向（HTTP `:8090`）**：通过 `ginauth` 校验用户 JWT、校验路径 `TenantID` 与身份租户一致，并由本地 Casbin PDP 鉴权（权限目录：`telemetry:telemetry`、`telemetry:snapshots`、`telemetry:aggregation` 均仅注册 `read`）。`IngestTelemetry` 对应的 `:ingest` 路由在 HTTP 网关层直接返回 `404`。
- **限流与装饰器**：所有 Command / Query 统一经 `platform/decorator` 包装 logging / metrics / tracing；逐 RPC 令牌桶限流默认关闭，支持对 `ingest`、`query-aggregation`、`get-fleet-snapshot` 单独开启（`GetSnapshots` 属于 Decision 热路径，不设限流）。

---

## 与其它服务的关系

```mermaid
flowchart LR
    Sim["vpp-simulator"] -->|遥测| GW["vpp-gateway"]
    EMS["EMS / 外部系统"] -->|遥测| GW
    GW -->|"gRPC IngestTelemetry"| Tel["vpp-telemetry"]
    Dec["vpp-decision"] -->|"gRPC GetSnapshots"| Tel
    Fc["vpp-forecast"] -->|"gRPC QueryAggregation"| Tel
    Admin["管理端"] -->|"HTTP 读接口"| Tel
    Tel -.->|"Kafka vpp.soe.events"| Alarm["vpp-alarm"]
```

| 服务 | 关系 |
|---|---|
| **Gateway** | 唯一常规写入方；完成外部地址 → `CUCode`、原始值 → canonical 值转换后调用 `IngestTelemetry` |
| **Resource** | 不直连；双方通过 `CUCode`（= Resource CU UUID）与 canonical `metric_id` 对齐身份 |
| **Decision** | 按显式 CU 列表与指标列表调用 `GetSnapshots`，自行依据每指标的 `Quality` 与 `ObservedAt` 判断可用性 |
| **Forecast** | 按时间窗调用 `QueryAggregation` 获取降采样历史序列 |
| **Alarm** | 消费 `vpp.soe.events`（schema v2），按 SOE `kind` 分别开单、合单与恢复 |
| **Dispatch / Simulator** | 不直接调用本服务；控制效果通过遥测数据闭环体现 |

---

## 写入链路与失败语义

一次 `IngestTelemetry` 对应**一台 CU + 一个时间戳 + N 个指标**（服务端无多 CU 批量写 RPC，由 Gateway 按 CU 循环调用）。

```mermaid
sequenceDiagram
    autonumber
    participant GW as vpp-gateway
    participant API as gRPC IngestTelemetry
    participant APP as IngestTelemetryHandler
    participant TS as TimescaleDB
    participant RD as Redis
    participant KF as Kafka

    GW->>API: TenantID, CUCode, Timestamp, Metrics[]
    API->>APP: 归一化缺省枚举/时间戳，构造 Command
    APP->>APP: 领域校验 + canonical float64 指标校验
    APP->>TS: SaveBatch（仅 GOOD 样本，ON CONFLICT DO NOTHING）
    alt TimescaleDB 失败
        TS-->>APP: error
        APP-->>GW: 整次请求失败（可安全重试）
    else TimescaleDB 成功
        APP->>RD: Find(tenant, cu)
        alt Redis 读失败或 key 不存在
            RD-->>APP: 空快照基线（读失败记 Error 日志 + 指标）
        end
        APP->>APP: Snapshot.Apply → 更新状态 + 生成 SOE 列表
        APP->>RD: Save(SET 整文档，TTL=0)
        Note over APP,RD: 写失败仅记 Error 日志 + 指标，不回滚
        APP->>KF: PublishSOE（异步 writer，best-effort）
        Note over APP,KF: 错误忽略，无 outbox 补偿
        APP-->>GW: SOECount
    end
```

### 失败语义（刻意不对称）

| 落点 | 失败行为 | 设计理由 |
|---|---|---|
| **TimescaleDB `SaveBatch`** | **硬门槛**：整次请求失败，调用方可重试 | 历史数据不能静默丢失；`ON CONFLICT DO NOTHING` 保证重试幂等 |
| **Redis `Find`** | 记 Error 日志与失败指标，按空快照继续 | 数据已落库，若返回错误触发重试会对旧基线重复判定 SOE |
| **Redis `Save`** | 记 Error 日志与失败指标，继续发布 SOE 并返回成功 | 避免重试导致重复发布同一批 SOE；快照滞后至下一次成功上报 |
| **Kafka `PublishSOE`** | 异步发送，不回滚前序写入；同步错误记录 Error 日志与失败指标 | 不让 Kafka 延迟阻塞写入热路径；异步错误经 writer ErrorLogger 输出，无 outbox 补偿 |

> **缺省值归一化**：`converter.go` 将缺省 `Type` 归一化为 `ANALOG`，缺省 `Quality` 归一化为 `GOOD`，缺省 `Timestamp` 取服务端当前时间。

---

## 快照与 SOE 状态机

`Snapshot` 是每 CU 一份的当前值文档，按 `metric_id` 独立保存 `Value / ObservedAt / Quality`。

```mermaid
flowchart LR
    START["首次样本<br/>（无上一笔）"] --> G["GOOD"]
    G -->|"DISCRETE 且值变化<br/>且间隔 ≤ staleAge"| DC["discrete_change"]
    G -->|"质量变为 BAD"| BAD["BAD / quality_bad"]
    G -->|"质量变为 UNCERTAIN"| UNC["UNCERTAIN / quality_uncertain"]
    BAD -->|"重复 BAD"| NO["不发事件"]
    UNC -->|"重复 UNCERTAIN"| NO
    BAD -->|"回到 GOOD"| REC["recovery"]
    UNC -->|"回到 GOOD"| REC
    G -->|"下一笔间隔 > staleAge<br/>（懒检测）"| ST["stale<br/>（描述上一笔观测）"]
    ST -->|"本次 GOOD"| REC
    ST -->|"本次 BAD"| BAD
    ST -->|"本次 UNCERTAIN"| UNC
```

### 状态迁移规则（`domain/model/snapshot.go`）

- **乱序与重复保护**：若某指标到达的样本时间戳不晚于其已有 `ObservedAt`，跳过该指标的快照覆盖与 SOE 判定（历史仍正常落库）；`Snapshot.UpdatedAt` 仅单调递增。
- **全量覆盖**：任意更新的样本（含 `BAD` / `UNCERTAIN`）均直接覆盖该指标的上一状态，不保留旧 `GOOD` 值。
- **懒检测陈旧**：无后台定时扫描。仅当该指标收到下一笔样本且与上一笔 `ObservedAt` 间隔超过 `metric-stale-age`（默认 90s）时，针对**上一笔观测**发出 `stale` 事件。
- **跨陈旧间隔后的恢复**：跨过 `staleAge` 后本次为 `GOOD` → 发 `recovery`，**不再**发 `discrete_change`；本次为 `BAD` / `UNCERTAIN` → 发对应质量事件。
- **去重与边界**：重复 `BAD` 或重复 `UNCERTAIN` 不重复发事件；`staleAge <= 0` 关闭间隔检测；上一笔 `ObservedAt` 为零值时不判陈旧；`Snapshot.UpdatedAt` 始终推进至本次记录时间戳。

### SOE 事件类型

契约定义在 `internal/platform/event/telemetry/`，wire 格式为扁平 JSON（非 `event.Envelope`），固定 `schema_version="v2"`，分区键 `tenant_id:cu_code` 保证同 CU 有序：

| `kind` | 触发条件 | 关键字段说明 |
|---|---|---|
| `discrete_change` | `DISCRETE` 指标；前后均 `GOOD`；值变化；间隔 ≤ `staleAge` | 携带 `value` 与 `previous_value` |
| `quality_bad` | 进入 `BAD`（重复 `BAD` 不发） | `quality="BAD"`，`value` 为当前值 |
| `quality_uncertain` | 进入 `UNCERTAIN`（重复 `UNCERTAIN` 不发） | `quality="UNCERTAIN"`，`value` 为当前值 |
| `stale` | 与上一笔间隔 > `staleAge`（懒检测） | `observed_at` / `quality` / `value` 描述**上一笔**观测，`previous_value` 为空 |
| `recovery` | 从 `BAD` / `UNCERTAIN` 回到 `GOOD`，或跨 `staleAge` 后收到 `GOOD` | `quality="GOOD"`，`previous_value` 为上一笔值 |

---

## 查询链路

```mermaid
flowchart LR
    QT["QueryTelemetry"] -->|"≤ 30 天；按 (ts, cu) 重组记录"| TS[("TimescaleDB<br/>telemetry_records")]
    QA["QueryAggregation"] -->|"≤ 30 天；time_bucket(step)"| TS
    GS["GetSnapshot"] -->|"GET 单 key"| RD[("Redis db=1")]
    GSS["GetSnapshots"] -->|"MGET（CU ≤ 1000, metric ≤ 32）"| RD
    GFS["GetFleetSnapshot"] -->|"SCAN + 批量 MGET"| RD
```

| 查询用例 | 数据源 | 约束与行为说明 |
|---|---|---|
| `QueryTelemetry` | TimescaleDB | 窗口 ≤ 30 天；`MetricID` 可省略（返回该 CU 全部指标）；`[StartTime, EndTime)` 左闭右开；单次上限 100,000 窄表行；窄表行按 `(ts, cu_code)` 重组 |
| `QueryAggregation` | TimescaleDB | 窗口 ≤ 30 天；`StepSeconds`（≥ 1s）与 `Functions` 必填；单次上限 10,000 个 bucket；直接对 `telemetry_records` 执行 `time_bucket`，无连续聚合刷新延迟 |
| `GetSnapshot` | Redis | 单 CU 当前快照；无记录返回 `NOT_FOUND`；`Stale` 默认按 5 分钟计算 |
| `GetSnapshots` | Redis | 显式 CU（≤ 1000）与指标（≤ 32）批量查询；缺失 CU 省略，返回顺序与请求一致，仅含请求且存在的指标 |
| `GetFleetSnapshot` | Redis | 租户下全量 CU 快照；内部 `SCAN` 后按批 `MGET`，无分页 |

---

## 数据存储

### TimescaleDB（库 `telemetry`）

由 `timescaledb.ApplySchema()` 在服务启动时幂等建表（若检测到遗留 `metric_name` 列则直接 `DROP` 重建）：

| 对象 | 结构与说明 |
|---|---|
| `telemetry_records` | 窄表超表（`chunk_time_interval = 1 day`），列：`ts` / `tenant_id` / `cu_code` / `metric_id` / `metric_type` / `value`，主键 `(ts, tenant_id, cu_code, metric_id)`，索引 `idx_telemetry_cu (tenant_id, cu_code, ts DESC)`。仅写入 `GOOD` 样本；默认配置 90 天 `add_retention_policy`（可配置 `timescaledb.retention-days`，设 `0` 关闭） |

### Redis（快照，db=1）

| 项 | 说明 |
|---|---|
| Key | `tenant:{tenantID}:cu:{cuCode}:snapshot:v2`（`v2` 与历史 `map[string]float64` 负载隔离，无双读） |
| Value | `model.Snapshot` 序列化 JSON |
| TTL | `0`（永不过期）；Redis 数据丢失后不会从 TimescaleDB 回填，待下次上报恢复 |

### Kafka（SOE 出站）

| 项 | 说明 |
|---|---|
| Topic | `vpp.soe.events`（常量定义在 `internal/platform/event/telemetry/topic.go`） |
| Producer | 共享 `platform/kafka.NewWriter`：`Async=true`、`RequiredAcks=RequireAll`、`Balancer=Hash`（key 为 `tenant_id:cu_code`）、`AllowAutoTopicCreation` 默认 `false` |
| 降级 | `kafka.brokers` 为空时在 `dev/local/test/ci` 降级为 no-op（仅 Debug 日志并丢弃事件）；非开发/测试环境启动校验直接失败 |

---

## API 接口

服务同时暴露 gRPC（`:5003`）与 HTTP（`:8090`），proto 定义见 `api/telemetry/proto/`。

| RPC | HTTP 路由（`:8090`） | 类型 | 说明 |
|---|---|---|---|
| `IngestTelemetry` | *仅 gRPC（HTTP 屏蔽返回 404）* | Write | 单 CU 单时间戳批量指标上报，返回生成的 `SOECount` |
| `QueryTelemetry` | `GET /api/tenants/{TenantID}/cus/{CUCode}/telemetry` | Read | 查询原始历史记录（`MetricID` 可选，窗口 ≤ 30 天） |
| `GetSnapshot` | `GET /api/tenants/{TenantID}/cus/{CUCode}/snapshot` | Read | 查询单 CU 实时快照（无快照返回 `NOT_FOUND`） |
| `GetSnapshots` | `GET /api/tenants/{TenantID}/snapshots:batch` | Read | 按显式 CU 列表 + 指标列表批量查询实时快照 |
| `GetFleetSnapshot` | `GET /api/tenants/{TenantID}/snapshots` | Read | 查询租户下全量 CU 实时快照 |
| `QueryAggregation` | `GET /api/tenants/{TenantID}/cus/{CUCode}/aggregation` | Read | 按指定步长与聚合函数查询降采样历史数据（窗口 ≤ 30 天） |

---

## 目录结构

```
internal/telemetry/
├── cmd/main.go                         # 可执行入口（thin main）
├── app.go                              # cobra + viper 配置加载
├── run.go                              # 日志、tracing、Consul（可选）初始化与启动
├── server.go                           # 依赖装配（DB/Redis/Kafka/Auth/gRPC/HTTP）与 errgroup 生命周期
├── config/config.go                    # Options → Config（应用级配置与限流器构建）
├── options/options.go                  # YAML/Env Options 定义与校验
├── data/
│   └── telemetry-authz-snapshot.json   # 本地 Casbin 策略快照（降级兜底）
├── domain/
│   ├── errors.go                       # 领域哨兵错误（ErrSnapshotNotFound / ErrRecordNotFound）
│   ├── model/                          # TelemetryRecord · Metric · Snapshot · SOEEvent ·
│   │                                   #  AggregationQuery · QueryCondition
│   └── port/                           # TelemetryRepository · SnapshotRepository ·
│                                       #  AggregationRepository · EventPublisher
├── application/
│   ├── app.go                          # Application 组装（1 Command + 5 Queries + 限流/装饰器）
│   ├── types/errors.go                 # 应用层错误（ErrQueryRangeExceeded）
│   ├── command/                        # IngestTelemetry 用例
│   └── query/                          # QueryTelemetry · GetSnapshot · GetSnapshots ·
│                                       #  GetFleetSnapshot · QueryAggregation · SnapshotView
└── adapter/
    ├── inbound/
    │   ├── grpc/                       # TelemetryService gRPC 实现、proto 转换与错误映射
    │   └── http/                       # grpc-gateway 挂载（屏蔽 :ingest）、ginauth 中间件、Casbin catalog
    └── outbound/
        ├── timescaledb/                # pgxpool、启动 DDL、原始读写与 time_bucket 聚合
        ├── redis/                      # SnapshotStore（GET / MGET / SCAN，v2 key）
        └── kafka/                      # SOE schema v2 异步发布器
```

---

## 依赖组件

| 组件 | 用途 | 默认地址 |
|---|---|---|
| TimescaleDB（PostgreSQL 16 + TimescaleDB） | 原始时序超表与聚合查询 | `127.0.0.1:5432`，库 `telemetry` |
| Redis | CU 实时快照存储（`db=1`） | `127.0.0.1:6379` |
| Kafka | 发布 `vpp.soe.events` | `kafka.brokers`（空 = 降级丢弃） |
| Casdoor | 用户 JWT JWKS、服务 token JWKS 与 Casbin 策略同步（`auth.mode=enforce` 时启用） | `telemetry.auth.idp` / `telemetry.auth.authz.casdoor.url` |
| Jaeger / OTEL | 分布式 tracing（可选） | `tracing.endpoint` |
| Prometheus | 指标暴露 `/metrics` | `:9103` |

> tracing 未配置时可降级启动；Kafka 未配置 `brokers` 时仅允许在 `dev/local/test/ci` 降级启动（非开发/测试环境直接拒绝启动）；TimescaleDB 与 Redis 为强依赖，连接失败直接中止启动。

---

## 已知限制与设计取舍

| 项 | 说明 |
|---|---|
| **多副本快照并发** | 单实例内已通过按 CU 分片锁串行化「读 → Apply → 写」，但跨副本尚无 Redis Lua / CAS 协调 |
| **SOE 无补偿** | 异步 best-effort 发布，无 outbox 与失败重试；Kafka 不可用时事件丢失 |
| **快照不可重建** | Redis 丢失后不从 TimescaleDB 回填，`GetSnapshot` 返回 `NOT_FOUND` 直到下一次上报 |
| **历史仅含 `GOOD`** | `BAD` / `UNCERTAIN` 不写入 `telemetry_records`，历史查询无法回溯质量故障期间的数值 |
| **仅支持 `float64` 指标** | `bool` / `int` / `enum` 尚未接入写入与快照 |
