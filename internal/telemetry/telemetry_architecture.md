# Telemetry 内部：一条上报怎么变成时序、快照与 SOE

> 与根目录 [`architecture.md`](../../architecture.md)（全局架构）互补：本文只画 **vpp-telemetry 服务内部**的结构与数据流。
> 对照代码：`internal/telemetry/`。接口细节见 [`README.md`](./README.md)，能力与边界见 [`OVERVIEW.md`](./OVERVIEW.md)。
>
> 图例：实线 = 当前生效路径；虚线 = 未装配或已废弃路径。

## 一、服务内部全景

Telemetry 只有一条写入链路（**Ingest**）和五条读取链路（**原始查询 / 单 CU 快照 / 批量快照 / 租户全量快照 / 聚合查询**）。
写入链路同时落三个地方：**TimescaleDB（历史）、Redis（当前值）、Kafka（SOE）**。三者失败语义不同，这是理解本服务的关键。

```mermaid
flowchart TB
    subgraph Callers["调用方"]
        GW["vpp-gateway<br/>唯一常规写入方"]
        DEC["vpp-decision<br/>按 CU 列表取快照"]
        FC["vpp-forecast<br/>按时间窗取聚合"]
        ADMIN["管理端 / 算法<br/>原始查询 / 快照查询"]
    end

    subgraph Svc["vpp-telemetry 服务内部"]
        PEP["gRPC 拦截器链<br/>tracing · logging · metrics<br/>可选 Path C PEP（仅读 RPC）"]
        API["telemetrypb.TelemetryService<br/>gRPC :5003"]

        subgraph App["Application（CQRS + decorator）"]
            CMD["IngestTelemetry<br/>（可选令牌桶限流）"]
            QRY["QueryTelemetry · GetSnapshot<br/>GetSnapshots · GetFleetSnapshot<br/>QueryAggregation"]
            POLICY["应用层策略<br/>30 天窗口 · CU≤1000 · metric≤32<br/>快照 stale 默认 5m"]
        end

        subgraph Dom["Domain（不依赖基础设施）"]
            MODEL["TelemetryRecord / Metric<br/>Snapshot / MetricState<br/>SOEEvent / AggregationQuery"]
            APPLY["Snapshot.Apply<br/>质量迁移 · 陈旧检测 · 离散变位"]
            CONTRACT["contracts.RequireNumericMetricID<br/>只接受已注册的 float64 指标"]
        end

        subgraph Out["Outbound Adapters"]
            TS["timescaledb<br/>TelemetryStore + AggregationStore"]
            RD["redis<br/>SnapshotStore"]
            KF["kafka<br/>EventPublisher（async）"]
            LEGACY["influxdb<br/>同 port 的遗留实现<br/>未装配"]
        end

        TSDB[("TimescaleDB / 库 telemetry<br/>telemetry_records 超表<br/>telemetry_15m 连续聚合")]
        REDIS[("Redis db=1<br/>tenant:T:cu:C:snapshot:v2")]
        TOPIC[("Kafka<br/>vpp.soe.events")]
    end

    ALARM["vpp-alarm"]

    GW -->|IngestTelemetry| PEP
    DEC -->|GetSnapshots| PEP
    FC -->|QueryAggregation| PEP
    ADMIN -->|QueryTelemetry / Snapshot| PEP
    PEP --> API
    API --> CMD
    API --> QRY

    CMD --> POLICY
    QRY --> POLICY
    CMD --> MODEL
    QRY --> MODEL
    MODEL --> APPLY
    MODEL --> CONTRACT

    CMD -->|SaveBatch| TS
    CMD -->|Find / Save| RD
    CMD -->|PublishSOE| KF
    QRY -->|Query / QueryAgg| TS
    QRY -->|Find / FindAll / FindByCUs| RD

    TS --> TSDB
    RD --> REDIS
    KF --> TOPIC
    TOPIC -->|消费 SOE| ALARM
    TS -.->|同 port，未装配| LEGACY
```

**分层规则**（与 resource / dispatch 一致）：

```
domain ← application ← adapter ← infrastructure
```

