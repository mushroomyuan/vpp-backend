# 认证鉴权体系

> 本文是改造后的**现状权威描述**。取舍与背景见 [ADR-001 认证鉴权演进](../discussion/2026-12-01-ADR-001-认证鉴权演进.md)（去边界化、服务内验签）与 [ADR-002 外部系统机机鉴权](../discussion/2026-12-02-ADR-002-外部系统机机鉴权.md)（API key 下沉）。测试与运维手册另行维护，不在本文范围。

---

## 1. 范围与原则

### 1.1 三个信任域，三种凭据

系统只有三种调用方，每种一种凭据，互不通用：

| 域       | 调用方                  | 传输          | 凭据                                    | 服务内 PEP | 产出身份                   |
| -------- | ----------------------- | ------------- | --------------------------------------- | ---------- | -------------------------- |
| 人       | 控制台 / 运维           | HTTP（北向）  | OIDC 用户 token                         | `ginauth`  | `identity.Principal`       |
| 内部服务 | resource / gateway / …  | gRPC（东西向）| 服务 token（`aud`=调用方 client_id + `azp`） | `grpcauth` | `identity.ServiceIdentity` |
| 外部系统 | EMS / 第三方            | HTTP（北向）  | API key                                 | `keyauth`  | `identity.ExternalClient`  |

第四种组合「外部系统 + gRPC + API key」被明确砍掉：对外机机统一 HTTP，不为一个尚不存在的需求维护第二套 gRPC key 校验。

```
人         ──HTTP + Bearer 用户 token──▶ [APISIX 可选] ──▶ ginauth ──▶ PDP ──▶ handler
内部服务   ──gRPC + Bearer 服务 token──────────────────▶ grpcauth（aud ∈ callers + azp 白名单）──▶ handler
外部系统   ──HTTP + X-API-KEY──────────────────────────▶ keyauth ──▶ handler
```

### 1.2 设计原则

1. **身份在服务内自证，边界不再是安全边界。** 能连上业务端口不再等于放行——服务自己验签。APISIX 仍对用户面 OIDC 路由做前置验签、挡住无效流量，但不再是唯一执行点（`/gateway/*` 的 API key 只由服务校验）；服务不再读取它注入的 `X-Userinfo`。
2. **认证与授权分离。** APISIX 与本文的认证层只回答"你是谁"；"你能做什么"一律由服务内 Casbin 判定。
3. **策略集中管理，决策本地执行。** 请求热路径不调用 Casdoor。Casdoor 短时不可用不会立刻打穿业务，而是按 §8 分级降级。
4. **两态：运行态与本地旁路。** 每个服务只有 `enforce`（认证 + 鉴权全开）与 `off`（认证 + 鉴权全关，仅 dev/test）。不存在 `observe` 或方法级 `enforce` 之类的中间态。
5. **单端点单凭据。** 一个端点只接受一种凭据，凭据类型即信任域，不做"按 token 形状猜类型"的分发。

### 1.3 实施状态

| 能力                                            | 现状                                                                       |
| ----------------------------------------------- | -------------------------------------------------------------------------- |
| 服务内验签用户 JWT + 本地 PDP + 目录注册         | resource / gateway / dispatch / telemetry / alarm / decision 全部就绪       |
| 东西向服务 token：出站注入                      | gateway、decision、dispatch                                                  |
| 东西向服务 token：入站校验 + 调用方白名单        | resource、gateway、telemetry、dispatch                                      |
| 外部系统 API key（gateway `telemetry:ingest`）   | 已下沉服务内，`enforce`                                                      |
| 强制姿态                                        | 六个已接入服务均为 `mode: enforce`；共享环境上线前需完成 §7 前置条件         |
| 未覆盖                                          | forecast（尚无 Casdoor client）、simulator（仍匿名调 `resource.ListPoints`） |

---

## 2. 配置参考

