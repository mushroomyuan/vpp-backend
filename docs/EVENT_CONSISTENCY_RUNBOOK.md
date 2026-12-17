# 事件一致性与对账 Runbook

> 适用服务：`resource`（生产者）、`gateway` / `dispatch` / `alarm`（消费者）、gateway 派生状态。
> 相关告警：`config/prometheus-event-alerts.yaml`。

## 1. 一致性模型（先读这段再看告警）

| 层 | 机制 | 保证 |
|---|---|---|
| 写库 + 发事件 | 事务型 outbox + 同步 ack（`Async=false` + acks=all，由 `platform/kafka` 统一构造） | 库改了事件一定落 outbox；`published` = broker 已确认 |
| 事件投递 | OutboxRelay 批量 + 指数退避 + `dropped` 终态 | at-least-once；毒消息不会无限重试 |
| 消费 | gateway / dispatch / alarm 的消费者（统一 `RunConsumer`） | 秒级收敛；lag / poison 看 `app_kafka_consumer_*` |
| 收敛兜底 | Gateway `MappingReconciler`（默认 5m 一轮） | 丢事件 / Kafka 长期不可用也能自动修复 |
| 安全 | decision 的 `resource_revision` fence；gateway 版本守卫 | 绝不用陈旧数据做不可逆动作 |

**结论：不要因为 Kafka 不可用而停写资源服务。** 写路径与事件路径已经解耦，停写只会把事件延迟放大成可用性事故。

## 2. 告警 → 处置

### 2.1 `ResourceOutboxBacklogGrowing`（warning）

症状：`app_outbox_pending_rows > 0` 且 `app_outbox_oldest_pending_age_seconds > 300`。

排查顺序：
1. `docker ps | grep kafka` / 集群 Kafka 状态；broker 是否可连（`kafka-topics.sh --bootstrap-server ... --list`）。
2. topic 是否存在：`vpp.resource.events`。**生产环境 `kafka.allow-auto-topic-creation` 默认关闭**，topic 必须预先创建；即使打开自动建 topic，首次也可能拿到 `Unknown Topic Or Partition`（建 topic 是异步的）。先建 topic 再判断其他原因。
3. `SELECT status, count(*), min(created_at) FROM resource_event_outbox GROUP BY status;`
4. `SELECT last_error FROM resource_event_outbox WHERE status='pending' ORDER BY created_at LIMIT 5;` 看具体错误（DNS、认证、超大消息）。
5. `/metrics` 里 `app_outbox_publish_failed_total` 是否持续增长。

处置：
- Kafka 恢复后无需人工干预，relay 会自动 drain（每 tick 最多 `outbox-batch-size` 条，默认 100/s）。
- 需要临时降速/提速：调整 `resource.outbox-poll-interval` / `outbox-batch-size` 后重启。
- **不要**手工把 pending 改成 published，也**不要**手工插入事件。

### 2.2 `ResourceOutboxDroppingEvents`（warning）

`dropped` 表示事件**永远发不出去**（payload 无法序列化 / 超过 `kafka.max-message-bytes`，默认 983040 字节 = 1 MiB 批 − 64 KiB 协议开销）。这些事件不会重试，必须人工对账：

```sql
SELECT id, tenant_id, event_type, resource_id, last_error, dropped_at
FROM resource_event_outbox WHERE status = 'dropped' ORDER BY dropped_at DESC;
```

- 若是 `resource.deleted` / `lifecycle.changed`：确认对应 gateway mapping 已禁用（见 2.4 的手工修复 SQL）；若没有，按 2.4 处理。
- 修复根因（例如超大 payload 的来源）后再清理：确认无需回放后可 `DELETE` 这些行。

### 2.3 `MappingReconcileStalled`（warning）

连续 15 分钟没有“无跳过”的对账周期。说明**派生状态停止收敛**。

1. 看 gateway 日志：`component=MappingReconciler`，`mapping reconciler: list tenants failed` / `cu state unavailable, skipping`。
2. 最常见原因：resource 不可达，或 **allowlist 未放行** `GetResourceDetail`（`PermissionDenied`）。检查 `config/resource.yaml` 中 `resource.auth.service.allowlist` 是否包含：
   ```yaml
   - method: /resourcepb.ResourceService/GetResourceDetail
     callers: [vpp-gateway-svc]
   ```
   镜像内的配置文件是烘焙的，改完 YAML 需要重新构建/发布。
3. `app_mapping_reconcile_skipped_total` 持续增长而 `checked` 不涨 → 全部请求失败。
4. 修复依赖后，下一轮（≤5m）会自动恢复；`app_mapping_reconcile_last_success_timestamp_seconds` 会跳到当前时间。