- `domain`：模型、快照状态迁移、查询值对象、port 接口，不 import 任何 adapter。
- `application`：用例编排、应用层策略（窗口上限、批量上限）、装饰器与限流，只依赖 domain port。
- `adapter/inbound/grpc`：proto ↔ application 的转换与错误映射。
- `adapter/outbound/*`：port 的具体实现；`timescaledb` 同时承担 infrastructure 职责（pgxpool、DDL）。

## 二、写入链路：一次 Ingest 做了什么

一次 `IngestTelemetry` = **一台 CU + 一个时间戳 + N 个指标**。调用方（gateway）按 CU 循环调用；服务端没有多 CU 批量写 RPC。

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
    API->>APP: 转成 command（缺 Timestamp 时取服务端 now）
    APP->>APP: 领域校验 + canonical metric 校验

    APP->>TS: SaveBatch（只写 GOOD；pgx.Batch；ON CONFLICT DO NOTHING）
    alt TimescaleDB 写入失败
        TS-->>APP: error
        APP-->>GW: 整次失败（调用方可重试）
    else 写入成功
        APP->>RD: Find(tenant, cu)
        alt Redis 读失败 / key 不存在
            RD-->>APP: 空基线（只记日志）
        end
        APP->>APP: Snapshot.Apply → 更新每指标状态 + 生成 SOE 列表
        APP->>RD: Save(SET 整个 JSON，无 TTL)
        Note over APP,RD: 写失败只记 Error 日志，不回滚、不重试
        APP->>KF: PublishSOE（best-effort，异步 writer）
        Note over APP,KF: 返回 nil 不代表已送达；写失败被忽略
        APP-->>GW: SOECount
    end
```

### 失败语义（刻意不对称）

| 步骤 | 失败时的行为 | 理由 |
|---|---|---|
| TimescaleDB `SaveBatch` | **硬门槛**：整次请求失败，调用方可重试 | 历史数据不能静默丢；`ON CONFLICT DO NOTHING` 让重试幂等 |
| Redis `Find` | 当空快照继续（跳过本次 SOE 判定） | 已落库，返回错误会触发重试并对旧基线重复判定 |
| Redis `Save` | 记 Error 日志后继续，仍发布 SOE、仍返回成功 | 记录已持久化；重试会重复发布同一批 SOE |
| Kafka `PublishSOE` | 完全忽略错误，异步发送 | 下游最终一致；不让 Kafka 延迟阻塞写入 |

> 结论：**只有历史写入是强一致门槛；快照和 SOE 都是尽力而为**。丢失的快照要等下一笔上报才恢复，丢失的 SOE 没有补偿路径。

### 写入前的过滤

- **只接受 canonical metric**：`contracts.ParseMetricID` + 注册表校验，且 `ValueKind` 必须是 `float64`。厂商点名（如 `power_kw`）会被拒绝。
- **只把 GOOD 样本写进 TimescaleDB**：`recordsToInsertRows` 过滤 `BAD` / `UNCERTAIN`；但快照会保留这些样本及其质量。
- 枚举缺省值会被归一化：`Type` 缺省 → `ANALOG`，`Quality` 缺省 → `GOOD`（见 `converter.go`）。

## 三、快照与 SOE：当前值怎么维护

`Snapshot` 是每 CU 一份的当前值文档，不是时序数据的副本。每个 metric 独立保存 `Value / ObservedAt / Quality`：

```json
{
  "TenantID": "tenant-001",
  "CUCode": "cu-001",
  "Metrics": {
    "energy_storage.state_of_charge.v1": {
      "MetricID": "energy_storage.state_of_charge.v1",
      "Value": 62.5,
      "ObservedAt": "2026-11-24T07:30:00Z",
      "Quality": "GOOD"
    }
  },
  "UpdatedAt": "2026-11-24T07:30:00Z"
}
```

Redis key：`tenant:{tenantID}:cu:{cuCode}:snapshot:v2`，TTL = 0（永不过期）。`v2` 后缀用于与旧的 `map[string]float64` 负载切割，旧 key 不双读、不回填。

### 状态迁移与 SOE 触发

```mermaid
flowchart LR
    START["首次样本<br/>（无上一笔）"] --> G["GOOD"]
    G -->|"DISCRETE 且值变化<br/>且间隔 ≤ staleAge"| DC["discrete_change"]
    G -->|"质量变为 BAD"| BAD["BAD / quality_bad"]
    G -->|"质量变为 UNCERTAIN"| UNC["UNCERTAIN / quality_uncertain"]
    BAD -->|"重复 BAD"| NO["不再发事件"]
    UNC -->|"重复 UNCERTAIN"| NO
    BAD -->|"回到 GOOD"| REC["recovery"]
    UNC -->|"回到 GOOD"| REC
    G -->|"下一笔间隔 > staleAge<br/>（懒检测）"| ST["stale<br/>描述上一笔观测"]
    ST -->|"本次 GOOD"| REC
    ST -->|"本次 BAD"| BAD
    ST -->|"本次 UNCERTAIN"| UNC
