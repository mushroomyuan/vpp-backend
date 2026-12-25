# vpp-telemetry 代码与架构审查报告

- **审查日期**：2026-12-25
- **审查范围**：`internal/telemetry/` 全量非测试源码（入口装配、配置、domain、application、inbound gRPC/HTTP、outbound TimescaleDB/Redis/Kafka/InfluxDB）及 `api/telemetry/proto/`
- **单测基线**：`go test ./...` 全部通过（6 个测试包全绿）

---

## 问题总览

| 编号 | 级别 | 状态 | 类别 | 概要 | 位置 |
|---|---|---|---|---|---|
| T-1 | **P0** | ✅ 已修复 | 逻辑 Bug | `Snapshot.Apply` 未防御乱序/迟到样本，会回退快照状态并误发 SOE | `domain/model/snapshot.go` |
| T-2 | **P0** | ✅ 已修复 | 接口 Bug | `toGRPCError` 字符串匹配漏掉多数领域校验错误，客户端参数错返回 `500 Internal` | `adapter/inbound/grpc/converter.go` |
| T-3 | **P1** | ✅ 已修复 | 参数校验 Bug | `QueryCondition.Validate` 漏检 `StartTime`/`EndTime` 零值 | `domain/model/query_condition.go` |
| T-4 | **P1** | ✅ 已修复 | 参数校验 Bug | `QueryAggregation` 静默将非法/缺省 `AggFunction` 当成 `AVG`，领域层未校验函数合法性 | `adapter/inbound/grpc/converter.go`、`domain/model/aggregation.go` |
| T-5 | **P1** | ✅ 已修复 | 安全 / 校验 | `GetSnapshot` / `GetFleetSnapshot` 未校验 `TenantID`/`CUCode` 非空；`TenantID` 含通配符可引发 Redis `SCAN` 跨租户扫描 | `application/query/get_snapshot.go`、`get_fleet_snapshot.go` |
| T-6 | **P1** | ✅ 已修复 | 并发 / 一致性 | 快照「读 → Apply → 写」非原子，并发上报或多副本存在 Lost Update（已补单实例分片锁） | `application/command/ingest_telemetry.go` |
| T-7 | **P1** | ✅ 已修复 | 性能 / OOM | `QueryAggregation` 与 `QueryTelemetry` 无结果集/最小步长上限；`GetFleetSnapshot` 存在 `SCAN` 后 N+1 逐个 `GET` | `timescaledb/repository.go`、`redis/snapshot_store.go` |
| T-8 | **P2** | ✅ 已修复 | 可靠性 / 运维 | Kafka 改造后未对生产环境空 `brokers` 做 fail-fast 校验，`PublishSOE` 返回错误被静默吞掉 | `options/options.go`、`application/command/ingest_telemetry.go` |
| T-9 | **P2** | ✅ 已修复 | 资源泄漏 / 健壮性 | `server.go` 启动失败路径漏关 `kafkaPublisher` / `authzWiring`；`http.Server` 未配置读写超时 | `server.go` |
| T-10 | **P2** | ✅ 已修复 | 架构 / 成本 | 移除未使用的 `telemetry_15m` 连续聚合，新增可配置的 `add_retention_policy`（默认 90 天） | `adapter/outbound/timescaledb/schema.go` |
| T-11 | **P3** | ✅ 已修复 | 边界细节 | HTTP 屏蔽 `:ingest` 改为 `HasSuffix`；`pgIntervalString` 改整数除法 + `Step >= 1s` 防护 | `adapter/inbound/http/gateway.go`、`timescaledb/repository.go` |
| T-12 | **P3** | ✅ 已修复 | 死代码 / 清理 | 移除 `adapter/outbound/influxdb` 与 `go.mod` 依赖；删除 `aggSelectClause`；修正过时注释与默认端口 | `adapter/outbound/influxdb/`、`timescaledb/mapper.go`、`options/options.go` 等 |

---

