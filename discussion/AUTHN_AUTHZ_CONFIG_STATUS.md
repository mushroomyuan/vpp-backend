# 认证鉴权配置现状（2026-12-07）

> 用途：当前配置项与遗留问题的状态页。逐项审查过程和 2026-12-03 的原始判断保留在 [AUTHN_AUTHZ_CONFIG_REVIEW.md](AUTHN_AUTHZ_CONFIG_REVIEW.md)（历史文档）。
>
> 状态标记：**已处理** / **未处理** / **暂缓或不采纳**。

## 1. 一句话结论

认证侧已完成两态化、`scope` 删除、gRPC 改 `aud` 白名单、用户应用关闭 `client_credentials`；配置解析已改为启动 fail-fast；Casdoor 连接已合并为 `authz.casdoor` 块。授权侧的策略来源已收敛为 `authz.policy`（平台策略组织 + 裸模型名），`owner` / `model-filter` 的一致性由结构保证；北向 API key 已收敛到 gateway 单一执行点（U7/U8）；decision 的配置形状已与其余服务统一；剩余问题主要是静态 API key 的存储形态（U9）与 Vault 接入（§4）。IdP 信任根已收敛为 `auth.idp`：用户与服务 token 共用 `issuer` / `jwks-url` / `jwks-refresh` / `clock-skew`，用户受众单独放在 `auth.user.audience`，服务受众仍由 `auth.service.allowlist[].callers` 推导。

---

## 2. 已处理

### 2.1 认证模式与遗留路径

| 项 | 当前状态 | 证据 |
| --- | --- | --- |
| `auth.trust-proxy-headers` | 已删除；`X-Userinfo` 兼容路径、旧 `grpcauth.UnaryServerInterceptor`、`authn/parser.go`、`casdoor/userinfo.go` 一并删除 | [`ginauth/auth.go`](../internal/platform/middleware/ginauth/auth.go)、各服务 `server.go` |
| 三态 `observe` | 已删除；`auth.mode` 只剩 `enforce` / `off` | [`authn/options.go`](../internal/platform/authn/options.go)、[`authn/validate.go`](../internal/platform/authn/validate.go) |
| `auth.mode` 解析 | 必填 + 枚举校验；`off` 只允许 `APP_ENV=dev/local/test/ci` | [`ValidateMode`](../internal/platform/authn/validate.go) |
| `rpc-allowlist[].enforce` | 已删除；方法是否强制由全局 `auth.mode` 决定 | 各服务 `config/*.yaml` |
| `authz.disabled` | 已删除；`auth.mode: off` 是唯一总开关 | [`authz/options.go`](../internal/platform/authz/options.go) |

### 2.2 用户面 JWT

| 项 | 当前状态 | 证据 |
| --- | --- | --- |
| `auth.user.audience` | `enforce` 下必填；为空启动失败 | [`ValidateResolved`](../internal/platform/authn/validate.go) |
| 用户 JWT 校验 | 签名、`iss`、`exp`、`aud` 必过；`aud` 必须等于用户 client | [`jwt/verifier.go`](../internal/platform/authn/jwt/verifier.go) |
| 用户 audience 与 gRPC caller 隔离 | `auth.user.audience` 不得出现在 `auth.service.allowlist[].callers` 并集中，否则启动失败 | [`ValidateResolved`](../internal/platform/authn/validate.go) |
| 缺 IdP 配置 | `enforce` 缺 `auth.idp.issuer` / `auth.idp.jwks-url` 启动失败，不再运行期 500 或 gRPC 旁路 | [`ValidateResolved`](../internal/platform/authn/validate.go)、各服务 `server.go` |
| IdP 信任根与消费域 | 用户与服务 token 共用 `auth.idp.issuer` / `jwks-url` / `jwks-refresh` / `clock-skew`；用户受众在 `auth.user.audience`，服务白名单在 `auth.service.allowlist`；`IDPEnabled` 取代误导性的 `JWTEnabled`——一个信任根、按所有权分消费面（user / service / external） | [`authn/options.go`](../internal/platform/authn/options.go)、各服务 `server.go` |