### 2.4 `MappingDriftRepaired`（info）

对账修复了不一致（mapping 被自动 disable）。说明：**有 disable 事件丢失或延迟**。

- 信息级，通常无需操作；关注它与 `ResourceOutboxBacklogGrowing` 的时间相关性。
- 如果 `drift` 持续大量出现而 outbox 指标正常，说明事件在生产端就没产生（检查 resource 命令是否走了 outbox 路径），或者消费者被跳过（`skipped`）。

手工修复单个 mapping（应急）：

```sql
-- gateway 库
SELECT id, tenant_id, cu_code, status, resource_version
FROM device_mappings WHERE cu_code = '<cu-id>';

UPDATE device_mappings
SET status = 'disabled', updated_at = NOW()
WHERE tenant_id = '<tenant>' AND cu_code = '<cu-id>' AND status = 'active';
```

> 重新启用映射仍是**显式操作**（调 `DisableMapping` 的反向管理接口 / 重建 mapping），对账不会自动启用任何东西。

### 2.5 `KafkaConsumerLagHigh`（warning）

症状：`app_kafka_consumer_lag{service,source} > 1000` 持续 10 分钟。

`lag` 来自 kafka-go `Reader.Stats().Lag`（最近一次 fetch 的 high-watermark 差），**不是** consumer group 的 committed lag（group consumer 用不了 `ReadLag`）。它只在上次 fetch 时更新，可能滞后于真实积压。

排查：
1. 服务是否活着、消费者是否启动：`app_kafka_consumer_messages_total{service,source}` 是否增长；`kafka.brokers` 为空时消费者按设计 no-op（只 warn，不报错）。
2. 是否卡在 handler 重试：`app_kafka_consumer_handler_errors_total` 是否增长，日志关键字 `kafka: transient ingest, retrying same message`（`component` 为 `LifecycleConsumer` / `CommandResultConsumer` / `AlarmDispatchConsumer` / `AlarmSOEConsumer`）。
3. 依赖是否变慢或不可用：DB、resource gRPC（gateway）、gateway gRPC（dispatch）。看 error 日志与依赖服务指标。
4. 消费能力是否不足：看 CPU、单条处理耗时（alarm 的 `alarm_ingest_duration_seconds`）。

处置：依赖恢复后 lag 会自动回落；gateway 的派生状态另有 `MappingReconciler` 兜底，dispatch / alarm 没有对账，长时间积压要评估数据延迟的影响。提高并发只能靠增加分区 + 组内副本（同一分区同一时刻只被一个成员消费）。

### 2.6 `KafkaConsumerStalled`（warning）

症状：`lag > 0` 且 `app_kafka_consumer_last_processed_timestamp_seconds` 距今超过 15 分钟（持续 5 分钟）。

含义比 lag 更明确：**消费者仍有积压，但已经 15 分钟没提交过任何 offset**。常见原因：
1. 同一条消息瞬时错误无限重试（退避 `kafka.retry-backoff`，默认 2s）——`handler_errors` 会持续增长。
2. handler 挂死（依赖调用没有超时，被 DB / gRPC 阻塞）。
3. 永久错误被错误分类为可重试（返回了 `Commit=false`）：日志里 `result/reason` 一直不变。

排查与处置：
- 先按 2.5 的第 2、3 步查依赖与日志。
- 依赖恢复后会自动追平；如需丢弃一条确认无用的消息，**不要手工改 offset**：让代码把该错误分类为 poison（`Commit=true`），或在明确接受派生状态不一致的前提下走对账补齐。
- gateway 的 mapping 最终会由 `MappingReconciler` 修复；dispatch / alarm 的丢失消息需按业务口径处理。

### 2.7 `KafkaConsumerPoisonMessages`（warning）

症状：`increase(app_kafka_consumer_poison_total[15m]) > 0`，标签带 `service` / `source` / `reason`。

poison = 消息被判定为永久不可处理，**已 commit 跳过**（避免卡住分区）。`reason` 常见值：`decode`（信封/payload 解不开）、`invalid`（缺必填字段、domain 拒绝、状态机非法）；alarm 另有 `rule`、`unique`、`fingerprint_collision` 等。

- `decode`：看日志 `kafka: poison ... committing skip` / `failed to deserialise ...`，检查生产方 schema / 版本，或事件是否被写坏。
- `invalid`：通常是生产方字段与消费方预期不一致，或重复/乱序事件撞上终态；结合日志里的 `error` 判断。
- 事件已被跳过：gateway 的 mapping 由 `MappingReconciler` 兜底；dispatch 的命令结果丢失会让 task 停到超时；alarm 的告警可能缺失，需按事件 ID 补查。
- 修复根因后可以对账收敛，但关键业务数据需要人工补齐。