## 详细审查记录

### T-1 [P0] `Snapshot.Apply` 未处理乱序/迟到样本

- **位置**：`internal/telemetry/domain/model/snapshot.go:53-77`
- **现状**：
  ```go
  for _, m := range record.Metrics {
      prev, exists := s.Metrics[m.MetricID]
      gapStale := exists && sampleWentStale(prev, record.Timestamp, staleAge)
      ...
      s.Metrics[m.MetricID] = MetricState{
          MetricID:   m.MetricID,
          Value:      m.Value,
          ObservedAt: record.Timestamp,
          Quality:    m.Quality,
      }
  }
  s.UpdatedAt = record.Timestamp
  ```
- **问题**：
  1. `sampleWentStale` 中专门判断了 `!at.After(prev.ObservedAt)` 返回 `false`，但 `Apply` 主体却无条件覆盖 `s.Metrics[m.MetricID]` 并将 `s.UpdatedAt` 设为 `record.Timestamp`。
  2. 当网络乱序、gateway 重试旧批次或设备补传历史数据时，较旧的样本会**把快照中的新值覆盖回旧值**，把 `UpdatedAt` 往回拨（导致 `IsStale` 误判），并且会基于“新状态 → 旧状态”的逆向跳变**误发 `discrete_change` / `quality_bad` / `recovery` SOE**。
- **建议**：
  - 按指标比较时间戳：`if exists && !record.Timestamp.After(prev.ObservedAt)` 时跳过该指标的快照覆盖与 SOE 判定（仍保留历史落库）。
  - `s.UpdatedAt` 仅单调递增：`if record.Timestamp.After(s.UpdatedAt) { s.UpdatedAt = record.Timestamp }`。

---

### T-2 [P0] `toGRPCError` 字符串匹配漏掉多数领域校验错误，误返回 `Internal (500)`

- **位置**：`internal/telemetry/adapter/inbound/grpc/converter.go:23-44`
- **现状**：
  ```go
  if strings.Contains(lower, "required") ||
      strings.Contains(lower, "invalid") ||
      strings.Contains(lower, "domain_err") {
      return status.Error(codes.InvalidArgument, msg)
  }
  return status.Error(codes.Internal, msg)
  ```
- **问题**：
  以下来自 `domain/model/telemetry_record.go` 和 `domain/model/aggregation.go` 的参数校验错误消息**全都不包含** `required`、`invalid` 或 `domain_err`：
  - `"domain: missing tenant_id"` / `"domain: missing cu_code"`
  - `"domain: timestamp cannot be zero"`
  - `"domain: telemetry record must contain at least one metric"`
  - `"domain: aggregation query must specify tenant_id and cu_code"`
  - `"domain: aggregation query time range cannot be zero"`
  - `"domain: start_time cannot be after end_time"`
  - `"domain: aggregation step must be a positive duration"`
  - `"domain: aggregation query must specify at least one function"`
  结果导致客户端传入合法格式但缺失必填项或时间倒挂的请求时，gRPC 返回 `codes.Internal`（HTTP 映射为 `500 Internal Server Error`），污染服务端 5xx 告警指标且误导调用方重试。
- **建议**：在 `domain/errors.go` 定义统一的哨兵错误（如 `ErrInvalidArgument` / `ErrValidation`），领域校验使用 `fmt.Errorf("%w: ...", domain.ErrInvalidArgument)`，在 `toGRPCError` 中用 `errors.Is(err, domain.ErrInvalidArgument)` 精确映射，彻底去掉脆弱的字符串匹配。

---

### T-3 [P1] `QueryCondition.Validate` 漏检 `StartTime` / `EndTime` 零值

