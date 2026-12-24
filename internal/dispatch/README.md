# vpp-dispatch

VPP 平台的**调度执行服务**。负责将上层下发的控制意图编排为可执行的 Task → Action → Command 状态机，通过 Gateway 完成设备侧下发，并消费命令结果事件推进后续步骤。

- **入站 gRPC**：管理端 / 算法侧提交调度任务、查询任务状态
- **出站 gRPC**：调用 `vpp-gateway.ExecuteCommand` 下发控制指令
- **入站 Kafka**：消费 `vpp.command.events`，驱动异步 continuation
- **出站 Kafka**：发布任务生命周期事件到 `vpp.dispatch.events`（`vpp-alarm` 消费 `task.failed`）

本服务**不负责**：协议转换、CUCode → ExternalID 映射、与 EMS 直连（均属 gateway）。

设计细节见 [plan_v2.md](./plan_v2.md)。

---

## 目录

- [服务职责](#服务职责)
- [架构设计](#架构设计)
- [核心执行链路](#核心执行链路)
- [数据存储](#数据存储)
- [API 接口](#api-接口)
- [目录结构](#目录结构)
- [依赖组件](#依赖组件)
- [启动方式](#启动方式)
- [基础连通测试](#基础连通测试)
- [关键设计约定](#关键设计约定)
- [当前开发进度](#当前开发进度)

---

## 服务职责

| 职责 | 说明 |
|---|---|
| **任务编排** | 维护 `DispatchTask` → `DispatchAction` → `ControlCommand` 聚合与状态机 |
| **顺控 / 并发** | Action 间按 `Sequence` 顺序执行；Action 内按 `ExecutionPolicy`（sequential / parallel）调度 Command |
| **指令下发** | 先把命令意图落为 `dispatching`，再同步调用 Gateway `ExecuteCommand`；成功只表示“已受理”，随后等待 Kafka 终态事件或状态查询 |
| **结果推进** | 消费 `command.completed` 事件或 `GetCommandStatus` 对账结果，幂等推进 Command / Action / Task；提交后统一 reload + `driveTask` 派发下一命令 |
| **超时与对账** | `TimeoutScanner` 按 `timeout-scan-interval` 扫描：到期命令先查询 Gateway；只有确认 `NOT_FOUND`（未受理）才用同一 `commandID` 重试；已受理只等待，超过 `execution-wait-limit` 仅告警不失败不重发 |
| **熔断不干预** | v1 固定 `FailurePolicy=fail_fast`：失败后取消剩余 Pending，Task → Failed，**不做自动补偿回滚** |

---

## 架构设计

服务采用**六边形架构 + CQRS**，对外暴露 **gRPC**；异步路径由 Kafka consumer 与 TimeoutScanner（对账扫描）驱动。

```
管理端 / 算法
      │ gRPC SubmitTask / GetTask
      ▼
┌─────────────────────────────────────────────────────────────┐
│                     Inbound Adapters                         │
│   adapter/inbound/grpc/          adapter/inbound/kafka/      │
│   · SubmitTask · GetTask         · CommandResultConsumer     │
│   · CancelTask                     (vpp.command.events)      │
└────────────────────────────┬────────────────────────────────┘
                             │ Command / Query
┌────────────────────────────▼────────────────────────────────┐
│                      Application Layer                       │
│  Commands                          Queries                   │
│  · SubmitTask                      · GetTask                 │
│  · CancelTask                                                │
│  · HandleCommandResult                                       │
│  · TimeoutScanner (goroutine)                                │
│  port: GatewayPort（集成语义，非 domain）                      │
└──────┬──────────────────────────────┬───────────────────────┘
       │ domain ports                 │
┌──────▼──────────────────────────────▼───────────────────────┐
│                       Domain Layer                           │
│  model: DispatchTask · DispatchAction · ControlCommand       │
│  service: Dispatcher · Validator                             │
│  port: TaskRepository（聚合读写 + 扫描） · TaskEventPublisher  │
└──────┬──────────────────────────────┬───────────────────────┘
       │ implements                   │
┌──────▼──────────────┐    ┌──────────▼───────────────────────┐
│ adapter/outbound/   │    │ adapter/outbound/                 │
│ postgres/           │    │ gateway_grpc/ → vpp-gateway       │
│ (TaskRepository)    │    │ kafka/        → vpp.dispatch.events│
└──────────┬──────────┘    └──────────────────────────────────┘
           ▼
┌──────────────────────┐
│  infrastructure/     │
│  persistent/postgres │  ← raw GORM（仅 *Model）
└──────────────────────┘
```

### 分层依赖规则

```
domain ← application ← adapter ← infrastructure
```

- `domain`：实体、状态机、`Dispatcher`、业务 port；不依赖 application / adapter
- `application`：用例编排；依赖 domain port + `application/port.GatewayPort`
- `adapter`：实现 port（Postgres / Gateway gRPC / Kafka）
- `infrastructure`：GORM model 与原始 SQL/CRUD，不引用 domain model

### 聚合仓储与并发控制

应用层只依赖一个 `TaskRepository` 聚合端口：

- `Find*` 读取整棵 Task/Action/Command 树，使用只读 `REPEATABLE READ` 事务保证同一快照（`task.version` 与命令状态同版本）。
- `Save` 创建整树，`version` 初始 1。
- `Apply(task, changedCommands, changedActions)` 是唯一写入口：单事务内 `UPDATE dispatch_tasks SET ... version = version + 1 WHERE id = ? AND version = ?`，成功后写变化的 command/action 行；版本不匹配返回 `domain.ErrVersionConflict` 并回滚。应用层 reload 后重算（最多 5 次）。
- 扫描读查询：`FindDueForReconciliation(now)`（`dispatching`/`sending` 且 deadline 到期的 running 任务命令）、`FindDispatchableTaskIDs(limit)`（running 任务里有可下发 Pending 命令的 task）。

旧的 `ActionRepository` / `CommandRepository` 写端口已删除；命令/Action 的写入只能通过 `Apply`，不存在绕过版本守卫的路径。`CommandResultOutcome.NextCommands` 也已移除：续派发统一由 `driveTask` reload 后按 `DispatchAction.CommandsToDispatch()` 计算。

---

## 核心执行链路

### 核心语义（阶段 2 之后）

命令状态（`control_commands.status`）：

```text
pending ──BeginDispatch（先落库）──▶ dispatching ──已受理──▶ sending ──终态事件/查询──▶ succeeded | failed
                                             │
                                             ├─ 明确业务拒绝 → failed（gateway_rejected，FailFast）
                                             ├─ 查询 NOT_FOUND 且还有预算 → pending（RetryCount+1，同 commandID 重试）
                                             └─ 查询 NOT_FOUND 且预算耗尽 → gateway AbandonUnacceptedCommand 原子确认后才 failed
sending ── 查询 NOT_FOUND → 保持 sending（不一致，告警，不重试不失败）
任意非终态 ── Gateway 终态事件/查询终态 ──▶ succeeded | failed（终态粘滞，迟到/重复 no-op）
```

- `ExecuteCommand` 成功只代表 gateway 已记录并受理；**任何**返回错误（超时/传输/内部/认证/熔断等）都是“结果未知”，保持 `dispatching` 并在下一轮扫描查询，不使任务失败。
- 以下 gRPC 业务码会触发“本调用被拒绝”的确认流程：`NotFound`、`FailedPrecondition`、`InvalidArgument`、`AlreadyExists`。它们不能直接让命令终态失败：旧的在途请求仍可能受理，必须先调用 `AbandonUnacceptedCommand`，由 gateway 原子返回 tombstone 或 active 状态；其余错误按未知处理。
- `RetryCount` 只统计“查询确认 `NOT_FOUND`（未受理）后的重试”；`Timeout` 是单次尝试的受理等待预算；已受理命令超过 `execution-wait-limit` 只记日志/指标，不失败不重发。
- `deadline_at` 是扫描器下一次对账时间：`BeginDispatch` 时为 `now+Timeout`；未受理的未知结果会立即置 `now`；受理后 `sending` 的检查间隔为 `timeout-scan-interval`。
- 扫描查询的非终态结果（`ACCEPTED`/`EXECUTING`/`NOT_FOUND`）带 attempt 守卫：只有当前仍是同一 `(状态, retry_count, sent_at)` 才应用；终态查询/事件对 `commandID` 权威，不受 attempt 限制。

### 下发与对账流程

```
SubmitTask
  ├─ 构建 Task（FailFast）+ idgen 分配 ID
  ├─ validator → taskRepo.Save（Pending 整树，version=1）
  ├─ startTask: Task.Start + first Action.Start → Apply
  └─ driveTask（reload 驱动）:
        ├─ 选择 ActionStatus=running 的 action / CommandsToDispatch()
        ├─ 仅取一个可下发命令：BeginDispatch → Apply（先落 dispatching）
        └─ gateway.ExecuteCommand
              ├─ Accepted       → OnCommandAccepted → sending（下一轮对账兜底）
              ├─ GatewayRejected → 先 AbandonUnacceptedCommand；tombstone/failed 才能 FailFast，active 则按 canonical state 继续
              └─ 其它错误/未知   → ScheduleReconcile(now)，保持 dispatching（不失败、不重试）

Gateway ──Kafka command.completed──▶ Dispatch CommandResultConsumer → HandleCommandResult
  ├─ reload → 终态则 no-op（但会 driveTask 恢复续派发）
  └─ OnCommandResult → Apply → driveTask
```

```
TimeoutScanner（默认每 10s；timeout-scan-interval）
  ├─ FindDispatchableTaskIDs → driveTask（恢复崩溃/冲突遗留的 Pending 命令）
  └─ FindDueForReconciliation(now) → 对每个命令 GetCommandStatus：
        ├─ SUCCEEDED/FAILED           → OnCommandResult → Apply → driveTask
        ├─ ACCEPTED/EXECUTING         → dispatching 确认受理转 sending；sending 仅延长下次检查
        ├─ NOT_FOUND + dispatching    → 有预算：PrepareRetry（同 commandID 重发）；耗尽：先 AbandonUnacceptedCommand，tombstone 才能 failed
        ├─ NOT_FOUND + sending        → 不一致：告警/指标，保持 sending，不重试
        └─ 查询失败（超时/不可用等）   → 保持原状态，不加 RetryCount，下轮再查
```

### 与周边服务关系

```
管理端 ──gRPC──▶ Dispatch (:5006)
Dispatch ──gRPC ExecuteCommand──▶ Gateway (:5005)
Gateway  ──Kafka vpp.command.events──▶ Dispatch
Dispatch ──Kafka vpp.dispatch.events──▶ （告警/监控，可选）
```

---

## 数据存储

### Postgres — `dispatch` 库

Schema：`migrations/dispatch/000001_init.up.sql` + `000002_task_idempotency.up.sql` + `000003_command_reconciliation.up.sql`
Compose 首次初始化：`migrations/initdb/50-dispatch-db.sh` + `51-dispatch-schema.sql` + `52-dispatch-idempotency.sql` + `53-dispatch-command-reconciliation.sql`

> 若 Postgres 数据卷在加入 init 脚本**之前**已创建，需手动建库并执行 up migration（见下方连通测试）。

| 表 | 说明 |
|---|---|
| `dispatch_tasks` | 任务根：类型、触发方式、`failure_policy`、状态、时间戳 |
| `dispatch_actions` | Action：`sequence`、`execution_policy`、状态 |
| `control_commands` | Command：`sequence`、CUCode、PointKey、`value`/`result` JSONB、超时字段 |

TimeoutScanner 依赖 partial index（`000003` 替换旧 `idx_control_commands_timeout_scan`）：

```sql
CREATE INDEX idx_control_commands_reconcile
    ON control_commands (deadline_at)
    WHERE status IN ('dispatching', 'sending');
```

`dispatch_tasks.version` 是聚合乐观锁版本；`control_commands.accepted_at` 记录受理时间；`execution_wait_exceeded_at` 记录首次超过 `execution-wait-limit` 的时间（仅供告警）。

### Kafka Topics

| Topic | 方向 | 说明 |
|---|---|---|
| `vpp.command.events` | 消费 | Gateway 发布的 `command.completed`（`platform/event/gateway`） |
| `vpp.dispatch.events` | 生产 | Task started / completed / failed（`platform/event/dispatch`） |

`kafka.brokers` 为空时：consumer / publisher 降级为 no-op，服务仍可启动（无法走异步闭环）。

消费循环指标统一为 `app_kafka_consumer_*{service,source}`（messages / handler_errors / poison / lag / last_processed），告警与处置见 `config/prometheus-event-alerts.yaml` 与 `docs/EVENT_CONSISTENCY_RUNBOOK.md`。

---

## API 接口

### gRPC — `:5006`

proto：`api/dispatch/proto/dispatch.proto`  
包名：`dispatchpb.DispatchService`

| RPC | 说明 | v1 状态 |
|---|---|---|
| `SubmitTask` | 创建任务并同步下发第一批命令 | ✅ |
| `GetTask` | 按 TenantID + TaskID 查询完整快照 | ✅ |
| `CancelTask` | 取消任务 | ✅ |

字段命名与仓库其他服务一致，采用 **PascalCase**（如 `TenantID`、`CUCode`）。

#### SubmitTask（摘要）

```text
SubmitTaskRequest
  TenantID, Name, Description
  TaskType      // "control"
  TriggerType   // "manual" | "scheduled" | "automatic"
  Actions[]
    Name, ActionType, Sequence
    ExecutionPolicy  // "sequential" | "parallel"
    Commands[]
      CUCode, PointKey
      Value oneof { BoolValue | IntValue | FloatValue | StringValue }
      TimeoutSeconds  // 0 → 默认 30s
      MaxRetries      // 0 → 默认 3

SubmitTaskResponse
  TaskID, Status  // 通常为 "running"
```

#### GetTask（摘要）

返回 Task 状态、`FailurePolicy`，以及嵌套的 Action / Command 状态（含失败时的 `ErrorCode` / `ErrorMessage`）。

#### CancelTask（摘要）

```text
CancelTaskRequest
  TenantID, TaskID

CancelTaskResponse
  Success
```

行为：

- Task 已处于终态（Completed/Failed/Cancelled）→ 返回 `FailedPrecondition`（`domain.ErrTaskAlreadyDone`）。
- 否则：所有非终态 Action 及其 Pending Command 置 `Cancelled`，Task 置 `Cancelled`，发布 `PublishTaskCancelled`（`vpp.dispatch.events` / `task.cancelled`）。
- 已处于 `Dispatching` 或 `Sending` 的 Command **不会**被强制取消——Gateway 没有撤回指令的 RPC，设备侧动作可能已发生。它们保持原状态；`HandleCommandResult` / `TimeoutScanner` 在处理回调或对账前会先判断 `task.IsFinished()`，若任务已被取消则直接丢弃（no-op），不会试图在已终结的任务上继续推进状态机。

---

## 目录结构

```
internal/dispatch/
├── cmd/main.go
├── app.go / run.go / server.go          # composition root
├── config/ · options/
├── application/
│   ├── app.go
│   ├── port/gateway.go                  # GatewayPort（集成语义）
│   ├── command/
│   │   ├── submit_task.go
│   │   ├── handle_command_result.go
│   │   ├── scan_timeouts.go
│   │   └── dispatch_helper.go           # 下发 + 三 repo 精确持久化
│   └── query/get_task.go
├── domain/
│   ├── model/ · port/ · service/
├── adapter/
│   ├── inbound/grpc/ · inbound/kafka/
│   └── outbound/postgres/ · gateway_grpc/ · kafka/
└── infrastructure/persistent/postgres/
```

---

## 依赖组件

| 组件 | 用途 | 默认地址 |
|---|---|---|
| PostgreSQL | 任务持久化（库名 `dispatch`） | `127.0.0.1:5432` |
| Kafka | 命令结果消费 + 任务事件发布 | `127.0.0.1:9092` |
| vpp-gateway | `ExecuteCommand` | gRPC `127.0.0.1:5005` |
| Jaeger OTLP | Tracing（可选） | `127.0.0.1:4318` |
| Prometheus | Metrics | `127.0.0.1:9105` |

配置文件：仓库根目录 [`config/dispatch.yaml`](../../config/dispatch.yaml)。

---

## 启动方式

### 1. 基础设施

```bash
# 仓库根目录
make infra-up
# 或
docker compose up -d postgres kafka jaeger
```

确认 `dispatch` 库存在（已有数据卷时可能需手动初始化）：

```bash
docker exec -i vpp-backend-postgres-1 \
  psql -U postgres -c "SELECT 'CREATE DATABASE dispatch' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'dispatch')\gexec"

docker exec -i vpp-backend-postgres-1 \
  psql -U postgres -d dispatch -v ON_ERROR_STOP=1 \
  < migrations/dispatch/000001_init.up.sql
```

建议预先创建 Kafka topic（也可依赖 auto-create）：

```bash
docker exec vpp-backend-kafka-1 kafka-topics.sh \
  --bootstrap-server localhost:9092 --create --if-not-exists \
  --topic vpp.command.events --partitions 1 --replication-factor 1
```

### 2. 启动服务

需先启动 **gateway**（dispatch 启动时会拨号 Gateway）：

```bash
make run-gateway     # :5005 / HTTP :8083
make run-dispatch    # :5006
```

或：

```bash
cd internal/gateway  && go run ./cmd/main.go -c ../../config/gateway.yaml
cd internal/dispatch && go run ./cmd/main.go -c ../../config/dispatch.yaml
```

---

## 基础连通测试

以下流程验证：**SubmitTask → Gateway ExecuteCommand → Kafka CommandCompleted → HandleCommandResult → GetTask=completed**。

前置：gateway + dispatch 已启动，`config/*.yaml` 中 `kafka.brokers` 指向 `127.0.0.1:9092`。

### 1. 在 Gateway 创建 Mapping

Dispatch 只认 `CUCode`；Gateway 需有 active mapping，否则 `ExecuteCommand` 返回 Rejected。

```bash
curl --noproxy '*' -sS -X POST \
  'http://127.0.0.1:8083/api/v1/tenants/tenant-e2e/mappings' \
  -H 'Content-Type: application/json' \
  -d '{
    "external_system": "ems-test",
    "external_id": "dev-001",
    "cu_code": "cu-e2e-001"
  }'
```

### 2. 提交调度任务

```bash
grpcurl -plaintext -d '{
  "TenantID": "tenant-e2e",
  "Name": "e2e-control-task",
  "Description": "smoke test",
  "TaskType": "control",
  "TriggerType": "manual",
  "Actions": [{
    "Name": "set-power",
    "ActionType": "control",
    "Sequence": 1,
    "ExecutionPolicy": "sequential",
    "Commands": [{
      "CUCode": "cu-e2e-001",
      "PointKey": "active_power",
      "FloatValue": 100.5,
      "TimeoutSeconds": 30,
      "MaxRetries": 3
    }]
  }]
}' 127.0.0.1:5006 dispatchpb.DispatchService/SubmitTask
```

期望响应：

```json
{
  "TaskID": "<uuid-v7>",
  "Status": "running"
}
```

### 3. 查询任务终态

将上一步 `TaskID` 代入（等待约 1–3 秒，等 Kafka 回调）：

```bash
grpcurl -plaintext -d '{
  "TenantID": "tenant-e2e",
  "TaskID": "<uuid-v7>"
}' 127.0.0.1:5006 dispatchpb.DispatchService/GetTask
```

期望：

```json
{
  "TaskID": "...",
  "Status": "completed",
  "FailurePolicy": "fail_fast",
  "Actions": [{
    "Status": "completed",
    "Commands": [{
      "CUCode": "cu-e2e-001",
      "PointKey": "active_power",
      "Status": "succeeded"
    }]
  }]
}
```

### 4. 旁路校验

```bash
# Postgres
docker exec vpp-backend-postgres-1 psql -U postgres -d dispatch \
  -c "SELECT id, status FROM dispatch_tasks ORDER BY created_at DESC LIMIT 3;"
docker exec vpp-backend-postgres-1 psql -U postgres -d dispatch \
  -c "SELECT id, status, cu_code, point_key FROM control_commands ORDER BY id DESC LIMIT 5;"

# 日志关键字
# gateway:  ems_log: command dispatched
# dispatch: HandleCommandResult ... Success:true
```

### 一次实测结果（Phase 7）

| 步骤 | 结果 |
|---|---|
| CreateMapping | `status=active` |
| SubmitTask | `Status=running`，返回 TaskID |
| Gateway | `ems_log` 收到 `command_id` + `active_power=100.5` |
| Kafka → HandleCommandResult | 约 1s 内处理成功 |
| GetTask | `Task/Action/Command` 均为 completed / succeeded |
| DB | `dispatch_tasks.status=completed`，`control_commands.status=succeeded` |

---

## 关键设计约定

1. **Dispatch 编排，Gateway 适配**  
   Dispatch 只知道 `CUCode` + `PointKey` + `CommandValue`；外部系统 ID / 协议细节在 Gateway。

2. **同步接受 ≠ 业务成功**  
   Gateway gRPC 成功映射为 `GatewayAccepted`；设备终态以 Kafka `command.completed` 为准（v1 `ems_log` 在同步成功后立即发事件，便于闭环联调）。

3. **FailFast 熔断不干预**  
   任一命令失败：取消剩余 Pending，Task → Failed，发布失败事件；**不自动下发反向补偿**。

4. **幂等**  
   `HandleCommandResult` 对已终态 Command 直接忽略，适配 Kafka at-least-once。

5. **Kafka 瞬时故障不拖垮进程**  
   Consumer 由 `platform/kafka.RunConsumer` 驱动：`FetchMessage` 失败时 warn + 按 `kafka.retry-backoff`（默认 2s）退避重试，避免 errgroup 整服务退出；handler 的瞬时错误重试同一条消息，解码失败等永久错误 commit 跳过。

6. **StringValue**  
   Gateway EMS v1 仅支持数值（bool→0/1）；`StringValue` 在 Gateway 侧会 Rejected。

---

## 当前开发进度

| 阶段 | 内容 | 状态 |
|---|---|---|
| Phase 1 | Gateway proto（CommandID / PointKey / oneof Value）+ handler | ✅ |
| Phase 2 | Dispatch domain | ✅ |
| Phase 3 | infrastructure + postgres adapter | ✅ |
| Phase 4 | application（Submit / HandleResult / TimeoutScanner / GetTask） | ✅ |
| Phase 5 | adapters + composition root | ✅ |
| Phase 6 | Gateway Kafka `CommandEventPublisher` | ✅ |
| Phase 7 | 端到端连通（Submit → Gateway → Kafka → completed） | ✅ |

### 已知未做 / 后续

- 真实 EMS 适配器（替换 `ems_log`）与真正异步设备回执
- 多 Action 顺控、Parallel、超时重试、熔断路径的专项用例

`CancelTask` 业务实现（✅ 已完成）与告警服务消费 `vpp.dispatch.events`（✅ `internal/alarm` 已完成）已从本列表移除。
