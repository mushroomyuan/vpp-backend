---
name: 认证鉴权改造试点（resource + gateway）
overview: 把「验签与身份判定」从 APISIX 收回到服务内部，以 resource、gateway 两个服务试点落地 ADR-001 的 D2（北向用户 JWT 服务侧验签）/ D3（东西向服务 token）/ D4（调用方白名单），沉淀可复制的 platform 组件，再推广到其余服务。全程「先身份后强制」，任一步可用 auth.mode 开关回滚。
todos:
  - id: authn-jwt-verify
    content: platform/authn/jwt：JWKS fetcher+cache + RS256 验签（iss/aud/exp/kid）+ 单测
    status: completed
  - id: authn-svc-token
    content: platform/authn/token：client_credentials TokenSource（缓存+singleflight 刷新）+ 出站注入 interceptor + 单测
    status: completed
  - id: svc-identity
    content: platform/identity.ServiceIdentity + 出站注入/入站解析接口抽象
    status: completed
  - id: grpcauth-svc
    content: platform/middleware/grpcauth：ServiceAuthUnaryServerInterceptor（scope=internal + azp 白名单 observe/enforce）
    status: completed
  - id: casdoor-clients
    content: Casdoor 建 client_credentials 应用 + 每服务 client + 自定义 aud/scope 冒烟
    status: completed
  - id: resource-integrate
    content: resource 接入：HTTP 用户 JWT 验签 + gRPC 服务 token 白名单（ResolveScope/ListPoints）+ config/wiring
    status: completed
  - id: gateway-integrate
    content: gateway 接入：HTTP mappings 用户 JWT 验签 + ExecuteCommand 白名单 + 出站注入 token + config/wiring
    status: completed
  - id: apisix-fwd-bearer
    content: APISIX 透传 Authorization 头 + 配置/文档同步
    status: completed
  - id: observe-enforce
    content: 按 P0(observe)→P1(出站身份)→P2(安全对 enforce) 分期验收，其余保持 observe
    status: pending
isProject: false
---

# 认证鉴权改造试点方案（resource + gateway）

> 本方案是 [ADR-001 认证鉴权演进](../../discussion/2026-12-01-ADR-001-认证鉴权演进.md) 的实施计划，先以 resource、gateway 试点，验证 D2/D3/D4 后再推广。与 ADR 的关系：ADR 定「方向与决策」，本方案定「resource+gateway 试点内的落地细节、拍板项与实施顺序」。

---

## 1. 目标与成功标准

**目标**：把「验签与身份判定」从 APISIX 收回到服务内部，用 `aud`（凭据类型）区分北向（用户）与东西向（服务），服务内 PEP 默认拒绝（fail-closed）。

**试点范围**：`internal/platform`（可复制组件）+ `resource` + `gateway`。

**成功标准**
1. `platform` 提供可复用组件：JWT 验签、服务 token 源、服务身份入站/出站拦截器、白名单判定、指标。
2. resource 与 gateway 的 HTTP（用户）与 gRPC（服务）分别按 `aud` 可验证区分，不再依赖 `X-Userinfo` 或网络位置。
3. 全程「先观察、后强制」，任一步 `auth.mode: off` 回退旧行为，不出现 D-9 式「一开就断」。
4. 试点验证通过后，剩余服务按 §11 清单接入。

**明确不做（试点内）**：
- gateway `telemetry:ingest` 的机机 key-auth 改造（D-8，见 §11）。
- dispatch / telemetry / decision / forecast / alarm 的接入（推广阶段）。
- on-behalf-of（ADR P3）、服务网格/mTLS。

---

## 2. 现状要点（已核实，评审以此核对）

- **无 JWT 能力**：`internal/platform/authn` 只有 `PrincipalParser`（解析可信头）+ `casdoor.ParseUserinfo`（claim→Principal），**无 JWT 验签**；`platform/go.mod` 无任何 JWT/OAuth2 库（`golang.org/x/crypto` 仅 indirect）。
- **resource**（`internal/resource/server.go`）：HTTP = gin + grpc-gateway（`:8082`，`AuthMiddleware` 读 `X-Userinfo`）；gRPC = `NewGRPCServer()`（`:5002`）**无鉴权拦截器**。两传输天然分端口，且 grpc-gateway 走进程内调用、不经过 gRPC 拦截器 → **resource 是「按传输区分北向/东西向」最干净的试点**。
- **gateway**（`internal/gateway/server.go`）：HTTP mappings 挂 PEP、`telemetry:ingest` 不挂（`router.go`）；gRPC `ExecuteCommand` **无鉴权拦截器**；出站 `telemetry_grpc` / `resource_grpc` 都经 `platformserver.DialGRPC`，**不携带 token**。
- **内部调用拓扑**：gateway→resource `ListPoints`、gateway→telemetry `IngestTelemetry`、decision→resource `ResolveScope`、dispatch→gateway `ExecuteCommand`。
- **Casdoor**：已支持 `client_credentials`；实测用户 JWT `aud=["vpp-resource-dev-client"]`（即 client_id，**非自定义值**）、`iss=http://host.docker.internal:8000`；token 端点 = `POST /api/login/oauth/access_token`。

