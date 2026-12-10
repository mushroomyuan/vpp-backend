# 认证鉴权三条链路

> 本文是 [AUTHN_AUTHZ_ARCHITECTURE.md](AUTHN_AUTHZ_ARCHITECTURE.md) 的流程图补充，描述**当前代码行为**（`auth.mode: enforce`）。
> 三条链路对应三个信任域、三种凭据，互不通用；一个端点只接受一种凭据。

```mermaid
flowchart LR
  subgraph U["① 人域 · HTTP · 用户 JWT · ginauth"]
    direction TB
    U1["控制台 / 浏览器"]
    U2["Casdoor<br/>登录并签发 access_token"]
    U3["APISIX<br/>openid-connect bearer_only（可选）"]
    U4["服务 HTTP 入口<br/>Authorization: Bearer 用户 JWT"]
    U5["ginauth.jwtAuth"]
    U6["jwt.Verifier.Verify<br/>RS256 + kid<br/>iss / exp / nbf / aud"]
    U401["401<br/>missing or invalid bearer token"]
    U7["authn.ParseClaims<br/>sub/id、owner、name、roles"]
    U8{"路径租户 == owner ?"}
    U403A["403<br/>tenant mismatch"]
    U9["Catalog(method, path)<br/>→ resource、action"]
    U403C["403<br/>catalog 未命中"]
    U10["本地 Casbin PDP<br/>Allow(roles, obj, act)"]
    U403B["403<br/>forbidden / degraded"]
    U11["Principal 写入 gin/request context<br/>→ handler"]

    U1 -->|"① 登录"| U2
    U2 -.->|"② access_token"| U1
    U1 -->|"③ Bearer token"| U3
    U3 -->|"转发 Authorization"| U4
    U4 --> U5 --> U6
    U6 -->|"失败"| U401
    U6 -->|"通过"| U7 --> U8
    U8 -->|"否"| U403A
    U8 -->|"是"| U9
    U9 -->|"空"| U403C
    U9 -->|"命中"| U10
    U10 -->|"拒绝"| U403B
    U10 -->|"允许"| U11
  end

  subgraph S["② 内部服务域 · gRPC · 服务 token · grpcauth"]
    direction TB
    S1["调用方服务<br/>gateway / dispatch / decision"]
    S2["token.Source<br/>client_credentials + 内存缓存<br/>提前 30s 刷新 / singleflight"]
    S3["Casdoor token 端点<br/>签发 aud = azp = 调用方 client_id"]
    S4["出站 Unary 拦截器<br/>authorization: Bearer 服务 token"]
    S5["被调服务 gRPC 入口"]
    S6["grpcauth Unary 拦截器<br/>health 方法固定旁路"]
    S7["jwt.Verifier.Verify<br/>RS256 + iss / exp<br/>aud ∈ callers 并集"]
    S401["Unauthenticated<br/>缺失 / 无效 / aud 不匹配"]
    S8["jwt.AuthorizedParty(claims)<br/>caller = azp"]
    S9{"method 在白名单<br/>且 azp ∈ callers ?"}
    S403["PermissionDenied<br/>caller not allowlisted"]
    S10["ServiceIdentity{Name} 写入 context<br/>→ handler"]

    S1 --> S2
    S2 -->|"client_credentials"| S3
    S3 -.->|"svc-token"| S2
    S2 --> S4 --> S5 --> S6 --> S7
    S7 -->|"失败"| S401
    S7 -->|"通过"| S8 --> S9
    S9 -->|"否"| S403
    S9 -->|"是"| S10
  end

  subgraph E["③ 外部系统域 · HTTP · API key · keyauth"]
    direction TB
    E1["EMS / 第三方系统"]
    E2["gateway HTTP<br/>POST /api/v1/tenants/:t/telemetry:ingest"]
    E3["keyauth.Middleware<br/>X-API-KEY"]
    E4{"header 非空 ?"}
    E401A["401<br/>missing API key"]
    E5["Resolver(key)<br/>StaticKeys / 未来 registry"]
    E6{"命中 key ?"}
    E401B["401<br/>invalid API key"]
    E7["ExternalClient{Name} 写入 context<br/>→ handler"]

    E1 --> E2 --> E3 --> E4
    E4 -->|"否"| E401A
    E4 -->|"是"| E5 --> E6
    E6 -->|"否"| E401B
    E6 -->|"是"| E7
  end
```