> 本节按**配置作用域**组织，不按代码目录组织。先看 §2.1 的总览，再按需查 §2.2–§2.8。
>
> **路径约定**：所有服务的认证段都位于 `<service>.auth.*`，授权段位于其下的 `auth.authz.*`（decision 已于 2026-12-07 从顶层 `auth.*` 归位为 `decision.auth.*`）。环境变量名 = 完整 YAML 路径中的 `.` 与 `-` 替换为 `_` 再大写，例如 `DISPATCH_AUTH_AUTHZ_CASDOOR_URL`、`DECISION_AUTH_AUTHZ_CASDOOR_URL`（见 [CONFIG_ENV_OVERRIDE.md](CONFIG_ENV_OVERRIDE.md)）。
>
> **默认值口径**：`代码默认` 指 YAML 键缺省时的行为；`仓库现值` 指当前 `config/*.yaml` 的值。两者不同的地方必须区分，否则会把“仓库现值”误当成“代码默认”。
>
> **审查记录**：逐项配置审查与遗留问题清单已移至 [discussion/AUTHN_AUTHZ_CONFIG_STATUS.md](../discussion/AUTHN_AUTHZ_CONFIG_STATUS.md)（工作记录，非权威）；更早的审查过程见 [discussion/AUTHN_AUTHZ_CONFIG_REVIEW.md](../discussion/AUTHN_AUTHZ_CONFIG_REVIEW.md)。本文只描述**当前行为**。

### 2.1 作用域总览

| 作用域       | 回答的问题                                   | 配置段                                                              | 代码消费者                          |
| ------------ | -------------------------------------------- | ------------------------------------------------------------------- | ----------------------------------- |
| 共享 IdP     | token 由谁签发、公钥和管理 API 在哪          | `auth.idp.issuer` / `jwks-url` / `jwks-refresh` / `clock-skew`、`auth.service.token-url`、`authz.casdoor.url` | JWT verifier / token source / Casdoor client |
| 全局姿态     | 三个信任域一起 `enforce` / `off`             | `auth.mode`                                                          | `ginauth` / `grpcauth` / `keyauth`  |
| 人域         | 用户 token 是否可信、能做什么                | `auth.user.audience`、`auth.authz.*`                                  | `ginauth` + `authz`                 |
| 内部服务域   | 调用方是谁、允许调哪些方法                   | `auth.service.*`（`client-id` / `client-secret` / `refresh-margin` / `allowlist`） | `token.Source` + `grpcauth`         |
| 外部系统域   | API key 是否有效                             | `auth.external.keys`                                                 | `keyauth`                           |
| 授权数据面   | 策略从哪同步、降级阈值                       | `auth.authz.*`                                                       | `authz.Syncer` / `Checker`          |

> 为简洁，下文把 `auth.authz.*` 简写为 `authz.*`；实际 YAML/env 路径都带 `auth.` 前缀（如 `DISPATCH_AUTH_AUTHZ_CASDOOR_URL`）。

### 2.2 共享 IdP：`auth.idp.*`、`auth.service.token-url`、`authz.casdoor.url`

| 键                        | 代码默认                  | 仓库现值                                          | 说明                                                                 |
| ------------------------- | ------------------------- | ------------------------------------------------- | -------------------------------------------------------------------- |
| `auth.idp.issuer`         | 空（无默认）              | `http://host.docker.internal:8000`                | 用户与服务 JWT 验签共用的 `iss`；Casdoor 的外部 origin                |
| `auth.idp.jwks-url`       | 空（无默认）              | `http://127.0.0.1:8000/.well-known/jwks`          | 公钥来源；用户与服务 verifier 共用                                   |
| `auth.idp.jwks-refresh`   | `15m`                     | `15m`                                             | JWKS 缓存 TTL                                                        |
| `auth.idp.clock-skew`     | `30s`                     | `30s`                                             | `exp` / `nbf` 容差                                                   |
| `auth.service.token-url`  | 空（无默认）              | `http://127.0.0.1:8000/api/login/oauth/access_token` | `client_credentials` 端点；与 `client-id` 同时非空才启用出站注入       |
| `authz.casdoor.url`       | `http://127.0.0.1:8000`   | `http://127.0.0.1:8000`                           | Admin API 与策略同步基址                                             |

四个 URL 指向同一个 IdP，但用途不同：`issuer` 是 token 里的外部 origin，`jwks-url` / `token-url` / `casdoor.url` 是服务到 IdP 的内部地址。当前**没有交叉校验**，任意一个漂移都可能表现为 401 或“同步不到策略”。

`auth.idp.*` 是用户 token 与服务 token 共用的**签名信任根**：两类 token 都由同一个 Casdoor 实例签发，靠 `aud` 做域隔离（用户面 `auth.user.audience`，服务面 `auth.service.allowlist[].callers` 并集），再用 `azp` + 方法白名单做调用方授权。因此 `IDPEnabled`（`issuer` 与 `jwks-url` 同时非空）同时决定用户 verifier 和 gRPC service verifier 是否构造——这是刻意的单信任根设计，不是两份可独立切换的配置。`enforce` 缺 `auth.idp.*` 会启动失败；配置了 IdP 但没有 `auth.service.allowlist[].callers` 时 service verifier 不构造，gRPC 请求 fail-closed（`Internal`）。