---

## 3. 拍板决策（ADR-001 §8 待定项的落地）

| # | 决策 | 结论 |
|---|---|---|
| D-A | JWT 库 | 用 **`github.com/golang-jwt/jwt/v5`**（platform 新增依赖）做 RS256 验签；JWKS 拉取自写轻量 fetcher+cache，**不引入** `x/oauth2` |
| D-B | 命名/判别 | 用户 token = 用户侧 client 签发，判别靠「**无 `scope=internal` + 有用户 claim**（`owner`/`name`/`roles`）」；服务 token = **`scope=internal`（必传）** + `azp`=每服务 client_id；`aud` **不用于区分**（Casdoor 固定 `aud`=client_id，不可自定义）。调用方身份取 **`azp`**（client_id），**不回退 `sub`**（服务 token 的 `sub`=应用 owner/name，非调用方）。新增 `identity.ServiceIdentity{ Name string }`，与用户 `identity.Principal` 并列 |
| D-C | Casdoor 应用/client | 为东西向建一个 `client_credentials` 应用，每服务一个 client（`vpp-resource-svc`、`vpp-gateway-svc`、`vpp-telemetry-svc`、`vpp-dispatch-svc`、`vpp-decision-svc` 预留） |
| D-D | token 刷新 | client_credentials **无 refresh token**；出站拦截器缓存 `{token, exp}`，`exp` 前 30s 懒刷新 + singleflight 去重；刷新失败沿用旧 token 至硬过期并退避重试 |
| D-E | aud 可自定义风险 | **已冒烟（2026-12-02）**：client_credentials 下发 RS256 JWT（kid=cert-vpp）；`aud`=client_id 且 `audience` 参数被忽略（**不可自定义**）；`scope` 可自定义（`scope=internal`→claim 生效）；`azp`=client_id、`sub`=应用 `owner/name`（非调用方）；`expires_in=86400`、无 refresh token。**结论**：服务 token 用 `scope=internal` + `azp` 白名单区分；用户 token 判别靠「无 `scope=internal` + 用户 claim」 |
| D-F | fail-closed | 服务内 PEP **默认拒绝**：HTTP 仅 `OPTIONS`/`/healthz` 显式放行；gRPC 仅 health/反射放行，其余都要验服务 token。消除「漏挂 PEP 裸奔」 |
| D-G | 观察/强制开关 | 每服务新增 `auth.mode`：`off`（回退旧 `trust-proxy-headers`）/ `observe`（验签失败只打点）/ `enforce`（失败 401/`Unauthenticated`） |
| D-H | APISIX 透传 Bearer | **已确认（2026-12-02）**：三条 OIDC 路由均已设 `access_token_in_authorization_header: true`，APISIX 把原始 JWT 放进 upstream 的 `Authorization` 头，**无需改动**；P2 强制前做一次端到端冒烟复核 |

---

## 4. 平台组件改造（`internal/platform`，可复制核心）

### 4.1 `platform/authn/jwt`（新）：用户 JWT 验签
- `Verifier`：JWKS 拉取 + TTL 缓存 + 按 `kid` 选 key + RS256 验签 + 校验 `iss`/`aud`/`exp`（含时钟偏移）。
- 接口：`Verify(ctx, rawToken string) (claims map[string]any, err error)`。
- 配置：`Issuer`、`Audience`、`JWKSURL`、`JWKSRefresh`、`ClockSkew`。
- 复用 `authn/casdoor/userinfo.go` 的 claim→`Principal` 映射，从**已验证** claims 出 `Principal`（`X-Userinfo` 降级为可选缓存）。

