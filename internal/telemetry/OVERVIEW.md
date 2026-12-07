# vpp-telemetry

## 服务定位

Telemetry 是时序遥测服务：接收已归一到内部身份（`TenantID + CUCode`）的量测数据，写入时序库，维护每台 CU 的实时快照，并发布 canonical SOE（离散变位、质量、陈旧、恢复）。

只认 `(TenantID, CUCode)`，不查 Resource、不做外部 ID 映射（由 Gateway 完成后再调用本服务）。**当前测点值的权威源是本服务的快照**，Decision 的实时状态判断也走这里。

## 功能特点

### 1. 写入：三个落点，三种失败语义

一次 `IngestTelemetry` = 一台 CU + 一个时间戳 + N 个指标，同时更新三处：

```
Ingest
  → TimescaleDB（历史，硬门槛）
  → Redis 快照（当前值，尽力而为）
  → Kafka SOE（状态迁移事实，best-effort）
```

| 落点 | 失败时 | 说明 |
|---|---|---|
| TimescaleDB | 整次请求失败，调用方可重试 | 历史不能静默丢；`ON CONFLICT DO NOTHING` 保证重试幂等 |
| Redis 读 | 当空快照继续 | 已落库，返回错误会导致重试并对旧基线重复判定 |
| Redis 写 | 记 Error 日志后继续 | 快照会滞后到下一次成功上报，但不回滚历史 |
| Kafka | 忽略错误 | 异步 producer；Kafka 不可用时会丢事件，没有 outbox 补偿 |

### 2. 只接受 canonical metric，当前只支持 float64

`contracts.RequireNumericMetricID` 同时校验：ID 已注册、格式合法、`ValueKind == float64`。厂商点名（`power_kw` 之类）在入口就被拒绝。`bool / int / enum` 指标尚未进入 ingest 与快照。

### 3. 快照按 metric 保存质量与观测时间

`Snapshot.Metrics` 是 `map[metric_id]MetricState`，每个 metric 独立保存 `Value / ObservedAt / Quality`。**任何新样本都覆盖旧状态**，包括 BAD / UNCERTAIN；旧 GOOD 值不会留在快照里冒充当前健康。

### 4. 陈旧是懒检测，不是后台扫描

没有定时扫描线程。只有当前 metric 来了下一笔样本、且与上一笔间隔超过 `metric-stale-age`（默认 90s）时，才对**上一笔**发 `stale`。跨过间隔后本次 GOOD 发 `recovery`，且**不**补发 `discrete_change`。

### 5. SOE 是状态迁移事实，不是原始副本

五种 kind：`discrete_change`、`quality_bad`、`quality_uncertain`、`stale`、`recovery`。wire 格式是扁平 JSON、`schema_version=v2`、canonical `metric_id`，按 `tenant_id:cu_code` 哈希分区保证同 CU 有序。告警服务按 kind 分别开单/合单。

### 6. 查询分三类：历史、当前、聚合

- 历史：`QueryTelemetry`（原始窄表行重组成记录）
- 当前：`GetSnapshot`（单 CU）/ `GetSnapshots`（显式 CU + metric 批量）/ `GetFleetSnapshot`（租户全量）
- 聚合：`QueryAggregation`（`time_bucket` + AVG/MAX/MIN/SUM/COUNT/LAST，步长由调用方指定）

历史上限 30 天；批量快照上限 1000 CU / 32 metric。快照的 `Stale` 是 CU 级心跳（默认 5 分钟），与单指标 `ObservedAt` 的 90s 陈旧判定是两件事。

### 7. 鉴权与限流：读 RPC 走 PEP，Ingest 是机器通道

- 读 RPC 映射到本地 Casbin（`telemetry:telemetry` / `telemetry:snapshots` / `telemetry:aggregation` 的 `read`）。
- `IngestTelemetry` 通过 `SkipUserAuth` 绕过用户 PEP，依赖 gateway → telemetry 的网络边界。
- gRPC 入站只做服务 token 校验；用户读走 HTTP，由 `auth.mode` 控制 JWT 验签 + 本地 Casbin。`auth.mode: off` 时本地直连不做鉴权。
- 逐 RPC 令牌桶限流默认全关，且只覆盖 `ingest`、`query-aggregation`、`get-fleet-snapshot`。