### 2.3 人域：用户 JWT

| 键                        | 代码默认                  | 仓库现值                        | 说明                                                                 |
| ------------------------- | ------------------------- | ------------------------------- | -------------------------------------------------------------------- |
| `auth.mode`               | `enforce`（NewOptions）    | `enforce`                       | 全局两态；省略时用代码默认，未知值启动失败；`off` 仅 dev/local/test/ci，语义见 §2.8 |
| `auth.user.audience`       | 空（enforce 下启动失败）  | `vpp-resource-dev-client`       | 用户 token 的 `aud`；必须与 APISIX OIDC 的 client_id 一致；enforce 必填 |

`ginauth` 的行为：

- `enforce`：从 `Authorization: Bearer` 验签，`iss` / `exp` / 签名 / `aud` 必过；失败 401。
- `off`：整段旁路（仅本地/测试）；不验签、不建 `Principal`、不执行租户绑定与 RBAC。

`off` 是完整旁路，不是“只观察认证”；它同时关闭鉴权，详见 §2.6、§8.1。

### 2.4 内部服务域：`auth.service.*`

| 键                             | 代码默认   | 仓库现值                | 说明                                                                 |
| ------------------------------ | ---------- | ----------------------- | -------------------------------------------------------------------- |
| `auth.service.client-id`       | 空         | gateway / dispatch / decision：`vpp-<svc>-svc` | 本服务的 Casdoor 应用；token 的 `aud`/`azp` 即此值；`ServiceEnabled` 需要它与 `token-url` 同时非空 |
| `auth.service.client-secret`   | 空         | 仓库 config 为开发态明文；K8s 已由 Secret 注入（`<SERVICE>_AUTH_SERVICE_CLIENT_SECRET`） | 上面 client 的密钥；生产仍需 Vault / 轮换流程                         |
| `auth.service.refresh-margin`  | `30s`      | `30s`                   | 到期前提前刷新的窗口                                                 |
| `auth.service.allowlist[].method`  | —          | 各服务按 RPC 列出       | gRPC 全方法名，如 `/dispatchpb.DispatchService/GetTask`               |
| `auth.service.allowlist[].callers` | —          | 各服务按调用方列出      | 允许的 `aud`/`azp` 列表（即调用方 client_id）；并集同时作为 gRPC aud 白名单 |

两个独立开关：

- **出站注入**由 `client-id` + `token-url` 是否非空决定（`ServiceEnabled`），与 `mode` 无关；
- **入站校验**只在 `auth.mode: enforce` 时执行；`enforce` 缺 `auth.idp.*` 会在启动期失败，不会出现“gRPC 旁路”。

`service.allowlist` 只保留 `method` + `callers`；enforce 下方法不在列表或 caller 不在列表都会被拒绝（fail-closed）。

服务端允许的 `aud` 集合是 `auth.service.allowlist[].callers` 的并集（`authn.Resolved.ServiceAudiences`，启动时去重排序）。`auth.user.audience` 不得出现在该集合中，启动校验会拒绝把用户 client 配成 gRPC 调用方。

### 2.5 外部系统域：`auth.external.keys`

| 键                          | 代码默认 | 仓库现值                          | 说明                                             |
| --------------------------- | -------- | --------------------------------- | ------------------------------------------------ |
| `auth.external.keys[].name` | —        | gateway：`vpp-simulator`          | 外部系统名（进指标与日志）                       |
| `auth.external.keys[].key`  | —        | gateway：`vpp-dev-simulator-key`  | 静态 key（试点实现，生产应哈希入库并支持轮换）   |

`len(keys) > 0` 才挂 `keyauth`；`enforce` 且 keys 为空时 gateway 启动失败，避免 `POST /telemetry:ingest` 匿名可达。APISIX 的 `/gateway/*` 路由只保留 `proxy-rewrite` + `limit-req`，`keyauth` 是唯一执行点，校验侧只有 `config/gateway.yaml` 一处配置。

### 2.6 授权数据面：`auth.authz.*`

