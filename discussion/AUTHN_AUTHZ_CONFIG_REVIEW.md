# 认证鉴权配置审查

> **历史文档（2026-12-04）**：本文是 2026-12-03 的逐项审查记录，包含大量已被后续实施取代的结论。当前状态、已处理/未处理清单见 [AUTHN_AUTHZ_CONFIG_STATUS.md](AUTHN_AUTHZ_CONFIG_STATUS.md)。

> 审查日期：2026-12-03
>
> 审查对象：`docs/AUTHN_AUTHZ_ARCHITECTURE.md` §2、`config/*.yaml`、`internal/platform/authn`、`internal/platform/authz`、`internal/platform/middleware/{ginauth,grpcauth,keyauth}`、各服务 `server.go` / `config` / `options`、`deploy/apisix`。
>
> 性质：审查记录。**2026-12-03 已实施 `trust-proxy-headers` 删除、双模式改造（删除 `observe` / `rpc-allowlist[].enforce` / `authz.disabled`）**；**2026-12-04 已实施 `auth.service.scope` 删除、gRPC 改用 `aud` 白名单、用户应用关闭 `client_credentials`**；`authz` profile 复审暂不采纳（保留四键 + `stale >= healthy` 校验）；`snapshot-path` 派生复审不采纳，改为六服务默认兜底；duration 静默回退已改为启动校验（见 §2.5、§2.6）；Casdoor 连接已收进 `authz.casdoor` 块（见 §2.2）。
>
> **2026-12-03 复审**：`auth.jwt.issuer` / `auth.jwt.jwks-url` / `auth.service.token-url` / `authz.casdoor.url` 的“下沉共享”与 `internal-url` 派生**暂不采纳**，四个键按消费域保留独立（见 §2.4）。
>
> **2026-12-03 双模式决策（已实施）**：`observe` 已删除；`auth.mode` 只剩 `enforce` / `off`，`off` 同时关闭认证与鉴权且仅 dev/test 可用；`rpc-allowlist[].enforce` 与 `authz.disabled` 已删除。本文 §3.1/§3.2/§5 中关于三态、按域拆分、authz observe 的内容已被取代，仅作审查历史保留。
>
> **2026-12-07 U15 关闭**：`auth.jwt.*` 收敛为 `auth.idp.*`；用户受众为 `auth.user.audience`，服务白名单为 `auth.service.allowlist`。一个信任根、按所有权分消费面。本文正文保留审查时的键名，仅作历史记录。

---

## 0. 结论摘要（历史记录）

1. **`auth.trust-proxy-headers` 没有保留必要。** 它只在 `auth.mode: off` 时对 HTTP 生效；gRPC 侧对应的旧拦截器 `grpcauth.UnaryServerInterceptor` 在生产装配里根本没有被注册；APISIX 的 OIDC 路由已经把原始 `Authorization` 透传给服务，服务完全可以自己验 JWT。保留它等于保留第二条可伪造的身份路径，还让 `authz` 的启用条件被迫依赖一个遗留开关。
2. **配置复杂的根因不是键太多，而是一个 `auth.mode` 同时控制三个信任域。** 同一个 `off / observe / enforce` 同时作用于用户 JWT（`ginauth`）、服务 token（`grpcauth`）、外部 API key（`keyauth`）。三个域的迁移节奏不同，却只能一起切换。
3. **`auth.mode: observe` 只观察认证，不观察授权。** HTTP 用户 JWT 验签失败会放行；但验签成功后，租户绑定和 Casbin 授权仍然照常拒绝（403），`authz` 同步也照常启动。因此“observe = 不拦”是错误理解；在策略没准备好时切 `observe` 也可能直接产生 403。
4. **`authz.disabled` 不是一个可用的“跳过授权”开关。** 它只是不构造 Checker；HTTP PEP 仍然挂着，请求通过租户绑定后遇到 nil Checker 会返回 500。它唯一“安全”的场景（`mode: off` + `trust-proxy-headers: false`）本来就不会建 PEP，等于没有作用。
5. **配置解析大量使用静默回退。** `auth.mode` 没有枚举校验，写错（如 `Enforce`）会静默降级为 observe；`audience` 为空会静默跳过受众校验；非法 duration 会静默回退默认值；`snapshot-path` 为空会静默关闭快照（2026-12-04 已修复：非法/非正 duration 启动失败，`snapshot-path` 空值使用各服务默认）。这些都不是“配置复杂”，而是**安全语义在解析阶段被悄悄改写**。
6. （历史建议）曾建议按信任域拆分配置；最终未采用三域 mode，而是收敛为 `enforce` / `off` 两态，见 §5。

---

## 1. 已实施：删除 `trust-proxy-headers`

> 本节保留删除前的代码事实和论证；结论已落地。

### 1.1 代码里它实际还控制什么

| 位置 | 实际行为 | 结论 |
| --- | --- | --- |
| `ginauth.legacyAuth`（[`auth.go`](../internal/platform/middleware/ginauth/auth.go)） | 仅当 `auth.mode` 为空或 `off` 时，决定是否要求 `X-Userinfo` | 旧路径，只在调试档生效 |
| `grpcauth.UnaryServerInterceptor`（`grpcauth/auth.go`，已删除） | 要求 gRPC metadata `x-userinfo`，再做租户 + RBAC | **生产装配中没有注册**，只在单测里出现 |
| `authz.ResolveParams.TrustProxyHeaders`（[`options.go`](../internal/platform/authz/options.go)） | 被当作“认证是否启用”的布尔量：`Enabled = TrustProxyHeaders && !Disabled` | 名字是 trust-proxy，语义却是 auth-enabled，是配置困惑的直接来源 |
| 服务 `config.CreateFromOptions` | `authEnabled := trust-proxy-headers || auth.mode != off`，再传给 `authz.Resolve` | 用一个遗留字段和 `mode` 做或运算，决定 PDP 是否启动 |
| `keyauth` | 不读这个字段 | 无关 |

