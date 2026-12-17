# Architecture & Coding Hard Rules

> 适用于 `internal/<service>` 下的业务服务：`resource` / `decision` / `dispatch` / `gateway` / `alarm` / `telemetry` / `forecast`。
> 这些规则守住模块边界、分层方向和数据一致性；违反会引入静默 bug，PR 必须逐条检查。

---

## 1. 模块与跨服务边界

- 每个服务一个独立 Go module（`internal/<svc>/go.mod`），`tests/integration` 也是独立 module，仓库没有根 `go.mod`。
- 服务内只允许 import：本服务包、`api/contracts`、`api/<svc>/proto/gen`、`internal/platform/*`（共享库，如 decorator / logging / metrics / authz / telemetry）。
- **禁止** import 另一个服务的 `domain` / `application` / `adapter` / `infrastructure` 包。跨服务只通过 gRPC / HTTP / Kafka + 契约类型交互。
- 跨服务共享词汇（`MetricID`、`ScopeType`、事件载荷等）放 `api/contracts` 或 `platform/event/<domain>`，不要在服务内另立同义类型或直接传 proto 类型。
- 禁止跨服务直连数据库；一个服务只读写自己的库。跨服务的数据需求走接口或事件，不共享表。

---

## 2. 服务内部结构与装配

### 2.1 两种内部形态（同一服务内不得混用）

| 形态 | 服务 | 持久化位置 |
|---|---|---|
| 分层式 | resource / dispatch / gateway | `infrastructure/persistent/<db>` 放 GORM Model + SQL + 事务原语；`adapter/outbound/<db>` 放端口实现 + 领域转换 + 错误翻译 |
| 紧凑式 | decision / alarm / telemetry / forecast | `adapter/outbound/<db>` 直接实现端口，内含 SQL / 驱动 / 行结构体与领域转换 |

新增持久化后端时按所在服务的既有形态实现；不要在一个服务里既放 `infrastructure` 层又在 adapter 里直接写 SQL。

### 2.2 目录基线

```
internal/<svc>/
  cmd/main.go          薄入口：<svc>.NewApp("<binary>").Run()
  app.go               cobra + viper：flag、配置文件、环境变量
  run.go               进程级初始化（logging / tracing / 注册中心）后调用 createServer
  server.go            组合根：依赖装配 + 生命周期（errgroup + 优雅退出）
  options/             viper 映射结构体（mapstructure tag）+ Validate() []error
  config/              校验后的强类型 Config + CreateFromOptions
  domain/              实体、值对象、领域服务、错误哨兵、端口
  application/         CQRS 用例；application/port 放仅用例需要的下游端口
  adapter/inbound/     grpc / http / kafka
  adapter/outbound/    postgres / kafka / 下游 gRPC client
  infrastructure/      仅分层式：GORM Model、SQL、Tx 原语、查询 builder
  metrics/             服务级 Prometheus 指标
```

### 2.3 装配规则

- 组合根是 `app.go` / `run.go` / `server.go` 三件套，只有这里可以 import 具体的 adapter、infrastructure 实现。其他包一律只依赖端口和 `Application`。
- `server.go` 的 `createServer` 是唯一装配点：metrics → DB → infra repo → adapter repo → 下游 client → `application.NewApplication` → inbound server → authz 装配。
- 配置分层：`options`（YAML/环境变量映射 + 校验）→ `config`（强类型，`CreateFromOptions`）→ 注入到装配代码。`domain` / `application` 不得 import `config` 或 `options`，只接收配置值（duration、开关、依赖）。
- 凭证、地址等运行期配置只从 `config.Config` 读取，不散落 `os.Getenv`。
- 启动顺序与关闭顺序都在 `server.go`：启动 metrics → DB → client → server；关闭时停流量 → drain worker → 关 publisher/consumer/client → 最后停 metrics。

---

## 3. 分层依赖方向（不可违反）

