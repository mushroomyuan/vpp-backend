# Adapter / Infrastructure 边界修复记录

> 日期：2026-11-25
> 关联 ADR：`docs/DECISIONS.md` ADR-007
> 背景阅读：`docs/WHY_NEED_INFRASTRUCTURE.md`

## 问题

代码审查发现 `infrastructure/persistent/postgres` 层的部分函数从未被调用，adapter 层（`adapter/outbound/postgres`）直接用裸 GORM 完成数据库写入，只复用了 infra 层的数据模型，与最初"application → port → adapter → infrastructure"的分层设计不符。

## 排查结论

infra 层并非整体被绕过：读路径和 Tx 变体方法（`FindCUByID`、`ListCUs`、`UpdateCUTx`、`FindNodeByID`、`RunInTx` 等约 47 个）都在正常使用。真正死掉的是 **14 个写路径方法**：

- `CURepository`: `CreateCU`、`BatchCreateCU`、`UpdateCU`、`SoftDeleteCU`、`BatchDeleteCU`
- `AssetRepository`: `CreateAsset`、`BatchCreateAsset`、`UpdateAsset`、`DeleteAsset`、`SoftDeleteAsset`、`BatchDeleteAsset`
- `NodeRepository.CreateNode`、`SiteRepository.CreateSite`、`UpdateSite`

**根因**：adapter 的 `Create`/`BatchDelete` 需要在一个事务里写多张表（node 行 + 扩展行 + outbox 事件），而 infra 的这些写方法不接受外部 `tx`，作者只能降级为在 `RunInTx` 回调里写裸 GORM。对比 `Update`——infra 提供了 `UpdateCUTx` 事务变体，它就被正常调用了。即：**写路径的 Tx 变体没补齐，导致调用方绕路**，属于执行不一致，而非分层设计失败。

## 决策（方案 A）

保留两层结构，把边界拉齐：

- **infra 的写方法一律接受 `tx *gorm.DB` 参数**（传 nil 表示直连连接池），与既有 `UpdateCUTx`/`UpdateNodeFieldsTx` 约定一致；
- **adapter 负责跨表事务编排**（`RunInTx`），事务内只允许调用 infra 方法，禁止出现裸 GORM；
- 删除或改造所有死方法，避免误导读者（例如原 `CreateCU` 里的 `WhenDB` 日志实际从未触发）。

## 变更清单

### infrastructure 层

| 原方法 | 处理 |
|---|---|
| `CURepository.CreateCU` | 改为 `CreateCUTx(ctx, tx, m)` |
| `CURepository.BatchCreateCU` | 删除（adapter 批量路径需要逐条处理 node，无法用 `CreateInBatches`） |
| `CURepository.UpdateCU` | 删除（本来就是 `UpdateCUTx` 的薄封装） |
| `CURepository.SoftDeleteCU` | 删除（CU 扩展表无软删除语义，实际走硬删） |
| `CURepository.BatchDeleteCU` | 改为 `BatchDeleteCUTx(ctx, tx, tenantID, nodeIDs)` |
| `AssetRepository.CreateAsset` | 改为 `CreateAssetTx(ctx, tx, m)` |
| `AssetRepository.BatchCreateAsset` | 删除（同上） |
| `AssetRepository.UpdateAsset` | 删除（本来就是 `UpdateAssetTx` 的薄封装） |
| `AssetRepository.DeleteAsset` / `SoftDeleteAsset` | 删除（无人调用） |
| `AssetRepository.BatchDeleteAsset` | 改为 `BatchDeleteAssetTx(ctx, tx, tenantID, nodeIDs)` |
| `SiteRepository.CreateSite` | 改为 `CreateSiteTx(ctx, tx, s)` |
| `SiteRepository.UpdateSite` | 删除（本来就是 `UpdateSiteTx` 的薄封装） |
| `NodeRepository.CreateNode` | 改为 `CreateNodeTx(ctx, tx, m)` |
| `NodeRepository` | 新增 `BatchSoftDeleteNodesTx(ctx, tx, tenantID, ids)`，替代 adapter 中批量软删 node 行的裸 GORM |

### adapter 层

- `cu_repository.go`、`asset_repository.go`、`site_repository.go` 中所有 `tx.WithContext(ctx).Clauses(...).Create/Delete` 裸调用替换为对应 infra Tx 方法；
- 移除这三个文件中不再需要的 `gorm.io/gorm/clause` import。

Point / Capability / Job / Outbox 等 repo 原本就是 adapter → infra 正常调用，未改动。Point 是自足聚合（无 node 行），其事务由 infra `CreatePoint` 内部自行开启，属于既有合理约定，保持不变。

## 新增约定

1. adapter 层（`adapter/outbound/postgres`）禁止直接出现 `tx.Create` / `tx.Delete` / `tx.Updates` 等裸 GORM 写调用；任何 SQL 都必须经由 infra 层方法发出。
2. infra 层新增写方法时，直接写成 Tx 变体形式 `XxxTx(ctx, tx, ...)`，`tx == nil` 表示直连连接池；不再提供"非 Tx 外壳 + Tx 变体"的双份方法。
3. 评审相关代码时可用快速检查：`grep -n "tx\.\(Create\|Delete\|Updates\|Save\)" adapter/outbound/postgres/` 应为空。

## 验证

- `go build ./...`、`go vet ./...`：通过（resource 模块）
- `go test ./... -count=1`：全部通过（resource 模块单测）
- infra 层 61 个导出方法复查：无无人调用的方法
- adapter 层裸 GORM 扫描：无残留

集成测试（`tests/integration`）需要数据库环境，本次未运行；涉及表结构与 SQL 语义均未改变（仅调用位置移动），风险低，但下次有环境时建议跑一遍。