### 1.2 为什么可以删

- **OIDC 路由已经透传 Bearer。** `deploy/apisix/routes/*.yaml` 与 `init.sh` 都设置了 `set_access_token_header: true` + `access_token_in_authorization_header: true`；服务侧 `ginauth` 直接读 `Authorization` 验签。`X-Userinfo` 只是 APISIX 额外注入的副本，服务已经不需要。
- **它只在 `off` 档有意义。** 而 `off` 是“本地调试/回退”档，不是生产档。为了一个调试档保留一条可伪造的身份路径，收益很低。
- **它让 `authz` 的启用条件变复杂。** 删掉后 `authz.Enabled` 可以直接等于 `authn.Enabled()`（即 `mode != off`），不再需要 `trust || mode` 的或运算，也不需要 `ResolveParams` 里那个名不副实的 `TrustProxyHeaders` 参数。
- **它已经在误导运维。** `docs/AUTHZ_RUNBOOK.md`、`docs/AUTHZ_TEST.md`、`docs/CASDOOR.md` 仍在教人“打开 `trust-proxy-headers` 来启用鉴权”。在新模型下，这个动作要么无效（`mode != off` 时），要么把人带回旧 `X-Userinfo` 路径（`mode: off` 时）。

### 1.3 删除方式建议

- 删除 `auth.trust-proxy-headers` 配置项、`ginauth.legacyAuth`、`casdoor.ParseUserinfo` 的 HTTP 用法、`grpcauth.UnaryServerInterceptor`（及其 `MethodCatalog` / `TenantIDFromRequest` / `ProtoTenantID`）。
- `mode: off` 只保留“显式本地旁路”，启动时打一条醒目的 `WARN`（或在非 dev 环境直接拒绝启动）。
- 如果确实需要过渡期兼容 APISIX `X-Userinfo`，把它做成独立的 `legacy-xuserinfo` 模式，而不是 `off` 的附属布尔量；但从当前代码和路由看，没有这个必要。

---

## 2. 配置逐项审查

图例：**保留** = 语义清楚、保留；**合并/下沉** = 保留能力但不应逐服务重复；**删除** = 当前无正面作用或可用其它开关替代；**改名/收窄** = 能力保留但当前名字或默认值会误导。

### 2.1 认证：`auth.*`

| 配置 | 实际作用 / 代码事实 | 结论 | 说明 |
| --- | --- | --- | --- |
| `auth.mode` | 同时控制 `ginauth`、`grpcauth`、`keyauth` | **已实施：enforce / off** | 必填 + 枚举校验；`off` 仅 dev/test；不按域拆分 |
| `auth.trust-proxy-headers` | 仅 `off` 档 HTTP 生效；gRPC 旧拦截器未注册；还被当作 authz 启用标志 | **删除** | 见 §1 |
| `auth.jwt.issuer` | 用户与服务 JWT 验签共用；代码无默认值 | **暂缓（保留现状）** | 按 `jwt.Verifier` 消费域保留；缺失时 `JWTEnabled=false`，HTTP 500、gRPC 直接旁路（见 §3.4、§2.4） |
| `auth.jwt.audience` | 用户 JWT 的 `aud` 校验；**空字符串 = 跳过校验** | **保留但改为必填** | 不能允许“留空不校验”；否则用户面与服务 token 的域隔离失效（见 §3.4） |
| `auth.jwt.jwks-url` | 用户与服务 JWT 验签共用；代码无默认值 | **暂缓（保留现状）** | 路径是 IdP 特定，不从 base 派生；与 `issuer` 等的一致性靠启动校验，不靠合并（见 §2.4） |
| `auth.jwt.jwks-refresh` | 默认 15m；全部服务相同 | **保留（2026-12-04 复审：不下沉）** | 显式配置便于审查；env 覆盖依赖 key 存在（见 §2.5） |
| `auth.jwt.clock-skew` | 默认 30s；全部服务相同 | **保留（2026-12-04 复审：不下沉）** | 同上 |
| `auth.service.token-url` | `client_credentials` 端点；与 `client-id` 同时非空才启用 | **暂缓（保留现状）** | 按 `token.Source` 消费域保留；端点路径是 IdP 特定，不从 base 派生（见 §2.4） |
| `auth.service.client-id` | 本服务身份；每服务不同 | **保留** | 必要的服务身份 |
| `auth.service.client-secret` | 本服务密钥；开发态明文 | **保留 + Secret** | 必要，但生产必须走 Secret/Vault |
| `auth.service.scope` | 请求 `client_credentials` 时的 scope 参数；入站不读它 | **已删除（2026-12-04）** | 只是请求参数回显；gRPC 改用 `aud` ∈ `rpc-allowlist[].callers` 并集 |
| `auth.service.refresh-margin` | 默认 30s；全部服务相同 | **保留（2026-12-04 复审：不下沉）** | 同上 |
| `auth.rpc-allowlist[].method` | 入站 gRPC 方法白名单 | **保留** | 核心东西向策略 |
| `auth.rpc-allowlist[].callers` | 允许的 `azp` | **保留** | 核心东西向策略 |
| `auth.rpc-allowlist[].enforce` | 单方法提前强制，与全局 `mode` 取或 | **已删除** | 两态后恒真，是死配置 |
| `auth.external.keys[].name` | 外部系统名 | **保留（试点）** | 生产应换成 registry + 哈希 |
| `auth.external.keys[].key` | 静态 key | **保留（试点）** | 与 APISIX consumer 重复，见 §3.7 |