```

规则细节（`domain/model/snapshot.go`）：

- **任何样本都覆盖旧状态**，包括 BAD / UNCERTAIN；旧 GOOD 值不会留在快照里冒充当前健康。
- **陈旧是懒检测**：没有后台扫描线程。只有当前 metric 来了下一笔样本、且与上一笔的间隔超过 `metric-stale-age`（默认 90s）时，才对**上一笔**发 `stale`。
- 跨过 stale 间隔后：本次 GOOD → `recovery`（**不**再发 `discrete_change`）；本次 BAD / UNCERTAIN → 对应质量事件。
- 重复 BAD / 重复 UNCERTAIN 不重复发事件。
- `staleAge <= 0` 关闭间隔检测；`ObservedAt` 为零值时不判陈旧（年龄未知）。
- `UpdatedAt` 总是推进到本笔样本时间，即使整批都没有 GOOD 样本。

### SOE 的五种 kind

| kind | 触发条件 | 关键字段 |
|---|---|---|
| `discrete_change` | `DISCRETE`；前后都是 GOOD；值变化；间隔 ≤ staleAge | `value`、`previous_value` |
| `quality_bad` | 进入 BAD（重复 BAD 不发） | `quality=BAD`、`value` |
| `quality_uncertain` | 进入 UNCERTAIN（重复 UNCERTAIN 不发） | `quality=UNCERTAIN`、`value` |
| `stale` | 下一笔样本与上一笔间隔 > staleAge，描述**上一笔** | `observed_at` = 上一笔时间 |
| `recovery` | 从 BAD / UNCERTAIN 回到 GOOD，或 stale 间隔后来了 GOOD | `quality=GOOD` |

wire 格式是 **扁平 JSON，schema v2**（`platform/event/telemetry`），没有 `Envelope`：

```json
{
  "schema_version": "v2",
  "tenant_id": "tenant-001",
  "cu_code": "cu-001",
  "metric_id": "electrical.active_power.v1",
  "kind": "stale",
  "quality": "GOOD",
  "value": 125.5,
  "previous_value": 120.0,
  "observed_at": "2026-11-24T07:28:00Z"
}
```

分区键是 `tenant_id:cu_code`，保证同一 CU 的事件有序；`SchemaVersion` 固定 `v2`，alarm 不双读 v1。

## 四、查询链路

```mermaid
flowchart LR
    subgraph RPC["读 RPC"]
        QT["QueryTelemetry"]
        GS["GetSnapshot"]
        GSS["GetSnapshots"]
        GFS["GetFleetSnapshot"]
        QA["QueryAggregation"]
    end

    subgraph App["应用层"]
        QCOND["QueryCondition<br/>租户 + CU + 可选 metric + 时间窗"]
        AGG["AggregationQuery<br/>step + functions"]
    end

    TS[("telemetry_records<br/>超表（原始样本）")]
    RD[("Redis 快照<br/>db=1")]

    QT --> QCOND -->|"≤ 30 天；按 (ts, cu) 重组记录"| TS
    QA --> AGG -->|"time_bucket(step)；≤ 30 天"| TS
    GS -->|"GET 单 key"| RD
    GSS -->|"MGET 显式 CU 列表"| RD
    GFS -->|"SCAN 租户 pattern + 逐个 GET"| RD
