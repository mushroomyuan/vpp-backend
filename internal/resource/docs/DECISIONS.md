# Architecture Decision Records (ADR)

> 记录已做出的关键设计决策、动机和取舍。接手时**先读这里**，避免重复争论已决定的问题。

---

## ADR-001 · 使用 DDD + Hexagonal 架构

**状态：** 已采纳

**背景：** VPP 是多服务分布式系统，resource 服务需要隔离业务逻辑、便于替换基础设施（如未来从 Postgres 迁移到 TimescaleDB）。

**决策：** 采用六边形架构（Ports & adapter）+ DDD 领域建模。
- `domain` 层不依赖任何框架
- 通过 `domain/port` 接口隔离基础设施
- `application` 层只编排领域对象，不含 SQL 逻辑

**取舍：**
- ✅ 测试友好（domain/application 层可纯 mock 测试）
- ✅ 基础设施可替换
- ❌ 新增实体需要跨 4 层添加文件（样板代码较多）

---

## ADR-002 · OutboxRelay 使用 DB 行锁而非 Redis 分布式锁

**状态：** 已采纳

**背景：** 后台轮询（outbox relay）需要在多 Pod 部署时保证同一行不被重复认领。

**决策：** 使用 PostgreSQL `SELECT FOR UPDATE SKIP LOCKED` 原子认领，不引入 Redis 或外部协调服务。

```sql
UPDATE resource_event_outbox
SET status='publishing', claimed_at=now, attempts=attempts+1
WHERE id IN (
    SELECT id FROM resource_event_outbox
    WHERE ... FOR UPDATE SKIP LOCKED
)
RETURNING *
```

**动机：**
- MVP 阶段不想增加基础设施依赖
- PostgreSQL 行锁足以满足 VPP 当前规模
- 单条 UPDATE...RETURNING 避免两步 SELECT+UPDATE 的 race condition

**取舍：**
- ✅ 无额外中间件
- ✅ 事务一致性强
- ❌ 吞吐量受限于 PG 锁竞争（高并发场景需重新评估）
- ❌ 如迁移到非 PG 数据库需重写认领逻辑

---

## ADR-003 · 批量导入改为同步单事务（取代异步 Job/Worker）

**状态：** 已采纳（2026-11 重构，取代原 ImportWorker 方案；原方案复盘见 `docs/LESSON_BATCH_IMPORT_OVERENGINEERING.md`）

**背景：** 原设计用 job 表 + ImportWorker 轮询 + 分片提交 + 补偿删除做异步导入。复盘确认该量级（单次导入至多几万条 point）不需要分片，且补偿机制在 ctx 取消、超大 IN 列表、stuck-reclaim 三类场景下失效，重试因随机 ID 不幂等。

**决策：** 批量导入同步执行：逐条校验 → 单事务批量插入（`BatchCreate`）→ 返回 `created_ids` / `skipped_count`。原子性由数据库事务提供。可选 `idempotency_key` 使实体 ID 按 `(tenant, key, index)` 派生为 UUID v5，插入前按 ID 查重跳过（只跳过 PK 冲突，业务唯一索引冲突仍报错），客户端超时后带同 key 重试不产生重复。单请求上限 `MaxImportItems = 5000`，更大导入由客户端分批。

**二次收口（2026-11）：** 接口与权限按资源拆分为 `ImportAssets` / `ImportCUs` / `ImportPoints` 三个 RPC——原 `SubmitBatchImport` 的 oneof union 层从未实现"混合导入"，只制造了 API 歧义，随之一并删除（含 `application/types` 包，per-type DTO 归入各自 command）。权限不再设独立对象，导入映射到 `resource:assets` / `resource:cus` / `resource:points` 的 `write`，与普通 CRUD 一致。

**取舍：**
- ✅ 无 job 表 / Worker / 补偿 / 重试状态机，机制代码大幅减少
- ✅ 任何失败整体回滚，无孤儿数据
- ❌ 单请求受 5000 条上限与网关超时约束（对该量级不构成问题）

---

## ADR-004 · CQRS 分离 Command / Query

**状态：** 已采纳

**背景：** 读写混用容易导致 Handler 职责不清，且读侧可能需要独立优化（缓存、只读副本）。

**决策：** `application/command`（写）和 `application/query`（读）严格分目录。两侧各自定义输入/输出类型，不共用。

**取舍：**
- ✅ 读写职责清晰，可独立演进
- ✅ 未来可为读侧接入缓存层而不影响写侧
- ❌ 小服务初期样板代码略多

---

## ADR-005 · 批量写入使用应用层分块而非 DB 存储过程

**状态：** 已采纳（导入路径见 ADR-003：同步单事务；本条仅约束单事务内的批量 INSERT 形态）

**决策：** 单事务内通过 GORM `CreateInBatches` 按 ≤500 行分批 INSERT（point 导入），以及按行循环插入 nodes/扩展表（asset/cu 导入）。

**动机：**
- 避免单次超大 INSERT 导致 PG 内存压力
- Go 层分块便于逐块释放内存（GC 友好）

**默认值：**
- 单请求导入上限 `MaxImportItems = 5000`
- GORM `CreateInBatches` 最大 500

---

## ADR-006 · SoftDelete 不级联（待最终决策）
**状态：** ⚠️ 待定

**背景：** 当 `SoftDelete` 一个 Site 时，其下的 Resource、CU、Point 应如何处理？

**当前实现：** 各实体独立软删除，无级联逻辑。`SiteRepository.SoftDelete` 只删 Site 行。

**待讨论选项：**
- A. 应用层事务中手动级联（在 `DeleteSiteHandler` 中顺序软删 Resource → CU → Point）
- B. DB 触发器级联（侵入基础设施，难以测试）
- C. 保持现状，由上层（调度服务）决定级联删除顺序

**影响文件：** `application/command/delete_site.go`，需在此决策后补充逻辑。

---

## ADR-007 · Adapter 写路径必须经由 Infrastructure 的 Tx 变体方法

**状态：** 已采纳（2026-11-25）

**背景：** 审查发现 infra 层 14 个写路径方法（`CreateCU`、`CreateAsset`、`CreateSite`、`CreateNode` 等）从未被调用——adapter 的 `Create`/`BatchDelete` 需要跨表事务（node 行 + 扩展行 + outbox），而这些方法不接受外部 `tx`，作者遂在 `RunInTx` 回调里写裸 GORM，导致分层被绕过、死代码误导读者。

**决策：** 保留 adapter → infrastructure 两层结构，约定：
- infra 写方法一律为 Tx 变体形式 `XxxTx(ctx, tx, ...)`（`tx == nil` 直连连接池）；
- adapter 负责事务编排（`RunInTx`），事务内禁止裸 GORM，只能调用 infra 方法。

**取舍：**
- ✅ 分层恢复完整，SQL 知识单点化，写路径日志（`WhenDB`）真正生效
- ✅ 消除 14 个死方法
- ❌ infra 方法签名统一带 `tx` 参数，略微啰嗦

**详细记录：** 见 `../ADAPTER_INFRA_BOUNDARY.md`

---