| 层 | 允许 import | 禁止 import |
|---|---|---|
| `domain` | 本服务 `domain/*`、`api/contracts`、`platform/event/<domain>` 的纯常量/载荷类型 | `application`、`adapter`、`infrastructure`、`platform` 运行时包（logging / metrics / telemetry / db） |
| `application` | `domain/*`、`application/*`、`platform` 公共库 | `adapter`、`infrastructure` |
| `adapter/inbound` | `application`、`domain` 类型、`platform`、协议库 | `infrastructure`、其他 adapter 包 |
| `adapter/outbound` | `domain` 端口/模型、`application/port`、`infrastructure`（仅分层式）、`platform` | `application/command`、`application/query` |
| `infrastructure` | 外部库、本包 `*Model`、`platform` 基础库 | 本服务 `domain` / `application` / `adapter` |

- 不要用「工具包」绕过方向：`domain` 里出现 `logrus`、`gorm`、`redis`、`kafka` 一律视为违规。
- 唯一例外是测试：in-package 单测可以 import 内存 adapter 做替身（如 decision 的 `adapter/outbound/memory`）；生产代码不允许。
- 评审快速检查：

```bash
grep -rn --include='*.go' --exclude='*_test.go' -E 'vpp-backend/[a-z]+/(adapter|infrastructure)' internal/*/domain internal/*/application
grep -rn --include='*.go' --exclude='*_test.go' -E 'vpp-backend/[a-z]+/application/(command|query)' internal/*/adapter/outbound
grep -rn --include='*.go' --exclude='*_test.go' -E 'vpp-backend/[a-z]+/(domain|application|adapter)' internal/*/infrastructure
```

（第三条只对分层式服务成立；`platform` 路径不会命中，因为正则锚定了服务名。）

---

## 4. 端口与依赖注入

- 端口由消费方定义，且只定义一次：
  - 仓储 / 状态存储 → `domain/port/`
  - 只有用例需要的下游客户端 → `application/port/`
  - 领域本身要读的跨服务数据 → `domain/port/`（如 decision 的 telemetry / resource 端口）
- 禁止在 adapter 内部另定义同义接口替代端口；也不要把业务端口塞进 `platform` 或 `application/types`。
- 每个 adapter 实现文件必须在类型定义附近写编译期断言：

```go
var _ port.SiteRepository = (*SiteRepositoryPostgres)(nil)
```

- 依赖全部走构造函数注入；`Application` 用 `Dependencies` 结构聚合，`NewApplication` 暴露 `Commands` / `Queries` / `Workers`。
- Handler / Application / Adapter 构造函数对必需依赖为 `nil`、非正 TTL/超时/重试次数必须 `panic`，错误信息写明参数名（快速失败，避免运行期 nil dereference）。
- 端口方法首参必须是 `ctx context.Context`；需要租户隔离的查询，签名或 filter 必须带 `TenantID`。

---

## 5. CQRS 用例规则

- `application/command`（写）与 `application/query`（读）严格分目录，入参/结果类型各自定义，不共用。
- 固定形状：

```go
type CreateSite struct { /* 入参 */ }
type CreateSiteResult struct { /* 结果；无返回用 struct{} */ }

type CreateSiteHandler = decorator.CommandHandler[CreateSite, *CreateSiteResult]

type createSiteHandler struct { siteRepo port.SiteRepository }

func NewCreateSiteHandler(siteRepo port.SiteRepository, metrics decorator.MetricsClient) CreateSiteHandler {
    if siteRepo == nil {
        panic("NewCreateSiteHandler parameter siteRepo is nil")
    }
    return decorator.ApplyCommandDecorators[CreateSite, *CreateSiteResult](createSiteHandler{siteRepo: siteRepo}, metrics)
}

func (h createSiteHandler) Handle(ctx context.Context, cmd CreateSite) (*CreateSiteResult, error)
```

- 实现类型必须小写不导出；构造函数返回接口类型；接口用 `=` 别名（`type XxxHandler = decorator.CommandHandler[...]`）。resource 的存量写法是等价的命名类型，改动时就近沿用，不要批量重写。
- **Handler 不写 tracing / metrics / logging**：`ApplyCommandDecorators` / `ApplyQueryDecorators` 已提供 `Logging → [RateLimit] → Metrics → Tracing`；手写 `telemetry.Start` 会重复建 span，属于违规。
- `Handle` 只做编排：校验入参 → 构造/加载领域对象 → 调端口 → 返回。禁止出现 SQL、`*gorm.DB`、Kafka 客户端、HTTP 客户端、`time.Sleep`。
- 事件发布：resource 的写用例把 outbox 事件作为仓储参数传入（与业务写同事务）；其他服务通过 `port.EventPublisher` 端口发布。禁止在 handler 里拼 Kafka 消息或 topic 字符串。
- 查询返回领域对象或 `XxxResult`；分页统一 `port.PageResult[T]`。
- 一个 Handler 一个用例；不要在一个 Handler 里按分支调用另一个 Handler，跨用例复用逻辑下沉到领域服务或 helper。