### 2.3 东西向服务 token

| 项 | 当前状态 | 证据 |
| --- | --- | --- |
| `auth.service.scope` | 已删除；token 请求不再带 `scope` | [`token/source.go`](../internal/platform/authn/token/source.go) |
| gRPC 调用方认证 | 验签后要求 `aud` ∈ `auth.service.allowlist[].callers` 并集，且 `azp` 命中该方法的 `callers` | [`grpcauth/service_auth.go`](../internal/platform/middleware/grpcauth/service_auth.go) |
| 缺服务 verifier | `Resolver == nil` 时 `Internal` 拒绝，不再直接放行 | [`grpcauth/service_auth.go`](../internal/platform/middleware/grpcauth/service_auth.go) |
| 用户应用 `client_credentials` | 已从 Casdoor seed、`init.sh` 和用户应用移除；`init.sh` 幂等且带负向 smoke | [`deploy/casdoor/init.sh`](../deploy/casdoor/init.sh)、[`deploy/casdoor/conf/init_data.json`](../deploy/casdoor/conf/init_data.json) |

### 2.4 配置健壮性

| 项 | 当前状态 | 证据 |
| --- | --- | --- |
| duration 静默回退 | 非法/非正 duration 启动失败；覆盖 `jwks-refresh`、`clock-skew`、`refresh-margin`、`sync-interval`、`healthy-after`、`stale-after` | [`authn/validate.go`](../internal/platform/authn/validate.go)、[`authz/validate.go`](../internal/platform/authz/validate.go) |
| 降级阈值冲突 | `stale-after < healthy-after` 启动失败；`==` 允许（无 Stale 区间）；启动日志打印生效值 | [`authz.ValidateResolved`](../internal/platform/authz/validate.go)、[`authz/log.go`](../internal/platform/authz/log.go) |
| 四个时间调参键 | 不下沉；`jwks-refresh` / `clock-skew` / `refresh-margin` / `sync-interval` 保留显式配置 | 六份 `config/*.yaml` |
| `snapshot-path` | 六个服务均有 `DefaultSnapshotPath`；空值 = 该服务默认路径，不再关闭持久化 | 各服务 `config/config.go` |
| Casdoor 连接 | `url` + `organization` / `application` / `username` / `password` 收进 `authz.casdoor` 块；env 名不变 | [`authz/options.go`](../internal/platform/authz/options.go)、六份 `config/*.yaml` |
| 策略来源 `authz.policy` | `owner`（平台策略组织）+ `model`（裸模型名）合并为一个块；`model` 内部拼成 `{owner}/{model}`，结构上不会再出现两个值指向不同组织；旧顶层 `owner` / `model-filter` 不再读取 | [`authz/options.go`](../internal/platform/authz/options.go)、[`authz/validate.go`](../internal/platform/authz/validate.go) |
| 策略来源自检 | `owner` / `model` 不得含 `/`；解析后的 model id 必须以 `owner/` 为前缀；同步 `rules==0` 时按 `perms` 为空/非空打不同 WARN | [`authz/validate.go`](../internal/platform/authz/validate.go)、[`authz/syncer.go`](../internal/platform/authz/syncer.go) |
| 外部 API key 空配置 | gateway `enforce` 缺 `auth.external.keys` 启动失败，不再匿名挂载 ingest | [`authn/validate.go`](../internal/platform/authn/validate.go)、[`gateway/server.go`](../internal/gateway/server.go) |
| 目录注册开关 | 正向 `register-catalog`（默认 `true`）；旧负向 `disable-register-catalog` 不再读取 | [`authz/options.go`](../internal/platform/authz/options.go)、六份 `config/*.yaml` |

### 2.5 授权运行逻辑

