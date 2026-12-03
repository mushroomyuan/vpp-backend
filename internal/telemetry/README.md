# vpp-telemetry

VPP 平台的**时序遥测服务**。接收控制单元（CU）上报的实时量测，持久化到时序库，维护每台 CU 的实时快照，并发布 canonical SOE（离散变位、质量、陈旧、恢复）。

- **写入入口**：gRPC `IngestTelemetry`（常规唯一写入方是 `vpp-gateway`）
- **读取入口**：gRPC `QueryTelemetry` / `GetSnapshot` / `GetSnapshots` / `GetFleetSnapshot` / `QueryAggregation`
- **出站**：Kafka `vpp.soe.events`（schema v2）
- **不做**：资产树、外部设备 ID 映射、控制下发（分别属于 Resource / Gateway / Dispatch）

---

## 目录

- [服务职责](#服务职责)
- [架构设计](#架构设计)
- [写入流程与失败语义](#写入流程与失败语义)
- [数据存储](#数据存储)
- [API 接口](#api-接口)
- [鉴权与限流](#鉴权与限流)
- [目录结构](#目录结构)
- [依赖组件](#依赖组件)
- [启动方式](#启动方式)
- [功能测试](#功能测试)
- [当前开发进度](#当前开发进度)
- [已知限制](#已知限制)

---

## 服务职责

| 职责 | 说明 |
|---|---|
| **写入路径** | 校验并写入 TimescaleDB 超表；更新 Redis 实时快照；按状态迁移发布 SOE 到 Kafka |
| **原始查询** | 按租户 / CU / 指标 / 时间范围查询历史原始记录（窗口 ≤ 30 天） |
| **实时快照** | 单 CU、显式 CU 列表批量、租户全量三种读法（来自 Redis） |
| **聚合查询** | 对历史数据做参数化降采样（AVG/MAX/MIN/SUM/COUNT/LAST），步长由调用方指定（窗口 ≤ 30 天） |
| **SOE** | 发布 `discrete_change` / `quality_bad` / `quality_uncertain` / `stale` / `recovery` 五类状态事实 |

---

## 架构设计

服务采用**六边形架构 + CQRS**，只有 gRPC 一个入站协议；内部按 `domain ← application ← adapter ← infrastructure` 分层。

```
调用方（gateway / decision / forecast / 管理端）
      │ gRPC :5003
      ▼
┌─────────────────────────────────────────────────────────────┐
│ Inbound Adapter  adapter/inbound/grpc/                       │
│   · telemetrypb.TelemetryService 实现                        │
│   · proto ↔ command/query 转换、错误码映射                    │
│   · 可选 Path C PEP（仅读 RPC）+ Ingest 机器通道 bypass       │
└────────────────────────────┬────────────────────────────────┘
                             │ Command / Query
┌────────────────────────────▼────────────────────────────────┐
│ Application  application/                                    │
│   Command：IngestTelemetry                                    │
│   Query：QueryTelemetry / GetSnapshot / GetSnapshots          │
│          GetFleetSnapshot / QueryAggregation                  │
│   策略：30 天窗口、批量上限、可选逐 RPC 限流                  │
└──────┬───────────────────────────────────────────────────────┘
       │ port
┌──────▼───────────────────────────────────────────────────────┐
│ Domain  domain/                                               │
│   model：TelemetryRecord · Metric · Snapshot · SOEEvent      │
│   service：Snapshot.Apply（质量迁移 / 陈旧 / 离散变位）        │
│   port：TelemetryRepository · SnapshotRepository              │
│         AggregationRepository · EventPublisher                │
└──────┬───────────────────────────────────────────────────────┘
       │ implements
┌──────▼───────────────────────────────────────────────────────┐
│ Outbound Adapters  adapter/outbound/                          │
│   timescaledb/ → TelemetryRepository + AggregationRepository  │
│   redis/       → SnapshotRepository                          │
│   kafka/       → EventPublisher                              │
│   influxdb/    → 同一 port 的遗留实现，未装配（dead code）     │
└───────────────────────────────────────────────────────────────┘
```

更细的内部全景、写入时序、SOE 状态机与查询路径见 [`telemetry_architecture.md`](./telemetry_architecture.md)。

---

## 写入流程与失败语义

一次 `IngestTelemetry` = **一台 CU + 一个时间戳 + N 个指标**。服务端没有多 CU 批量写 RPC，gateway 按 CU 循环调用。

```
[1] 构建并验证 TelemetryRecord
      · tenant_id / cu_code / timestamp / metrics 非空
      · 每个 metric 必须是已注册的 canonical ID 且 ValueKind=float64
[2] SaveBatch → TimescaleDB（硬门槛；只写 GOOD 样本；ON CONFLICT DO NOTHING）
[3] Find Snapshot ← Redis（读失败按空快照继续）
[4] Snapshot.Apply → 更新每指标状态 + 生成 SOE 列表
[5] Save Snapshot → Redis（写失败只记日志，不回滚）
[6] PublishSOE → Kafka（best-effort，异步）
```

| 步骤 | 失败时 | 结果 |
|---|---|---|
| TimescaleDB 写入 | 整次请求失败 | 调用方可重试；`ON CONFLICT` 保证重试幂等 |
| Redis 读 | 用空基线继续 | 可能漏掉一轮 SOE 判定，下一次上报恢复一致 |
| Redis 写 | Error 日志后继续 | 历史与 SOE 照常，快照滞后到下一次成功上报 |
| Kafka 发布 | 忽略错误 | SOE 可能丢失，没有补偿/outbox |

> 枚举缺省值会被归一化：`Type` 缺省 → `ANALOG`，`Quality` 缺省 → `GOOD`。时间戳缺省时取服务端 `now`。

---

## 数据存储

### TimescaleDB — 时序超表（库 `telemetry`）

```sql
-- 窄表：一行一个指标样本
telemetry_records (
    ts          TIMESTAMPTZ      NOT NULL,
    tenant_id   TEXT             NOT NULL,
    cu_code     TEXT             NOT NULL,
    metric_id   TEXT             NOT NULL,  -- canonical ID
    metric_type TEXT             NOT NULL,  -- ANALOG / DISCRETE
    value       DOUBLE PRECISION NOT NULL,
    PRIMARY KEY (ts, tenant_id, cu_code, metric_id)
)
-- hypertable，chunk_time_interval = 1 day
-- 索引：(tenant_id, cu_code, ts DESC)
```

- **只写 GOOD 样本**：`BAD` / `UNCERTAIN` 会被写入层过滤；它们只体现在快照和 SOE 里，历史查询看不到。
- Schema 在启动时由 `ApplySchema()` 幂等创建；如果检测到旧 `metric_name` 列，会 **DROP 表/视图重建**（无迁移、无回填）。
- 另有 `telemetry_15m` 连续聚合（15 分钟、每 5 分钟刷新），但**当前查询路径没有使用它**；聚合查询直接对原始表做 `time_bucket`。
- **没有 retention policy**，历史数据不会自动清理。

### Redis — 实时快照（db=1）

```
KEY:   tenant:{tenantID}:cu:{cuCode}:snapshot:v2
VALUE: Snapshot JSON（Metrics 是 map[metric_id]{Value, ObservedAt, Quality}）
TTL:   0（永不过期）
```

- `v2` 后缀用于与旧的 `map[string]float64` 负载切割；旧 key 不双读、不回填。
- 每次成功 Ingest 后覆盖整个文档；读取支持 `GET` / `MGET` / `SCAN`。
- 快照不会从 TimescaleDB 重建：Redis 丢 key 后，`GetSnapshot` 会 `NOT_FOUND`，直到该 CU 下一次上报。

### Kafka — SOE

| 项 | 值 |
|---|---|
| topic | `vpp.soe.events` |
| payload | 扁平 JSON，`schema_version=v2`，canonical `metric_id` |
| key | `tenant_id:cu_code`（同 CU 有序） |
| 降级 | `kafka.brokers` 为空 → 只打日志并丢弃，进程仍可启动 |

五种 kind 的触发条件见 [`OVERVIEW.md`](./OVERVIEW.md) 或 [`telemetry_architecture.md`](./telemetry_architecture.md)。

---

## API 接口

gRPC `:5003`，proto 在 `api/telemetry/proto/`。

| RPC | 类型 | 数据源 | 说明 |
|---|---|---|---|
| `IngestTelemetry` | Write | TimescaleDB + Redis + Kafka | 一台 CU 一个采样周期的全部指标 |
| `QueryTelemetry` | Read | TimescaleDB | 原始历史记录；窗口 ≤ 30 天；`MetricID` 可省略 |
| `GetSnapshot` | Read | Redis | 单 CU 当前状态；无快照返回 `NOT_FOUND` |
| `GetSnapshots` | Read | Redis | 显式 CU 列表（≤ 1000）+ metric 列表（≤ 32）；缺失 CU 省略 |
| `GetFleetSnapshot` | Read | Redis | 租户下全部 CU；`SCAN` + 逐个 `GET` |
| `QueryAggregation` | Read | TimescaleDB | 参数化 `time_bucket`；窗口 ≤ 30 天 |

proto 同时声明了 HTTP 路由（grpc-gateway 注解），但**服务没有注册 HTTP 入口**，这些注解目前不生效：

| HTTP 路由（未启用） | 对应 RPC |
|---|---|
| `POST /api/tenants/{TenantID}/cus/{CUCode}/telemetry:ingest` | IngestTelemetry |
| `GET /api/tenants/{TenantID}/cus/{CUCode}/telemetry` | QueryTelemetry |
| `GET /api/tenants/{TenantID}/cus/{CUCode}/snapshot` | GetSnapshot |
| `GET /api/tenants/{TenantID}/snapshots:batch` | GetSnapshots |
| `GET /api/tenants/{TenantID}/snapshots` | GetFleetSnapshot |
| `GET /api/tenants/{TenantID}/cus/{CUCode}/aggregation` | QueryAggregation |

---

## 鉴权与限流

- `telemetry.auth.trust-proxy-headers=true` 时装配 gRPC PEP：读 RPC 要求 `x-userinfo` + 本地 Casbin；`IngestTelemetry` 通过 `SkipUserAuth` 走机器通道。
- 默认 `false`：本地直连 `:5003` 不做鉴权（仅供调试）。经 APISIX 时走 `:9081` 的 Path C OIDC。
- Casbin catalog：
  - `QueryTelemetry` → `telemetry:telemetry` / `read`
  - `GetSnapshot` / `GetSnapshots` / `GetFleetSnapshot` → `telemetry:snapshots` / `read`
  - `QueryAggregation` → `telemetry:aggregation` / `read`
- 限流是逐 RPC 令牌桶，默认全关；目前只支持 `ingest`、`query-aggregation`、`get-fleet-snapshot` 三个入口（`GetSnapshots` 不在限流范围）。

---

## 目录结构

```
internal/telemetry/
├── cmd/main.go                     # 进程入口
├── app.go                          # cobra + viper 配置加载
├── run.go                          # tracing / discovery / 启动
├── server.go                       # 组装根：依赖接线 + errgroup 生命周期
├── config/config.go                # 应用级配置
├── options/options.go              # YAML → Options
├── application/
│   ├── app.go                      # Application：1 Command + 5 Queries
│   ├── command/ingest_telemetry.go
│   ├── query/
│   │   ├── query_telemetry.go
│   │   ├── get_snapshot.go
│   │   ├── get_snapshots.go
│   │   ├── get_fleet_snapshot.go
│   │   ├── query_aggregation.go
│   │   └── views.go                # SnapshotView / MetricStateView
│   └── types/errors.go             # ErrQueryRangeExceeded
├── domain/
│   ├── errors.go
│   ├── model/
│   │   ├── telemetry_record.go
│   │   ├── metric.go
│   │   ├── snapshot.go             # Apply：质量 / 陈旧 / 离散变位
│   │   ├── soe_event.go
│   │   ├── aggregation.go
│   │   └── query_condition.go
│   └── port/
│       ├── telemetry_repository.go
│       ├── snapshot_repository.go
│       ├── aggregation_repository.go
│       └── event_publisher.go
└── adapter/
    ├── inbound/grpc/
    │   ├── server.go
    │   ├── handlers.go
    │   ├── converter.go
    │   ├── catalog.go              # Casbin catalog
    │   ├── authz_catalog.go
    │   └── auth_bypass.go          # Ingest 机器通道
    └── outbound/
        ├── timescaledb/            # 原始写入/查询 + 聚合 + DDL（激活）
        ├── redis/                  # 快照存取（激活）
        ├── kafka/                  # SOE 发布（激活）
        └── influxdb/               # 遗留实现，未装配
```

---

## 依赖组件

| 组件 | 用途 | 默认地址 |
|---|---|---|
| TimescaleDB（`timescale/timescaledb:latest-pg16`） | 时序原始记录 + 连续聚合 | `127.0.0.1:5432`，库 `telemetry` |
| Redis 7 | CU 实时快照（db=1） | `127.0.0.1:6379` |
| Kafka | SOE 事件发布 | `127.0.0.1:9092`，topic `vpp.soe.events` |
| Casdoor（可选） | `trust-proxy-headers=true` 时的 JWT / Casbin 策略源 | `127.0.0.1:8000` |
| Jaeger OTLP | Tracing（可选） | `127.0.0.1:4318` |
| Prometheus | `/metrics` | `:9103` |

---

## 启动方式

### 1. 基础设施

```bash
make infra-up     # Postgres/TimescaleDB + Redis + Kafka + Jaeger + Prometheus + Loki/Grafana
```

`migrations/initdb/30-telemetry-db.sh` 会创建 `telemetry` 库并启用 TimescaleDB 扩展；表结构由服务启动时 `ApplySchema()` 创建。

### 2. 配置文件

完整配置见 [`config/telemetry.yaml`](../../config/telemetry.yaml)，关键字段：

```yaml
telemetry:
  service-name: telemetry
  grpc-addr: 127.0.0.1:5003
  metrics-addr: 127.0.0.1:9103
  consul-addr: ""              # 空 = 不注册 Consul，走 K8s Service DNS
  metric-stale-age: 90s        # 单指标“陈旧”间隔
  auth:
    trust-proxy-headers: false # 本地直连调试；经 APISIX 时置 true
    authz:
      casdoor-url: http://127.0.0.1:8000
      # …见配置文件
  rate-limit:                  # 逐 RPC 令牌桶，默认全关
    ingest:        { enabled: false, rps: 200, burst: 400 }
    query-aggregation: { enabled: false, rps: 50, burst: 100 }
    get-fleet-snapshot: { enabled: false, rps: 50, burst: 100 }

timescaledb:
  host: 127.0.0.1
  port: 5432
  dbname: telemetry
  user: postgres
  password: postgres123

redis:
  addr: 127.0.0.1:6379
  db: 1

kafka:
  brokers: [127.0.0.1:9092]
  topic: vpp.soe.events
```

### 3. 启动服务

```bash
make run-telemetry
# 或
cd internal/telemetry
go run ./cmd/main.go -c ../../config/telemetry.yaml
```

启动日志特征：

```
metrics server listening on 127.0.0.1:9103
timescaledb pool connected to 127.0.0.1:5432/telemetry
timescaledb schema verified
redis client connected to 127.0.0.1:6379 (db=1)
kafka: SOE publisher connected to [127.0.0.1:9092], topic=vpp.soe.events
gRPC server listening on 127.0.0.1:5003
```

---

## 功能测试

使用 [`grpcurl`](https://github.com/fullstorydev/grpcurl)：

```bash
go install github.com/fullstorydev/grpcurl/cmd/grpcurl@latest
grpcurl -plaintext 127.0.0.1:5003 list telemetrypb.TelemetryService
```

> 当前契约注册表只接受 4 个 canonical 指标：`electrical.active_power.v1`、`electrical.reactive_power.v1`、`electrical.active_power_setpoint.v1`、`energy_storage.state_of_charge.v1`。旧的 `power_kw` / `voltage_v` 之类会被判 `InvalidArgument`。

### 1. IngestTelemetry — 写入 GOOD 样本

```bash
grpcurl -plaintext -d '{
  "TenantID":  "tenant-001",
  "CUCode":    "cu-001",
  "Timestamp": "2026-11-24T08:00:00Z",
  "Metrics": [
    {"MetricID": "electrical.active_power.v1",            "Value": 125.5},
    {"MetricID": "energy_storage.state_of_charge.v1",     "Value": 62.5}
  ]
}' 127.0.0.1:5003 telemetrypb.TelemetryService/IngestTelemetry
```

预期：`{"SOECount": 0}`（首次写入没有“上一笔”，不发事件）。

### 2. 验证 SOE — 质量故障与恢复

把有功改为 BAD：

```bash
grpcurl -plaintext -d '{
  "TenantID":  "tenant-001",
  "CUCode":    "cu-001",
  "Timestamp": "2026-11-24T08:00:30Z",
  "Metrics": [
    {"MetricID": "electrical.active_power.v1", "Value": 125.5, "Quality": "QUALITY_STATUS_BAD"},
    {"MetricID": "energy_storage.state_of_charge.v1", "Value": 62.5}
  ]
}' 127.0.0.1:5003 telemetrypb.TelemetryService/IngestTelemetry
```

预期：`{"SOECount": 1}`（`quality_bad`）。注意 BAD 样本**不会**写进 TimescaleDB。

再把有功改回 GOOD：

```bash
grpcurl -plaintext -d '{
  "TenantID":  "tenant-001",
  "CUCode":    "cu-001",
  "Timestamp": "2026-11-24T08:01:00Z",
  "Metrics": [
    {"MetricID": "electrical.active_power.v1", "Value": 125.0}
  ]
}' 127.0.0.1:5003 telemetrypb.TelemetryService/IngestTelemetry
```

预期：`{"SOECount": 1}`（`recovery`）。

> `discrete_change` 需要把一个指标按 `METRIC_TYPE_DISCRETE` 上报，并且前后两笔都是 GOOD、值发生变化。当前契约注册表里的 4 个指标都是连续量；生产上应先补一个离散量 metric 契约再验证。

### 3. QueryTelemetry — 原始历史

```bash
grpcurl -plaintext -d '{
  "TenantID":   "tenant-001",
  "CUCode":     "cu-001",
  "MetricID":   "electrical.active_power.v1",
  "StartTime":  "2026-11-24T00:00:00Z",
  "EndTime":    "2026-11-24T23:59:59Z"
}' 127.0.0.1:5003 telemetrypb.TelemetryService/QueryTelemetry
```

`MetricID` 可省略（返回该 CU 所有指标）；`EndTime` 是开区间（`ts < end`）；窗口超过 30 天返回 `InvalidArgument`。

### 4. GetSnapshot — 单 CU 当前状态

```bash
grpcurl -plaintext -d '{
  "TenantID": "tenant-001",
  "CUCode":   "cu-001"
}' 127.0.0.1:5003 telemetrypb.TelemetryService/GetSnapshot
```

响应里的 `Metrics` 是数组，每个元素含 `MetricID / DoubleValue / ObservedAt / Quality`；`Stale` 是 CU 级心跳（默认 5 分钟），单指标新鲜度看各自的 `ObservedAt`。

### 5. GetSnapshots — 显式批量

```bash
grpcurl -plaintext -d '{
  "TenantID": "tenant-001",
  "CUCodes":  ["cu-001", "cu-002"],
  "MetricIDs": ["electrical.active_power.v1"],
  "StaleAgeSeconds": 300
}' 127.0.0.1:5003 telemetrypb.TelemetryService/GetSnapshots
```

不存在的 CU 会被省略；返回顺序跟随请求 CU 顺序。

### 6. GetFleetSnapshot — 租户全量

```bash
grpcurl -plaintext -d '{"TenantID": "tenant-001"}' \
  127.0.0.1:5003 telemetrypb.TelemetryService/GetFleetSnapshot
```

### 7. QueryAggregation — 降采样

```bash
grpcurl -plaintext -d '{
  "TenantID":    "tenant-001",
  "CUCode":      "cu-001",
  "MetricID":    "electrical.active_power.v1",
  "StartTime":   "2026-11-24T00:00:00Z",
  "EndTime":     "2026-11-24T23:59:59Z",
  "StepSeconds": 900,
  "Functions":   ["AGG_FUNCTION_AVG", "AGG_FUNCTION_MAX", "AGG_FUNCTION_LAST"]
}' 127.0.0.1:5003 telemetrypb.TelemetryService/QueryAggregation
```

聚合直接扫原始表（`time_bucket`），**没有** 5 分钟连续聚合刷新延迟；30 天内步长过小会产生大量 bucket，注意调用方自己的结果量。

### 8. Prometheus

```bash
curl -s http://127.0.0.1:9103/metrics | grep app_
```

---

## 当前开发进度

### ✅ 已完成

- [x] 领域模型：`TelemetryRecord`、`Metric`、`Snapshot`/`MetricState`、`SOEEvent`、`AggregationQuery`、`QueryCondition`
- [x] 6 个 gRPC RPC：Ingest + 5 个查询
- [x] TimescaleDB 适配器：启动自动建表/超表/索引、原始写入与查询、参数化 `time_bucket` 聚合
- [x] Redis 快照适配器：v2 key、JSON 文档、`GET` / `MGET` / `SCAN`
- [x] Kafka SOE 发布：schema v2、五类 kind、按 CU 哈希分区、异步 producer、无 broker 降级
- [x] canonical metric 校验与质量语义（GOOD 入库、快照保留 BAD/UNCERTAIN）
- [x] 读 RPC 的 Path C PEP + Casbin catalog；Ingest 机器通道 bypass
- [x] 逐 RPC 令牌桶限流（默认关闭，按需开启）
- [x] CQRS 装饰器（logging / metrics / tracing）与单元测试

### 🚧 未做 / 待补

- [ ] **Retention**：TimescaleDB `add_retention_policy`（当前历史无限增长）
- [ ] **HTTP 网关**：proto 注解已有，未挂 grpc-gateway
- [ ] **多 CU 批量写 RPC**：当前由 gateway 循环调用
- [ ] **快照重建**：Redis 丢失后无法从 TimescaleDB 回填
- [ ] **非 float64 指标**：bool / int / enum 尚未进入 ingest 与快照
- [ ] **单 CU 并发安全**：快照读改写没有 CAS / 事务，多副本或并发上报会丢更新
- [ ] **SOE 可靠投递**：无 outbox / 重试，Kafka 故障会丢事件
- [ ] **telemetry 跨服务集成测试**：`tests/integration` 目前覆盖 dispatch/gateway，不覆盖本服务

---

## 已知限制

| 限制 | 说明 |
|---|---|
| 快照读改写非原子 | 同一 CU 并发上报会互相覆盖；当前 `replicas: 1`，但代码没有按 CU 分区或 CAS |
| 无 retention | 超表不自动清理，长期运行需要手工加策略 |
| SOE best-effort | 异步发送、错误忽略；Kafka 不可用时事件永久丢失 |
| 快照不可重建 | Redis 丢数据后 `GetSnapshot` 返回 `NOT_FOUND`，直到下一次上报 |
| 历史只含 GOOD | BAD / UNCERTAIN 不落 TimescaleDB，历史查询无法回溯质量故障期间的值 |
| 聚合无结果上限 | 30 天窗口内步长可很小，bucket 数量由调用方控制，服务端不设上限 |
| 无 HTTP 北向 | 只能 gRPC；proto 的 HTTP 注解未启用 |
| 遗留 InfluxDB 适配器 | `adapter/outbound/influxdb` 仍保留完整实现与依赖，但没有任何 wiring 引用它 |