### 2.2 授权：`authz.*`

| 配置 | 实际作用 / 代码事实 | 结论 | 说明 |
| --- | --- | --- | --- |
| `authz.disabled` | 只是不构造 Checker；HTTP PEP 仍挂载 → 请求通过租户绑定后 500 | **已删除** | `off` 是唯一总开关；见 §3.3 |
| `authz.casdoor.url` | Admin API 基址；默认 `http://127.0.0.1:8000` | **已并入 casdoor 块（2026-12-04）** | 仍按 `authz.CasdoorClient` 消费域独立；与 `jwks-url` / `token-url` 分离（见 §2.4） |
| `authz.casdoor.organization` | 同步账号登录组织；默认 `built-in` | **已合并为凭据块（2026-12-04）** | 4 个字段 × 6 服务重复 |
| `authz.casdoor.application` | 同步账号登录应用；默认 `app-built-in` | **已合并为凭据块（2026-12-04）** | 同上 |
| `authz.casdoor.username` | 同步账号；默认 `admin` | **已合并为凭据块（2026-12-04）** | 同上 |
| `authz.casdoor.password` | 同步账号口令；默认 `123` | **已合并为凭据块 + Secret（2026-12-04）** | 明文入库，生产风险 |
| `authz.owner` | 拉取哪个组织的 Permission；默认 `default` | **改名** | 与 `casdoor.organization` 名称冲突；建议 `permission-owner`，并与 `model-filter` 一起校验 |
| `authz.model-filter` | 只导入该 Model；默认 `default/vpp-rbac` | **保留但收窄** | 空值会导入所有 Model，并让目录注册因 `Model required` 失败；应与 `owner` 绑定校验 |
| `authz.snapshot-path` | 最后成功策略快照；六服务均有代码默认 | **保留 + 默认兜底（2026-12-04 已实施）** | 空值 = 该服务默认 `./data/<svc>-authz-snapshot.json`，不再等于关闭持久化；派生复审不采纳（见 §2.5） |
| `authz.sync-interval` | 默认 30s；全部服务相同 | **保留（2026-12-04 复审：不下沉）** | 同上 |
| `authz.healthy-after` | 管理类默认 5m，控制类 1m | **保留（2026-12-04 复审：不 profile）** | 四键继续逐项可调；`stale < healthy` 启动校验拒绝（见 §2.6） |
| `authz.stale-after` | 管理类默认 30m，控制类 5m | **保留（2026-12-04 复审：不 profile）** | 同上；不再静默夹紧，`stale < healthy` 启动失败 |
| `authz.allow-read-when-invalid` | Invalid 且有策略时放行 `read`；默认 false | **保留（2026-12-04：随四键保留）** | 当前全部 false；若保留，需要明确“read 由 action 字符串硬编码”的耦合 |
| `authz.deny-writes-when-stale` | Stale 时拒绝非 `read`；控制类 true | **保留（2026-12-04 复审：不 profile）** | 与 `healthy/stale` 同属降级策略，但暂不收拢为档位 |
| `authz.disable-register-catalog` | 跳过启动目录 upsert；默认 false | **改名/收窄** | 负向布尔；建议 `register-catalog: true`，或改成一次性 Job，避免每个副本启动都写 Casdoor |

> 2026-12-04：Casdoor 的 `url` 与四个登录字段已收进 `authz.casdoor` 块（`authz.casdoor.url/organization/application/username/password`）。叶子名保持不变，因此 viper 的 env 名（`*_AUTH_AUTHZ_CASDOOR_*`）不变。
>
> 另外，`authz.stale-after` 必须 ≥ `authz.healthy-after`；启动校验拒绝 `stale < healthy`，两者相等允许（此时没有 Stale 区间）。

### 2.3 结论汇总

- **已删除**：`auth.trust-proxy-headers`、`authz.disabled`、`rpc-allowlist[].enforce`、`observe`、`auth.service.scope`。
- **已合并**：Casdoor 的 `url` 与四个登录字段收进 `authz.casdoor` 块（见 §2.2）。
- **已加校验**：`authz.stale-after` 必须 ≥ `authz.healthy-after`；`stale < healthy` 启动失败，不再静默夹紧。
- **2026-12-04 复审不采纳“下沉为代码默认”**：`jwks-refresh`、`clock-skew`、`refresh-margin`、`sync-interval` 保留显式配置（见 §2.5）；Casdoor 四件套已合并为凭据块（见 §2.2）。
- **已收窄**：`auth.mode`（`enforce|off` + 必填 + 环境校验）、`auth.jwt.audience`（enforce 必填）。
- **仍待处理**：`authz.owner` → `permission-owner`、`authz.model-filter`（与 owner 校验）、`disable-register-catalog` → `register-catalog`。
- **已改为显式配置 + 默认兜底**：`authz.snapshot-path`；六服务均补 `DefaultSnapshotPath`，空值 = 该服务默认路径。
- **2026-12-04 复审不采纳 profile**：保留 `healthy-after` / `stale-after` / `deny-writes-when-stale` / `allow-read-when-invalid` 四个键，改为 `stale >= healthy` 启动校验（见 §2.6）。
- **暂不采纳（2026-12-03 复审）**：`issuer` / `jwks-url` / `token-url` / `casdoor.url` 的“下沉共享”与 `internal-url` 派生；四个键按消费域保留独立，理由见 §2.4。

