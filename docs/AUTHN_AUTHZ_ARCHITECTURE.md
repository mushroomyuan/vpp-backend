# 认证鉴权体系

> 本文是改造后的**现状权威描述**。取舍与背景见 [ADR-001 认证鉴权演进](../discussion/2026-12-01-ADR-001-认证鉴权演进.md)（去边界化、服务内验签）与 [ADR-002 外部系统机机鉴权](../discussion/2026-12-02-ADR-002-外部系统机机鉴权.md)（API key 下沉）。测试与运维手册另行维护，不在本文范围。

---

## 1. 范围与原则

### 1.1 三个信任域，三种凭据

系统只有三种调用方，每种一种凭据，互不通用：

| 域       | 调用方                  | 传输          | 凭据                                    | 服务内 PEP | 产出身份                   |
| -------- | ----------------------- | ------------- | --------------------------------------- | ---------- | -------------------------- |
| 人       | 控制台 / 运维           | HTTP（北向）  | OIDC 用户 token                         | `ginauth`  | `identity.Principal`       |
| 内部服务 | resource / gateway / …  | gRPC（东西向）| 服务 token（`scope=internal` + `azp`）  | `grpcauth` | `identity.ServiceIdentity` |
| 外部系统 | EMS / 第三方            | HTTP（北向）  | API key                                 | `keyauth`  | `identity.ExternalClient`  |

第四种组合「外部系统 + gRPC + API key」被明确砍掉：对外机机统一 HTTP，不为一个尚不存在的需求维护第二套 gRPC key 校验。

```
人         ──HTTP + Bearer 用户 token──▶ [APISIX 可选] ──▶ ginauth ──▶ PDP ──▶ handler
内部服务   ──gRPC + Bearer 服务 token──────────────────▶ grpcauth（azp 白名单）──▶ handler
外部系统   ──HTTP + X-API-KEY──────────────────────────▶ keyauth ──▶ handler
```

### 1.2 设计原则

1. **身份在服务内自证，边界不再是安全边界。** 能连上业务端口不再等于放行——服务自己验签。APISIX 仍做前置验签，挡住无效流量，但不再是唯一执行点；它注入的 `X-Userinfo` 只在 `mode: off` 的兼容路径上使用。
2. **认证与授权分离。** APISIX 与本文的认证层只回答"你是谁"；"你能做什么"一律由服务内 Casbin 判定。
3. **策略集中管理，决策本地执行。** 请求热路径不调用 Casdoor。Casdoor 短时不可用不会立刻打穿业务，而是按 §8 分级降级。
4. **先观测后强制。** 每个服务有 `off / observe / enforce` 全局三态，另有方法级 `enforce` 可单独收紧一个安全的调用对。稳态目标是 `enforce`。
5. **单端点单凭据。** 一个端点只接受一种凭据，凭据类型即信任域，不做"按 token 形状猜类型"的分发。

### 1.3 实施状态

| 能力                                            | 现状                                                                       |
| ----------------------------------------------- | -------------------------------------------------------------------------- |
| 服务内验签用户 JWT + 本地 PDP + 目录注册         | resource / gateway / dispatch / telemetry / alarm / decision 全部就绪       |
| 东西向服务 token：出站注入                      | gateway、decision、dispatch                                                  |
| 东西向服务 token：入站校验 + 调用方白名单        | resource、gateway、telemetry、dispatch                                      |
| 外部系统 API key（gateway `telemetry:ingest`）   | 已下沉服务内，`observe`                                                      |
| 强制姿态                                        | 全部服务 `mode: observe`，无方法级 `enforce`（见 §7 就绪矩阵）             |
| 未覆盖                                          | forecast（尚无 Casdoor client）、simulator（仍匿名调 `resource.ListPoints`） |

---

## 2. 配置参考

### 2.1 认证：`auth.*`