| 键                               | 代码默认                                             | 仓库现值                                             | 说明                                                                 |
| -------------------------------- | ---------------------------------------------------- | ---------------------------------------------------- | -------------------------------------------------------------------- |
| `authz.casdoor.url`               | `http://127.0.0.1:8000`                              | `http://127.0.0.1:8000`                              | Admin API 与策略同步基址                                               |
| `authz.casdoor.organization`     | `built-in`                                           | `built-in`                                           | 同步账号登录组织（登录身份，不是策略来源）                             |
| `authz.casdoor.application`      | `app-built-in`                                       | `app-built-in`                                       | 同步账号登录应用                                                       |
| `authz.casdoor.username`         | `admin`                                              | `admin`                                              | 同步账号                                                               |
| `authz.casdoor.password`         | `123`                                                | `123`（开发值）                                      | 同步账号口令                                                           |
| `authz.policy.owner`             | `default`                                            | `default`                                            | 平台策略组织：拉取哪个组织的 Permission；不是租户选择器                  |
| `authz.policy.model`             | `vpp-rbac`                                           | `vpp-rbac`                                           | 平台策略模型名；内部拼成 `<owner>/<model>`，必须与 `owner` 同组织        |
| `authz.snapshot-path`            | 各服务 `./data/<svc>-authz-snapshot.json`（六服务均有默认） | 各服务 `./data/<svc>-authz-snapshot.json`          | 最后成功策略快照；空值 = 默认路径，不再关闭持久化                     |
| `authz.sync-interval`            | `30s`                                                | `30s`                                                | 轮询周期                                                               |
| `authz.healthy-after`            | 管理类 `5m` / 控制类 `1m`                            | 管理类 `5m` / dispatch、decision `1m`                 | 健康档上限                                                             |
| `authz.stale-after`              | 管理类 `30m` / 控制类 `5m`                           | 管理类 `30m` / dispatch、decision `5m`                | 硬阈值（≥ 即 Invalid）                                                 |
| `authz.allow-read-when-invalid`  | `false`                                              | `false`                                              | Invalid 且有策略时是否放行 `read`                                       |
| `authz.deny-writes-when-stale`   | `false`（dispatch / decision 为 `true`）             | 同左                                                 | Stale 时拒绝非 `read`                                                   |
| `authz.register-catalog`         | `true`                                               | `true`（六份 YAML 显式）                              | 启动时 upsert 目录；`false` 跳过（例如由一次性 Job 负责）              |

> 2026-12-04：Casdoor 连接已收进 `authz.casdoor` 块，旧平铺 `casdoor-*` 键已移除；env 名不变。`authz.stale-after` 必须 ≥ `authz.healthy-after`，启动校验拒绝 `stale < healthy`（相等允许，但此时没有 Stale 区间）。

启用条件：**`auth.mode == enforce`**。`off` 时 Checker、Casdoor syncer、目录注册全部不启动；不存在独立的 `authz.disabled` 开关。

### 2.7 授权总开关

没有独立的 `authz.disabled`。`auth.mode: off` 是唯一的总开关：它同时关闭认证与鉴权；`enforce` 时 PDP 与 Casdoor 同步始终启用。

### 2.8 开关组合与生效范围

`auth.mode` 同时控制三种 PEP；`enforce` 下三者都拒绝，`off` 下三者都旁路：

| `auth.mode` | HTTP 用户面（`ginauth`）                                                        | gRPC 服务面（`grpcauth`）                                      | 外部 key 面（`keyauth`） | `authz` |
| ----------- | ------------------------------------------------------------------------------- | -------------------------------------------------------------- | ------------------------ | ------- |
| `off`       | 旁路                                                                            | 旁路                                                           | 旁路                     | 不启用  |
| `enforce`   | 验签失败 401；租户/RBAC 拒绝 403                                                | 缺失/无效 `Unauthenticated`；白名单外 `PermissionDenied`        | 缺失/无效 401            | 启用    |

几个容易踩的组合：