---

## 6. 领域模型

- 实体、值对象、领域服务放 `domain/model` 或 `domain/<subdomain>`；禁止出现 `gorm` tag（数据库映射留在持久化层）。序列化 tag 只用于确实要跨进程传输/落 JSONB 的类型，并注释说明。
- 有不变量的聚合必须有构造函数 `NewXxx(params) (*T, error)`，负责必填校验、枚举合法性和默认值；禁止外部直接赋值绕过校验。
  - 例外：由 DTO 批量装配的树形聚合（dispatch 的 Task / Action / Command）可用 `Validate()`，但写库前必须调用。
- 状态机只能经由领域方法转换（`Start` / `Complete` / `Fail` / `Cancel` / `Acknowledge` / `Close` 等），应用层禁止直接改 `Status`；非法转换返回 error。
- 可空性语义：`*string` / `*float64` / `*bool` 表示「未设置」，与零值 `""` / `0` / `false` 不同；可选时间戳用 `*time.Time`；枚举用命名 string/int 类型，零值表示未指定，**禁止** `*枚举`。
- 并发控制：聚合带 `Version int64`；更新语句带 `WHERE id = ? AND version = ?` + `version + 1`，`RowsAffected == 0` 翻译成 `ErrVersionConflict`。
- 领域错误哨兵放 `domain/errors.go`；领域拆成子包时放对应子包（如 `decision/domain/policy/errors.go`、`plan/execution.go`）。哨兵用 `errors.New`，带上下文时 `fmt.Errorf("...: %w", err)`。
- 仅应用层策略错误（如查询时间窗上限）可放 `application/types`，必须注释说明它不是领域不变量。
- 领域层不写日志、不读配置、不做 IO、不感知数据库。

---

## 7. 错误处理

| 场景 | 规则 |
|---|---|
| 驱动错误（gorm / pgx / sql） | 只允许出现在持久化实现（分层式的 adapter、紧凑式的持久化 adapter），进入 application 前必须翻译成领域哨兵 |
| 判断哨兵 | 必须 `errors.Is`，禁止 `==` / `!=` |
| 向上包装 | `fmt.Errorf("context: %w", err)`，保留 Unwrap 链 |
| 唯一约束 | 按 `SQLSTATE + ConstraintName` 区分，不要只看 `23505`；约束名常量与迁移文件保持一致 |
| 瞬时 vs 毒消息 | 网络 / 序列化 / 死锁类可重试；CHECK / NOT NULL / 解码失败是毒消息，禁止无限重试 |
| 传输层映射 | 集中在 inbound adapter 的 `errors.go` / `toGRPCError`：gRPC 用 `NotFound` / `Aborted` / `InvalidArgument` / `Internal`；HTTP 用 404 / 409 / 400 / 500 |
| 吞错 | 禁止 `_ = err` 忽略非预期错误；清理/关闭类错误至少 `logrus.Warn` |

- 错误信息写「什么失败 + 关键标识」（如 `persist task 8f3a: %w`），不要只返回 `errors.New("failed")`。
- 领域层不要返回 `status.Error` / HTTP 状态码；协议错误只在 inbound adapter 生成。
- 幂等冲突、乐观锁冲突是业务可预期错误，必须有独立哨兵，不能混进 `Internal`。

---

## 8. 持久化

### 8.1 表结构约定

- 表名 / 列名 snake_case；主键 UUID 由应用生成（UUIDv7，`idgen.Must()`），不依赖数据库序列。
- 多租户表必须带 `tenant_id`；所有查询按租户过滤，禁止跨租户返回数据。
- 业务表带 `created_at` / `updated_at`；软删除用 `deleted_at`，查询默认过滤已删除行。
- 聚合版本列 `version BIGINT NOT NULL DEFAULT 1`；外键、CHECK、唯一索引写在迁移里，不靠应用层兜底。
- 状态、类型等枚举列存字符串或受控小整数；关键状态列在迁移里加 CHECK，不要存无约束的自由文本。