| 项 | 当前状态 | 证据 |
| --- | --- | --- |
| 降级档位 | 保留 `healthy-after` / `stale-after` / `deny-writes-when-stale` / `allow-read-when-invalid` 四键，不引入 `profile` | 见 §4 |
| 策略快照 | 启动时加载最后成功快照；每次成功同步后原子写入；快照年龄参与 Stale/Invalid 判定 | [`authz/casbin_checker.go`](../internal/platform/authz/casbin_checker.go)、[`authz/snapshot.go`](../internal/platform/authz/snapshot.go) |
| 策略同步 | 启动先同步一次，之后按 `sync-interval` 全量拉取；失败保留旧策略并累计 staleness | [`authz/syncer.go`](../internal/platform/authz/syncer.go) |
| `Resolved.Sync` | 已删除；`Wire` 只按 `Enabled` 起 Syncer，不再有“只注册不同步”分支 | [`authz/options.go`](../internal/platform/authz/options.go)、[`authz/wire.go`](../internal/platform/authz/wire.go) |
| `ResolveParams.ServiceName` | 已删除；指标服务名仍由 `Wire(serviceName)` 提供，不再有未使用的重复字段 | [`authz/options.go`](../internal/platform/authz/options.go)、[`authz/wire.go`](../internal/platform/authz/wire.go) |
| 读操作分类 | `ActionRead` + `IsReadAction` 统一；降级判断不再比较散落的 `"read"` 字面量 | [`authz/action.go`](../internal/platform/authz/action.go)、[`authz/casbin_checker.go`](../internal/platform/authz/casbin_checker.go) |

### 2.6 可观测性与协议边界

| 项 | 当前状态 | 证据 |
| --- | --- | --- |
| U12 verify 指标分链路 | `authn_jwt_verify_total` 增加 `kind` 标签（`user` / `service`）；两个 verifier 在构造时分别打点 | [`authn/metrics.go`](../internal/platform/authn/metrics.go)、[`jwt/verifier.go`](../internal/platform/authn/jwt/verifier.go)、各服务 `server.go` |
| U13 health / reflection | gRPC health（`/grpc.health.v1.Health/`）在 `grpcauth` 显式跳过服务鉴权，K8s `grpc` probe 可用；reflection 保持注册，仅作本地 grpcurl 调试：streaming、不经 APISIX、只返回 descriptor | [`grpcauth/service_auth.go`](../internal/platform/middleware/grpcauth/service_auth.go)、各服务 `server.go` |
| U14 dispatch 目录 | 只保留 `dispatch:tasks:read`；`submit` / `cancel` 的目录条目与 Casdoor seed 权限已移除（无用户面执行点；gRPC 由服务白名单控制） | [`dispatch/authz_catalog.go`](../internal/dispatch/adapter/inbound/http/authz_catalog.go)、[`build_init_data.py`](../deploy/casdoor/init/build_init_data.py) |

### 2.7 北向边界与配置一致性

| 项 | 当前状态 | 证据 |
| --- | --- | --- |
| U7 APISIX / 服务双份 key-auth | `/gateway/*` 只保留 `proxy-rewrite` + `limit-req`；`key-auth` 插件与 consumer 已删除，gateway 的 `keyauth` 是唯一执行点 | [`init.sh`](../deploy/apisix/init.sh)、[`routes/gateway.yaml`](../deploy/apisix/routes/gateway.yaml) |
| U8 路由 YAML 与 `init.sh` 漂移 | `routes/gateway.yaml` 同步移除 consumer / `key-auth`，与 `init.sh` 保持一致；实际生效仍以 `init.sh` 为准 | [`routes/gateway.yaml`](../deploy/apisix/routes/gateway.yaml) |
| U10 K8s Secret 注入 | decision 补齐 `DECISION_AUTH_AUTHZ_CASDOOR_PASSWORD`；gateway / dispatch / decision 的 `client-secret` 改由 Secret 注入（`<SERVICE>_AUTH_SERVICE_CLIENT_SECRET`）。dev 明文仍在 `config/*.yaml`，Vault / 轮换流程见 §4 | [`secret.yaml`](../deploy/k8s/base/secret.yaml)、各 deployment |
| decision 配置形状 | `auth` 收进 `decision.auth.*`，与其余服务一致；`service-name` 改为 `decision`；metrics 绑 `127.0.0.1:9108`；K8s 移除不存在的 gRPC `:5008` | [`config/decision.yaml`](../config/decision.yaml)、[`options.go`](../internal/decision/options/options.go) |