> **若将来仍要下沉**：不能直接把重复的 YAML 行删掉来“下沉”。各服务用的是 viper `AutomaticEnv`，只有 key 已经存在（YAML 或 `SetDefault` / `BindEnv`）时才会读环境变量（见 [CONFIG_ENV_OVERRIDE.md](../docs/CONFIG_ENV_OVERRIDE.md) §3）。要真正去重，必须在代码里补 `SetDefault` / `BindEnv`，或统一配置加载器；否则 K8s 的 env 覆盖会静默失效。


### 2.4 复审：四个 IdP 坐标保留独立键，不做合并/派生（2026-12-03）

§2.1 曾把 `auth.jwt.issuer`、`auth.jwt.jwks-url`、`auth.service.token-url`、`authz.casdoor.url` 标为“下沉共享”，并建议用一个 `idp.internal-url` 派生 `jwks-url` / `token-url`。复审后**暂不采纳**：

1. **路径是 IdP 特定的，不是 OIDC 通用约定。** `/.well-known/jwks` 与 `/api/login/oauth/access_token` 都是 Casdoor 的端点路径。把它们从 `internal-url` 派生，等于把 Casdoor 路径硬编码进 `authn` 代码；换 IdP、加反向代理、或让 JWKS 走 CDN 时反而更难改。
2. **四个键分属三个消费域，不是一个配置域。**
   - `issuer` / `jwks-url` → [`jwt.Verifier`](../internal/platform/authn/jwt/verifier.go)（用户与服务 token 验签共用）；
   - `token-url` → [`token.Source`](../internal/platform/authn/token/source.go)；
   - `casdoor.url` → [`authz.CasdoorClient`](../internal/platform/authz/casdoor.go)。

   按消费域分块，读者能直接看出“这个值谁在用”；按“同一个 host”合并，反而把三个组件的配置生命周期耦在一起。
3. **`issuer` 不是网络端点，是 `iss` 的字符串比对值。** 服务不会访问它；`internal-url` 则是服务要连的地址。两者放进同一个 `idp` 块语义混杂，且 Docker / K8s / 反向代理下取值本来就可能不同。
4. **`internal-url` 掩盖了差异。** JWKS、token、admin API 今天恰好同 host，但完全可以被不同代理 / CDN / 网络策略服务；一个 base 会假设它们永远共享 host + path 前缀，这是不必要的约束。
5. **当前按 `jwt` / `service` / `authz` 分块与代码作用域一致。** 这是配置可读性的主要来源；合并会破坏它。

**保留的残余建议**（不改变配置形状）：

- 启动时做一致性校验：`mode != off` 时 `issuer` / `jwks-url` 必须非空；可选校验四个 URL 的 host 是否指向同一 IdP，或显式允许“JWKS 走 CDN / token 走代理”的例外。
- 如果确实要单源，放在**部署层**（Helm / Kustomize 渲染每个服务完整的 ConfigMap），不要在运行时合并成一个共享块。
- 重复的代价仍然存在（改 Casdoor 地址要改 4 个键 × 6 个服务），这是已知的可维护性债务；后续若引入统一配置渲染，再评估是否值得收敛。

### 2.5 复审：五个调参键保留显式配置，不下沉（2026-12-04）

`jwks-refresh` / `clock-skew` / `refresh-margin` / `sync-interval` 在 `authn.Resolve` / `authz.Resolve` 里本来就有代码默认（15m / 30s / 30s / 30s），六份 YAML 的值与默认完全相同。删掉 YAML 行不会改变解析结果，但会破坏现有的环境变量覆盖契约：

1. **viper 的 `AutomaticEnv` 不枚举环境变量。** `viper.Unmarshal` 只解码 `AllSettings` 中已有的 key（来自 YAML / `SetDefault` / `BindEnv`）；key 不在 YAML 里，`GATEWAY_AUTH_JWT_JWKS_REFRESH` 这类覆盖会被静默忽略。
2. **K8s 正在依赖这条契约。** 六个服务的 ConfigMap 都用 `*_AUTH_AUTHZ_SNAPSHOT_PATH` 把快照覆盖到 `/tmp`（例如 [`gateway/configmap.yaml`](../deploy/k8s/base/gateway/configmap.yaml)）；Pod 根文件系统只读，只有 `/tmp` 是 emptyDir（[`gateway/deployment.yaml`](../deploy/k8s/base/gateway/deployment.yaml)）。删掉 YAML key 会让覆盖失效，默认的 `./data/...` 在容器里不可写。
3. **这些值直接决定安全/可用性窗口。** `clock-skew` 是 token 过期后的容忍窗口，`jwks-refresh` 是密钥轮换/吊销的生效延迟，`sync-interval` 是权限变更的生效延迟；放在 YAML 里可在 review / diff 中看到，按环境调参也不必改代码。

因此本轮保留五个显式键，不再把默认值藏进代码。`snapshot-path` 也不再派生，改为六个服务各自提供 `DefaultSnapshotPath`（形如 `./data/<svc>-authz-snapshot.json`），显式值优先；空值不再表示“关闭持久化”。若要真正关闭，应另加显式布尔开关，而不是复用空字符串。