### 4.2 `platform/authn/token`（新）：服务 token 源（出站）
- `TokenSource`：client_credentials grant（`POST /api/login/oauth/access_token`）+ 缓存 + singleflight 刷新。
- 接口：`Token(ctx) (string, error)`；配置：`TokenURL`、`ClientID`、`ClientSecret`、`Scope`/`Audience`、`RefreshMargin`。
- 提供 `ServiceTokenUnaryClientInterceptor(src)`，供出站 gRPC client 注入 `Authorization: Bearer <svc-token>`。

### 4.3 `platform/identity`：ServiceIdentity
- 新增 `ServiceIdentity{ Name string }` + context 存取（仿照现有 `Principal`）。
- 定义「出站身份注入器」「入站身份解析器」两个接口（切 mTLS 只换实现，白名单不变）。

### 4.4 `platform/middleware/grpcauth`：服务身份入站
- 新增 `ServiceAuthUnaryServerInterceptor`：验 `Authorization`(aud=internal) → 解析 `azp`→`ServiceIdentity` → 白名单判定（observe/enforce）。
- 与现有用户 `UnaryServerInterceptor` 并列（用户 JWT vs 服务 token 两套入站）。

### 4.5 metrics（`platform/metrics` 风格对齐）
- 新增 `authn_jwt_verify_total{result}`、`authn_svc_token_fetch_total{result}`、`authn_svc_identity_denied_total{service,method}`。

---

## 5. resource 服务改造

- **HTTP（D2 用户 JWT）**：`adapter/inbound/http/auth.go` 的 `AuthMiddleware` 改为：读 `Authorization: Bearer` → `jwt.Verifier.Verify`（aud=`vpp-api`）→ 出 `Principal` → 租户绑定 + Casbin RBAC。`X-Userinfo` 仅作缓存。fail-closed；`auth.mode` 控制 observe/enforce。
- **gRPC（D3 服务 token + D4）**：`server.go` 给 `NewGRPCServer` 增加 `grpcauth.ServiceAuthUnaryServerInterceptor` + 方法级白名单：
  - `ResolveScope` ← `decision`（试点期 **observe**，decision 未接入）
  - `ListPoints` ← `gateway`（试点期可 **enforce**，gateway 在试点内）
  - 其余方法默认拒绝。
- **wiring**（`internal/resource/server.go`、`config/config.go`、`options/options.go`）：新增 `auth.mode`、`auth.jwt.*`、`auth.service.*`、`auth.service.rpc-allowlist` 解析与装配。

---

## 6. gateway 服务改造

- **HTTP mappings（D2）**：`adapter/inbound/http/auth.go` 同 resource 改为用户 JWT 验签；`router.go` 挂载不变。
- **HTTP ingest**：**试点不动**，继续 APISIX `key-auth`（D-8 的「simulator→服务 token」单独延后，见 §11）。
- **gRPC ExecuteCommand（D3 入站）**：加 `ServiceAuthUnaryServerInterceptor` + 白名单 `ExecuteCommand ← dispatch`（试点期 **observe**，dispatch 未接入）。
- **出站（D3 出站）**：`telemetry_grpc/client.go`、`resource_grpc/client.go` 的 interceptor 链加 `ServiceTokenUnaryClientInterceptor`（gateway 自己的 client）。
- **wiring**（`internal/gateway/server.go`、`config/config.go`、`options/options.go`）：新增同 resource 的 `auth.*` 段 + 服务 client 凭据。

---

## 7. 配置 / Casdoor / APISIX 变更

- **Casdoor**：新增 `client_credentials` 应用 + 各服务 client（§3 D-C）；更新 `deploy/casdoor/conf/credentials.yaml` 与 `init_data.json`（或 Admin API 建应用）。
- **config**：`config/resource.yaml`、`config/gateway.yaml` 新增 `auth:` 段（mode、jwt、service、rpc-allowlist、svc client_id/secret）。
- **APISIX**：确认/配置把 `Authorization` 透传 upstream（`deploy/apisix/init.sh`、路由配置）。
- **文档**：`docs/AUTHN_AUTHZ_ARCHITECTURE.md` §4/§8 同步修订「服务自验签」；ADR-001 状态转 Accepted、§8 待定项回填决策。

---

## 8. 试点内分期（严格「先身份后强制」）