- **`auth.mode` 写错（含 `observe`、`Enforce`）**：启动失败，不会静默降级；省略时用代码默认 `enforce`。
- **`off` 用于非 dev/test**：启动失败；`off` 必须显式允许（`APP_ENV=dev|local|test|ci`）。
- **`enforce` 缺 `auth.idp.*`**：启动失败；不会出现 HTTP 500 / gRPC 旁路。
- **`auth.user.audience: ""`**：enforce 启动失败；受众校验是用户面与服务 token 的域隔离前提。
- **`authz.snapshot-path: ""`**：使用该服务的默认路径（`./data/<svc>-authz-snapshot.json`）；空值不能关闭持久化。
- **`authz.policy.model` 写成 `default/vpp-rbac`**：启动失败；组织名只写在 `authz.policy.owner`，`model` 只写裸模型名。
- **`auth.service.allowlist[].callers` 配成 `auth.user.audience`（用户 client）**：启动失败；用户 client 不能作为 gRPC 服务调用方。
- **服务有 gRPC 但 `ServiceAudiences` 为空**：不构造 service verifier，所有 gRPC 请求 fail-closed（`Internal`）。
- **`healthz` / `OPTIONS`**：`/healthz` 在所有服务上都注册在认证中间件之前；`ginauth` 与 `keyauth` 还会跳过 `OPTIONS`。这两个是代码里的固定旁路，不是配置。

### 2.9 各服务当前配置

所有服务的认证段都在 `<service>.auth`；授权段都在其下的 `auth.authz`。

| 服务      | HTTP   | gRPC   | 用户 JWT PEP        | 入站白名单 | 出站注入 | APISIX 入口              |
| --------- | ------ | ------ | ------------------- | ---------- | -------- | ------------------------ |
| resource  | :8082  | :5002  | ✅                  | 2 条       | —        | `/resource/*`（OIDC）    |
| gateway   | :8083  | :5005  | ✅（仅 mappings）   | 1 条       | ✅       | `/gateway/*`（路由/限流；keyauth 在服务内） |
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
- 唯一了解 Casdoor wire 格式的是 [`platform/authn/claims.go`](../internal/platform/authn/claims.go)；换 IdP 只改这一处。

### 3.2 Casdoor 数据模型

- **Organization = 租户**（`Principal.TenantID`）。种子只有 `default`，对应各服务路径里的 `{tenant}`。
- **User**：`admin` / `operator` / `viewer`（种子用户，密码见 `init_data.json`，仅开发）。
- **Role**：同名三角色，通过 `users` 字段绑定；角色 ID 形如 `default/admin`。
- **Application**：控制台应用 `vpp-resource`（client `vpp-resource-dev-client`，`authorization_code` / `password` / `refresh_token`，**不含 `client_credentials`**）；另有一组服务应用 `vpp-<svc>-svc`，`grantTypes` 仅 `client_credentials`。
- **Token**：`tokenFormat=JWT-Custom`，只带 `Owner / Name / Id / IsAdmin / Roles`（避免整包 User 撑爆请求头），有效期 24h，refresh 168h。
- **签名密钥**：Cert `admin/cert-vpp`（RSA 私钥 + 证书，由 `init_data.json` 种入），公钥经 OIDC discovery / JWKS 暴露。

Casdoor 侧有三套互不通用的凭据，用途不同：

| 用途                              | 账号                                             | 接口                                                                                             |
| --------------------------------- | ------------------------------------------------ | ------------------------------------------------------------------------------------------------ |
| 业务用户取 token                  | `vpp-resource-dev-client` + 用户口令             | `POST /api/login/oauth/access_token`                                                             |
| 服务取东西向 token                | `vpp-<svc>-svc` + 其 secret                      | `POST /api/login/oauth/access_token`（`grant_type=client_credentials`，不传 scope）               |
| 策略同步与目录注册                | 内置控制台账号 `built-in / app-built-in / admin` | `POST /api/login`（session cookie）+ `/api/get-permissions`、`/api/add-permission`、`/api/update-permission` |

### 3.3 用户 token 与服务 token 怎么区分

Casdoor 的 access token 里，`aud` 固定等于**发起 token 请求的应用的 `clientId`**（数组），`azp` 也是这个 client_id。它表达的是“谁换的 token”，不是“token 给哪个 callee 用”；Casdoor 不是 RFC 9068 的 resource-server audience 模型。

| claim | 用户 token | 服务 token |
| --- | --- | --- |
| `aud` | `["vpp-resource-dev-client"]` | `["vpp-decision-svc"]` 等 |
| `azp` | `vpp-resource-dev-client` | 调用方 client_id（身份来源） |
| `scope` | 不再使用 | 不再使用 |
| `owner` / `name` / `roles` | 有，人身份 | 无，或为应用 owner |

- 用户路径：`ginauth` 用配了 `audience` 的 verifier；服务 token 的 `aud` 是服务 client_id，不匹配即拒。
- 服务路径：service verifier 要求 `aud` 属于该服务 `auth.service.allowlist[].callers` 的并集；`grpcauth` 再用 `azp` 做方法级白名单。**不回退 `sub`**（服务 token 的 `sub` 是应用自身，不是调用方）。
- `scope` 不再是判别位：它只是请求参数回显，用户 password grant 也能带 `internal`；真正的类别判断是 `aud` + `azp`。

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