### 8. 只有 gRPC，没有 HTTP 入口

proto 里保留了完整的 grpc-gateway 注解，但服务只注册 gRPC `:5003`；HTTP 注解目前不产生监听端口。北向读 RPC 走 APISIX `:9081` 的 Path C OIDC。

## 架构概览

```mermaid
flowchart TB
    subgraph Upstream["上游"]
        GW["vpp-gateway<br/>（唯一常规写入方）"]
    end

    subgraph Telemetry["vpp-telemetry"]
        GRPC["gRPC :5003<br/>Ingest · Query · Snapshot ×3 · Agg"]
        App["Application（CQRS）<br/>1 Command + 5 Queries<br/>decorator + 可选限流"]
        Dom["Domain<br/>Record · Snapshot · SOE · Metric<br/>Snapshot.Apply 状态迁移"]
        TS[("TimescaleDB<br/>telemetry_records 超表")]
        Redis[("Redis db=1<br/>CU 快照 v2")]
        Pub["SOE Publisher<br/>schema v2"]
    end

    subgraph Downstream["下游"]
        Kafka[("Kafka<br/>vpp.soe.events")]
        Alarm["vpp-alarm"]
        Readers["Decision / Forecast / 管理端"]
    end

    GW -->|IngestTelemetry| GRPC
    Readers -->|Query / Snapshot / Aggregation| GRPC
    GRPC --> App
    App --> Dom
    App -->|SaveBatch| TS
    App -->|Find / Save| Redis
    App -->|PublishSOE| Pub
    Pub --> Kafka
    Kafka --> Alarm
```

更细的分层、写入时序、SOE 状态机与查询路径见 [`telemetry_architecture.md`](./telemetry_architecture.md)。

## 与其它服务的关系

```mermaid
flowchart LR
    Sim[Simulator] -->|遥测| GW[Gateway]
    EMS[EMS] -->|遥测| GW
    GW -->|IngestTelemetry| Tel[Telemetry]
    Dec[Decision] -->|GetSnapshots| Tel
    Fc[Forecast] -->|QueryAggregation| Tel
    Tel -.->|soe.events| Alarm[Alarm]
```

| 服务 | 关系 |
|---|---|
| **Gateway** | 唯一常规写入方；完成外部→`CUCode`、原始值→canonical 值后再 Ingest |
| **Resource** | 不直连；身份约定共享 `CUCode` |
| **Decision** | 按显式 CU + metric 列表调用 `GetSnapshots`；质量与观测时间随每个 metric 返回 |
| **Forecast** | 按时间窗调用 `QueryAggregation`（AVG + LAST）；不查 Resource |
| **Alarm** | 消费 schema v2 SOE：离散变位、质量、陈旧、恢复各自合单 |
| **Dispatch / Simulator** | 不直接读写本服务；控制闭环靠遥测数据间接体现 |

## 已知限制 / 设计取舍

- **单副本假设**：快照是「读整文档 → 改 → 写整文档」，没有 CAS/事务；同 CU 并发上报或多副本会互相覆盖。
- **SOE 无补偿**：异步发送、错误忽略，没有 outbox / 重试；Kafka 短暂不可用会丢事件。
- **快照不可重建**：Redis 丢失后不会从 TimescaleDB 回填，直到该 CU 下一次上报。
- **无 retention**：`telemetry_records` 只建超表，没有 `add_retention_policy`。
- **时序只存 GOOD 样本**：BAD / UNCERTAIN 只进快照和 SOE，原始历史里没有它们的值。
- **聚合不使用连续聚合视图**：`telemetry_15m` 只建不用，查询直接对原始表做 `time_bucket`。
- **无 HTTP 北向**：proto 注解存在，但未挂 grpc-gateway。

## 文档索引

- [`README.md`](./README.md)：接口、配置、启动与联调命令。
- [`telemetry_architecture.md`](./telemetry_architecture.md)：服务内部架构图与数据流。