| 阶段 | 内容 | 验收 | 回滚 |
|---|---|---|---|
| **P0 平台 + observe** | §4 平台组件 + resource/gateway 接入 observe；Casdoor/APISIX 冒烟 | 指标可见「验签失败/缺失」，业务不受影响；Casdoor 自定义 aud 冒烟结论落定 | `auth.mode: off` |
| **P1 出站身份** | gateway 出站注入服务 token；resource/gateway 入站 observe 能看到调用方身份 | resource/gateway 指标能看到 `azp`，仍不强制 | 关注入，回退直连 |
| **P2 强制（安全对）** | 仅对安全对 enforce：`gateway→resource ListPoints`；HTTP 用户 JWT（APISIX 透传 OK 后）enforce | 外部无 token 401；`ListPoints` 无内部身份 `Unauthenticated`；白名单外 `PermissionDenied` | 逐对回退开关 |

**试点内明确不 enforce**（调用方未接入试点）：`decision→resource ResolveScope`、`dispatch→gateway ExecuteCommand`、`gateway→telemetry Ingest`——均保持 observe，待对应服务接入后再强。

---

## 9. 测试与验收

- **单测**：`jwt.Verifier`（伪造/过期/错 aud/错 iss/换 kid）；`TokenSource`（缓存命中/临近过期刷新/singleflight/失败沿用）；白名单判定；入站/出站 interceptor。
- **冒烟**：Casdoor `client_credentials` 换 token + 自定义 `aud`/`scope` 结论（§3 D-E）。
- **联调**：APISIX 透传 Bearer → resource/gateway 验签通过；gateway→resource 携带服务 token 且 resource 白名单判定正确；`make casdoor-token` / `make apisix-init` 链路回归。

---

## 10. 风险与回滚

1. **Casdoor 不能自定义 aud**（§3 D-E）→ fallback `scope=internal`，白名单看 `azp`；不阻塞整体方向。
2. **APISIX 不透传 Bearer** → P2 前必须先配 APISIX；否则 D2 无法 enforce（但平台组件与 D3 不受影响）。
3. **新增 JWT 依赖** → `platform/go.mod` 变更，需 `go mod tidy`；多模块 workspace 下注意 `replace` 指向。
4. **强制过早打断内部调用** → 严格遵守 §8「安全对才 enforce」，其余 observe；任何异常 `auth.mode: off` 即回退旧行为。

---

## 11. 试点后推广清单（本次不做）

1. telemetry / dispatch / decision / forecast / alarm 按同一模式接入（入站服务 token + 白名单，出站注入）。
2. dispatch→gateway `ExecuteCommand`、decision→resource `ResolveScope`、gateway→telemetry `Ingest` 由 observe 转 enforce。
3. gateway `telemetry:ingest` 的机机身份：simulator 并入服务 token，真实外部 EMS 单独设计（D-8 收口/拆分）。
4. on-behalf-of（ADR P3）仅在真实「内部调用以用户权限执行」需求出现时启动。

---

## 12. 关键改动文件

- 新建 `internal/platform/authn/jwt/`（验签 + JWKS）
- 新建 `internal/platform/authn/token/`（服务 token 源 + 出站注入）
- `internal/platform/identity/identity.go`（`ServiceIdentity`）
- `internal/platform/middleware/grpcauth/`（`ServiceAuthUnaryServerInterceptor`）
- `internal/platform/metrics/`（authn 指标）
- `internal/platform/server/grpc_client.go`（如需要，出站注入 helper）
- `internal/resource/adapter/inbound/http/auth.go`、`internal/resource/server.go`、`config/config.go`、`options/options.go`
- `internal/gateway/adapter/inbound/http/auth.go`、`internal/gateway/server.go`、`config/config.go`、`options/options.go`
- `internal/gateway/adapter/outbound/telemetry_grpc/client.go`、`resource_grpc/client.go`
- `config/resource.yaml`、`config/gateway.yaml`
- `deploy/casdoor/`（应用/client）、`deploy/apisix/init.sh`（透传 Bearer）
- `docs/AUTHN_AUTHZ_ARCHITECTURE.md`、`discussion/2026-12-01-ADR-001-认证鉴权演进.md`

---

## 13. 建议实施顺序

1. 落盘本方案 + 回填 ADR-001 §8（已完成于本文件）。
2. Casdoor client_credentials 冒烟（§3 D-E）——**先确认 aud 可自定义**，再定命名细节。
3. §4 平台组件 + 单测（jwt / token / identity / grpcauth-svc / metrics）。
4. Casdoor 应用/client 落库 + config/APISIX 变更。
5. resource 接入（§5）、gateway 接入（§6）。
6. 按 §8 分期跑 observe → enforce，完成 §9 验收。