---

## 3. 未处理

> U1、U2、U6 已处理并从下表移除（见 §2.4）；U3、U4、U5 已处理（见 §2.5）；U12–U14 已处理（见 §2.6）；U7、U8、U10 已处理（见 §2.7）；U11 转入 D-18；U15 已关闭（见 §2.2）；编号保留不复用。

### 3.1 授权数据面

暂无未处理项。U2 已处理（见 §2.4）；U2b（每个 Pod 启动都注册，改一次性 Job）见 [DEFERRED_OPTIMIZATIONS.md](../docs/DEFERRED_OPTIMIZATIONS.md) D-15；U3–U5 已在 §2.5 关闭。

### 3.2 部署与凭据

| ID | 问题 | 现状 / 风险 | 建议 | 优先级 |
| --- | --- | --- | --- | --- |
| U9 | 外部 API key 仍是静态明文，registry/哈希/轮换未做 | 唯一执行点已是 gateway `keyauth`；但 key 仍随 `config/gateway.yaml` 构建进镜像，轮换要重建镜像，simulator 侧还有配置/Secret 副本 | 当前接受静态表；接 registry + 哈希存储、双 key 轮换窗口（触发条件：真实外部系统或轮换要求） | P3 |

> U10 的 K8s 部分已关闭（见 §2.7）；生产 Vault / 轮换流程见 §4。U11 转入 [DEFERRED_OPTIMIZATIONS.md](../docs/DEFERRED_OPTIMIZATIONS.md) D-18。

### 3.3 可观测性与协议边界

暂无未处理项。U12–U14 已处理（见 §2.6）。

### 3.4 结构性债务

暂无未处理项。U15（`JWTEnabled` 同时决定用户 verifier 与服务 verifier 的构造，配置形状暗示两个可独立切换的信任根）已关闭（2026-12-07）：共享信任根收敛为 `auth.idp`，用户受众在 `auth.user.audience`，服务白名单在 `auth.service.allowlist`；一个信任根、按所有权分消费面。见 §2.2。

---

## 4. 暂缓或明确不采纳

| 项 | 结论 | 原因 |
| --- | --- | --- |
| 降级策略合并为 `profile: management|control` | 暂不采纳（2026-12-04） | 业务组合未定型；保留四键 + `stale >= healthy` 校验，避免用灵活性换确定性 |
| `snapshot-path` 由 `ServiceName` 派生 | 不采纳 | 改为六服务各自提供 `DefaultSnapshotPath`；显式值优先 |
| 五个调参键下沉为代码默认 | 不采纳 | viper env 覆盖依赖 YAML key 存在；显式配置便于审查 |
| 四个 IdP URL 合并 / `internal-url` 派生 | 暂缓（2026-12-03） | 路径是 IdP 特定；`issuer` / `jwks-url` / `token-url` / `casdoor.url` 按消费域独立 |
| Vault / External Secrets 接入 | 暂缓（2026-12-07） | 只有 kind 单副本试点；K8s Secret 注入已补齐，Vault 需要真集群与 CA / 网络前提 |
| 双证书 / mTLS / `kid` 固定 / 缩短 TTL | 未纳入本轮 | 需要单独的凭据与轮换方案 |

> 2026-12-06 新增的暂缓项（access token TTL、单平台 API audience、共享 application、同步 hash/jitter、目录注册一次性、租户自定义角色）见 [DEFERRED_OPTIMIZATIONS.md](../docs/DEFERRED_OPTIMIZATIONS.md) D-11–D-17。

---

## 5. 当前配置速查

### 5.1 认证 `auth.*`