### 8.2 迁移

- 路径：`migrations/<svc>/<6 位序号>_<snake_name>.up.sql` + 同名 `.down.sql`，成对提交。
- 已应用的迁移禁止修改；任何变更新增下一个序号。
- `migrations/initdb/` 是 compose 新容器的初始化快照（`<NN>-<svc>-<topic>.sql`），表结构变更要同步对应文件。
- 新增迁移必须同步 `tests/integration/` 中显式列出的建库脚本（`env_test.go`、`decision_chain_test.go`），否则集成库缺表。
- 禁止 `AutoMigrate` 建生产表；生产 schema 只来自迁移。例外：telemetry 的 TimescaleDB schema 由 `adapter/outbound/timescaledb.ApplySchema` 在代码中管理。

### 8.3 分层式服务（resource / dispatch / gateway）

- `infrastructure/persistent/<db>` 只出现 `*Model`、GORM/SQL、事务原语和日志；不认识领域类型和领域错误。
- 每个数据库方法第一行固定：

```go
func (r *SiteRepository) FindSiteByID(ctx context.Context, q *builder.Site) (result *SiteModel, err error) {
    _, deferLog := logging.WhenDB(ctx, "SiteRepository.FindSiteByID", q)
    defer func() { deferLog(result, &err) }()
    // ...
}
```

- 写方法统一 Tx 变体：`XxxTx(ctx, tx, ...)`；`tx == nil` 表示走连接池（`pg.UseTransaction(tx)`）。新代码不再提供「非 Tx 外壳 + Tx 变体」两份实现（`internal/resource/docs/DECISIONS.md` ADR-007）。
- 事务编排只能在 adapter：`RunInTx(func(tx *gorm.DB) error { ... })`，回调内只调用 infra 的 `XxxTx` 方法。
- adapter 中禁止裸 GORM 写调用（`tx.Create` / `tx.Delete` / `tx.Updates` / `tx.Save`）。快速检查：

```bash
grep -rn --include='*.go' -E 'tx\.(Create|Delete|Updates|Save)\(' internal/{resource,dispatch,gateway}/adapter/outbound
```

  （`gorm.Expr` 生成 `version+1` / `updated_at` 表达式、`RunInTx` 事务编排不在此列。）
- 跨表业务写必须一个事务：node 行 + 扩展表行 + outbox 行同时提交；失败整体回滚。
- 领域 ↔ Model 转换集中在 `converter.go`（`XxxDomainToDB` / `XxxToDomain`），repo 方法不内联大段字段映射。
- 复杂查询用 `builder` 包（`builder.NewSite().TenantID(...).Paginate(...).Fill(db)`），不把 JOIN / 过滤条件散落在 repo 方法里。

### 8.4 紧凑式服务（decision / alarm / telemetry / forecast）

- 持久化 adapter 直接实现端口，负责 SQL、行结构体、领域转换和错误翻译；SQL 不得泄漏到 handler。
- 复杂 SQL 放包内 `sql.go` 或查询常量，不做字符串拼接；动态条件用参数占位符。
- 多表写仍要求单事务（如 decision 的 `PlanRepository.Save`：objective / plan / steps / commands / cooldown / outbox 一次提交）。
- 新增或改写的数据库方法同样使用 `logging.WhenDB`；存量未接入的 adapter 不追溯，但不要扩大缺口。
- 批量写用 `CreateInBatches`，每批 ≤ 500（`internal/resource/docs/DECISIONS.md` ADR-005）；单请求导入上限 5000。

---

## 9. 并发与 Worker

- 后台轮询 worker 单 goroutine 消费，不在轮询循环里开新 goroutine。
- 多副本安全只靠数据库：
  - 认领用 `SELECT ... FOR UPDATE SKIP LOCKED`（resource outbox）或乐观锁 + lease token（decision outbox）。
  - 禁止引入 Redis / 外部锁替代数据库行锁（resource ADR-002）。