## 读图要点

1. **三个 PEP 是并列的，不是串联的。** 三条链路各自有入口和凭据，不存在“先验 JWT 再验 API key”的组合；同一端点只挂一种中间件。
2. **认证与授权分离。** `Verify` / `ParseClaims` / `Resolver` 只回答“你是谁”；“你能做什么”只在链路①由本地 Casbin 判定。链路②只有方法级调用方白名单，链路③没有 RBAC。
3. **同一 IdP、同一 JWKS，靠 `aud` 做域隔离。** 用户 token 和服务 token 都由同一个 Casdoor 签发；用户面要求 `aud = auth.user.audience`，服务面要求 `aud ∈ auth.service.allowlist[].callers` 并集。
4. **`auth.mode` 是三条链路共同的总闸门。** `enforce` 按图执行；`off` 时三个 PEP 全部旁路，不验签、不建身份、不查 PDP（仅 dev/test）。
5. **固定旁路。** `/healthz` 注册在认证中间件之前；`ginauth` / `keyauth` 跳过 `OPTIONS`；`grpcauth` 跳过 `/grpc.health.v1.Health/`。
6. **APISIX 不是链路②③的 PEP。** 链路①的 APISIX OIDC 是可选前置验签；链路②③不经过 APISIX 的 `openid-connect`。

## 三条链路对照

| 维度 | ① 人域 | ② 内部服务域 | ③ 外部系统域 |
| --- | --- | --- | --- |
| 调用方 | 控制台 / 运维 | resource、gateway、dispatch、decision 等 | EMS / 第三方 |
| 传输 | HTTP（北向） | gRPC（东西向） | HTTP（北向） |
| 凭据 | `Authorization: Bearer <用户 JWT>` | `authorization: Bearer <服务 token>`（gRPC metadata） | `X-API-KEY` |
| PEP | `ginauth` | `grpcauth` | `keyauth` |
| 认证校验 | RS256 + `kid`、`iss`、`exp`、`nbf`、`aud` | RS256 + `kid`、`iss`、`exp`、`nbf`、`aud` ∈ callers 并集 | key 是否在注册表 |
| 额外校验 | 路径租户 == `owner`；Catalog → PDP | `azp` ∈ 该方法的 `callers` | — |
| 授权 | 本地 Casbin（角色 × 对象 × 动作） | 方法级白名单（无 RBAC） | 无（key 有效即放行） |
| 产出身份 | `identity.Principal` | `identity.ServiceIdentity` | `identity.ExternalClient` |
| 缺失 / 无效凭据 | HTTP 401 | gRPC `Unauthenticated` | HTTP 401 |
| 越权 | HTTP 403 | gRPC `PermissionDenied` | — |

## 代码入口

| 环节 | 位置 |
| --- | --- |
| 用户 JWT 中间件 | [`ginauth/auth.go`](../internal/platform/middleware/ginauth/auth.go) |
| JWT 验签 / JWKS 缓存 | [`authn/jwt/verifier.go`](../internal/platform/authn/jwt/verifier.go) |
| claim → Principal | [`authn/claims.go`](../internal/platform/authn/claims.go) |
| gRPC 服务身份校验 | [`grpcauth/service_auth.go`](../internal/platform/middleware/grpcauth/service_auth.go) |
| 服务 token 获取 / 缓存 | [`authn/token/source.go`](../internal/platform/authn/token/source.go) |
| 出站服务 token 注入 | [`grpcauth/client_token.go`](../internal/platform/middleware/grpcauth/client_token.go) |
| API key 中间件 | [`keyauth/keyauth.go`](../internal/platform/middleware/keyauth/keyauth.go) |
| 本地 PDP 三档判定 | [`authz/casbin_checker.go`](../internal/platform/authz/casbin_checker.go) |
| APISIX OIDC 路由示例 | [`deploy/apisix/routes/resource.yaml`](../deploy/apisix/routes/resource.yaml) |