| 键                               | 默认值                                          | 说明                                                     |
| -------------------------------- | ----------------------------------------------- | -------------------------------------------------------- |
| `auth.mode`                      | `observe`                                       | `off` / `observe` / `enforce`，语义见 §2.3                |
| `auth.trust-proxy-headers`       | `false`                                         | 仅 `off` 生效：要求 APISIX 注入的 `X-Userinfo`            |
| `auth.jwt.issuer`                | `http://host.docker.internal:8000`              | `iss` 精确匹配                                           |
| `auth.jwt.audience`              | `vpp-resource-dev-client`                       | 必填 `aud`；留空则不校验                                 |
| `auth.jwt.jwks-url`              | `http://127.0.0.1:8000/.well-known/jwks`        | 公钥来源                                                 |
| `auth.jwt.jwks-refresh`          | `15m`                                           | JWKS 缓存 TTL                                            |
| `auth.jwt.clock-skew`            | `30s`                                           | `exp` / `nbf` 容差                                       |
| `auth.service.token-url`         | —                                               | client_credentials 端点；与 `client-id` 同时非空才启用    |
| `auth.service.client-id`         | —                                               | 本服务的 Casdoor 应用（`vpp-<svc>-svc`）                 |
| `auth.service.client-secret`     | —                                               | 上面 client 的密钥；开发态明文写在配置里                  |
| `auth.service.scope`             | `internal`                                      | 东西向判别位，**不要改**                                  |
| `auth.service.refresh-margin`    | `30s`                                           | 到期前提前刷新的窗口                                     |
| `auth.rpc-allowlist[].method`    | —                                               | gRPC 全方法名，如 `/dispatchpb.DispatchService/GetTask`   |
| `auth.rpc-allowlist[].callers`   | —                                               | 允许的 `azp` 列表（即调用方 client_id）                   |
| `auth.rpc-allowlist[].enforce`   | `false`                                         | 该方法是否独立强制，与全局 `mode` 取或                    |
| `auth.external.keys[].name`      | —                                               | 外部系统名（进指标与日志）                                |
| `auth.external.keys[].key`       | —                                               | 静态 key（试点实现，生产应哈希入库）                      |

### 2.2 授权：`authz.*`

| 键                               | 默认值                                                             | 说明                          |
| -------------------------------- | ------------------------------------------------------------------ | ----------------------------- |
| `authz.disabled`                 | `false`                                                            | 跳过 Checker；仅用于纯调试     |
| `authz.casdoor-url`              | `http://127.0.0.1:8000`                                            | Admin API 与同步基址          |
| `authz.casdoor-organization` / `-application` | `built-in` / `app-built-in`                              | 同步账号所属组织与应用         |
| `authz.casdoor-username` / `-password` | `admin` / `123`                                              | 同步账号（开发默认）           |
| `authz.owner`                    | `default`                                                          | 拉取哪个组织的 Permission      |
| `authz.model-filter`             | `default/vpp-rbac`                                                 | 只导入该 Casbin Model 的权限   |
| `authz.snapshot-path`            | 各服务 YAML 显式配置 `./data/<svc>-authz-snapshot.json`             | 最后成功策略快照；空则仅内存   |
| `authz.sync-interval`            | `30s`                                                              | 轮询周期                      |
| `authz.healthy-after`            | `5m`                                                               | 健康档上限                    |
| `authz.stale-after`              | `30m`                                                              | 硬阈值（≥ 即 Invalid）        |
| `authz.allow-read-when-invalid`  | `false`                                                            | Invalid 且有策略时是否放行读   |
| `authz.deny-writes-when-stale`   | `false`（dispatch / decision 为 `true`）                            | Stale 时拒绝非 `read`          |
| `authz.disable-register-catalog` | `false`                                                            | 跳过启动时的目录 upsert        |

### 2.3 开关组合与生效范围

| `auth.mode` | `trust-proxy-headers` | 行为                                                                    |
| ----------- | --------------------- | ----------------------------------------------------------------------- |
| `off`       | `false`               | 完全放行，不建 Checker。**仅本地直连调试**                               |
| `off`       | `true`                | 旧路径：要求 `X-Userinfo`，校验租户绑定 + RBAC（兼容 APISIX 注入）       |
| `observe`   | —                     | 三种 PEP 都验签并记指标，但失败只告警不拒绝；PDP 与目录同步照常启用      |
| `enforce`   | —                     | 验签失败拒绝，失败即 401 / `Unauthenticated`；白名单外 `PermissionDenied` |

两条容易踩的组合：

- `off` 且 `trust-proxy-headers: false` → 裸奔，`authz` 也被忽略。生产禁止。
- `off` + `authz.disabled: true` → 不会建 Checker；若又开了 `trust-proxy-headers`，PEP 在但 Checker 为 nil，所有请求 500。不要使用。

**`authz` 的启用条件是 `auth.mode != off` 或 `trust-proxy-headers: true`**，与是否真的会拒绝无关：`observe` 下 PDP 已经在跑、目录已经在注册，只是不拦。

### 2.4 各服务当前配置

| 服务      | HTTP   | gRPC   | 用户 JWT PEP        | 入站白名单 | 出站注入 | APISIX 入口              |
| --------- | ------ | ------ | ------------------- | ---------- | -------- | ------------------------ |
| resource  | :8082  | :5002  | ✅                  | 2 条       | —        | `/resource/*`（OIDC）    |
| gateway   | :8083  | :5005  | ✅（仅 mappings）   | 1 条       | ✅       | `/gateway/*`（key-auth） |
| dispatch  | :8089  | :5006  | ✅（仅 GetTask）    | 3 条       | ✅       | `/dispatch/*`（GET）     |
| telemetry | :8090  | :5003  | ✅                  | 3 条       | —        | `/telemetry/*`（GET）    |
| decision  | :8088  | 无     | ✅                  | 不适用     | ✅       | 无（集群内 / port-forward） |
| alarm     | :8087  | 无     | ✅                  | 不适用     | —        | `/alarm/*`（GET/POST）   |