**同时修复 duration 静默回退**：各服务 `Options.Validate()` 调用 `authn.JWTConfig.ValidateDurations` / `authn.ServiceConfig.ValidateDurations` / `authz.Options.ValidateDurations`；另有 `authz.ValidateResolved` 校验 `stale >= healthy`。空值仍表示“用默认”，非空值必须能被 `time.ParseDuration` 解析且大于 0，否则启动失败；不再出现 `stale-after: 5M` 悄悄回退到默认档的情况。

### 2.6 复审：降级策略暂不收拢为 profile（2026-12-04）

`healthy-after` / `stale-after` / `deny-writes-when-stale` / `allow-read-when-invalid` 的“合并为 profile”本轮不采纳。理由：

1. **业务组合尚未定型。** 六个服务目前只落在 management（5m/30m/false）和 control（1m/5m/true）两种组合上，但 profile 会把预设值变成跨服务的版本化契约；以后调整 control 的阈值，六个服务的 YAML diff 里看不出变化。
2. **灵活性仍有价值。** 新服务、特殊租户或临时排障可能需要单独调某个阈值；用 profile 硬替换后，只能新增 profile 或改代码。
3. **冲突可以用校验解决，不必收拢参数。** 真正有害的是 `stale < healthy` 这种矛盾组合，而不是“存在四个键”。启动时校验生效值即可，既不牺牲灵活性，也不会静默夹紧。

因此保留四个键，`Resolve` 继续按服务默认值兜底；新增 `authz.ValidateResolved` 校验 `stale >= healthy`（相等允许，表示没有 Stale 区间），并在六个服务启动时打印生效的降级参数。等出现第三种固定组合、或运维反复复制同一组值时，再评估“profile 提供默认 + 单项可覆盖”的形态。

---

## 3. 配置背后的代码结构问题

### 3.1 一个 `auth.mode` 管三个信任域

> **2026-12-03 决策：不采纳按域拆分。** 已收敛为 `enforce|off` 两态；域间差异用 canary / 部署批次处理，不再增加三个永久 mode。

`authn.Mode` 被三个 PEP 共用：

- `ginauth`：用户 JWT；
- `grpcauth.ServiceAuthUnaryServerInterceptor`：服务 token；
- `keyauth`：外部 API key。

这意味着 gateway 不能“API key 先强制、用户 JWT 继续 observe”，也不能“服务 token 强制、用户 JWT 继续 observe”。三个域的迁移节奏被绑死。ADR-001 的“逐对切 enforce”说的是 gRPC 方法级，但 `auth.mode` 是服务级、且跨域；方法级 `rpc-allowlist[].enforce` 只能解决东西向，不能解决用户面/外部面。

**已废弃（2026-12-03）**：未按域拆分。最终采用 `enforce` / `off` 两态；域间差异用 canary / 部署批次处理，见 §5。

### 3.2 `auth.mode: observe` 不是授权 observe

> **2026-12-03 决策：已通过删除 `observe` 解决。** 不再新增 authz observe；enforce 前用 canary + `authz_decision_total` 验证授权数据。

HTTP 用户路径在验签成功后会无条件进入 `enforcePrincipal`：

1. 路径租户 ≠ `Principal.TenantID` → 403；
2. `checker == nil` → 500；
3. `Catalog` 算不出 `(resource, action)` → 403；
4. `checker.Allow` 拒绝 → 403。

这些检查**没有看 `cfg.Mode`**。所以 `observe` 只对“验签失败”放行；对“验签成功但授权不通过”仍然拒绝。`authz` 也照常同步、照常参与判定。

这带来两个后果：

- **“先 observe 再 enforce”对授权不成立。** 如果 Casdoor 里角色还没绑好，切 `observe` 就可能让已登录用户 403；这不是认证迁移能覆盖的。
- **没有“授权只观察”的档位。** 想在正式拒绝前先看“如果 enforce 会拒哪些请求”，当前做不到。`authz.disabled` 不是这个档位（它直接 500）。

**已废弃（2026-12-03）**：不新增 authz observe；`observe` 已整体删除，enforce 前用 canary + `authz_decision_total` 验证授权数据。

### 3.3 `authz.disabled` 的 nil Checker 路径（历史；该开关已删除）

`authz.Resolve`：

```go
enabled := p.TrustProxyHeaders && !o.Disabled
```

`Enabled=false` 时服务不构造 Checker，但 `ginauth.Middleware` 仍然被挂载，`permissionChecker` 为 nil。`enforcePrincipal` 对 nil Checker 的处理是 500，不是“跳过授权”。

因此：

- `mode: off` + `trust: false` + `authz.disabled: true`：PEP 不生效，`disabled` 无作用；
- `mode: off` + `trust: true` + `authz.disabled: true`：带合法 `X-Userinfo` 的请求 500；
- `mode: observe` / `enforce` + `authz.disabled: true`：带合法 token 的请求 500，不带 token 的请求在 observe 下放行、enforce 下 401。

这不是一个“纯调试”开关，而是一个**HTTP 有效身份请求在通过租户绑定后必 500**的开关。建议删除；如果确实需要“认证但跳过授权”，应显式构造一个 `AllowAllChecker` 并打 `WARN`，而不是 nil。

### 3.4 `auth.jwt.*` 同时是服务 token 的启用条件

