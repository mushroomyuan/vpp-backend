# vpp-alarm

VPP 平台的**告警中心**。消费已有 Kafka topic，按规则开单 / 合单，提供租户内查询、确认、关闭。告警是充血聚合，**不是事件副本**。

- **入站 Kafka**：`vpp.dispatch.events`（仅 `task.failed`）+ `vpp.soe.events`（schema v2，canonical `metric_id`）
- **入站 HTTP**：管理端 List / Get / Ack / Close（纯 Gin，无 proto / gRPC）
- **出站**：Postgres `alarm` 库；通知口先打日志（`Notifier`），不接邮件 / 短信

本服务**不负责**：全量事件归档、消费 `vpp.command.events` / `vpp.resource.events`、规则 DSL、告警抑制风暴、自动关闭恢复单、APISIX 北向。SOE 生产者已改为 schema v2。

SQL CTE 细节见 [plan_v1.md](./plan_v1.md)；`Decision`/`Attributes`/`Evaluator`/
fingerprint 版本的设计取舍见 [DECISION_DESIGN.md](./DECISION_DESIGN.md)。

---

## 目录

- [服务职责](#服务职责)
- [架构设计](#架构设计)
- [Fingerprint 与去重](#fingerprint-与去重)
- [规则](#规则)
- [HTTP 与鉴权](#http-与鉴权)
- [可观测性](#可观测性)
- [数据存储](#数据存储)
- [目录结构](#目录结构)
- [依赖组件](#依赖组件)
- [启动方式](#启动方式)
- [关键设计约定](#关键设计约定)
- [已知技术债](#已知技术债v1-故意不做)

---

## 服务职责

| 职责 | 说明 |
|---|---|
| **任务失败开单** | 消费 `task.failed` Envelope，默认 `severity=critical`，一次失败一张单 |
| **SOE 合单** | 同一 CU + canonical metric + kind 在 open 期间合并，`count` 累加。质量、陈旧、恢复与离散变位不并成一张单 |
| **精确一次** | `alarm_event_dedup` PK `(tenant_id, event_id)`；Kafka at-least-once 重投不重复写 |
| **人管面** | 租户内 List / Get / Ack / Close；ack/close 乐观锁，冲突 409 |
| **通知口** | `Notifier` port，v1 只打日志 |

**不负责**

- Phase C 审计仓库；按 CommandID / TaskID 查生命周期不在这里
- `task.started` / `task.completed`（噪声）
- 消费时调 `GetTask` 拼失败原因（热路径不去耦合 dispatch）
- 多副本消费者（kind `replicas: 1`）

---

## 架构设计

服务采用**六边形架构 + CQRS**，对外只暴露 **HTTP**；ingest 由两个 Kafka consumer 驱动。

```
telemetry / dispatch
      │ Kafka  vpp.soe.events / vpp.dispatch.events
      ▼
┌─────────────────────────────────────────────────────────────┐
│                     Inbound Adapters                         │
│   adapter/inbound/kafka/         adapter/inbound/http/       │
│   · DispatchConsumer             · List / Get / Ack / Close  │
│   · SOEConsumer                  · Path C PEP + catalog      │
└────────────────────────────┬────────────────────────────────┘
                             │ Command / Query
┌────────────────────────────▼────────────────────────────────┐
│                      Application Layer                       │
│  Commands                          Queries                   │
│  · IngestEvent                     · ListAlarms              │
│  · Acknowledge                     · GetAlarm                │
│  · Close                                                     │
└──────┬──────────────────────────────┬───────────────────────┘
       │ domain ports                 │
┌──────▼──────────────────────────────▼───────────────────────┐
│                       Domain Layer                           │
│  model: Alarm · IncomingEvent · Fingerprint                  │
│  service: RuleEvaluator                                      │
│  port: AlarmRepository · Notifier · Observer                 │
└──────┬──────────────────────────────┬───────────────────────┘
       │ implements                   │
┌──────▼──────────────┐    ┌──────────▼───────────────────────┐
│ adapter/outbound/   │    │ adapter/outbound/notify/          │
│ postgres/           │    │ log.go                            │
│ (dedup + upsert)    │    │                                   │
└──────────┬──────────┘    └──────────────────────────────────┘
           ▼
      Postgres 库 alarm
```

`server.go` 用 errgroup 拉起：HTTP、两个 consumer、authz Syncer、metrics。健康检查只用 `GET /healthz`。Kafka brokers 为空时 consumer no-op，进程仍能起来。

---

## Fingerprint 与去重

这是两件事，不要混用。

| 机制 | 约束 | 负责 |
|---|---|---|
| Fingerprint + 部分唯一索引 | `alarms_open_fingerprint_uidx`：`(tenant_id, fingerprint) WHERE status <> 'closed'` | 和哪条 **open** 告警聚合 |
| `alarm_event_dedup` | PK `(tenant_id, event_id)`，约束名 `alarm_event_dedup_pkey` | Kafka 精确一次 |

`LastEventID` 是展示字段，最近一次真正更新了本行的 event_id，**不是**唯一键。

**Dispatch：** fingerprint 含 `event_id`，一次 `task.failed` 一张单。部分唯一索引不会把两次失败合成一条。去重完全交给 dedup 表。Kafka payload 的 `trigger_type` 只进 `DispatchAttributes` 展示（人工 / 自动），**不进** fingerprint。

**SOE：** fingerprint **不含** 单次事件的时间 / 数值，**含 kind**。同一测点同一种事实连发：dedup 未命中则 `count+1`；dedup 命中则整笔成功返回、不 bump count。关闭后再来：部分唯一索引不再命中已 closed 行，INSERT 新开一条。BAD、UNCERTAIN、陈旧、恢复各自一张单，互不合并。

### Fingerprint

不要用 `|` 裸拼接（`cu_code` / `metric_id` / `task_id` 可能含分隔符）。

Dispatch 仍是 `v1:`。SOE 在键从自由文本点名换成 canonical `metric_id` + kind 时显式升到 `v2:`，不沿用 `soe:v1:`。

```
dispatch fingerprint = "v1:" + hex(sha256(canonical UTF-8))
soe fingerprint      = "v2:" + hex(sha256(canonical UTF-8))
```

字段之间用 `\x1f`（unit separator），顺序固定：

- dispatch：`dispatch` + tenant_id + task_id + event_id
- soe：`soe` + kind + tenant_id + cu_code + metric_id

**聚合粒度一旦落库即持久化契约**：以后若改成「整 CU 一条告警」，必须再升 fingerprint 版本，不能默默改哈希输入。

### Event ID

哈希输入与 fingerprint **同一套规范**：`\x1f` 分隔，禁止裸拼接。否则 `cu="AB", metric="C"` 与 `cu="A", metric="BC"` 会得到同一个 id，去重表会把第二次真实事件吞掉。

- dispatch：用 Envelope 已有 `event_id`
- SOE：`soe:v2:` + hex(sha256(canonical))

```
tenant_id \x1f cu_code \x1f metric_id \x1f kind \x1f RFC3339Nano(observed_at) \x1f quality \x1f FormatFloat(value) \x1f previous_or_empty
```

`FormatFloat` = `strconv.FormatFloat(x, 'g', 17, 64)`。`previous_or_empty` 在没有上一值时是空字符串。同一次事实重投 → 同一 id；时间、质量或值不同 → 不同 id。展示名和单位来自 `api/contracts` 描述符，不进 fingerprint。

### 写入语义

一条 SQL，**dedup INSERT 必须在 alarms upsert 之前**。隔离级别用 Postgres 默认 **READ COMMITTED**（不是 SERIALIZABLE）。23505 按 **ConstraintName** 分流：

| 约束名 | ingest `result` / `reason` | 含义 |
|---|---|---|
| `alarm_event_dedup_pkey` | `dedup_hit` / `none` | 精确一次命中，整笔成功 |
| `alarms_open_fingerprint_uidx` | `poison` / `fingerprint_collision` | 数据完整性问题，**不要**和 decode poison 绑同一条告警规则 |
| 其它 unique | `poison` / `unique` | 未预期的唯一冲突 |

ingest 侧不要先 load 再 `Touch()` 写回。乱序：较新的 SOE 先写、较旧的后到（不同 event_id）→ `count+1`，但 `last_*` 不回退。

---

## 规则

静态 YAML，无 DSL。未命中或禁用 → **dropped**（commit offset，**不写** dedup）。

| 规则 id | 默认 | 说明 |
|---|---|---|
| `dispatch-task-failed` | enabled，`critical` | 仅 `task.failed` |
| `soe-discrete-change` | enabled，`warning` | `kind=discrete_change` 且质量 GOOD |
| `soe-quality-bad` | enabled，`critical` | `kind=quality_bad` |
| `soe-quality-uncertain` | enabled，`warning` | `kind=quality_uncertain` |
| `soe-metric-stale` | enabled，`warning` | `kind=stale`。旧 good 值不是当前健康 |
| `soe-recovery` | enabled，`info` | `kind=recovery`。单独开单，不自动关闭故障单 |

`metric-ids` 空 = 契约注册表中的全部 metric。写入的 ID 必须 `ParseMetricID` 通过，厂商点名在启动时拒绝。未注册的入站 `metric_id` 按规则未命中丢弃，不回退成原字符串。

配置见 [`config/alarm.yaml`](../../config/alarm.yaml)。wire 契约见 `platform/event/telemetry`，`schema_version` 必须是 `v2`。

---

## HTTP 与鉴权

基路径 `/api/v1/tenants/:tenant_id/alarms`。**没有** `POST /alarms`（只从 Kafka ingest）。

| 方法 | 路径 | 权限 |
|---|---|---|
| `GET` | `/` | `read` |
| `GET` | `/:id` | `read` |
| `POST` | `/:id/ack` | `ack` |
| `POST` | `/:id/close` | `close` |

Catalog：`alarm:alerts` + `read` / `ack` / `close`。占位角色：viewer=`read`，operator=`read+ack+close`，admin=全部。Actor 来自 PEP，不从 body 取。路径 `tenant_id` 必须等于已验证身份的 owner。

ack / close 带期望 `version`，冲突 → **409** 并返回当前 `version`。

alarm 自身验签用户 JWT：`auth.mode` 两态 `enforce`（认证 + 鉴权，默认）/ `off`（全旁路，仅本地/测试）；`auth.idp.*` 配 issuer / JWKS，`auth.user.audience` 配用户 `aud`。alarm 无 gRPC 入站（事件走 Kafka），因此没有 `auth.service.allowlist`。

北向入口是 APISIX `/alarm/*`（OIDC + `proxy-rewrite` 剥前缀，放行 `GET` / `POST` / `OPTIONS`），
upstream 走 kind NodePort `:30087`（`ALARM_HTTP_UPSTREAM`）：

```bash
# 无 token → 401（OIDC）
curl --noproxy '*' -o /dev/null -w '%{http_code}\n' \
  http://127.0.0.1:9080/alarm/api/v1/tenants/default/alarms
# 带 Casdoor token → 服务内再判 RBAC（alarm:alerts）
curl --noproxy '*' -H "Authorization: Bearer $(make -s casdoor-token)" \
  http://127.0.0.1:9080/alarm/api/v1/tenants/default/alarms
```

绕过 APISIX 直连（调试）：`kubectl -n vpp port-forward svc/alarm 8087:8087`。

---

## 可观测性

ingest **只有这一条** Counter，禁止再拆 `alarm_ingest_poison_total` / `dropped_total` / `retry_total`：

```
alarm_ingest_total{source,result,reason}
```

- `source`：`dispatch` \| `soe`
- `result`：`ok` \| `dedup_hit` \| `dropped` \| `poison` \| `retry`
- `reason`：`none`（ok / dedup_hit）\| `rule` \| `decode` \| `db` \| `unique` \| `fingerprint_collision` \| `transient`

另有 `alarm_ingest_duration_seconds{source}`、`alarm_ack_conflict_total`、`alarm_close_conflict_total`。

消费循环层指标（fetch 数、fetch/commit 失败与瞬时重试、lag、毒消息跳过、最后提交时间）已统一在 platform：`app_kafka_consumer_*{service="alarm",source}`，不再有 `alarm_consumer_*`；说明见 `internal/platform/README.md`，告警与处置见 `config/prometheus-event-alerts.yaml` 与 `docs/EVENT_CONSISTENCY_RUNBOOK.md`。

**Open gauge（进程内）：** `alarm_open_alarms{source}`。新开 +1，close −1，SOE 合单不变。启动时 `CalibrateOpenAlarms` 扫一次 DB 校准；**校准查询不是每 scrape 都跑**，不要周期性 `SELECT COUNT(*) FROM alarms WHERE status <> 'closed'`。

**Lag：** kafka-go `ReadLag()` 不能和 consumer group 一起用。v1 用 `Reader.Stats().Lag`（最近一次 fetch 的 high-watermark 差，暴露为 `app_kafka_consumer_lag{service="alarm",source}`），不是 group committed lag。真 group lag 是下一刀。

毒消息看 `result="poison"`；数据完整性单独看 `reason="fingerprint_collision"`，不要和 `reason="decode"` 绑同一条阈值。

---

## 数据存储

Postgres 独立库 `alarm`（`migrations/alarm/000001_init.up.sql`）。不出站查其它业务库，不用 Redis。

| 表 | 说明 |
|---|---|
| `alarms` | 告警聚合；部分唯一索引 `alarms_open_fingerprint_uidx` |
| `alarm_event_dedup` | 只追加；PK 即 `alarm_event_dedup_pkey`；已有 `ingested_at` 索引给以后 retention |

---

## 目录结构

```
internal/alarm/
  cmd/main.go
  app.go  run.go  server.go
  application/{command,query}/
  domain/{model,port,service}/
  adapter/inbound/{http,kafka}/
  adapter/outbound/{postgres,notify}/
  metrics/
  config/  options/
```

---

## 依赖组件

| 组件 | 用途 |
|---|---|
| Postgres `alarm` 库 | 告警 + 去重表 |
| Kafka | `vpp.dispatch.events` / `vpp.soe.events` |
| Casdoor（可选） | `auth.mode` ≠ off 时的 JWT 验签与 PDP 策略同步 |
| Prometheus `:9107` | 指标 |

---

## 启动方式

需要 Postgres 已建 `alarm` 库（compose `migrations/initdb/70-alarm-db.sh` 会建库并跑 migration）。

```bash
make run-alarm
# 或
cd internal/alarm && go run ./cmd/main.go -c ../../config/alarm.yaml
```

端口：HTTP `:8087`，metrics `:9107`。kind 为 ClusterIP，无 extraPortMappings。

---

## 关键设计约定

1. **Fingerprint 管合单，dedup 表管精确一次。** `LastEventID` 不是唯一键。
2. **哈希契约不可默默改。** 分隔符是 `\x1f`，不是 `|`；改粒度必须新版本 + 迁移。
3. **一条 SQL，dedup 先行。** READ COMMITTED；23505 按约束名分流。
4. **无 POST /alarms。** Actor 来自 PEP。
5. **ingest 只用 `alarm_ingest_total`。** open gauge 进程内计数，启动校准一次。
6. **单副本。** 水平扩展靠分区 + 去重表，不要靠再加 replicas。

---

## 已知技术债（v1 故意不做）

- **closed 行与 `alarm_event_dedup` 无限堆积。** 正确性不受影响。retention 按 `ingested_at` 删即可，v1 不跑归档 job。
- SOE 无 Envelope；合成 event_id 依赖 `observed_at` 精度。schema 只接受 v2。
- 单副本消费者；表已经为分区扩展预留。
- 恢复事件单独开 info 单，不自动关闭质量 / 陈旧单。无 webhook、无 APISIX `/alarm/*`。
- `app_kafka_consumer_lag{service="alarm"}` 是 Stats 水位，不是 group committed lag。