### 2.8 `KafkaConsumerHandlerErrors`（warning）

症状：10 分钟内 `app_kafka_consumer_handler_errors_total` 增量超过 10（持续 5 分钟）。

该计数包括 fetch 失败、commit 失败，以及 handler 返回 `Commit=false` 的瞬时重试（**每次重试都 +1**）。默认 2s 退避下，一条卡住的消息 10 分钟约 300 次。

- 短时 broker / coordinator / DB 抖动通常远低于阈值。
- 持续增长说明消费者在空转重试：按 2.6 的步骤区分依赖故障和错误分类问题。

## 3. Kafka 故障期间与恢复后

**期间**（预期行为，不是故障）：
- resource 写请求照常成功（outbox 缓冲）。
- gateway 绑定缓存靠 TTL 30s 回源，遥测路由基本不受影响。
- mapping 的禁用延迟 ≤ 对账周期（默认 5m）——这是可承诺的 staleness 上界。
- 控制面不受影响：decision 用 `resource_revision` 在执行前 fence，不依赖事件。

**恢复后**：
1. 观察 `app_outbox_pending_rows` 归零、`app_outbox_oldest_pending_age_seconds` 回落。
2. 观察 `app_mapping_reconcile_drift_total` 是否出现一波增长——出现属正常（对账在修复窗口期留下的 drift），确认后不再增长即可。
3. 若窗口期内产生了需要清理的脏数据（例如已删 CU 的遥测仍被接收），按业务口径清理，并在 `docs/EVENT_CONSISTENCY_RUNBOOK.md` 记录本次事件。
4. 观察各消费者 `app_kafka_consumer_lag` 回落；`app_kafka_consumer_poison_total` 不应因重放而增长（出现 `decode` poison 说明事件格式或版本有问题）。

## 4. 对账开关与事件投递配置

### 4.1 对账（gateway）

```yaml
# config/gateway.yaml
mapping-reconcile:
  interval: 5m     # 一轮间隔
  batch-size: 200  # 每租户每轮最多检查的 mapping 数（大租户轮转覆盖）
  dry-run: false   # true = 只统计不写库
```

- **首次上线建议 `dry-run: true`**，观察 1–2 轮：`checked` 是否接近 active mapping 数、`drift` 是否符合预期、`skipped` 是否长期为 0。
- 确认无误后改 `dry-run: false` 并重启 gateway。
- 需要紧急停用对账：`dry-run: true` 或把 `interval` 调大（无破坏性副作用）。

### 4.2 生产端 producer（resource / gateway / dispatch / telemetry）

```yaml
# config/resource.yaml（其余服务的 kafka 段同名同义）
kafka:
  allow-auto-topic-creation: true   # 仅本地；生产必须 false 或删掉（代码默认 false）
  max-message-bytes: 983040         # 单事件上限，必须 ≤ broker 的 message.max.bytes
```

- **topic 必须预创建**（生产）：`vpp.resource.events`、`vpp.command.events`、`vpp.dispatch.events`、`vpp.soe.events`。自动建 topic 默认关闭，漏建会让生产者持续失败并在 `/metrics` 里表现为投递错误，而不是静默降级。
- `max-message-bytes` 大于 broker 的 `message.max.bytes` 时，超限事件会被 broker 拒绝（`MessageSizeTooLarge`）并进入 `dropped` 终态；小于实际需要时会误判正常事件为超限。改动必须两侧一起调。

## 5. 迁移与回滚

| 迁移 | 内容 | 回滚 |
|---|---|---|
| `migrations/resource/000009_event_subject_version` | outbox 增加 `subject_version` | `DROP COLUMN`，旧代码可继续运行 |
| `migrations/gateway/000002_mapping_resource_version` | mapping 增加 `resource_version` | `DROP COLUMN` |

- 两列都有默认值 0，滚动升级期间新旧版本可共存。
- `subject_version = 0` 的事件按“未知版本”处理：消费端**无条件** disable（保持旧行为），不会误拒。
- docker 初始化的库不走 golang-migrate，需要手工执行上面的 `ALTER TABLE`，或重建数据卷。

## 6. 不要做的事

- ❌ 不要因为 Kafka 挂了就让 resource 写接口返回 5xx（只会放大故障，换不来一致性）。
- ❌ 不要手工改 outbox 行状态（`published` / `dropped`）。
- ❌ 不要把 readiness 绑到 Kafka 或 resource（会摘掉管理面副本）。
- ❌ 不要让对账自动“启用” mapping（启用必须是人的决定）。
- ❌ 不要用 `updated_at` 做版本比较（同毫秒并发会乱序）；用 `subject_version` / `resource_version`。