- 认领必须防止同一行被并发处理：带租约的收尾写校验 token（decision，失败返回 `ErrLeaseLost`）；无 token 的用 claim 超时回收 + 幂等收尾（resource outbox）。不得出现两个 worker 同时处理同一行。
- worker 归属判据：
  - 失败不能杀进程、瞬时错误可自愈的 worker 用独立 goroutine 启动，shutdown 时先 drain 再退出（见 resource 的 `OutboxRelay`）。
  - 其余后台循环（decision 的 `DecisionLoop` / `PlanExecutionLoop`、dispatch 的 `TimeoutScanner`、alarm 的 Kafka consumer）放 errgroup，由 ctx 取消退出。
- 所有 goroutine 必须有 ctx 或 Close 归宿；启动的 client / consumer 在 server 关闭时逐个关闭并记录错误。
- 共享状态用 mutex 或 channel 明确保护；不要用 `sync.Map` / 全局变量做缓存，缓存要有 TTL 和容量上限。

---

## 10. 事件与消息

- topic、event type、version 常量的唯一来源是 `platform/event/<domain>`；producer / consumer 禁止硬编码字符串。
- 线上格式统一 `event.Envelope[T]`（`event_id` / `event_type` / `version` / `tenant_id` / `occurred_at` / `payload`）；消费者按 `event_type` 过滤，未知类型忽略。
- 发布只经 outbound publisher 端口；需要与业务写原子性的事件走事务性 outbox（resource 的 `resource_event_outbox`、decision 的 `decision_outbox`），投递语义是 at-least-once。
- 消费循环统一由 `platform/kafka.RunConsumer` 实现，顺序固定：`FetchMessage → handle(Class) → Commit=true 才 commit`。
  - 毒消息（解码失败、约束冲突、规则丢弃）必须返回 `Commit=true` 跳过并计数，不能卡住分区。
  - 瞬时错误返回 `Commit=false`，按配置的 `kafka.retry-backoff`（默认 2s）原地重试同一条；同一毒消息禁止无限重试。
- 消费者必须幂等：终态忽略、唯一键 / dedup 表、或业务幂等键。不要假设消息只投一次。
- 一个服务一个 consumer group，group id 写进配置；不要多个 consumer 共享 group 处理不同语义的消息。

---

## 11. Inbound Adapter（接口层）

- 只做协议适配：绑定 / 校验请求 → 调 application handler → 转换结果 → 映射错误。不写业务规则、不碰仓储。
- 文件职责固定：

```
server.go / handler.go   注册与请求入口
converter.go / dto.go    协议类型 ↔ command/query/领域类型
errors.go                领域错误 ↔ HTTP/gRPC 状态码
catalog.go               路由 / RPC → (object, action) 映射
authz_catalog.go         本服务权限清单（启动时注册到 Casdoor）
router.go                gin 路由（手写 HTTP 服务）
```

- gRPC server 必须用 `platformserver.NewGRPCServer(...)`（统一 otel / logging / health 拦截器），不要自行 `grpc.NewServer`；鉴权拦截器通过可变参数传入。
- HTTP：protobuf 定义的 REST 走 grpc-gateway；手写服务用 gin。手写接口的错误体统一 `{"error": "..."}`，409 额外带 `version` / `status`。
- 新增 RPC / 路由的固定动作：改 proto → `make gen`（不手改 `api/*/proto/gen`）→ 加 handler → 加 converter → 加错误映射 → 加 `CatalogOf` / `resourceOf` 与 `AuthzCatalog` → 补测试。漏掉 catalog = 上线即 403。
- 鉴权 fail-closed：object/action 无法映射、checker 缺失、身份缺失 → 拒绝，不得放行。
- `tenant_id` 来自身份或请求路径，并校验路径租户与身份一致；不要从请求体里信任租户。

---

## 12. 可观测性

- Tracing：HTTP/gRPC 由 otel 中间件自动建 span，application 由 decorator 建 span，Kafka 用 `platform/telemetry.StartKafkaConsumer` / `StartKafkaProducer`。业务代码不手写 span。
- Logging：
  - 有请求 ctx 的路径用 `logging.Infof/Warnf/Errorf(ctx, logrus.Fields{...}, ...)`，自动带 trace id。
  - 装配、启动、生命周期用 `logrus`（无 ctx）。
  - `domain` 不写日志；禁止 `fmt.Print` / 裸 `log.Printf`。