`/healthz` 在所有服务上都注册在认证中间件之前，始终免鉴权。

---

## 3. 身份与 Principal 契约

### 3.1 三种身份，互不转换

业务代码只依赖 [`platform/identity`](../internal/platform/identity/identity.go) 的三个类型，分别由三种 PEP 写入 context：

```go
type Principal struct {        // 人；ginauth 写入
    UserID   string   // sub（缺省 id）
    TenantID string   // owner
    Username string   // name
    Roles    []string // roles[].name
    IsAdmin  bool     // isAdmin，仅提示，不参与判定
}

type ServiceIdentity struct {  // 内部服务；grpcauth 写入
    Name string    // azp，即调用方 client_id
}

type ExternalClient struct {   // 外部系统；keyauth 写入
    Name string
}
```

- 三种身份**不互转、不合并**：人不会变成服务，服务之间不传递用户身份（on-behalf-of 明确延后）。
- 授权只看 `Principal.Roles`；`IsAdmin` 不参与 Casbin 判定。
- 唯一了解 Casdoor wire 格式的是 [`platform/authn/casdoor`](../internal/platform/authn/casdoor/userinfo.go)；换 IdP 只改这一处。

### 3.2 Casdoor 数据模型

- **Organization = 租户**（`Principal.TenantID`）。种子只有 `default`，对应各服务路径里的 `{tenant}`。
- **User**：`admin` / `operator` / `viewer`（种子用户，密码见 `init_data.json`，仅开发）。
- **Role**：同名三角色，通过 `users` 字段绑定；角色 ID 形如 `default/admin`。
- **Application**：控制台应用 `vpp-resource`（client `vpp-resource-dev-client`，`authorization_code` / `password` 等）；另有一组服务应用 `vpp-<svc>-svc`，`grantTypes` 仅 `client_credentials`。
- **Token**：`tokenFormat=JWT-Custom`，只带 `Owner / Name / Id / IsAdmin / Roles`（避免整包 User 撑爆请求头），有效期 24h，refresh 168h。
- **签名密钥**：Cert `admin/cert-vpp`（RSA 私钥 + 证书，由 `init_data.json` 种入），公钥经 OIDC discovery / JWKS 暴露。

Casdoor 侧有三套互不通用的凭据，用途不同：

| 用途                              | 账号                                             | 接口                                                                                             |
| --------------------------------- | ------------------------------------------------ | ------------------------------------------------------------------------------------------------ |
| 业务用户取 token                  | `vpp-resource-dev-client` + 用户口令             | `POST /api/login/oauth/access_token`                                                             |
| 服务取东西向 token                | `vpp-<svc>-svc` + 其 secret                      | `POST /api/login/oauth/access_token`（`grant_type=client_credentials`、`scope=internal`）         |
| 策略同步与目录注册                | 内置控制台账号 `built-in / app-built-in / admin` | `POST /api/login`（session cookie）+ `/api/get-permissions`、`/api/add-permission`、`/api/update-permission` |

### 3.3 用户 token 与服务 token 怎么区分

Casdoor 的 `aud` **不可自定义**（固定等于 `client_id`），因此不能靠 `aud` 表达"内部"语义；判别位是 `scope`：

| claim            | 用户 token                        | 服务 token                          |
| ---------------- | --------------------------------- | ----------------------------------- |
| `aud`            | 控制台 client（`vpp-resource-dev-client`） | 自身 client_id（如 `vpp-decision-svc`） |
| `scope`          | 无 `internal`                     | **`internal`**                      |
| `azp`            | 控制台 client                     | 调用方 client_id（身份来源）         |
| `owner` / `name` / `roles` | 有，人身份              | 无，或为应用 owner                  |

- 用户路径：`ginauth` 用配了 `audience` 的 verifier，audience 不匹配即拒——服务 token 因此进不来。
- 服务路径：`grpcauth` 额外要求 `scope` 含 `internal`，并用 `azp` 作调用方名；**不回退 `sub`**（服务 token 的 `sub` 是应用自身，不是调用方）。

---

## 4. 认证链路

### 4.1 用户 JWT（HTTP 北向）