```

| RPC | 数据源 | 上限 / 语义 |
|---|---|---|
| `QueryTelemetry` | TimescaleDB | 时间窗 ≤ 30 天；`MetricID` 可选；按 `(timestamp, cu_code)` 把窄表行重组成 `TelemetryRecord` |
| `GetSnapshot` | Redis | 单 CU；key 不存在 → `NOT_FOUND`；`Stale` 默认按 5 分钟判断 |
| `GetSnapshots` | Redis | 显式 CU 列表（≤ 1000）+ metric 列表（≤ 32）；`MGET`；缺失的 CU 直接省略；只返回请求且存在的 metric |
| `GetFleetSnapshot` | Redis | 租户下全部 CU；`SCAN` + 逐个 `GET`；无分页 |
| `QueryAggregation` | TimescaleDB | 时间窗 ≤ 30 天；`step` 由调用方指定；函数 `AVG/MAX/MIN/SUM/COUNT/LAST`，窗口内无样本时对应字段为空 |

**快照的 `stale` 与单指标的 `stale` 是两件事**：

- `Snapshot.Stale`：CU 级心跳，看 `UpdatedAt`，默认阈值 5 分钟（可被请求里的 `StaleAgeSeconds` 覆盖）。
- SOE 的 `stale` / Decision 的 `telemetry-stale-age`：单指标样本级，看 `MetricState.ObservedAt`，默认 90s。

## 五、存储布局

### TimescaleDB（库 `telemetry`）

```sql
-- 窄表：一行一个指标样本。只在服务启动时幂等创建。
telemetry_records (
    ts          TIMESTAMPTZ      NOT NULL,
    tenant_id   TEXT             NOT NULL,
    cu_code     TEXT             NOT NULL,
    metric_id   TEXT             NOT NULL,   -- canonical ID
    metric_type TEXT             NOT NULL,   -- ANALOG / DISCRETE
    value       DOUBLE PRECISION NOT NULL,
    PRIMARY KEY (ts, tenant_id, cu_code, metric_id)
)
-- hypertable，chunk_time_interval = 1 day
-- 索引：(tenant_id, cu_code, ts DESC)
-- 写入：INSERT ... ON CONFLICT DO NOTHING；只写 GOOD 样本

-- 15 分钟连续聚合，启动时创建并每 5 分钟刷新；当前查询路径没有使用它。
telemetry_15m (
    bucket, tenant_id, cu_code, metric_id,
    avg, max, min, sum, count, last
)
```

启动时 `ApplySchema` 会检测旧 `metric_name` 列；存在则**直接 DROP 掉 `telemetry_15m` 和 `telemetry_records` 重建**（无迁移、无回填）。

### Redis（db=1）

| 项 | 值 |
|---|---|
| key | `tenant:{tenantID}:cu:{cuCode}:snapshot:v2` |
| value | 整个 `Snapshot` 的 JSON（字段名是 Go 默认 PascalCase） |
| TTL | 0（永不过期） |
| 写入 | 每次成功 Ingest 后整文档 `SET`，覆盖旧值 |
| 读取 | `Find`（单 key）/ `FindByCUs`（`MGET`）/ `FindAll`（`SCAN`） |

### Kafka

| 项 | 值 |
|---|---|
| topic | `vpp.soe.events` |
| payload | 扁平 `SOEPayload`，`schema_version=v2` |
| key | `tenant_id:cu_code` |
| 生产者 | segmentio/kafka-go，`Async=true`、`AllowAutoTopicCreation=true` |
| 降级 | `kafka.brokers` 为空 → log-only，事件丢弃，进程仍可启动 |

## 六、鉴权、限流与横切

- **读 RPC 才有用户 PEP**：`QueryTelemetry` / `GetSnapshot` / `GetSnapshots` / `GetFleetSnapshot` / `QueryAggregation` 映射到 Casbin catalog（`telemetry:telemetry` / `telemetry:snapshots` / `telemetry:aggregation` 的 `read`）。
- **`IngestTelemetry` 是机器通道**：`SkipUserAuth` 直接绕过 PEP，靠网络边界（gateway → telemetry）保护。
- PEP 与 authz syncer 只在 `telemetry.auth.trust-proxy-headers=true` 时装配；默认 false，本地直连 `:5003` 不做鉴权。经 APISIX 时走 `:9081` 的 Path C OIDC（`x-userinfo`）。
- **限流是逐 RPC 的令牌桶，默认全关**：只覆盖 `ingest`、`query-aggregation`、`get-fleet-snapshot` 三个入口；`GetSnapshots`（Decision 热路径）不在限流范围内。
- **横切**：所有 Command/Query 统一套 `decorator` 的 logging / metrics / tracing；`server.go` 用 errgroup 拉起 gRPC、metrics、authz syncer 和信号处理，30s 优雅退出。
- **没有 HTTP 入口**：proto 里有完整的 grpc-gateway 注解，但服务只注册 gRPC；注解目前不产生任何监听端口。

## 七、与其它服务的边界

```mermaid
flowchart LR
    GW["vpp-gateway"] -->|"IngestTelemetry<br/>（机器通道，唯一常规写入方）"| Tel["vpp-telemetry"]
    Sim["vpp-simulator"] -->|"遥测经 gateway 上行"| GW
    EMS["EMS / 外部系统"] -->|"遥测经 gateway 上行"| GW
    Dec["vpp-decision"] -->|"GetSnapshots<br/>按 CU + metric 取当前值"| Tel
    Fc["vpp-forecast"] -->|"QueryAggregation<br/>按时间窗取历史"| Tel
    Admin["管理端 / 算法"] -->|"QueryTelemetry / 快照查询"| Tel
    Tel -.->|"vpp.soe.events（唯一出站）"| Alarm["vpp-alarm"]