- Metrics：名字带服务前缀（`alarm_ingest_total`、`decision_cycle_total`），方法 nil-safe，启动时预初始化标签值；通过 `metrics.Client.RegisterCollector` 注册，不自建 registry 或 metrics HTTP server。
- 健康检查：HTTP `/healthz` + gRPC health 由公共 server 提供；新增服务不要另起一套探针协议。

---

## 13. 测试

- `domain`：纯单测，无 IO、无 `time.Sleep`；状态机、不变量、边界值必须覆盖。
- `application`：手写 stub 端口，禁止真实 DB / 网络；用 `NewApplication` 做用例级测试。
- 持久化 adapter / `infrastructure`：真库集成测试——testcontainers `postgres:16-alpine`，扫描生产 `migrations/<svc>/*.up.sql` 建表，测试间 `TRUNCATE ... CASCADE`。
  - **禁止 SQLite**：shared-cache 锁会制造假死锁，AutoMigrate 假 schema 会掩盖真库约束。
  - 按 decision 的 `adapter/outbound/postgres/testdb_test.go` 模式：目录扫描 `migrations/`、全局共享一个容器、每个测试 `TRUNCATE`；新增表要加进 `TRUNCATE` 列表。
- 跨服务链路：`tests/integration`（独立 module），真实容器 + bufconn 内存 gRPC；隔离靠不同 `TenantID` / `CUCode`，不靠端口和容器数量。
- 单测默认 `t.Parallel()`；共享真库 / 容器的测试不要并行。
- 断言用标准库即可；集成测试可用 `testify`；不要引入 mock 框架或代码生成式 mock。
- 提交前最小验证：`make vet`、`make test`；涉及迁移或跨服务改动再加 `make test-integration`。

---

## 14. 命名约定

| 类型 | 命名 | 示例 |
|---|---|---|
| 用例入参 / 结果 | `Xxx` / `XxxResult` | `CreateSite` / `CreateSiteResult` |
| Handler 接口 | `XxxHandler = decorator.CommandHandler[In, Out]` | `CreateSiteHandler` |
| Handler 实现 / 构造 | `xxxHandler` / `NewXxxHandler` | `createSiteHandler` |
| 仓储端口 | `XxxRepository`（状态型可 `XxxStore`） | `SiteRepository` |
| 下游端口 | `XxxPort` / `XxxClient` | `GatewayPort` / `TelemetryClient` |
| 事件端口 | `XxxEventPublisher` | `ResourceEventPublisher` |
| Adapter 实现 | 透出后端，同服务内统一 | `SiteRepositoryPostgres` / `PolicyRepository` / `TelemetryStore` |
| 持久化行结构 | `XxxModel`（GORM）/ `xxxRow`（raw SQL 扫描） | `SiteModel` / `alarmRow` |
| 查询构建器 | `builder.New<Entity>()` + `Fill(*gorm.DB)` | `builder.NewSite()` |
| 转换函数 | `<T>DomainToDB` / `<T>ToDomain` / `<T>ToProto` / `<T>ProtoToDomain` | `SiteDomainToDB` |
| 事件常量 | `TopicXxx` / `TypeXxxYyy` / `VersionVn` | `TopicResourceEvents` |
| 错误哨兵 | `ErrXxx` | `ErrSiteNotFound` |

---

## 15. PR 快速检查

- [ ] 反向依赖 grep 为空（§3）
- [ ] 新增 adapter 有编译期断言（§4）
- [ ] handler 没有手写 telemetry / metrics / log（§5）
- [ ] 新增 DB 写路径只有 Tx 变体，adapter 无裸写（§8.3）
- [ ] 新迁移 up/down 成对，`initdb` 与集成测试脚本已同步（§8.2）
- [ ] 新增 RPC / 路由已登记 `catalog.go` + `authz_catalog.go`（§11）
- [ ] 新事件常量进 `platform/event/<domain>`，消费者已按 type 过滤（§10）
- [ ] 错误比较用 `errors.Is`，包装用 `%w`（§7）
- [ ] 跨服务边界没有新增内部包 import（§1）