`ginauth` 是共享中间件，各服务只提供 `TenantID`（路径租户正则）与 `Catalog`（对象/动作映射）两个函数。租户前缀分两组：resource / dispatch / telemetry / decision 用 `/api/tenants/`；gateway / alarm 用 `/api/v1/tenants/`。

### 4.2 服务 token（gRPC 东西向）

```
调用方 → 出站拦截器注入 Authorization: Bearer <service token>
       → 被调服务 grpcauth
         ├─ 取 metadata 里的 authorization
         ├─ Verify：iss / exp / 签名
         ├─ 校验 aud ∈ auth.service.allowlist callers 并集
         ├─ 取 azp 作调用方名
         ├─ 查 auth.service.allowlist：方法是否存在、azp 是否在 callers 内
         └─ 通过：ServiceIdentity 写入 context
```

入站校验只做**身份 + 调用方白名单**，不做 RBAC：东西向调用的授权粒度就是"这个方法允许谁调"，不需要角色矩阵。代码见 [`platform/middleware/grpcauth/service_auth.go`](../internal/platform/middleware/grpcauth/service_auth.go)。

gRPC health（`/grpc.health.v1.Health/`）是固定旁路：K8s `grpc` probe 不带 token，`grpcauth` 在鉴权前直接放行。reflection 是 bidi stream，不在 unary 拦截器内；服务保留它只为本地 `grpcurl` 调试，不经 APISIX、只返回 descriptor。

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

- `client_credentials` 向 Casdoor 换 token（不传 scope），内存缓存；
- 到期前 `refresh-margin`（默认 30s）主动刷新，刷新失败**继续用未硬过期的旧 token**；
- 并发刷新用 singleflight 合并，避免打爆 token 端点。
- 注入动作是传输层胶水，与入站校验同住 [`platform/middleware/grpcauth/client_token.go`](../internal/platform/middleware/grpcauth/client_token.go)；`platform/authn` 不依赖任何传输库（gRPC / gin），才能被非 gRPC 调用方复用。
- 装配期校验：服务需要发起东西向调用时，`auth.mode=enforce` 且缺 `service.token-url` / `service.client-id` 直接启动失败（`authn.ValidateOutboundForEnforce`），不会退化成匿名调用、把失败点推到被调方。

**取不到 token 时出站调用直接失败**（不匿名降级）：一旦下游切 `enforce`，匿名调用本来就会被拒，静默降级只会把失败点推远、掩盖问题。代价是 Casdoor 成为东西向调用的硬依赖，见 §8.5。

---

## 5. 授权模型

### 5.1 权限目录（Catalog）

命名规范（所有服务共用）：

| 层                       | 格式                            | 示例                                              |
| ------------------------ | ------------------------------- | ------------------------------------------------- |
| Casbin `obj`             | `{service}:{resource}`          | `dispatch:tasks`                                  |
| Casbin `act`             | `{action}`                      | `read` / `write` / `delete` / `ack` / `close` / `change-lifecycle` |
| 完整权限 ID（文档/审计） | `{service}:{resource}:{action}` | `dispatch:tasks:read`                             |
| Casdoor Permission 名    | `catalog-{obj 冒号换 -}-{act}`  | `catalog-dispatch-tasks-read`                     |

当前目录（与各服务代码里的 `AuthzCatalog` 一一对应）：