- **位置**：`internal/telemetry/domain/model/query_condition.go:30-42`、`internal/telemetry/application/query/query_telemetry.go:46-55`
- **问题**：
  - `AggregationQuery.Validate()` 检查了 `StartTime.IsZero() || EndTime.IsZero()`，但 `QueryCondition.Validate()` 漏掉了该检查。
  - 当调用方未传 `StartTime` 和 `EndTime`（均为零值）时，`EndTime.Sub(StartTime) == 0 <= 30d` 且 `!StartTime.After(EndTime)`，请求会直接穿透到 TimescaleDB 执行 `ts >= '0001-01-01' AND ts < '0001-01-01'` 并返回空数组，而非拒绝非法请求。
  - 若 `StartTime` 为零而 `EndTime` 非零，`EndTime.Sub(StartTime)` 会因 `time.Duration` 溢出（最大约 290 年）返回 `math.MaxInt64`，被误报为“超过 30 天窗口”而非“缺少开始时间”。
- **建议**：在 `QueryCondition.Validate()` 中补充 `StartTime.IsZero() || EndTime.IsZero()` 检查，并在 `QueryTelemetryHandler` 中先调用 `cond.Validate()` 再检查 `maxQueryRange`。

---

### T-4 [P1] `QueryAggregation` 静默吞掉非法 `AggFunction`，领域层缺少枚举校验

- **位置**：`internal/telemetry/adapter/inbound/grpc/converter.go:96-113`、`internal/telemetry/domain/model/aggregation.go:34-54`
- **问题**：
  1. `aggFunctionProtoToDomain` 的 `default` 分支把 `AGG_FUNCTION_UNSPECIFIED`（0）或未知枚举值静默转成 `model.AggAvg`，调用方传错参数不会被发现。
  2. `AggregationQuery.Validate()` 只检查了 `len(q.Functions) == 0`，没有校验切片中的每个 `AggFunction` 是否属于已知集合。若通过内部调用传入未知值，`buildAggSQL` 会拼出空的聚合列列表，产生非法 SQL 语法错误。
- **建议**：`aggFunctionProtoToDomain` 对未知枚举保留空值或返回错误，并在 `AggregationQuery.Validate()` 中显式校验每个 `AggFunction` 合法性。

---

### T-5 [P1] `GetSnapshot` / `GetFleetSnapshot` 缺少入参校验与 Redis glob 注入风险

- **位置**：`internal/telemetry/application/query/get_snapshot.go`、`get_fleet_snapshot.go`、`adapter/outbound/redis/keys.go`
- **问题**：
  1. `GetSnapshot` 未校验 `TenantID` / `CUCode` 非空；`GetFleetSnapshot` 未校验 `TenantID` 非空（而 `GetSnapshots` 做了校验）。
  2. `GetFleetSnapshot` 拼接 `tenant:%s:cu:*:snapshot:v2` 作为 Redis `SCAN MATCH` glob 模式。若 `TenantID` 包含 `*`、`?`、`[` 等 glob 字符（尤其在 gRPC 直连或内部调用场景无 HTTP path tenant binding 时），会跨租户匹配并返回其他租户的快照。
  3. 三个快照接口的 `StaleAgeSeconds < 0` 在 `handlers.go` 中被静默当成 0（退回 5 分钟默认值），而不是报错。
- **建议**：统一在应用层校验 `TenantID`（及 `CUCode`）非空且不含 Redis glob/分隔符字符（`:`、`*`、`?`、`[`、`]`）；对负数 `StaleAgeSeconds` 返回 `InvalidArgument`。

---

### T-6 [P1] 快照读改写非原子（Lost Update）

- **位置**：`internal/telemetry/application/command/ingest_telemetry.go:112-146`
- **问题**：
  - `Find` → `Snapshot.Apply` → `Save` 是无锁的 Read-Modify-Write。
  - 若同一 CU 在同一时刻并发上报两批不同指标（或未来横向扩容至多副本），后写入的整文档会覆盖先写入的指标更新，同时两次 `Apply` 都基于旧基线计算，导致 SOE 重复或漏发。