```

| 服务 | 关系 |
|---|---|
| **Gateway** | 唯一常规写入方；完成外部地址 → `CUCode`、原始值 → canonical 值之后再 Ingest |
| **Resource** | 不直连；身份约定共享 `CUCode`，Telemetry 不查资源树 |
| **Decision** | 按显式 CU 列表 + metric 列表调 `GetSnapshots`；质量与观测时间随每个 metric 返回 |
| **Forecast** | 调 `QueryAggregation`（AVG + LAST）；不查 Resource |
| **Alarm** | 唯一消费者：schema v2 SOE，按 kind 分别开单/合单 |
| **Dispatch / Simulator** | 不直接读写本服务；控制闭环通过遥测数据间接体现 |

## 八、代码地图

| 路径 | 角色 |
|---|---|
| `server.go` | 组装根：metrics → TimescaleDB pool + `ApplySchema` → Redis → Kafka → Application → gRPC；errgroup 生命周期 |
| `application/app.go` | CQRS 组装：1 个 Command + 5 个 Query，装饰器与限流在这里注入 |
| `application/command/ingest_telemetry.go` | 写入用例：校验 → SaveBatch → Find/Apply/Save 快照 → PublishSOE |
| `application/query/*.go` | 读用例与 read model（`SnapshotView`、`MetricStateView`）；30 天策略在 `query_telemetry.go` / `query_aggregation.go` |
| `domain/model/snapshot.go` | 快照状态迁移与 SOE 判定的唯一实现 |
| `domain/model/metric.go` | canonical metric 校验（只接受 float64）与质量枚举 |
| `adapter/inbound/grpc/` | proto 转换、错误码映射、PEP bypass、Casbin catalog |
| `adapter/outbound/timescaledb/` | 原始写入/查询、参数化 `time_bucket` 聚合、启动 DDL |
| `adapter/outbound/redis/` | 快照 JSON 存取、`MGET`、`SCAN`、key 版本 v2 |
| `adapter/outbound/kafka/` | SOE schema v2 序列化、按 CU 哈希分区、异步 producer |
| `adapter/outbound/influxdb/` | 同一 port 的另一个实现，**未被任何 wiring 引用**（含 `go.mod` 依赖） |

## 九、已知限制（当前实现的事实）

- **单副本假设**：快照是「读整文档 → 改 → 写整文档」，没有 CAS / 事务 / 分区协调；多副本或同 CU 并发上报会互相覆盖。
- **无 retention**：`telemetry_records` 只建超表，没有 `add_retention_policy`。
- **SOE 无补偿**：异步发送、错误忽略，没有 outbox / 重试。
- **快照不可重建**：Redis 丢失后不会从 TimescaleDB 回填，`GetSnapshot` 会 `NOT_FOUND`，直到该 CU 下一次上报。
- **无 HTTP 北向**：proto 注解存在，但服务未挂 grpc-gateway。
- **只支持 float64 指标**：`bool / int / enum` 尚未进入 ingest 与快照。
- **聚合不使用连续聚合视图**：`telemetry_15m` 只建不用，实际查询走原始表的 `time_bucket`。