| 服务      | 对象                                                                        | 动作                                  |
| --------- | --------------------------------------------------------------------------- | ------------------------------------- |
| resource  | `resource:sites`                                                             | read、write                           |
| resource  | `resource:assets` / `resource:points`                                        | read、write、delete                   |
| resource  | `resource:cus`                                                               | read、write                           |
| resource  | `resource:tree`                                                              | read、write、change-lifecycle         |
| gateway   | `gateway:mappings`                                                           | read、write、delete                   |
| dispatch  | `dispatch:tasks`                                                             | read                                  |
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
2. 拉取：`POST /api/login`（控制台账号）→ session cookie → `GET /api/get-permissions?owner=<policy.owner>`。
3. 过滤：`IsEnabled`、`State`（空或 `Approved`）、`Effect`（空或 `Allow`）、`Model == <policy.owner>/<policy.model>`（完整 model id）。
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
- `dispatch` 目录只保留 `read`：HTTP 面只挂 `GET /tasks/:id`，`submit` / `cancel` 没有用户面执行点（gRPC 面只判调用方白名单、不判动作），因此不注册目录条目与种子权限。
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
| resource  | `ListPoints`                           | `vpp-gateway-svc`      | simulator 需补服务 token（§7） |
| resource  | `ResolveScope`                         | `vpp-decision-svc`     | 就绪                          |
| gateway   | `ExecuteCommand`                       | `vpp-dispatch-svc`     | 就绪                          |
| gateway   | `GetCommandStatus`                     | `vpp-dispatch-svc`     | 就绪                          |
| telemetry | `IngestTelemetry`                      | `vpp-gateway-svc`      | 就绪                          |
| telemetry | `GetSnapshots`                         | `vpp-decision-svc`     | 就绪                          |
| telemetry | `QueryAggregation`                     | `vpp-forecast-svc`     | forecast 需补 client（§7）      |
| dispatch  | `SubmitTask` / `CancelTask` / `GetTask` | `vpp-decision-svc`     | 就绪                          |
| 其他方法  | —                                      | —                      | 不在白名单：enforce 拒绝（fail-closed） |

---

## 7. 强制上线前置条件

仓库配置默认 `auth.mode: enforce`，但共享环境部署前必须完成以下调用方迁移；否则未带服务 token 的 gRPC 调用会被拒绝。

| 前置条件 | 现状 | 阻塞点 |
| --- | --- | --- |
| dispatch `SubmitTask`/`CancelTask`/`GetTask` | decision 已注入 | 无 |
| gateway `ExecuteCommand` | dispatch 已注入 | 无 |
| resource `ResolveScope` | decision 已注入 | 无 |
| telemetry `IngestTelemetry` | gateway 已注入 | 无 |
| telemetry `GetSnapshots` | decision 已注入 | 无 |
| resource `ListPoints` | simulator 匿名 | simulator 需补服务 token，resource allowlist 增加 `vpp-simulator-svc` |
| telemetry `QueryAggregation` | forecast 匿名 | forecast 需补 Casdoor client / 服务 token |
| decision HTTP 策略 API | 无种子权限 | 先在 Casdoor 绑定 admin / 测试角色 |

迁移期用 canary 实例或部署批次观察 401/403，不再通过 `observe` 或 `rpc-allowlist[].enforce` 做运行时灰度。

---

## 8. 降级与故障模式

### 8.1 认证失败的表现

| 场景                              | 表现                                                     |
| --------------------------------- | -------------------------------------------------------- |
| 用户 token 缺失 / 过期 / 验签失败 | HTTP 401                                                   |
| 用户 token `aud` 不匹配           | 同上；服务 token 打用户接口会走这里（`audience` 非空时）  |
| 路径租户 ≠ token `owner`          | HTTP 403 `tenant mismatch`                                |
| 服务 token 缺失 / 无效            | gRPC `Unauthenticated`（`enforce`）                        |
| 服务 token `aud` 不在服务 client 集合 | gRPC `Unauthenticated`                                |
| `azp` 不在该方法的 `callers` 内   | gRPC `PermissionDenied`                                   |
| API key 缺失 / 不在表内           | HTTP 401（`enforce`）                                     |

`off` 下所有认证与鉴权都跳过；`enforce` 下认证失败直接 401/`Unauthenticated`，不会继续到业务 handler。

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

`Syncer` 会把最近一次成功同步的策略连同时间戳落盘（仓库默认 `./data/<svc>-authz-snapshot.json`；K8s ConfigMap 覆盖到 `/tmp` 的 emptyDir）。重启后优先加载快照并按快照时间戳走正常三档判断，避免把"服务重启几十秒"和"Casdoor 真失联"混为一谈、误入冷启动安全网。跨 Pod 持久化与 readiness gate 的取舍见 [DEFERRED_OPTIMIZATIONS.md](DEFERRED_OPTIMIZATIONS.md) D-18。

### 8.4 阈值分级

| 服务                                    | healthy-after | stale-after | deny-writes-when-stale | allow-read-when-invalid |
| --------------------------------------- | ------------- | ----------- | ---------------------- | ----------------------- |
| resource / gateway / telemetry / alarm  | 5m            | 30m         | 否                     | 否                      |
| dispatch / decision（控制类）           | 1m            | 5m          | 是                     | 否                      |