```
控制台 → [APISIX OIDC（可选）] → 服务 ginauth
                                  ├─ Authorization: Bearer <jwt>
                                  ├─ Verify：iss / aud / exp / 签名（JWKS 缓存 15m）
                                  ├─ casdoor.ParseClaims → Principal
                                  ├─ 路径租户 vs Principal.TenantID（不一致 → 403）
                                  ├─ Catalog(method, path) → PDP.Allow
                                  └─ 通过：Principal 写入 gin context 与 request context
```

`ginauth` 是共享中间件，各服务只提供 `TenantID`（路径租户正则）与 `Catalog`（对象/动作映射）两个函数。租户前缀有两处不同：resource / gateway / dispatch / telemetry / decision 用 `/api/tenants/`，alarm 用 `/api/v1/tenants/`。

### 4.2 服务 token（gRPC 东西向）

```
调用方 → 出站拦截器注入 Authorization: Bearer <service token>
       → 被调服务 grpcauth
         ├─ 取 metadata 里的 authorization
         ├─ Verify：iss / exp / 签名
         ├─ 要求 scope 含 internal，取 azp 作调用方名
         ├─ 查 auth.rpc-allowlist：方法是否存在、azp 是否在 callers 内
         └─ 通过：ServiceIdentity 写入 context（observe 下也写）
```

入站校验只做**身份 + 调用方白名单**，不做 RBAC：东西向调用的授权粒度就是"这个方法允许谁调"，不需要角色矩阵。代码见 [`platform/middleware/grpcauth/service_auth.go`](../internal/platform/middleware/grpcauth/service_auth.go)。

### 4.3 API key（HTTP 北向，外部系统）

```
外部系统 → gateway keyauth
           ├─ X-API-KEY
           ├─ Resolver(key) → 外部系统名（试点为静态表）
           └─ 通过：ExternalClient 写入 context
```

目前只有 gateway 的 `POST /api/v1/tenants/:t/telemetry:ingest` 使用它；`/gateway/.../mappings*` 是人管接口，仍走用户 JWT。两者挂在不同路由组上，互不影响。代码见 [`platform/middleware/keyauth`](../internal/platform/middleware/keyauth/keyauth.go)。

### 4.4 出站：服务 token 的获取

出站身份由 [`platform/authn/token`](../internal/platform/authn/token/source.go) 统一提供：

- `client_credentials` 向 Casdoor 换 token，`scope=internal`，内存缓存；
- 到期前 `refresh-margin`（默认 30s）主动刷新，刷新失败**继续用未硬过期的旧 token**；
- 并发刷新用 singleflight 合并，避免打爆 token 端点。

**取不到 token 时出站调用直接失败**（不匿名降级）：一旦下游切 `enforce`，匿名调用本来就会被拒，静默降级只会把失败点推远、掩盖问题。代价是 Casdoor 成为东西向调用的硬依赖，见 §8.5。

---

## 5. 授权模型

### 5.1 权限目录（Catalog）

命名规范（所有服务共用）：

| 层                       | 格式                            | 示例                                              |
| ------------------------ | ------------------------------- | ------------------------------------------------- |
| Casbin `obj`             | `{service}:{resource}`          | `dispatch:tasks`                                  |
| Casbin `act`             | `{action}`                      | `submit` / `read` / `cancel` / `change-lifecycle` |
| 完整权限 ID（文档/审计） | `{service}:{resource}:{action}` | `dispatch:tasks:submit`                           |
| Casdoor Permission 名    | `catalog-{obj 冒号换 -}-{act}`  | `catalog-dispatch-tasks-submit`                   |

当前目录（与各服务代码里的 `AuthzCatalog` 一一对应）：

| 服务      | 对象                                                                        | 动作                                  |
| --------- | --------------------------------------------------------------------------- | ------------------------------------- |
| resource  | `resource:sites`                                                             | read、write                           |
| resource  | `resource:assets` / `resource:points`                                        | read、write、delete                   |
| resource  | `resource:cus`                                                               | read、write                           |
| resource  | `resource:tree`                                                              | read、write、change-lifecycle         |
| gateway   | `gateway:mappings`                                                           | read、write、delete                   |
| dispatch  | `dispatch:tasks`                                                             | submit、read、cancel                  |
| telemetry | `telemetry:telemetry` / `telemetry:snapshots` / `telemetry:aggregation`      | read                                  |
| alarm     | `alarm:alerts`                                                               | read、ack、close                      |
| decision  | `decision:policies`                                                          | read、write                           |

**注册语义**（服务启动时，`authz` 启用即执行）：

- 每个 `(Object, Action)` upsert 一条 Casdoor Permission：`Resources=[obj]`、`Actions=[act]`、`Effect=Allow`、`IsEnabled=true`、`State=Approved`、`Roles` 为空。
- 已存在时只更新 `Resources / Actions / Model / DisplayName / Description`，保留人工绑定的 `Roles / Users / Groups`。
- 不删除代码里已下线的条目（Casdoor 会留残余，需人工清理）；注册失败只记 `Warn`，不阻断启动。
- 种子里预置了 resource / gateway / dispatch / telemetry / alarm 的 Permission 与角色绑定；**decision 暂无种子**，启用后它的目录条目 `Roles` 为空 → 在 Casdoor 绑定角色前，任何角色都会被拒。

