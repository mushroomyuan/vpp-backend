# 批量导入设计复盘：一次过度设计的教训

> 复盘对象：`internal/resource/application/batch` + worker/executor/job 机制
> 结论：**在不需要分片的量级上做了分片，再用不可靠的补偿机制给分片打补丁，复杂度换来的是更低的可靠性。**

## 1. 背景

资源服务（resource）是项目最早开发的服务。批量导入（批量创建 site/asset/CU/point）被设计为：

- 客户端提交 payload → 创建 job 落库（pending）；
- 后台 ImportWorker 通过 `SELECT FOR UPDATE SKIP LOCKED` 认领 job；
- executor 调用 `BatchCreate*`，把数据按 `batchSize=100` 分片，**每片独立事务提交**；
- 每片成功后 `onChunk` 回调更新 job 表进度；
- 后续分片失败时，对已成功分片执行 `BatchDelete` **补偿删除**，保证 `RetryJob` 可以"安全重跑"；
- 失败 job 支持手动 Retry（受 MaxAttempts 限制），崩溃的 running job 会被 stuck-reclaim 回收重跑。

配套的应用层设施：`types`、`worker`、`executors`、`batch`（含 compensate）、job 领域模型与状态机、outbox 事件。

## 2. 这套机制的实际问题

### 2.1 重试不幂等，"安全重跑"完全依赖补偿 100% 成功

每次执行用 `idgen.Must()` 生成全新随机 ID（`create_cu.go:73`、`create_point.go:77`、`create_asset.go:79`）。一旦补偿失败：

- **CU/Asset**：无任何业务唯一约束，重跑静默制造重复数据，且无后续清理机制；
- **Point**：`uq_points_active_metric` / `uq_points_active_external_address` 是 partial unique（`WHERE deleted_at IS NULL`，见 `migrations/resource/000001_init.up.sql:102-105`）。残留的 active 行使重试插入**必然撞唯一约束**，而补偿只删本轮 IDs，job 永久失败直到 MaxAttempts 耗尽。

### 2.2 补偿在最需要它的场景下失效

- `compensateCreated` 复用入参 `ctx`（`compensate.go:22`）。分片失败常见原因恰是 ctx 取消/超时（worker 关停、客户端取消），此时补偿删除立即失败，**孤儿数据必然产生**；
- 补偿删除**不分片**：创建按 100 分片，补偿却一次性把全部 IDs 塞进单条 `node_id IN ?`（`cu_repo.go:87`、`asset_repo.go:88`、`node_repo.go:286`）。PostgreSQL 单语句参数上限 65535，大导入时补偿必失败——恰好在大导入最需要补偿时失效。

### 2.3 崩溃回收（stuck-reclaim）绕开补偿，与设计文档自相矛盾

`ClaimPendingJob`（`job_repo.go:67`）会回收超时 running job 重跑，但崩溃前已提交的分片从未补偿。后果即 2.1：points 永久失败，CU/asset 重复。`docs/DECISIONS.md` 声明"进程崩溃脏数据不在覆盖范围"，但 reclaim 机制事实上打开了这条路径。

### 2.4 次要问题

- 进度不回退：失败后 job 上 `Succeeded=N` 但数据已被补偿删除，展示误导；`ResetForRetry` 也不清零计数；
- "onChunk 失败触发补偿"是死代码：executor 回调永远返回 nil，且进度 Save 错误被静默吞掉；
- 导入期间数据**部分对外可见**，无整体原子性；
- 接口没有条数上限，deploy 也没有显式 body size 配置，实际吞吐边界无人控制。

## 3. 根因分析

1. **低估了数据库和网络吞吐量。** 批量插入是万级行/秒；1 万条 point 单事务插入是秒级操作，远低于 60s 网关超时。1MB body ≈ 1.5k–3k 条记录，20MB ≈ 3–6 万条。VPP 资源拓扑导入（point 是数量主体）撑死几万条，**根本不需要分片**。
2. **用分片提交解决"大导入"，制造了"非原子性"这个本不存在的问题，再用补偿机制打补丁。** 补偿本质是手工事务回滚，注定不如数据库回滚可靠。
3. **把可靠性寄托在"撤销"而不是"幂等"上。** 在正式表上做删除式撤销，任何一步失败/崩溃都留下无法自愈的孤儿。
4. **超前设计**：为想象中的海量导入提前建了 worker/job/compensation 全套设施，复杂度（types、worker、executor、batch、job 状态机、outbox）远超需求本身。

## 4. 更好的方案（按规模分层）

### 层级 1：同步单事务导入（当前量级就该这样做）

- HTTP/gRPC 同步接口，硬上限（如 5000 条/请求），超限客户端自行分批；
- upfront 全量校验（现有代码已具备）→ 单事务批量 INSERT，失败整体回滚，**原子性由数据库提供，不要应用层补偿**；
- 幂等键（客户端生成 import_id 或 ID 从 `(import_id, item_index)` 派生）防超时重试重复——一次性十几行代码，替代整个补偿+job 状态机；
- 实现侧把逐条 `CreateNodeTx+CreateCUTx` 改为批量 unnest/COPY（当前 1 万条 = 2 万次 round trip，是唯一的真实性能瓶颈）。

### 层级 2：staging 表模式（真需要 10 万+ 异步导入时）

- 分片写入 `import_staging` 表，每行带 `(job_id, item_index)` 主键 → **重试天然幂等**，崩溃重跑 `ON CONFLICT DO NOTHING`；
- 全部就位后一个**短事务** `INSERT INTO points SELECT ... WHERE job_id=?`，可见性切换原子；
- 正式表永远不做"撤销"；孤儿 staging 行由 reaper 按 job_id 清理，删错也无害；
- 进度 = `SELECT count(*) FROM staging WHERE job_id=?`，无需 onChunk 回调。

核心思想：**永远不要在正式数据上做撤销，把可见性切换做成一个原子动作。**

### 层级 3：文件上传 + 对象存储 + 流式解析

CSV/百万行级别才需要，VPP 资源导入预计不会到达，不做。

## 5. 教训清单（以后设计批量/异步功能前自查）

1. **先算量级再选架构**：估算记录大小、单次导入条数、DB 吞吐（批量 INSERT 万级行/秒）、网关默认 body 限制（nginx/APISIX 1MB、gRPC 4MB）。量级不到分片门槛，就不要分片。
2. **原子性优先找数据库要**：单事务能覆盖的规模，绝不用"分片提交+补偿"。补偿是手工回滚，可靠性上限天然低于数据库回滚。
3. **重试必须幂等，不能依赖撤销**：确定性 ID / 幂等键 / `ON CONFLICT` 是重试的兜底；删除式补偿只能作为辅助，不能作为唯一防线。
4. **后台任务框架是有成本的**：worker/job 状态机/进度回调/compensation 都是要长期维护的机制代码，收益不明确时不要超前引入。
5. **失败路径要推演到底**：逐个问——ctx 取消时怎么办？进程在每一步之间崩溃怎么办？补救措施自身失败了怎么办？重跑和上次的数据如何区分？答不上来的路径，迟早会出事。
6. **接口要显式设防**：条数上限、body size、超时，都要在代码或配置里写明，不要依赖各层默认值。