- **建议**：
  - 短期（单副本）：在应用层按 `(tenantID, cuCode)` 加分片互斥锁（striped mutex）串行化同 CU 的 `Find→Apply→Save`。
  - 长期（多副本）：改用 Redis Lua 脚本或 `WATCH/MULTI/EXEC` 乐观锁（按 metric 维度比对 `ObservedAt` 做条件更新）。

---

### T-7 [P1] 查询链路的性能与 OOM 隐患

- **位置**：
  - `internal/telemetry/adapter/outbound/redis/snapshot_store.go:67-98`
  - `internal/telemetry/adapter/outbound/timescaledb/repository.go:57-105, 115-186`
- **问题**：
  1. **`GetFleetSnapshot` N+1 查询**：`FindAll` 每次 `SCAN` 拿到最多 100 个 key 后，在循环里**逐个串行调用 `s.client.Get`**，而不是直接复用 `MGet`。租户下有 1000 台 CU 时会产生 1000+ 次网络 RTT。
  2. **`QueryAggregation` 无 bucket 数量上限**：30 天窗口配合 `StepSeconds=1` 最多产生 259 万个 bucket，服务端一次性全量扫库并全部装入 Go 切片，极易 OOM。
  3. **`QueryTelemetry` 无分页/行数上限**：30 天高频原始采样同样一次性全量读入 `rawRows` 再重组，无 `LIMIT` 保护。
- **建议**：
  - `FindAll` 改为每批 `SCAN` 得到的 `keys` 直接用一次 `MGet` 拉取（可将 RTT 降低 100 倍）。
  - `QueryAggregation` 增加最大 bucket 数限制（如 `window / step <= 10000`）或最小步长约束。
  - `QueryTelemetry` 增加合理的默认/最大行数上限或游标分页。

---

### T-8 [P2] Kafka 改造遗留：空 `brokers` 静默降级与 `PublishSOE` 错误丢弃

- **位置**：`internal/telemetry/options/options.go:154-202`、`internal/telemetry/application/command/ingest_telemetry.go:149-151`
- **问题**：
  1. 对比 `resource` 服务在 `APP_ENV` 非 `dev|local|test|ci` 时若 `kafka.brokers` 为空直接拒绝启动，`telemetry` 的 `options.Validate()` 没有该校验；生产环境若漏配 `kafka.brokers`，SOE 会全部静默丢弃（且只在 `Debug` 级别打日志，生产默认 `Info` 级别完全不可见）。
  2. `IngestTelemetry` 中 `_ = h.publisher.PublishSOE(ctx, event)` 完全忽略返回值。虽然 writer 是异步的，但 `json.Marshal` 失败或 `ctx` 已取消导致的同步错误也会被静默吞掉，没有任何日志或失败指标。
- **建议**：
  - 参照 `resource` 在非开发/测试环境对空 `kafka.brokers` 做启动校验（或至少改为 `Warn` 日志 + 指标计数）。
  - `IngestTelemetry` 检查 `PublishSOE` 返回的 `err`，记录 `Warn/Error` 日志并打 `countMetric("soe", "publish", "failure")`。

---

### T-9 [P2] `server.go` 初始化失败资源泄漏与 HTTP 服务器缺少超时配置

- **位置**：`internal/telemetry/server.go:104-240`
- **问题**：
  1. `eventPublisher := kafka.NewEventPublisher(kafkaCfg)` 创建后，后续 `authz.Wire`、`RegisterCollector`、`NewVerifier`、`httpgw.Mount` 任一步失败返回时，均未调用 `eventPublisher.Close()`（以及成功构造后的 `authzWiring` 清理）。
  2. `Run()` 中若 `net.Listen("tcp", s.cfg.GRPCAddr)` 失败直接返回，已打开的 `tsPool`、`redisClient`、`kafkaPublisher`、`metricsCancel`、`gatewayCancel` 均未释放。
  3. `httpSrv: &http.Server{Addr: appCfg.HTTPAddr, Handler: ginEngine}` 未配置 `ReadHeaderTimeout` / `ReadTimeout` / `WriteTimeout` / `IdleTimeout`，存在慢连接（Slowloris）耗尽连接风险。