**新增一个权限**：服务代码加 `AuthzCatalog` 条目 + `(method,path)` / `fullMethod` 映射 → 重启服务（目录 upsert）→ 在 Casdoor 给 `catalog-*` 绑定角色 → 等一个同步周期（≤30s）生效。不需要改其他服务或公共代码。

### 5.2 Casbin Model

所有服务共用一份模型（[`platform/authz/model.conf`](../internal/platform/authz/model.conf)，与 [`deploy/casdoor/conf/authz_model.conf`](../deploy/casdoor/conf/authz_model.conf) 保持同步）：

```ini
[request_definition]
r = sub, obj, act

[policy_definition]
p = sub, obj, act

[role_definition]
g = _, _

[policy_effect]
e = some(where (p.eft == allow))

[matchers]
m = g(r.sub, p.sub) && keyMatch2(r.obj, p.obj) && r.act == p.act
```

- `r.sub` 是裸角色名（`admin` / `operator` / …）；同步时 `default/admin` 会去掉 owner 前缀。
- 多角色时逐个 `Enforce(role, obj, act)`，任一允许即通过。
- `keyMatch2` 支持策略侧通配（如 `resource:*`）。
- `g()` 规则不参与，本地没有角色继承：角色完全来自 token。

### 5.3 策略同步（B1 轮询）

`authz` 启用时每个服务跑一个 `Syncer`：

1. 启动：先注册目录（未禁用时），再立即同步一次，之后每 30s 一次。
2. 拉取：`POST /api/login`（控制台账号）→ session cookie → `GET /api/get-permissions?owner=<owner>`。
3. 过滤：`IsEnabled`、`State`（空或 `Approved`）、`Effect`（空或 `Allow`）、`Model == model-filter`。
4. 展开：`role × resources × actions` → Casbin 规则；成功同步是**全量替换**（Clear + Add），不是增量。
5. 落盘：记录 `lastSuccess`，原子写快照（临时文件 + rename）。
6. 失败：保留旧规则与旧时间戳，只打日志与指标；档位随 staleness 自然降级。

---

## 6. PEP 映射

PEP 在查权限前，把请求翻译成目录里的两个值：**对象**（`resource:sites`）与**动作**（`read`）。任何一个算不出来就直接 403，不进入判定。

### 6.1 HTTP：对象与动作

| 服务      | 对象判定                                                                 | 动作判定                                                        |
| --------- | ------------------------------------------------------------------------ | --------------------------------------------------------------- |
| resource  | 见 §6.2 的顺序表                                                          | `:changeLifecycle` → `change-lifecycle`（优先）；GET/HEAD → `read`；DELETE → `delete`；POST/PUT/PATCH → `write` |
| gateway   | 含 `/mappings` → `gateway:mappings`；否则拒绝                              | GET/HEAD → `read`；DELETE → `delete`；POST/PUT/PATCH → `write`     |
| dispatch  | 含 `/tasks` → `dispatch:tasks`；否则拒绝                                   | 只认 GET/HEAD → `read`（HTTP 只暴露 GetTask）                      |
| telemetry | `/aggregation` → `telemetry:aggregation`；`/snapshot` → `telemetry:snapshots`；`/telemetry` → `telemetry:telemetry`；否则拒绝 | 只认 GET/HEAD → `read`    |
| decision  | 含 `/policies` → `decision:policies`；否则拒绝                             | GET/HEAD → `read`；POST/PUT/PATCH/DELETE → `write`                 |
| alarm     | 含 `/alarms` → `alarm:alerts`；否则拒绝                                    | 以 `/ack` 结尾 → `ack`；以 `/close` 结尾 → `close`；GET/HEAD → `read` |

三点说明：

- 只有 `resource` 需要多级对象判定，其余服务的对象由路径里的一个关键字决定。
- `dispatch` 目录里的 `submit` / `cancel` 当前没有任何执行点会用到：HTTP 面只挂 `GET /tasks/:id`，gRPC 面只判调用方白名单、不判动作。
- `telemetry` 的 `IngestTelemetry` 在 proto 里有 HTTP 注解，但 grpc-gateway 挂载后该路径被显式遮蔽为 404，机机写接口不会变成用户面。

### 6.2 resource 的对象判定顺序

按顺序匹配，命中即停；顺序本身有语义。