各服务 `server.go` 里，用户 verifier 和 gRPC 服务 verifier 都包在同一个 `if cfg.Authn.JWTEnabled` 里：

```go
if cfg.Authn.JWTEnabled {
    userVerifier = jwt.NewVerifier(... Audience ...)
    serviceVerifier = jwt.NewVerifier(... no Audience ...)
}
```

而 `JWTEnabled = issuer != "" && jwks-url != ""`。于是：

- **没有配置 `auth.jwt.*` 的服务，即使 `auth.mode: enforce`，gRPC 服务鉴权也会直接旁路**（`Resolver == nil` → `handler`）；
- 同一情况下 HTTP 用户面不是旁路，而是 500（`jwtAuth` 的 `Verifier == nil` 分支）。

这造成“同一个 mode 下，HTTP 失败关闭、gRPC 失败开放”的不一致。根因是把“用户 JWT 的 IdP 配置”复用成了“服务 token 验签的启用条件”。建议：

- ~~把 IdP（issuer/JWKS）配置独立成共享块，用户和服务 token 都显式依赖它~~（2026-12-03 暂缓：四个键按消费域保留，见 §2.4）；
- 启动时校验：`mode != off` 时必须有可用 verifier，否则拒绝启动，而不是运行期 500/旁路；
- 服务 token 的启用与用户 JWT 的 `audience` 解耦。

### 3.5 没有枚举/交叉校验，错误配置静默降级

> 2026-12-04 更新：duration 静默回退已修复；`auth.mode` 枚举校验与 `auth.jwt.audience` 必填已在 2026-12-03 实施。以下保留当时的发现，已修复项就地标注。

- ~~`authn.Mode` 是字符串；`IsZero()` 只认 `""`/`"off"`，`enforce` 分支只认精确的 `"enforce"`。`mode: Enforce` / `mode: enforced` / 尾随空格都会变成“非 off、非 enforce” → 认证按 observe 处理。~~ **2026-12-03 已修复**：`mode` 必填 + 枚举校验，未知值启动失败。
- ~~`durationOr` 对非法 duration 静默回退默认值；`stale-after: 5M` 不会报错，会悄悄回到 30m 或 5m。~~ **2026-12-04 已修复**：`Options.Validate()` 调用 `ValidateDurations`，非空且非法/非正的 duration 直接启动失败。
- ~~`auth.jwt.audience` 空值跳过校验。~~ **2026-12-03 起 enforce 必填**，`ValidateResolved` 拒绝空值。
- ~~`authz.snapshot-path` 空值关闭持久化。~~ **2026-12-04 起**空值 = 各服务默认路径（六服务均已补 `DefaultSnapshotPath`）。
- `authz.model-filter` 空值导入所有 Model，并让目录注册失败。
- `authz.owner` 与 `model-filter` 没有一致性校验（`owner=tenant-a` + `model=default/vpp-rbac` 会拉不到策略）。
- `casdoor.url` / `jwks-url` / `token-url` / `issuer` 没有一致性校验。

这些都应该在 `Options.Validate()` 或 `authn/authz.Resolve` 里 fail-fast，而不是运行期才暴露。

### 3.6 遗留路径与死代码

- `grpcauth.UnaryServerInterceptor`（用户 `x-userinfo` 的 gRPC PEP）在生产装配里没有注册；`MethodCatalog`、`TenantIDFromRequest`、`ProtoTenantID` 也随之只剩测试用途。
- `ginauth.legacyAuth` 只在 `mode: off` + `trust: true` 时可达。
- `authz.Resolved.Sync` 在 `Resolve` 里恒等于 `Enabled`；`Wire` 里 `if r.Sync { ... } else { ... }` 的 else 分支在正常配置下不可达。
- `authz.ResolveParams.ServiceName` 被所有服务传入，但 `Resolve` 从未使用。
- `authz.ResolveParams.TrustProxyHeaders` 的名字与语义不符（实际是 auth-enabled）。

这些不是“配置项”，而是配置项背后的判定结构冗余。删掉 `trust-proxy-headers` 后可以一并清理。

### 3.7 APISIX 与服务内 keyauth 双份执行

`deploy/apisix/init.sh` 仍然给 `/gateway/*` 挂 `key-auth`，并把 `X-API-KEY` 作为 header；同时 `config/gateway.yaml` 的 `auth.external.keys` 在服务内也校验同一把 key。结果是：

- 同一凭据有两个配置源：`deploy/apisix/conf/consumers.yaml` / `init.sh` 的 `SIMULATOR_API_KEY`，与 `config/gateway.yaml` 的 `external.keys[].key`；
- 轮换/撤销需要改两处，漏一处就出现“边缘放行、服务拒绝”或反之；
- APISIX 在服务之前拒绝无效 key，服务侧 `observe` 收集不到无效 key 的指标，违背“先 observe”的初衷；
- ADR-002 §5 已经写了“摘除 APISIX key-auth”，但代码/部署没跟上。

**建议**：按 ADR-002 摘除 APISIX `key-auth`（保留路由/限流），让 `keyauth` 成为唯一执行点；或者反过来明确 APISIX 仍是外部域的边界，但这与“去边界化”的目标冲突。

另外，`deploy/apisix/routes/gateway.yaml` 里的 `key-auth: {}` 没有写 `header: X-API-KEY`，而 `init.sh` 写了。若有人按 YAML 文件应用，APISIX 会读默认 `apikey` header，simulator 的 `X-API-KEY` 会 401。路由 YAML 与 `init.sh` 是两套表示，已经出现漂移。