| 键 | 默认 / 要求 |
| --- | --- |
| `mode` | 必填；`enforce` / `off`；`off` 仅 dev/test |
| `idp.issuer` / `idp.jwks-url` | `enforce` 必填 |
| `idp.jwks-refresh` | `15m` |
| `idp.clock-skew` | `30s` |
| `user.audience` | `enforce` 必填；用户 token 的 `aud` |
| `service.token-url` / `client-id` / `client-secret` | 出站 token 需要；`client-id` 为空则关闭出站注入 |
| `service.refresh-margin` | `30s` |
| `service.allowlist[].method` / `callers` | 入站 gRPC 方法白名单；未列出的方法 fail-closed |
| `external.keys` | gateway `enforce` 必填 |

> `auth.jwt.*` 已迁移为 `auth.idp.*`：`issuer` / `jwks-url` / `jwks-refresh` / `clock-skew` 平移到 `auth.idp`，`audience` 移到 `auth.user.audience`，服务白名单从 `auth.rpc-allowlist` 移到 `auth.service.allowlist`。旧键不再读取；`enforce` 下漏改会因 `IDPEnabled=false` 启动失败，不会静默半开。K8s env 为 `<SERVICE>_AUTH_IDP_JWKS_URL`（decision 为 `DECISION_AUTH_IDP_JWKS_URL`），旧 `*_AUTH_JWT_JWKS_URL` 不再生效。

### 5.2 授权 `authz.*`

| 键 | 默认 / 要求 |
| --- | --- |
| `casdoor.url` | `http://127.0.0.1:8000` |
| `casdoor.organization` | `built-in` |
| `casdoor.application` | `app-built-in` |
| `casdoor.username` | `admin` |
| `casdoor.password` | `123`（开发值） |
| `policy.owner` | `default`（平台策略组织，不是租户选择器） |
| `policy.model` | `vpp-rbac`（裸模型名；内部拼成 `default/vpp-rbac`） |
| `snapshot-path` | 各服务 `./data/<svc>-authz-snapshot.json`；空值 = 默认，不能通过空值关闭持久化 |
| `sync-interval` | `30s` |
| `healthy-after` | 管理类 `5m` / 控制类 `1m` |
| `stale-after` | 管理类 `30m` / 控制类 `5m`；必须 ≥ `healthy-after` |
| `deny-writes-when-stale` | `false`；dispatch / decision 为 `true` |
| `allow-read-when-invalid` | `false` |
| `register-catalog` | `true`（YAML 显式；省略时仍为 `true`） |

> 旧 `disable-register-catalog` 不再读取；改用 `register-catalog`（env: `*_AUTH_AUTHZ_REGISTER_CATALOG`，旧 `*_DISABLE_REGISTER_CATALOG` 不再生效）。
>
> Casdoor 的旧平铺 YAML 键（`casdoor-url` 等）已不再读取；仓库内六份配置已迁移到 `casdoor` 块。env 名不变。
>
> 旧顶层 `owner` / `model-filter` 同样不再读取，已迁移为 `policy.owner` / `policy.model`。`policy.model` 只写裸模型名（`vpp-rbac`），不要再写成 `default/vpp-rbac`；组织名只写在 `policy.owner`。升级已有部署时要同步改 ConfigMap/values：旧键不会报错，只会静默回落到默认值。

---

## 6. 回归检查

```bash
cd internal/platform && go test ./...
for s in gateway resource dispatch telemetry alarm decision; do
  (cd internal/$s && go test ./... && go build ./...)
done
gofmt -l internal/platform/authz internal/*/server.go internal/*/options/options.go
git diff --check
```

启动期自检：

- `GATEWAY_AUTH_AUTHZ_STALE_AFTER=1m GATEWAY_AUTH_AUTHZ_HEALTHY_AFTER=5m` → 启动失败；
- `GATEWAY_AUTH_AUTHZ_POLICY_MODEL=default/vpp-rbac` → 启动失败（model 必须是裸名）；
- `GATEWAY_AUTH_IDP_CLOCK_SKEW=bogus` → 启动失败；
- 启动日志应包含 `authz degradation policy`，并显示 `policy_owner` / `policy_model` / `healthy_after` / `stale_after`；
- 同步后若 `rules=0`，日志应出现 `authz policy sync imported 0 rules` 或 `returned no permissions` 的 WARN。