| 顺序 | 条件                                                                         | 对象                |
| ---- | ---------------------------------------------------------------------------- | ------------------- |
| 1    | 最后一段形如 `{assets\|cus\|points}:submit`                                    | 对应的 `resource:*`  |
| 2    | 最后一段是 `:move` / `:batchMove` / `:rename` / `:changeLifecycle` / `:exportTree` | `resource:tree`     |
| 3    | 含 `points` 段                                                                | `resource:points`   |
| 4    | 含 `capabilities` 或 `cus` 段                                                 | `resource:cus`      |
| 5    | 含 `resources` 段，且其后出现 `detail` / `children` / `breadcrumb`             | `resource:tree`     |
| 6    | 含 `resources` 段，其余情况                                                    | `resource:assets`   |
| 7    | 含 `sites` 段                                                                 | `resource:sites`    |
| 8    | 都不匹配                                                                      | `resource:tree`     |

第 5/6 条先于第 7 条，所以 `/sites/{id}/resources` 归 `resource:assets` 而不是 `resource:sites`；按段精确匹配（不是子串），避免 `/endpoint-points` 之类的未来路由被误判。

### 6.3 gRPC：方法级白名单

gRPC 面没有 RBAC，只有"这个方法允许谁调"：

| 服务      | RPC                                    | 允许的 `azp`           | 备注                          |
| --------- | -------------------------------------- | ---------------------- | ----------------------------- |
| resource  | `ListPoints`                           | `vpp-gateway-svc`      | simulator 仍匿名调用，暂不可强制 |
| resource  | `ResolveScope`                         | `vpp-decision-svc`     | 就绪                          |
| gateway   | `ExecuteCommand`                       | `vpp-dispatch-svc`     | 就绪                          |
| telemetry | `IngestTelemetry`                      | `vpp-gateway-svc`      | 就绪                          |
| telemetry | `GetSnapshots`                         | `vpp-decision-svc`     | 就绪                          |
| telemetry | `QueryAggregation`                     | `vpp-forecast-svc`     | forecast 无 client，暂不可强制  |
| dispatch  | `SubmitTask` / `CancelTask` / `GetTask` | `vpp-decision-svc`     | 就绪                          |
| 其他方法  | —                                      | —                      | 不在白名单：observe 放行、enforce 拒绝（fail-closed） |

---

## 7. 强制姿态与就绪矩阵

所有服务的 `mode` 当前都是 `observe`，`rpc-allowlist` 各条都是 `enforce: false`。可以成对切到强制的前提是**调用方已经带凭据**：

| 服务 / 方法                        | 调用方已注入 | 可切 `enforce` |
| ---------------------------------- | ------------ | -------------- |
| dispatch `SubmitTask`/`CancelTask`/`GetTask` | ✅  | 可以           |
| gateway `ExecuteCommand`           | ✅           | 可以           |
| resource `ResolveScope`            | ✅           | 可以           |
| telemetry `IngestTelemetry`        | ✅           | 可以           |
| telemetry `GetSnapshots`           | ✅           | 可以           |
| resource `ListPoints`              | 否（simulator 匿名） | 不可以 |
| telemetry `QueryAggregation`       | 否（forecast 无 client） | 不可以 |

强制范围由两个开关决定：全局 `auth.mode: enforce`，以及单方法的 `rpc-allowlist[].enforce: true`（与全局取或）。回退只需把 `mode` 改回 `observe`，不需要改代码。

---

## 8. 降级与故障模式

### 8.1 认证失败的表现

| 场景                              | 表现                                                     |
| --------------------------------- | -------------------------------------------------------- |
| 用户 token 缺失 / 过期 / 验签失败 | HTTP 401（`enforce`）；`observe` 只记指标并继续            |
| 用户 token `aud` 不匹配           | 同上；服务 token 打用户接口会走这里                        |
| 路径租户 ≠ token `owner`          | HTTP 403 `tenant mismatch`                                |
| 服务 token 缺失 / 无效            | gRPC `Unauthenticated`（`enforce`）                        |
| 服务 token 无 `scope=internal`    | gRPC `Unauthenticated`                                    |
| `azp` 不在该方法的 `callers` 内   | gRPC `PermissionDenied`                                   |
| API key 缺失 / 不在表内           | HTTP 401（`enforce`）                                     |

`observe` 下的"继续"分两种：HTTP 用户路径继续但**没有身份、也就跳过 RBAC**（等价于暂时放行）；gRPC 路径继续且已附带验过的身份。这正是 `observe` 只能当迁移窗口、不能当稳态的原因。

### 8.2 授权三档

判定依据 `staleness = now - lastSuccess`（从未成功同步视为无限大）：