### 3.8 授权目录里有“永远不会被判定”的条目

`dispatch` 的 `AuthzCatalog` 包含 `dispatch:tasks` 的 `submit` / `cancel`，但：

- HTTP 面只暴露 `GET /tasks/:id`（只产生 `read`）；
- gRPC 面 `SubmitTask` / `CancelTask` 只走调用方白名单，不做 RBAC。

也就是说，这两个权限在 Casdoor 里绑定任何角色都不会影响执行点。它们会给运维“已经配了权限”的错觉，也会增加目录噪声。建议在接入执行点之前从目录移除，或在文档中明确标注“仅登记、未执行”。

### 3.9 观测性：用户 JWT 与服务 JWT 共用一个指标

`authn_jwt_verify_total{service,result}` 同时被用户 verifier 和服务 verifier 使用，没有 `kind=user|service` 标签。东西向服务 token 验签失败会被记成用户 JWT 失败，排障时分不清是哪条链路。建议加 `kind` 标签，或拆成两个指标。

### 3.10 可选中间件按“配置是否存在”挂载，缺配置即裸奔

- gateway 只有在 `len(auth.external.keys) > 0` 时才构造 `externalAuth`；`router.go` 在 `externalAuth == nil` 时仍然挂载 `POST /telemetry:ingest`，只是不挂 PEP。删掉/漏写 `auth.external.keys` 后，这个端点即使在 `mode: enforce` 下也是匿名的。
- 各服务只有在 `JWTEnabled` 时才构造 gRPC `serviceVerifier`；`ServiceAuthUnaryServerInterceptor` 在 `Resolver == nil` 时直接 `handler`，同样在 `enforce` 下旁路。
- 这类“配置存在才启用”的写法把安全开关变成了“删配置 = 关闭鉴权”，与 fail-closed 原则相反。建议中间件始终挂载；空 registry / 空 verifier 时显式拒绝并在启动时报错，而不是不挂。

### 3.11 gRPC health / reflection 没有从 allowlist 中豁免

`NewGRPCServer` 把 `grpc.health.v1.Health` 注册在同一个 interceptor 链上；`ServiceAuthUnaryServerInterceptor` 对所有 unary 方法生效，没有 health / reflection 白名单。`mode: enforce` 下，不带服务 token 的 health check 会得到 `Unauthenticated`，reflection 同理。当前 K8s 探针走 HTTP `/healthz`，所以这是潜在问题；但计划 D-F 写的是“gRPC 仅 health/反射放行”，代码与计划不一致。建议在拦截器里显式放行 health / reflection，或把它们加入 allowlist 并文档化。

---

## 4. 危险/反直觉组合清单

| 组合 | 实际行为 | 风险 |
| --- | --- | --- |
| `auth.mode` 未设置（空） | 视为 `off`；`trust` 默认 false → 三种 PEP 全旁路，`authz` 不启动 | **默认 fail-open**；漏写一行配置就裸奔 |
| `auth.mode: Enforce` / `enforced` / 尾随空格 | 认证按 observe 处理（不拒绝），`authz` 仍执行 | 以为已强制，实际未强制；无任何报错 |
| `mode: observe` + 有效 token + 无策略/无角色 | 验签通过 → 租户/RBAC 仍执行 → 403 | “observe 不拦”是误解；策略没准备好时上线即 403 |
| `mode: observe` + `authz.disabled: true` + 有效 token | Checker 为 nil → 500 | 不是“跳过授权”，是“授权不可用” |
| `mode: enforce` + 缺少 `auth.jwt.*` | HTTP 500（`jwt verifier not configured`）；gRPC 旁路 | HTTP 失败关闭、gRPC 失败开放，且状态码不是 401 |
| `mode: observe` + 缺少 `auth.jwt.*` | HTTP 500（不是 observe 放行）；gRPC 旁路 | observe 也不安全 |
| `auth.jwt.audience: ""` | 跳过受众校验 | 服务 token / 其它 Casdoor client 的 token 可能进入用户面授权判定；域隔离失效 |
| `authz.snapshot-path` 漏写 | 使用该服务默认 `./data/<svc>-authz-snapshot.json`；默认路径不可写时同步持续报错 | 不再静默关闭持久化；但容器内默认路径通常不可写，K8s 必须用 env 覆盖到 `/tmp` |
| `authz.model-filter: ""` | 同步导入所有 Model；目录注册报 `Model required` | 策略来源扩大 + 目录注册失败；权限可能被意外放大 |
| `authz.owner` 与 `model-filter` 不一致 | 拉到 0 条策略 | 进入冷启动/失效档；所有非 admin 403 |
| `authz.healthy-after` / `stale-after` 写成非法值 | 启动失败（`ValidateDurations`） | 配置错误在启动暴露；不再静默改写降级档位 |
| `authz.stale-after` < `healthy-after` | 启动失败（`ValidateResolved`） | 不再静默夹紧成相等；配置错误在启动暴露 |
| `rpc-allowlist[].callers` 配成 `auth.jwt.audience`（用户 client） | 用户 client 进入服务 aud 集合 | 启动校验拒绝；否则用户 token 可能被当作服务 token |
| 服务有 gRPC 但 `ServiceAudiences` 为空 | 不构造 service verifier | 所有 gRPC 请求 fail-closed（`Internal`） |
| `auth.external.keys` 为空 / 漏写 | gateway 不挂 `keyauth`，`POST /telemetry:ingest` 匿名可达 | `mode: enforce` 也挡不住；无启动报错 |
| gRPC health / reflection + `mode: enforce` | 未带 token 的 health check 被 `Unauthenticated` | 未来改用 gRPC 探针 / 反射调试会失效；与计划 D-F 不一致 |
| `mode: off` + `trust: true` | HTTP 走旧 `X-Userinfo` + RBAC；gRPC/keyauth 旁路；`authz` 启动 | 以为“off = 全关”，实际是“旧鉴权 + 部分旁路” |
| APISIX `key-auth` + 服务 `keyauth` 同时开 | 边缘先拒，服务后验 | 两个配置源；observe 指标不完整；轮换易漏 |