控制类收紧一档：误放行会驱动真实设备动作或触发调度，代价高于配置类服务。

> 这里的 `read` 是 `authz.ActionRead`；Stale/Invalid 的读判定统一走 `IsReadAction`，不再在各服务 catalog 里比较字符串。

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
| `authn_jwt_verify_total{service,kind,result}` | Counter | 验签结果；`kind` = `user` / `service`，`result` = `ok` / `missing` / `expired` / `invalid_signature` / `keys_unavailable` 等 |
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
- 东西向拒绝 `WARN`：`service auth rejected`（含 caller / method / mode）。

> 已知偏差：`AuthzPolicyStale` 的区间写死为 300–1800s，只匹配 5m/30m 阈值；dispatch / decision 的 1m/5m 阈值下，300s 时已进入 Invalid，该告警不会按预期触发。需按服务调整规则，或改用带 `tier` 标签的表达式。

---

## 10. 安全边界与已知限制

1. **边界信任已消除，默认姿态是 enforce。** 服务自己验签、不再读取 `X-Userinfo`；`off` 仅用于本地/测试。共享环境必须完成 §7 的调用方迁移后才能部署 enforce 版本。
2. **仍有两条匿名东西向链路**：`forecast → telemetry.QueryAggregation`（无 Casdoor client）与 `simulator → resource.ListPoints`。这两对在补齐身份前不可强制。
3. **出站 token 失败即失败。** Casdoor 从"只是签发票据"变成东西向调用的硬依赖；这条没有匿名降级（理由见 §4.4），需要靠 Casdoor 可用性或后续的降级策略解决。
4. **`:9081` 是明文 h2c，无 TLS。** Bearer 在 client ↔ APISIX、以及服务之间的东西向链路上都是明文；跨机部署前必须上 TLS（`:9443` 预留）。
5. **开发态密钥入库**：RSA 私钥（`init_data.json` / `conf/certs/jwt.key`）、同步账号 `admin/123`、OIDC client secret、各服务 `client-secret`、种子用户口令均为开发值。
6. **服务 token 的 `client_secret` 在仓库 `config/*.yaml` 里仍是开发明文**，读到配置即等于拿到该服务身份；K8s 已改为 Secret 注入（gateway / dispatch / decision），生产仍需 Vault / 轮换流程。
7. **本地 Casbin 没有角色继承**：角色完全来自 token，用户角色变更需重新登录才生效；权限矩阵变更在 ≤ 一个同步周期内生效。
8. **目录只增不删**：代码里删掉的条目会在 Casdoor 残留；空 `Roles` 的条目不会产生任何允许。
9. **快照是本地明文 JSON**，无签名/加密，可被同机进程篡改（篡改后按内容生效）。
10. **同步是 N 个服务各自轮询**（B1），服务数量增长会放大 Casdoor 负载；集中同步 + 广播（B1′）未实施。
11. **同步账号是 Casdoor 内置管理员**：泄露等同策略库写权限，目前仅靠配置文件保护。
12. **decision 没有 APISIX 入口**，Policy API 只在集群内 / port-forward 暴露；它也是唯一启用了 authz 但没有种子权限的服务，切 `enforce` 前必须先绑角色。

---

## 11. 演进方向

| 方向                                                    | 状态     | 触发条件                                   |
| ------------------------------------------------------- | -------- | ------------------------------------------ |
| 按 §7 就绪矩阵逐对切 `enforce`，稳态全量强制             | 进行中   | 逐对观察无误后                            |
| forecast 建 Casdoor client、simulator 补服务身份         | 未开始   | 这两条链路要纳入强制时                     |
| 出站 token 的降级策略（取不到时匿名放行 vs 失败）        | 待决策   | Casdoor 可用性成为瓶颈时                   |
| 外部系统 key registry（哈希存储 + 轮换 / 撤销 + 限额）   | 未开始   | 接入真实 EMS，脱离静态 key 表              |
| B1′：单一 `Syncer` 轮询 + Kafka 广播               | 未开始   | 服务数量或 Casdoor 轮询负载成为问题        |
| mTLS 作为第二凭据（服务间）                              | 未决策   | 需要传输层身份、或服务 token 泄露风险变高时 |
| decision / forecast 北向接入 APISIX                      | 未实施   | 这两个服务需要统一入口时                   |
| Casdoor HA（多副本 + 共享 Redis）                        | 基础设施 | 有 SLA 诉求时                              |