| 档位        | 条件                                      | 行为                                                                 |
| ----------- | ----------------------------------------- | -------------------------------------------------------------------- |
| **Healthy** | `staleness < healthy-after`               | 正常查本地 Casbin                                                     |
| **Stale**   | `healthy-after ≤ staleness < stale-after` | 继续用旧策略，`Degraded=true`；若 `deny-writes-when-stale`，非 `read` 直接拒绝 |
| **Invalid** | `staleness ≥ stale-after`，或从未同步成功  | 有历史策略时默认全拒（`allow-read-when-invalid` 可放行 `read`）；完全没有策略时只放行 `SafetyNetRole`（默认 `admin`） |

拒绝时 HTTP 403、gRPC `PermissionDenied`；降级拒绝的文案是 `forbidden: authorization unavailable or policy stale`，与普通越权区分。

### 8.3 冷启动与磁盘快照

服务重启后、还没成功同步过一次时本地没有任何策略：此时**不会**放行任意角色，只放行 `SafetyNetRole`（默认 `admin`）。

`PolicySyncer` 会把最近一次成功同步的策略连同时间戳落盘（`./data/<svc>-authz-snapshot.json`）。重启后优先加载快照并按快照时间戳走正常三档判断，避免把"服务重启几十秒"和"Casdoor 真失联"混为一谈、误入冷启动安全网。

### 8.4 阈值分级

| 服务                                    | healthy-after | stale-after | deny-writes-when-stale | allow-read-when-invalid |
| --------------------------------------- | ------------- | ----------- | ---------------------- | ----------------------- |
| resource / gateway / telemetry / alarm  | 5m            | 30m         | 否                     | 否                      |
| dispatch / decision（控制类）           | 1m            | 5m          | 是                     | 否                      |

控制类收紧一档：误放行会驱动真实设备动作或触发调度，代价高于配置类服务。

### 8.5 故障影响

| 故障                                  | 影响                                                              | 外部表现                                       |
| ------------------------------------- | ----------------------------------------------------------------- | ---------------------------------------------- |
| Casdoor 短时不可达                    | 服务内 JWKS 已缓存 15m，存量 token 仍可验；同步失败沿用旧策略       | 无感；`authz_policy_sync_failures_total` 增长  |
| Casdoor 长时间不可达                  | 越过 `stale-after` 进 Invalid；且**出站取不到服务 token，东西向调用失败** | 写全拒、读默认拒；东西向调用报错          |
| 服务重启 + 无快照                     | 冷启动                                                            | 仅 `admin` 角色放行                            |
| 服务重启 + 有快照                     | 按快照时间戳判档                                                   | 可能直接是 Stale / Invalid                     |
| APISIX 不可用                         | 北向入口不可达；但已不再影响"验签正确性"                            | 经 APISIX 的请求失败，直连端口仍可验签          |
| 同步账号口令错误 / 权限不足           | 同步持续失败                                                      | 同 Casdoor 长失联，且 `AuthzPolicySyncFailing` |
| 快照文件损坏                          | 启动失败                                                          | 进程起不来，需删除或修复快照                   |

> 两条依赖路径不同：**认证路径**（服务 → JWKS）失败是 401 / `Unauthenticated`；**授权路径**（服务 → Casdoor Admin API）失败走 §8.2 降级，不会立刻 401。

---

## 9. 可观测性

认证指标（`platform/authn`）：

| 指标                                      | 类型    | 含义                                        |
| ----------------------------------------- | ------- | ------------------------------------------- |
| `authn_jwt_verify_total{service,result}`  | Counter | 验签结果：`ok` / `missing` / `expired` / `invalid_signature` / `keys_unavailable` 等 |
| `authn_svc_token_fetch_total{service,result}` | Counter | 出站取服务 token 的结果：`ok` / `fail` / `stale` |
| `authn_svc_identity_denied_total{service,caller,method}` | Counter | 东西向调用被白名单拒绝            |
| `authn_key_verify_total{service,result}`  | Counter | API key 校验结果：`ok` / `missing` / `invalid` |

授权指标（`platform/authz`）：

| 指标                                                         | 类型    | 含义                                    |
| ------------------------------------------------------------ | ------- | --------------------------------------- |
| `authz_policy_sync_last_success_timestamp{service}`          | Gauge   | 最近一次成功同步的 Unix 时间戳          |
| `authz_policy_sync_failures_total{service}`                  | Counter | 同步失败次数                            |
| `authz_policy_sync_successes_total{service}`                 | Counter | 同步成功次数                            |
| `authz_policy_stale_seconds{service}`                        | Gauge   | 距上次成功同步的秒数；`-1` 表示从未同步 |
| `authz_policy_loaded{service}`                               | Gauge   | `1` 表示本地已有策略规则                |
| `authz_policy_tier{service,tier="healthy\|stale\|invalid"}`  | Gauge   | 当前档位（命中为 1）                    |
| `authz_decision_total{service,result="allow\|deny\|degraded_allow\|degraded_deny"}` | Counter | 授权判定分布 |