- **建议**：在 `createServer` 中用 `ok` 标志 + `defer` 统一回收失败时的已初始化资源；为 `http.Server` 补齐 `ReadHeaderTimeout`（如 10s）与 `IdleTimeout`（如 60s）。

---

### T-10 [P2] `telemetry_15m` 连续聚合维护但未用 & 超表缺少 Retention

- **位置**：`internal/telemetry/adapter/outbound/timescaledb/schema.go:63-95`
- **问题**：
  1. 启动时创建的 `telemetry_15m` 连续聚合每 5 分钟由 TimescaleDB 后台 worker 刷新一次，持续占用 CPU/IO 与磁盘空间，但 `AggregationStore.Query` 始终直接查询原始表 `telemetry_records`，从未读取 `telemetry_15m`。
  2. `telemetry_records` 未配置 `add_retention_policy`，长期运行磁盘无限增长。
- **建议**：要么在 `QueryAggregation` 中对 `Step >= 15m`（且对齐 15 分钟边界）的查询路由到 `telemetry_15m` 真正发挥其价值，要么暂时移除无用的 `telemetry_15m` 物化视图与刷新策略以减少无效后台负载；并按业务保留期补充 `add_retention_policy`（可配置开关/天数）。

---

### T-11 [P3] 若干边界细节

1. **HTTP 屏蔽 `:ingest` 的方式**：`adapter/inbound/http/gateway.go:22` 使用 `strings.Contains(c.Request.URL.Path, ":ingest")`。虽然约定 `CUCode` 为 UUID，但更稳妥的做法是匹配后缀 `strings.HasSuffix(c.Request.URL.Path, ":ingest")`。
2. **`pgIntervalString` 亚秒截断**：`adapter/outbound/timescaledb/repository.go:191-202` 中 `default: return fmt.Sprintf("%d seconds", int(d.Seconds()))`，若内部调用传入 `< 1s` 的 `time.Duration`，会被截断为 `"0 seconds"` 触发 DB 错误（可在 `AggregationQuery.Validate()` 中明确要求 `Step >= time.Second` 或使用 `int64(d / time.Second)`）。

---

### T-12 [P3] 死代码、多余依赖与配置/注释漂移

1. **遗留 InfluxDB 适配器与重型依赖**：`internal/telemetry/adapter/outbound/influxdb/`（`store.go`、`flux.go`）无任何引用，却在 `internal/telemetry/go.mod` 中引入 `github.com/influxdata/influxdb-client-go/v2` 及其传递依赖，建议移除以精简模块依赖与构建体积。
2. **未使用的函数**：`internal/telemetry/adapter/outbound/timescaledb/mapper.go:100-147` 的 `aggSelectClause` 从未被调用（dead code）。
3. **残留的过时注释**：
   - `options/options.go:30`：`Auth configures gRPC identity middleware (x-userinfo / Casdoor) for read RPCs`（实际已改为 HTTP user JWT + gRPC service token）。
   - `timescaledb/repository.go:189`：`that can be cast via $1::interval inside a Flux query`（Flux 是 InfluxDB 语法）。
   - `redis/snapshot_store.go:20`：注释写 key 为 `tenant:{tenantID}:cu:{cuCode}:snapshot`，遗漏 `:v2` 后缀。
   - `run.go`：仍保留 `ConsulAddr` 注册分支，而全局架构已移除 Consul。
4. **代码默认端口与项目约定冲突**：`options/options.go:126-129` 默认 `GRPCAddr: ":9092"`（与 Kafka 默认端口冲突，仓库 YAML 为 `127.0.0.1:5003`）、`MetricsAddr: ":9093"`（仓库 YAML 为 `127.0.0.1:9103`），建议对齐为 `:5003` / `:8090` / `:9103`。
