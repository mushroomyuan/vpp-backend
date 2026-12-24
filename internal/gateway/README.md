# vpp-gateway

VPP 平台的协议集成网关。负责外部 EMS/IoT 系统与内部微服务之间的 **ID 映射、协议转换与双向转发**：

- **入站 HTTP**：外部系统上报遥测、运维管理设备映射
- **入站 gRPC**：内部 dispatch 服务下发控制指令
- **出站 gRPC**：将标准化遥测转发至 `vpp-telemetry`
- **出站外部系统**：将控制指令翻译为外部设备 ID 后下发（`ExternalSystem=simulator` → Simulator HTTP；其它 → `ems_log`）

---

## 目录

- [服务职责](#服务职责)
- [架构设计](#架构设计)
- [数据存储](#数据存储)
- [API 接口](#api-接口)
- [目录结构](#目录结构)
- [依赖组件](#依赖组件)
- [启动方式](#启动方式)
- [功能测试](#功能测试)
- [当前开发进度](#当前开发进度)

---

## 服务职责

| 职责 | 说明 |
|---|---|
| **设备映射** | 维护 `(TenantID, ExternalSystem, ExternalID) → CUCode` 的映射关系，存于本地 Postgres |
| **遥测接入** | 接收 EMS 外部格式遥测，查映射后转换为标准格式，调用 telemetry 的 `IngestTelemetry` |
| **指令下发** | 接收 dispatch 的内部 `(TenantID, CUCode)` 控制请求，反查映射后转发至 EMS 适配器 |
| **映射治理** | 支持创建 / 查询 / 删除 / 禁用映射；禁用后拒绝遥测与指令（v1 stale mapping 兜底） |

---

## 架构设计

服务采用**六边形架构 + CQRS**，对外暴露 **HTTP + gRPC 双协议**：

```
外部 EMS / IoT                         dispatch（内部）
      │ HTTP POST telemetry                  │ gRPC ExecuteCommand
      ▼                                      ▼
┌─────────────────────────────────────────────────────────────┐
│                     Inbound Adapters                         │
│   adapter/inbound/http/          adapter/inbound/grpc/       │
│   · 遥测接入 · 映射 CRUD          · ExecuteCommand           │
└────────────────────────────┬────────────────────────────────┘
                             │ Command / Query
┌────────────────────────────▼────────────────────────────────┐
│                      Application Layer                       │
│  Commands                          Queries                   │
│  · ReceiveTelemetry                · ListMappings            │
│  · ExecuteCommand                                            │
│  · CreateMapping / DeleteMapping / DisableMapping            │
└──────┬──────────────────────────────┬───────────────────────┘
       │ port interfaces              │
┌──────▼──────────────────────────────▼───────────────────────┐
│                       Domain Layer                           │
│  model: DeviceMapping · ExternalTelemetry · StandardTelemetry│
│  port:  MappingRepository · TelemetryClient · EMSClient      │
└──────┬──────────────────────────────┬───────────────────────┘
       │ implements                   │
┌──────▼──────────────┐    ┌──────────▼───────────────────────┐
│ adapter/outbound/   │    │ adapter/outbound/                 │
│ postgres/           │    │ telemetry_grpc/  → vpp-telemetry  │
│ MappingRepository   │    │ simulator/       → vpp-simulator HTTP │
│                     │    │ ems_log/         → log-only default  │
└─────────────────────┘    └──────────────────────────────────┘
```

### 遥测上报流程（ReceiveTelemetry）

```
EMS HTTP POST
  { external_system, external_id, metrics[] }
       │
       ▼
[1] 查 device_mappings（tenant + external_system + external_id）
       │  mapping.status == active，否则 404 / 409
       ▼
[2] 转换为 StandardTelemetry（TenantID + CUCode + Metrics）
       │
       ▼
[3] gRPC IngestTelemetry → vpp-telemetry (:5003)
```

### 控制指令流程（ExecuteCommand）

```
dispatch gRPC ExecuteCommand
  { CommandID, TenantID, CUCode, PointKey=canonical MetricID, Value=canonical }
       │
       ▼
[1] 按 (tenant_id, command_id) 查 command_executions
       │  已存在：accepted/executing/succeeded 返回当前记录；
       │           failed 返回失败；不再次调用 EMS 或直接发布事件
       ▼
[2] 反查 device_mappings（tenant + cu_code）
       │
       ▼
[3] 按 (tenant, cu, metric_id) 取绑定，逆转换
       │  raw = (canonical - offset) / scale
       │  缓存回退、revision 不一致、不可写、越界、不可逆 → 拒绝，不下发
       ▼
[4] Claim 写入 command_executions（command_id 主键幂等）
       │  accepted；同时持久化不可变执行计划 target_address/target_value
       ▼
[5] 返回 accepted（不再在请求 context 内调用 EMS）
       ▼
[6] CommandExecutor 领取到期记录（accepted 或租约过期的 executing），
    写 attempt/lease_token 后调用 EMSClient.SendCommand：
       成功 → succeeded
       明确拒绝（EMSRejectedError）→ failed
       未知错误 → 保持 executing，释放租约并按指数退避重试
       │  终态与 command_event_outbox 同事务提交，写回时校验 lease_token
       ▼
[7] outbox relay 同步 ack 后发布 command.completed
```

> 同步响应只表示 gateway 已受理；同一 `command_id` 的重复请求不会再次下发。EMS 调用由后台 worker 在独立 context 中执行，请求取消/进程重启不会使已受理记录失去推进者。自动重试要求适配器声明 `IdempotentSubmit`（同一 commandID 重复提交不产生第二次外部效果）；不支持的适配器在落库前被拒绝。当前同步适配器返回成功即终态，真实异步 EMS 回调仍在阶段 4 接入。

dispatch 只有在 gateway 的 `AbandonUnacceptedCommand` 原子写入“未受理 tombstone”后，才能把一次未确认的 `ExecuteCommand` 判为失败。单次 `NOT_FOUND` 或同步拒绝只是线索，旧的在途请求仍可能随后 Claim；tombstone 与 Claim 由同一主键串行化。

---

## 数据存储

### Postgres — 设备映射表

Schema 定义见 `migrations/gateway/`（`000001` 设备映射、`000002` mapping resource version、`000003` 命令执行记录、`000004` 命令终态 outbox），由 compose init 脚本自动建库建表。

```sql
device_mappings (
    id              VARCHAR(36)  PRIMARY KEY,
    tenant_id       VARCHAR(64)  NOT NULL,
    external_system VARCHAR(64)  NOT NULL,   -- 如 "ems-sg"
    external_id     VARCHAR(128) NOT NULL,   -- EMS 侧设备 ID，如 "SG001"
    cu_code         VARCHAR(128) NOT NULL,   -- 内部 CU 标识，telemetry 寻址键
    status           VARCHAR(16) NOT NULL,  -- active / disabled
    resource_version BIGINT      NOT NULL,  -- 已应用到的 resource CU 版本（0 = 未知）
    created_at       TIMESTAMPTZ,
    updated_at       TIMESTAMPTZ,
    UNIQUE (tenant_id, external_system, external_id)
)
```

> 映射仍不校验 CU 是否存在，由运维显式创建。遥测上行会按 CU 调用 Resource `ListPoints` 读取点绑定并短时缓存。

### Postgres — 命令执行记录表

`command_executions` 记录被 gateway 受理的控制命令，是命令执行事实的平台内载体。迁移见 `migrations/gateway/000003_command_executions.up.sql`，表结构：

```sql
command_executions (
    command_id      VARCHAR(64)  PRIMARY KEY,  -- 幂等键
    tenant_id       VARCHAR(64)  NOT NULL,
    cu_code         VARCHAR(128) NOT NULL,
    point_key       VARCHAR(128) NOT NULL,
    request_hash    CHAR(64)     NOT NULL,     -- 同 command_id 不同请求 → 冲突
    external_system VARCHAR(64)  NOT NULL,
    external_id     VARCHAR(128) NOT NULL,
    status          VARCHAR(16)  NOT NULL,     -- accepted/executing/succeeded/failed
    error_code      VARCHAR(64)  NOT NULL DEFAULT '',
    error_message   TEXT         NOT NULL DEFAULT '',
    accepted_at     TIMESTAMPTZ  NOT NULL,
    ack_at          TIMESTAMPTZ,
    finished_at     TIMESTAMPTZ,
    updated_at      TIMESTAMPTZ  NOT NULL,
    version         BIGINT       NOT NULL DEFAULT 1
)
```

`command_id` 主键就是幂等认领。`CommandExecutor` 只为 `execution_plan_version=1` 的记录调用 EMS：accepted 行、executing 且租约过期的行都可被重新领取；每次领取更换 `lease_token`，终态/重试释放都必须匹配 token，旧 worker 不能覆盖新租约。迁移前（plan_version=0）的 accepted/executing 行不自动领取，需人工对账。`last_error` 保留最近一次未知错误，`next_attempt_at` 控制退避。

### Postgres — 命令终态 outbox

迁移 `000004_command_event_outbox` 新增 `command_event_outbox`，`000005_command_execution_recovery` 为 `command_executions` 增加执行计划、租约和重试字段。`executing → succeeded/failed` 与唯一一条 `command.completed` outbox 行在同一事务提交；成功和失败都发布终态事件。relay 默认每 1s 认领 100 条，使用同步 writer、`acks=all` 和指数退避；只有 broker 确认后才标记 `published`。崩溃遗留的 `publishing` 超过 2 分钟会重新认领，因此投递语义是 at-least-once。

outbox 持久化 `event_id`、`occurred_at` 和原始 JSON payload，重试不改变事件身份或内容。broker 未配置时不认领；非法或超大消息进入 `dropped`，不会伪装成已发布。配置为 `gateway.outbox-poll-interval`、`gateway.outbox-batch-size` 和 `kafka.max-message-bytes`。

### 派生状态对账（MappingReconciler）

`status` 是**派生态**：resource 的 CU 被删除或离开 `active` 时，gateway 通过 Kafka 事件把对应 mapping 置为 `disabled`。事件可能丢失或延迟，因此派生状态不能只靠事件：

| 路径 | 触发 | 作用 |
|---|---|---|
| 快路径 | Kafka `resource.deleted` / `resource.lifecycle.changed` | 秒级 disable |
| 兜底 | `MappingReconciler` 每 5 分钟（`mapping-reconcile.interval`）对账 | 修复丢事件造成的永久不一致 |

对账规则：

1. 只检查 `status='active'` 的 mapping（每租户每轮最多 `batch-size` 条，按 ID 轮转，大租户跨轮覆盖）。
2. 读 Resource `GetResourceDetail`：
   - **CU 不存在 / lifecycle 非 active** → `Disable`（幂等）；计数 `app_mapping_reconcile_drift_total`。
   - **读失败（Unavailable / DeadlineExceeded / 权限拒绝）** → 跳过，绝不禁用；计数 `_skipped_total`，本轮不更新 `last_success`。
3. **只 disable，不 enable**：重新启用映射仍是显式运维动作。
4. 消费端版本守卫：事件携带 `subject_version`（envelope 字段），`disable` 只在 `resource_version < subject_version` 时生效，补发/乱序成为 no-op；`subject_version=0`（老事件）按旧行为无条件 disable。resource 会在同事务内用 `UPDATE ... RETURNING version` 取变更后的 `nodes.version` 盖章，删除也会递增版本。

> 注意：子树删除只发布**根节点**的 `resource.deleted` 事件，子孙 CU 的 mapping 不会被事件覆盖，完全依赖对账修复——这是对账不能省的原因。

> 依赖：resource 的 service allowlist 必须放行 `gateway → /resourcepb.ResourceService/GetResourceDetail`，否则对账全部 skipped（`MappingReconcileStalled` 会告警）。
> 灰度：首次上线用 `mapping-reconcile.dry-run: true` 观察指标，再切 `false`。
> 运维手册：`docs/EVENT_CONSISTENCY_RUNBOOK.md`。

---

## API 接口

### HTTP（外部 EMS 接入）— `:8083`

| 方法 | 路由 | 说明 |
|---|---|---|
| `POST` | `/api/v1/tenants/:tenant_id/telemetry:ingest` | EMS 上报遥测（外部 ID 格式） |
| `POST` | `/api/v1/tenants/:tenant_id/mappings` | 创建设备映射 |
| `GET` | `/api/v1/tenants/:tenant_id/mappings` | 查询映射列表 |
| `DELETE` | `/api/v1/tenants/:tenant_id/mappings/:id` | 删除映射 |
| `PATCH` | `/api/v1/tenants/:tenant_id/mappings/:id/disable` | 禁用映射 |

### gRPC（内部 dispatch 接入）— `:5005`

proto 定义见 `api/gateway/proto/gateway.proto`。

| RPC | 方向 | 说明 |
|---|---|---|
| `ExecuteCommand` | Write | 内部 CUCode → 外部设备 ID，受理并记录命令；重复 `command_id` 幂等 |
| `GetCommandStatus` | Read | 按 `tenant_id + command_id` 查询命令执行状态（阶段 2 起供 dispatch 对账） |

---

## 目录结构

```
internal/gateway/
├── cmd/
│   └── main.go                          # 进程入口
├── app.go                               # cobra 命令 + viper 配置加载
├── run.go                               # tracing + 启动
├── server.go                            # 组装根：HTTP + gRPC 双服务器
├── config/
│   └── config.go
├── options/
│   └── options.go
├── application/
│   ├── app.go
│   ├── command/
│   │   ├── receive_telemetry.go         # EMS 遥测 → telemetry gRPC
│   │   ├── execute_command.go           # dispatch 指令 → EMS
│   │   ├── create_mapping.go
│   │   ├── delete_mapping.go
│   │   └── disable_mapping.go
│   └── query/
│       └── list_mappings.go
├── domain/
│   ├── errors.go
│   ├── model/
│   │   ├── device_mapping.go
│   │   ├── external_telemetry.go
│   │   └── standard_telemetry.go
│   └── port/
│       ├── mapping_repository.go
│       ├── telemetry_client.go
│       └── ems_client.go
├── adapter/
│   ├── inbound/
│   │   ├── http/                        # Gin 路由（无 grpc-gateway）
│   │   └── grpc/                        # GatewayService
│   └── outbound/
│       ├── postgres/                    # MappingRepository 适配
│       ├── telemetry_grpc/              # → vpp-telemetry
│       ├── simulator/                   # vpp-simulator HTTP 出站
│       └── ems_log/                     # log-only default
└── infrastructure/persistent/postgres/  # GORM 仓储实现
```

---

## 依赖组件

| 组件 | 用途 | 端口 |
|---|---|---|
| Postgres | 设备映射持久化（`gateway` 库） | 5432 |
| vpp-telemetry | 遥测写入（gRPC `IngestTelemetry`） | 5003 |
| Jaeger | 分布式链路追踪 | 4318 |
| Prometheus | 指标采集 | 9104（本服务 `/metrics`） |

### 服务端口一览

| 服务 | gRPC | HTTP | Metrics |
|---|---|---|---|
| resource | `:5002` | — | `:9102` |
| telemetry | `:5003` | — | `:9103` |
| **gateway** | **`:5005`** | **`:8083`** | **`:9104`** |

> gateway gRPC 使用 **5005** 而非 5004。部分 WSL2 环境下 5004 端口会出现「能 bind 但 connect 被拒绝」的异常，已在本地验证；若遇类似问题请换端口。

---

## 启动方式

### 1. 启动基础设施

```bash
# 在项目根目录执行
make infra-up
```

> **首次初始化 Postgres**：init 脚本仅在 `data/postgres_data` 为空时执行。若库表缺失，需清空数据卷后重建：
> ```bash
> docker compose down
> rm -rf data/postgres_data
> make infra-up
> ```

### 2. 启动依赖服务

gateway 依赖 **telemetry** 服务（出站 gRPC）。测试前需先启动：

```bash
make run-telemetry   # 终端 1
make run-gateway     # 终端 2
```

### 3. 配置文件

配置文件位于 `config/gateway.yaml`：

```yaml
gateway:
  grpc-addr: 127.0.0.1:5005      # 内部 gRPC（dispatch 调用）
  http-addr: 127.0.0.1:8083      # 外部 EMS HTTP
  metrics-addr: 127.0.0.1:9104
  consul-addr: ""

database:
  host: 127.0.0.1
  port: 5432
  dbname: gateway
  user: postgres
  password: postgres123

telemetry-grpc:
  addr: 127.0.0.1:5003           # vpp-telemetry gRPC 地址
```

### 4. 启动成功日志特征

```
telemetry_grpc: connected to 127.0.0.1:5003
HTTP server listening on 127.0.0.1:8083
gRPC server listening on 127.0.0.1:5005
```

---

## 功能测试

端到端测试需要 **telemetry + gateway** 同时运行。HTTP 测试用 `curl`，gRPC 测试推荐 [`grpcurl`](https://github.com/fullstorydev/grpcurl)：

```bash
go install github.com/fullstorydev/grpcurl/cmd/grpcurl@latest
```

以下示例统一使用租户 `001`：

```bash
export TENANT=001
export BASE=http://127.0.0.1:8083/api/v1/tenants/${TENANT}
```

---

### 0. 前置检查

```bash
# telemetry gRPC 可达
grpcurl -plaintext 127.0.0.1:5003 list telemetrypb.TelemetryService

# gateway gRPC 可达（注意端口 5005）
grpcurl -plaintext 127.0.0.1:5005 list gatewaypb.GatewayService

# gateway HTTP 可达
curl -s -o /dev/null -w '%{http_code}\n' "${BASE}/mappings"
```

---

### 1. CreateMapping — 创建设备映射

将 EMS 外部设备 `ems-sg / SG001` 映射到内部 CU `cu-001`：

```bash
curl -s -X POST "${BASE}/mappings" \
  -H "Content-Type: application/json" \
  -d '{
    "external_system": "ems-sg",
    "external_id": "SG001",
    "cu_code": "cu-001"
  }' | jq .
```

预期响应（示例）：

```json
{
  "id": "019f1d3f-1e02-744e-8f97-a48c643b6ae3",
  "tenant_id": "001",
  "external_system": "ems-sg",
  "external_id": "SG001",
  "cu_code": "cu-001",
  "status": "active"
}
```

记录返回的 `id`，后续禁用/删除测试会用到：

```bash
export MAPPING_ID="<上一步返回的 id>"
```

---

### 2. ListMappings — 查询映射列表

```bash
curl -s "${BASE}/mappings" | jq .
```

---

### 3. ReceiveTelemetry — EMS 上报遥测（HTTP）

```bash
curl -v -X POST "${BASE}/telemetry:ingest" \
  -H "Content-Type: application/json" \
  -d '{
    "external_system": "ems-sg",
    "external_id": "SG001",
    "timestamp": "2026-06-29T10:00:00Z",
    "metrics": [
      {"external_address": "p_act", "value": 100.5},
      {"external_address": "q_act", "value": 20.0}
    ]
  }'
```

预期：**HTTP 204 No Content**。Gateway 用该 CU 的点绑定把 `external_address` 和原始值换成 canonical MetricID 后再写入 Telemetry。没有绑定的点被隔离，不会原样入库，也不阻断同批已知点。

---

### 4. GetSnapshot — 验证 telemetry 侧已写入

在 **telemetry** 服务上查询快照。**TenantID 必须与映射一致**（本例为 `001`，不要用 `t-demo`）：

```bash
grpcurl -plaintext -d '{
  "TenantID": "001",
  "CUCode":   "cu-001"
}' 127.0.0.1:5003 telemetrypb.TelemetryService/GetSnapshot
```

预期响应（示例）：

快照键是绑定后的 canonical MetricID。下面假设 `p_act` 绑到 `electrical.active_power.v1`、`q_act` 绑到 `electrical.reactive_power.v1`，且 scale 为 1、offset 为 0：

```json
{
  "TenantID": "001",
  "CUCode": "cu-001",
  "Metrics": {
    "electrical.active_power.v1": 100.5,
    "electrical.reactive_power.v1": 20
  },
  "UpdatedAt": "2026-06-29T10:00:00Z",
  "Stale": true
}
```

> `Stale: true` 表示快照时间距当前超过默认阈值，测试数据时间戳较旧时会出现，属正常现象。

---

### 5. DisableMapping — 禁用映射

```bash
curl -v -X PATCH "${BASE}/mappings/${MAPPING_ID}/disable"
```

预期：**HTTP 204**。

禁用后再次上报遥测，应返回 **409 Conflict**：

```bash
curl -v -X POST "${BASE}/telemetry:ingest" \
  -H "Content-Type: application/json" \
  -d '{
    "external_system": "ems-sg",
    "external_id": "SG001",
    "metrics": [{"external_address": "p_act", "value": 100}]
  }'
```

预期响应：

```json
{"error":"device mapping is disabled"}
```

---

### 6. DeleteMapping + 重建映射

```bash
curl -v -X DELETE "${BASE}/mappings/${MAPPING_ID}"

curl -s -X POST "${BASE}/mappings" \
  -H "Content-Type: application/json" \
  -d '{
    "external_system": "ems-sg",
    "external_id": "SG001",
    "cu_code": "cu-001"
  }'
```

---

### 7. ExecuteCommand — dispatch 下发控制指令（gRPC）

```bash
grpcurl -plaintext -d '{
  "CommandID": "0190a8c0-0000-7000-8000-000000000001",
  "TenantID":  "001",
  "CUCode":    "cu-001",
  "PointKey":  "electrical.active_power_setpoint.v1",
  "FloatValue": -20
}' 127.0.0.1:5005 gatewaypb.GatewayService/ExecuteCommand
```

`PointKey` 是 canonical MetricID。该 CU 上要有可写绑定，Gateway 才把值逆转换后发给设备。没有绑定、缓存回退、revision 不一致或越界时，命令会被拒绝。

同步响应只表示 Gateway 已受理；同一 `CommandID` 重复调用不会再次调用 EMS。终态可查 `GetCommandStatus(TenantID, CommandID)`，或消费 `vpp.command.events` 的 `command.completed`。

预期响应：

```json
{
  "ExternalID": "SG001",
  "ExternalSystem": "ems-sg"
}
```

gateway 日志中可见 EMS log-only 输出：

```
ems_log: command dispatched (log-only, no real EMS connection)
  external_system=ems-sg external_id=SG001 command=set_power value=500
```

---

### Prometheus 指标

```bash
curl http://127.0.0.1:9104/metrics | grep app_
```

对账相关（`service` 标签 = 服务名）：

| 指标 | 含义 | 告警 |
|---|---|---|
| `app_mapping_reconcile_checked_total` | 已核对 CU 状态的 mapping 数 | — |
| `app_mapping_reconcile_drift_total` | 发现不一致并 disable 的数量 | `MappingDriftRepaired`（info） |
| `app_mapping_reconcile_skipped_total` | 因依赖失败而跳过的检查数 | `MappingReconcileStalled` |
| `app_mapping_reconcile_last_success_timestamp_seconds` | 最近一次无跳过的对账完成时间 | `MappingReconcileStalled` |
| `app_mapping_reconcile_duration_seconds` | 单轮对账耗时 | — |

消费循环相关（同一 `service` 标签）：

| 指标 | 含义 | 告警 |
|---|---|---|
| `app_kafka_consumer_messages_total` | 已 fetch 的资源事件数 | — |
| `app_kafka_consumer_handler_errors_total` | fetch/commit 失败与瞬时重试次数 | `KafkaConsumerHandlerErrors` |
| `app_kafka_consumer_poison_total` | 判定为毒消息并跳过的事件数（`reason` 维度） | `KafkaConsumerPoisonMessages` |
| `app_kafka_consumer_lag` | 上次 fetch 的 lag 水位（非 group committed lag） | `KafkaConsumerLagHigh` |
| `app_kafka_consumer_last_processed_timestamp_seconds` | 最近一次提交 offset 的时间 | `KafkaConsumerStalled` |

命令 outbox（`service="gateway"`）：

| 指标 | 含义 | 告警 |
|---|---|---|
| `app_outbox_claimed_total` / `app_outbox_published_total` | 已认领 / broker 确认并落 published 的行数 | — |
| `app_outbox_publish_failed_total` / `app_outbox_dropped_total` | 瞬时失败重试 / 永久丢弃行数 | `GatewayCommandOutboxDroppingEvents` |
| `app_outbox_pending_rows` | `pending + publishing` 的未投递行数 | `GatewayCommandOutboxBacklogGrowing` |
| `app_outbox_oldest_pending_age_seconds` | 最老未投递行年龄 | `GatewayCommandOutboxBacklogGrowing` |

命令执行 worker：

| 指标 | 含义 | 告警 |
|---|---|---|
| `gateway_command_execution_claimed_total` | 被 worker 认领的执行次数（含租约回收重领） | — |
| `gateway_command_execution_attempt_total{result}` | 外部调用结果：succeeded / rejected / unknown | — |
| `gateway_command_execution_retry_total` | 未知结果释放租约并安排重试的次数 | `GatewayCommandExecutionRetrying` |

Resource 同名指标使用 `service="resource"`，告警规则在 `config/prometheus-event-alerts.yaml`。

---

## 当前开发进度

### ✅ 已完成

- [x] 领域模型：`DeviceMapping`、`ExternalTelemetry`、`StandardTelemetry`
- [x] 出站端口接口（`MappingRepository` / `TelemetryClient` / `EMSClient`）
- [x] 应用层 CQRS：遥测接入、指令下发、映射 CRUD + 禁用
- [x] HTTP 入站适配器（Gin，纯 REST，无 grpc-gateway）
- [x] gRPC 入站适配器（`GatewayService.ExecuteCommand` / `GetCommandStatus`）
- [x] 命令执行记录与幂等受理（`command_executions`，按 `command_id` 认领）
- [x] 成功/失败终态与 outbox 同事务落库，relay 同步确认、故障补发与崩溃回收
- [x] Postgres 映射仓储（GORM + 迁移脚本）
- [x] Telemetry gRPC 出站客户端（`IngestTelemetry`）
- [x] EMS log-only 出站客户端（v1 占位）
- [x] 双服务器生命周期（gRPC GracefulStop + HTTP Shutdown）
- [x] Proto 定义与代码生成（`api/gateway/proto/gateway.proto`）
- [x] 配置系统 + `config/gateway.yaml`
- [x] Makefile 快捷命令（`make run-gateway`）
- [x] 端到端功能测试流程（映射 → 遥测上报 → snapshot 验证 → 指令下发）

### 🚧 进行中 / 待完成

- [ ] **真实 EMS 适配器**：替换 `ems_log`，对接具体厂商协议
- [ ] **Kafka 消费者**：订阅 resource CU 生命周期事件，自动禁用/清理 stale mapping（v2）
- [ ] **Resource 存在性校验**：创建映射时可选调用 resource gRPC 验证 CUCode（v2）
- [ ] **单元 / 集成测试**：Application Handler mock 测试 + testcontainers 端到端
- [x] **API key（Phase 1 → 服务内）**：外部 EMS 经 `:9080/gateway/*` 需 `X-API-KEY`；由 Gateway 的 `keyauth` 校验（APISIX 只路由/限流）
- [x] **APISIX + Casdoor OIDC（Phase 2）**：管理端经 `:9080/resource/*`（Resource 侧 RBAC；与 Gateway EMS 线独立）
- [ ] **mTLS**（真实 EMS 对接，APISIX `mutual-tls` 插件）

### 📌 已知限制

| 限制 | 说明 |
|---|---|
| EMS 为 log-only | v1 不连接真实 EMS，仅验证 dispatch → mapping → adapter 链路 |
| 映射手动维护 | v1 无 Kafka 自动同步；CU 删除后需运维手动 `DisableMapping` |
| WSL 5004 端口 | 部分 WSL2 环境 TCP 5004 不可用，已改用 5005 |