告警见 [`config/prometheus-authz-alerts.yaml`](../config/prometheus-authz-alerts.yaml)：`AuthzPolicySyncFailing`（10 分钟内失败 > 3 次并持续 5m）、`AuthzPolicyStale`、`AuthzPolicyInvalid`、`AuthzPolicyNotLoaded`。

日志关键字：

- 档位迁移（→ Stale / Invalid）`ERROR`：`authz policy sync tier degraded`（含前后档位、上次同步时间、是否有策略）。
- 降级模式下仍放行 `WARN`：`authz decision made in degraded mode`。
- PDP 执行错误 `ERROR`：`authz Allow failed`。
- 用户验签失败 `WARN`：`user JWT verification failed`。
- 东西向拒绝 `WARN`：`service auth rejected or absent`（含 caller / method / mode）。

> 已知偏差：`AuthzPolicyStale` 的区间写死为 300–1800s，只匹配 5m/30m 阈值；dispatch / decision 的 1m/5m 阈值下，300s 时已进入 Invalid，该告警不会按预期触发。需按服务调整规则，或改用带 `tier` 标签的表达式。

---

## 10. 安全边界与已知限制

1. **边界信任已消除，但强制尚未开启。** 服务现在自己验签（不再只信 `X-Userinfo`），但全部服务仍 `mode: observe` —— 事实上仍是"只观测、不拦"。真正的安全收益要等 §7 逐对切到 `enforce` 之后才兑现。
2. **仍有两条匿名东西向链路**：`forecast → telemetry.QueryAggregation`（无 Casdoor client）与 `simulator → resource.ListPoints`。这两对在补齐身份前不可强制。
3. **出站 token 失败即失败。** Casdoor 从"只是签发票据"变成东西向调用的硬依赖；这条没有匿名降级（理由见 §4.4），需要靠 Casdoor 可用性或后续的降级策略解决。
4. **`:9081` 是明文 h2c，无 TLS。** Bearer 在 client ↔ APISIX、以及服务之间的东西向链路上都是明文；跨机部署前必须上 TLS（`:9443` 预留）。
5. **开发态密钥入库**：RSA 私钥（`init_data.json` / `conf/certs/jwt.key`）、同步账号 `admin/123`、OIDC client secret、各服务 `client-secret`、种子用户口令均为开发值。
6. **服务 token 用 `client_secret` 明文写在配置文件里**，读到配置即等于拿到该服务身份；生产需要密钥管理（Secret / Vault）。
7. **本地 Casbin 没有角色继承**：角色完全来自 token，用户角色变更需重新登录才生效；权限矩阵变更在 ≤ 一个同步周期内生效。
8. **目录只增不删**：代码里删掉的条目会在 Casdoor 残留；空 `Roles` 的条目不会产生任何允许。
9. **快照是本地明文 JSON**，无签名/加密，可被同机进程篡改（篡改后按内容生效）。
10. **同步是 N 个服务各自轮询**（B1），服务数量增长会放大 Casdoor 负载；集中同步 + 广播（B1′）未实施。
11. **同步账号是 Casdoor 内置管理员**：泄露等同策略库写权限，目前仅靠配置文件保护。
12. **decision 没有 APISIX 入口**，Policy API 只在集群内 / port-forward 暴露；它也是唯一没有种子权限的服务，切 `enforce` 前必须先绑角色。

---

## 11. 演进方向

| 方向                                                    | 状态     | 触发条件                                   |
| ------------------------------------------------------- | -------- | ------------------------------------------ |
| 按 §7 就绪矩阵逐对切 `enforce`，稳态全量强制             | 进行中   | 逐对观察无误后                            |
| forecast 建 Casdoor client、simulator 补服务身份         | 未开始   | 这两条链路要纳入强制时                     |
| 出站 token 的降级策略（取不到时匿名放行 vs 失败）        | 待决策   | Casdoor 可用性成为瓶颈时                   |
| 外部系统 key registry（哈希存储 + 轮换 / 撤销 + 限额）   | 未开始   | 接入真实 EMS，脱离静态 key 表              |
| B1′：单一 `PolicySyncer` 轮询 + Kafka 广播               | 未开始   | 服务数量或 Casdoor 轮询负载成为问题        |
| mTLS 作为第二凭据（服务间）                              | 未决策   | 需要传输层身份、或服务 token 泄露风险变高时 |
| decision / forecast 北向接入 APISIX                      | 未实施   | 这两个服务需要统一入口时                   |
| Casdoor HA（多副本 + 共享 Redis）                        | 基础设施 | 有 SLA 诉求时                              |