---

## 5. 双模式目标形状（认证部分已实施；authz 降级策略暂不 profile）

> 2026-12-03 实施：`auth.mode` 只剩 `enforce` / `off`；`off` 同时关闭认证与鉴权，仅 dev/test 可用。

```yaml
auth:
  mode: enforce   # enforce | off (dev/test only)
  jwt:
    issuer: http://host.docker.internal:8000
    audience: vpp-resource-dev-client
    jwks-url: http://127.0.0.1:8000/.well-known/jwks
  service:
    client-id: vpp-gateway-svc
    client-secret: ${SECRET}
  rpc-allowlist:
    - method: /gatewaypb.GatewayService/ExecuteCommand
      callers: [vpp-dispatch-svc]
  external:
    keys:
      - name: vpp-simulator
        key: ${SIMULATOR_KEY}
  authz:
    owner: default
    model-filter: default/vpp-rbac
    snapshot-path: ""          # 可省略；空 = ./data/<service>-authz-snapshot.json
    sync-interval: 30s
    casdoor:
      url: http://127.0.0.1:8000
      organization: built-in
      application: app-built-in
      username: admin
      password: ${CASDOOR_PASSWORD}
```

**已实施**：删除 `observe`；删除 `rpc-allowlist[].enforce`；删除 `authz.disabled`；删除 `auth.service.scope`；gRPC 改用 `aud` 白名单；用户应用关闭 `client_credentials`；`mode` 必填 + 枚举校验；`off` 环境闸；enforce 缺 JWT / audience / external keys 启动失败；六服务补齐 `snapshot-path` 默认；非法/非正 duration 启动失败。

**仍未实施**：IdP 四个 URL 的合并/派生（前一轮已暂缓）。`authz` profile 化、`snapshot-path` 派生与五键下沉已于 2026-12-04 复审不采纳（见 §2.5、§2.6）。

---

## 6. 证据索引

| 结论 | 主要代码/配置 |
| --- | --- |
| `trust-proxy-headers` 仅 off 档 HTTP 生效 | [`ginauth/auth.go`](../internal/platform/middleware/ginauth/auth.go)（`grpcauth/auth.go` 已删除） |
| gRPC 旧拦截器未注册 | 各服务 `server.go` 只注册 `ServiceAuthUnaryServerInterceptor` |
| `authz` 启用依赖 trust/mode | [`authz/options.go`](../internal/platform/authz/options.go)、各服务 `config/config.go` |
| `authz.disabled` → nil Checker → 500 | [`authz/options.go`](../internal/platform/authz/options.go)、[`ginauth/auth.go`](../internal/platform/middleware/ginauth/auth.go) |
| observe 仍执行租户/RBAC | [`ginauth/auth.go`](../internal/platform/middleware/ginauth/auth.go) 的 `enforcePrincipal` |
| 用户/服务 verifier 共用 `JWTEnabled` | 各服务 `server.go` |
| `audience` 空值跳过 | [`authn/jwt/verifier.go`](../internal/platform/authn/jwt/verifier.go) |
| gRPC aud 白名单来自 callers 并集 | [`authn/options.go`](../internal/platform/authn/options.go)、各服务 `server.go` |
| 用户应用关闭 client_credentials | [`deploy/casdoor/init.sh`](../deploy/casdoor/init.sh)、[`deploy/casdoor/conf/init_data.json`](../deploy/casdoor/conf/init_data.json) |
| `snapshot-path` 各服务有默认，显式值优先 | [`authz/options.go`](../internal/platform/authz/options.go)、各服务 `config/config.go` |
| Casdoor 连接收进 `authz.casdoor` 块 | [`authz/options.go`](../internal/platform/authz/options.go)、六份 `config/*.yaml` |
| `model-filter` 空值导入全部 | [`authz/policy.go`](../internal/platform/authz/policy.go)、[`authz/catalog.go`](../internal/platform/authz/catalog.go) |
| APISIX key-auth 双份 | [`deploy/apisix/init.sh`](../deploy/apisix/init.sh)、[`config/gateway.yaml`](../config/gateway.yaml)、[`deploy/apisix/conf/consumers.yaml`](../deploy/apisix/conf/consumers.yaml) |
| 路由 YAML 与 init.sh 漂移 | [`deploy/apisix/routes/gateway.yaml`](../deploy/apisix/routes/gateway.yaml)、[`deploy/apisix/init.sh`](../deploy/apisix/init.sh) |
| dispatch 目录有未执行条目 | [`dispatch/authz_catalog.go`](../internal/dispatch/adapter/inbound/http/authz_catalog.go)、[`docs/AUTHN_AUTHZ_ARCHITECTURE.md`](../docs/AUTHN_AUTHZ_ARCHITECTURE.md) §6.1 |
