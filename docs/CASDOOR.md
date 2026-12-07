# Casdoor 部署与配置指南

> 本地 IdP（Identity Provider），为 APISIX Phase 2 保护 `/resource/*` 提供 OIDC。  
> 当前阶段：**C0–C4 已完成**（compose → token → APISIX OIDC → Resource RBAC → 文档闭环）。  
> 凭据清单：[`deploy/casdoor/conf/credentials.yaml`](../deploy/casdoor/conf/credentials.yaml)。

---

## 1. 在整体架构里的位置

| 层次 | 组件 | 职责 |
|------|------|------|
| IdP | **Casdoor** | 用户 / 组织 / 角色；登录；JWT **签发** |
| 认证 | **APISIX + 服务**（C2/C3） | APISIX 前置验 Bearer；服务侧再验 JWT（不使用 `X-Userinfo`） |
| 细粒度授权 | **Resource**（C3） | 解析身份；租户校验；RBAC |
| EMS 机机 | Gateway `keyauth`（APISIX 只路由/限流） | **不经 Casdoor**（API key 在服务内校验） |

```
管理端 / curl
    │  1. Password Grant / 登录拿 token
    ▼
Casdoor :8000
    │  2. Authorization: Bearer <JWT>
    ▼
APISIX :9080 /resource/*   ← C2 openid-connect
    │  Authorization: Bearer（透传）
    ▼
Resource :8082             ← C3 middleware（自验 JWT）
```

业务代码 **不引入** `casdoor-sdk-go`。换 IdP 时：改 APISIX `discovery` + 重写 claim→`identity.Principal` 映射（见 §7.6）；**不要**让 usecase 依赖 Casdoor 字段名。

---

## 2. 快速启动

```bash
make infra-up          # Postgres 等
make casdoor-up        # 确保 casdoor 库 + 起容器
make casdoor-init      # 等待就绪 + 校验种子 + Password Grant 冒烟
make apisix-up && make apisix-init   # Phase 2：/resource/* OIDC
# 服务侧默认 auth.mode: enforce，会自己验 Authorization Bearer
make run-resource AUTH_MODE=enforce   # 或 make run-all AUTH_MODE=enforce
```

完整验收步骤见 **§11 端到端联调清单**。

| 项 | 值 |
|----|-----|
| UI | http://127.0.0.1:8000 |
| OIDC discovery | http://127.0.0.1:8000/.well-known/openid-configuration |
| JWKS | http://127.0.0.1:8000/.well-known/jwks |
| Application | `vpp-resource` |
| Client ID / Secret | `vpp-resource-dev-client` / `vpp-resource-dev-secret` |
| Organization（= tenant） | `default` |
| 控制台（built-in） | `admin` / `123` |
| 业务用户 | `admin` / `operator` / `viewer`（密码见 credentials.yaml） |

Makefile：`casdoor-up` / `casdoor-down` / `casdoor-init` / `casdoor-status` / `casdoor-logs` / `casdoor-db`。

---

## 3. 目录与文件职责

```
deploy/casdoor/
  docker-compose.casdoor.yaml   # 容器编排
  conf/
    app.conf                    # Casdoor 运行时配置（DSN、initData*）
    init_data.json              # 空库首次启动时导入的种子
    authz_model.conf            # C5：共享 Casbin Model（嵌入 init_data）
    credentials.yaml            # 给人看的凭据说明（不驱动运行）
    certs/jwt.{crt,key}         # 固定 DEV RSA（写入 init_data）
  init.sh                       # make casdoor-init：建库检查 + 校验 + 冒烟
  init/build_init_data.py       # 从 certs + authz_model 重新生成 init_data.json
  README.md                     # 短入口，细节以本文为准

migrations/initdb/60-casdoor-db.sh   # 全新 Postgres volume 时 CREATE DATABASE
```

| 文件 | 写 DB？ | 作用 |
|------|---------|------|
| `build_init_data.py` | 否 | 生成 / 重写 `init_data.json`（换证或改种子结构时用；含 C5 authz Model/Permission） |
| `init_data.json` | 间接 | 被 Casdoor **空库首次启动**读入并写入 Postgres |
| `authz_model.conf` | 否 | C5 Casbin Model 源文件；由 `build_init_data.py` 嵌入 Model 种子 |
| `init.sh` | 仅可能 `CREATE DATABASE`；并 upsert `vpp-resource` 的 `tokenFormat` | 等就绪、SQL/API 校验、Password Grant 冒烟、把已有库改成 JWT-Custom |
| `app.conf` | 否 | 告诉 Casdoor 连哪、种子文件在哪、`initDataNewOnly` |
| `credentials.yaml` | 否 | 文档用凭据清单 |

---

## 4. 种子数据链路（三者关系）

```mermaid
flowchart LR
  certs["certs/jwt.crt + jwt.key"]
  py["build_init_data.py"]
  json["init_data.json"]
  casdoor["Casdoor 首次启动<br/>initDataNewOnly=true"]
  db["Postgres · casdoor"]
  sh["init.sh"]

  certs --> py
  py -->|"生成"| json
  json -->|"挂载 /conf/init_data.json"| casdoor
  casdoor -->|"唯一灌入 org/app/user/role/cert"| db
  sh -->|"校验 + 冒烟，不重灌"| db
```

要点：

1. **真正往表里写 org/user/app 的只有 Casdoor 进程**（读 `init_data.json`）。
2. `initDataNewOnly = true`：库非空则**不再**导入 org/user/role。改种子结构通常要 drop 库再启（见 §7）。**例外：** `tokenFormat` / `tokenFields` 由 `make casdoor-init` 经 Admin API 热更新，不必 drop。
3. `init.sh` 用 built-in `admin/123` 登控制台 API，并核对 `default` / `vpp-resource` / Password Grant。

种子内容摘要：

- Organization `default`（= VPP `tenant_id`）
- Application `vpp-resource`：`grantTypes` **必须含** `password`（否则 C1 `casdoor-token` 报 `unsupported_grant_type`）、**不得含** `client_credentials`（用户应用只发人类登录 token；机器 token 走 `vpp-*-svc`）；`tokenFormat=JWT-Custom`，`tokenFields` 只含 C3 需要的 `Owner/Name/Id/IsAdmin/Roles`（默认 `JWT` 会把全部 Permission 对象打进 access_token，admin JWT ~10KB，APISIX 报 `400 Request Header Or Cookie Too Large`）
- Cert `cert-vpp`：固定 PEM，避免每次重启 JWKS 漂移
- Roles：`admin` / `operator` / `viewer`；用户同名绑定

---

## 5. 镜像版本

| 项 | 说明 |
|----|------|
| **当前 pin** | `casbin/casdoor:3.125.0` |
| 曾用 | `v1.804.0`（1.x 旧线，方案占位未对齐 Hub） |
| Hub 主线 | **3.x**（tag **无** `v` 前缀，如 `3.125.0`） |
| 为何不盯 `latest` | 发版极频；pin 具体小版本便于复现 |

**选型理由（本地 dev）：**

- `v1.804.0` 偏旧，与官网 / Hub 主线脱节，不推荐继续用。
- Casdoor 3.x 小版本几乎日更；本地无生产 SLA，直接跟 **Hub 当前最新 patch**（撰写时为 `3.125.0`）即可兼顾新功能与可拉取性。
- 跨大版本（1→3）schema 可能变：本地约定 **drop `casdoor` 库 → 重建 → 再 `casdoor-up` / `casdoor-init`**，用 `init_data.json` 重灌。

升级步骤见 §7。

---

## 6. 服务侧 JWT 验签（C3）

经 APISIX 的 `/resource/*` 是受保护入口；服务侧不再信任 `X-Userinfo`，而是自己验 `Authorization: Bearer`。

| `resource.auth.mode` | 行为 |
|----------------------|------|
| `off` | 认证 + 鉴权全旁路，仅 dev/test |
| `enforce` | 验签失败 401；租户 / RBAC 拒绝 403 |

旧的 `auth.trust-proxy-headers` 已删除；不要再按旧文档去打开它。`auth.mode: off` 仅 dev/test 可用，生产配 `off` 会启动失败。

K8s 后旧 `:8082` 已离开 host；集群内是 ClusterIP。compose APISIX 仍经 kind NodePort `:30082` hairpin，从 WSL 直连该口仍绕过 APISIX（见 `discussion/k8s网络拓扑.md` §5）。

---

## 6.1 Resource 应用层（C3）

| 组件 | 路径 |
|------|------|
| VPP 身份契约 `Principal` | [`internal/platform/identity/identity.go`](../internal/platform/identity/identity.go) |
| Casdoor claim → `Principal`（ACL） | [`internal/platform/authn/claims.go`](../internal/platform/authn/claims.go) |
| Gin 中间件（租户 + PermissionChecker） | [`internal/resource/adapter/inbound/http/auth.go`](../internal/resource/adapter/inbound/http/auth.go) |
| 目录映射 `resourceOf` / `actionOf` | [`catalog.go`](../internal/resource/adapter/inbound/http/catalog.go) |
| 本地 PDP + 策略同步 | [`internal/platform/authz/`](../internal/platform/authz/) |
| 挂载 | [`internal/resource/server.go`](../internal/resource/server.go)（`NewGinEngine` 之后） |

授权矩阵（现状占位角色；**策略在 Casdoor**，种子对齐下表）：

| 角色 | GET | POST/PUT/PATCH | DELETE / `:changeLifecycle` |
|------|-----|----------------|------------------------------|
| viewer | 允许 | 拒绝 | 拒绝 |
| operator | 允许 | 允许 | 拒绝 |
| admin | 允许 | 允许 | 允许 |

路径含 `/api/tenants/{id}/...` 时：`id` 必须等于 `Identity.TenantID`，否则 **403**。  
`/api/imports/{assets|cus|points}:submit` 无 path tenant：不做路径租户校验（本期不做 body 租户深校验），但权限上等同于对应资源的 `write`（导入 asset 需要 `resource:assets:write`，其余同理）。

经 APISIX 联调前：保持 `auth.mode: enforce`（PDP 与 Casdoor 策略同步始终启用，见 `auth.authz.*`）；本地直联可用 `off`。

单元测试：`go test ./middleware/ ./authz/`（platform）、`go test ./adapter/inbound/http/`（resource）。

---

## 7. 运维操作

### 7.1 日常

```bash
make casdoor-up && make casdoor-init
make casdoor-status
make casdoor-logs
make casdoor-down
```

### 7.2 升级镜像 / 换大版本后重灌（本地）

```bash
make casdoor-down

# 改 deploy/casdoor/docker-compose.casdoor.yaml 中 image tag 后：
docker exec vpp-backend-postgres-1 \
  psql -U postgres -c 'DROP DATABASE IF EXISTS casdoor WITH (FORCE);'
docker exec vpp-backend-postgres-1 \
  psql -U postgres -c 'CREATE DATABASE casdoor;'

make casdoor-up
make casdoor-init
```

### 7.3 轮换 DEV JWT 证书

```bash
openssl genrsa -out deploy/casdoor/conf/certs/jwt.key 2048
openssl req -new -x509 -key deploy/casdoor/conf/certs/jwt.key \
  -out deploy/casdoor/conf/certs/jwt.crt -days 3650 -subj '/CN=vpp-casdoor-dev'
python3 deploy/casdoor/init/build_init_data.py
# 再按 §7.2 drop 库重灌；若 APISIX 已接 OIDC，重启 APISIX 清 JWKS 缓存
```

### 7.4 拿 token（C1）

```bash
# 仅输出 access_token（可嵌进 curl）
make -s casdoor-token
make -s casdoor-token USER=operator

# 解码 JWT：打印 header/payload + C3 字段映射
make -s casdoor-token USER=admin DECODE=1

curl --noproxy '*' -s \
  -H "Authorization: Bearer $(make -s casdoor-token USER=admin)" \
  http://127.0.0.1:9080/resource/api/tenants/default/sites
```

实现：[`deploy/casdoor/token.sh`](../deploy/casdoor/token.sh)（Password Grant）。  
注意：脚本用 `CASDOOR_USER`，避免与 shell 的 `USER`（系统登录名）冲突；Makefile 的 `USER=admin|operator|viewer` 会转成 `CASDOOR_USER`。

---

## 7.5 JWT claim 实测格式（C1 门禁 · Casdoor 3.125.0）

实测 Password Grant 签发的 access_token（`alg=RS256`, `kid=cert-vpp`）。  
应用 `vpp-resource` 使用 **`JWT-Custom`**：payload 里只有 C3 需要的用户字段，**不含** `permissions`（策略由各服务 Syncer 拉 `get-permissions`，不进 JWT）。  
**`authn/casdoor/userinfo.go` 必须按此结构解析，不要假设 `roles` 是 `string[]`。**

### Casdoor wire → VPP `Principal`

| `Principal`（稳定契约） | Casdoor claim（可替换面） | 实测类型 | 示例 |
|------------------------|---------------------------|----------|------|
| `UserID` | `sub`（缺省时 `id`） | string (UUID) | `cd4686dc-129b-…` |
| `TenantID` | `owner` | string | `default` |
| `Username` | `name` | string | `admin` |
| `Roles` | `roles[].name` | **对象数组** | 见下 |
| `IsAdmin` | `isAdmin` | bool | 仅提示；RBAC 看 `Roles` |

### `roles` 原始形态（节选）

```json
"roles": [
  {
    "owner": "default",
    "name": "admin",
    "createdTime": "2026-07-29T10:39:28Z",
    "displayName": "Admin",
    "description": "Full Resource API access",
    "users": null,
    "groups": [],
    "roles": [],
    "domains": null,
    "isEnabled": true
  }
]
```

operator / viewer 同结构，仅 `name` 为 `operator` / `viewer`。

### 其它常用标准字段

| Claim | 值 |
|-------|-----|
| `iss` | `http://host.docker.internal:8000`（与 `app.conf` origin 一致） |
| `aud` | 用户 token：`["vpp-resource-dev-client"]`；服务 token：`["vpp-<svc>-svc"]` |
| `azp` | 与 `aud` 相同的 client_id |
| `scope` | 不再使用；Casdoor 会回显请求参数，但服务端不再据此判权 |
| `tokenType` | `access-token` |
| JWT `kid` | `cert-vpp` |

### 对 C2 / C3 的约定

- **C2**：APISIX `openid-connect` 验 Bearer 并透传 `Authorization`；`X-Userinfo` 仍会注入，但服务侧不再读取。
- **C3**：服务侧验 `Authorization: Bearer` 后，用 `authn.ParseClaims` 映射 `Principal.TenantID` / `Roles`，再做 path 租户与 RBAC。

复现：`make -s casdoor-token USER=admin DECODE=1`。

---

## 7.6 身份契约分层（显式 ACL，暂不多实现）

| 层 | 内容 | 替换 IdP 时 |
|----|------|-------------|
| **稳定** | `identity.Principal` + Resource RBAC（`admin`/`operator`/`viewer`） | 尽量不动 |
| **Casdoor ACL** | [`authn/claims.go`](../internal/platform/authn/claims.go) + 本节 claim 表 | **重写映射**；更新 §7.5 实测样例 |
| **运维** | APISIX `discovery` / client_id / secret | 改 IdP 端点与凭证 |

解析入口统一在 `authn.ParseClaims`：当前只有 Casdoor。注释标明「这是 Casdoor 形状」，避免把 `owner` 误当成行业标准 OIDC。

---

## 8. 故障排查

| 现象 | 可能原因 | 处理 |
|------|---------|------|
| `make casdoor-up` 连不上库 | Postgres 未起 / 无 `casdoor` 库 | `make infra-up`；`make casdoor-db` |
| 种子校验失败（无 org/app） | 库非空且从未导入；或 init_data 未挂载 | §7.2 drop 重灌；检查 compose volume |
| `unsupported_grant_type` | Application 未开 Password Grant | 确认 `init_data` 的 `grantTypes` 含 `password` 后重灌 |
| `400 Request Header Or Cookie Too Large`（经 APISIX） | access_token 仍是默认 `JWT`（整包 User + Permission） | `make casdoor-init` 会把 `vpp-resource` 改成 `JWT-Custom`；再重新 `make -s casdoor-token` |
| OIDC / token 全 401（接 APISIX 后） | JWKS 缓存旧钥；或 DB 被 wipe 后钥变了 | 固定 cert + 重启 APISIX；`make apisix-init` |
| 有效 token 仍 401 | discovery/JWKS 不可达 | Casdoor `origin` 必须是 `host.docker.internal:8000` |
| 经 APISIX 200 但直连像没鉴权 | `auth.mode: off` | 预期（§6）；联调请改为 `enforce` |
| 403 tenant mismatch | path tenant ≠ JWT `owner` | 用 `default` path，或换对应 org 用户 |
| 403 role cannot perform | viewer 写 / operator 删 | 换 `USER=admin` 或按 §6.1 矩阵 |
| Admin API Basic 认证怪错 | Casdoor 把 Basic 当 client_id | 用 session 登录（`init.sh` 已如此） |
| 直连 :8082 像没鉴权 | `auth.mode: off` | 预期，见 §6 |

---

## 9. 阶段状态

| 阶段 | 内容 | 状态 |
|------|------|------|
| **C0** | compose、种子、init 校验、镜像 pin | ✅ |
| **C1** | `make casdoor-token`；JWT decode 记录 claim 格式 | ✅ |
| **C2** | APISIX `/resource/*`：`openid-connect` + `set_userinfo_header` | ✅ |
| **C3** | Resource 验用户 JWT + 租户 + RBAC（按 §7.5 映射） | ✅ |
| **C4** | 联调清单 + 与 APISIX.md / architecture 文档闭环 | ✅ |
| **C5+** | 集中式授权（Casdoor PAP + 本地 Casbin PDP） | 见 [`AUTHZ_CENTRALIZATION_PLAN.md`](../discussion/AUTHZ_CENTRALIZATION_PLAN.md)（历史计划）；**C5–C10 已完成**（C10a/b/c） |

相关：[`docs/APISIX.md`](APISIX.md) §11.6；[`architecture.md`](../architecture.md) 北向入口；[`discussion/AUTHZ_CENTRALIZATION_PLAN.md`](../discussion/AUTHZ_CENTRALIZATION_PLAN.md)；联调 [`docs/AUTHZ_TEST.md`](AUTHZ_TEST.md)；运维 [`docs/AUTHZ_RUNBOOK.md`](AUTHZ_RUNBOOK.md)。

---

## 10. 相关路径

- [`deploy/casdoor/`](../deploy/casdoor/)
- [`deploy/casdoor/token.sh`](../deploy/casdoor/token.sh)（C1）
- [`migrations/initdb/60-casdoor-db.sh`](../migrations/initdb/60-casdoor-db.sh)
- [`deploy/apisix/`](../deploy/apisix/)（C2）
- [`internal/platform/identity/identity.go`](../internal/platform/identity/identity.go)（C3 · VPP `Principal`）
- [`internal/platform/authn/claims.go`](../internal/platform/authn/claims.go)（C3 · Casdoor ACL）
- [`internal/platform/authz/`](../internal/platform/authz/)（C6 · PermissionChecker / Casbin / Syncer）
- [`internal/resource/adapter/inbound/http/auth.go`](../internal/resource/adapter/inbound/http/auth.go)（C7 · PEP）
- [`config/resource.yaml`](../config/resource.yaml) — `auth.mode` / `auth.idp.*` / `auth.authz.*`
- [`docs/K8S_DEPLOYMENT.md`](K8S_DEPLOYMENT.md) — 本机 kind；Resource 经 APISIX NodePort
- [`docs/AUTHZ_TEST.md`](AUTHZ_TEST.md)（C5–C7 联调测试）

---

## 11. 端到端联调清单（C4）

> C5–C7 授权同步与「改 Casdoor 权限是否生效」见 **[`AUTHZ_TEST.md`](AUTHZ_TEST.md)**（含 Syncer、降级、最小验收清单）。  
> 下文保留 C4 认证门卫冒烟；与 `AUTHZ_TEST.md` §4 可对照执行。

前提：Postgres / Casdoor / APISIX 已起；[`config/resource.yaml`](../config/resource.yaml) 保持 **`auth.mode: enforce`**（本地直联可用 `off`）；Resource 已 `make run-resource AUTH_MODE=enforce`（或 `run-all AUTH_MODE=enforce`）。

```bash
make casdoor-init
make apisix-init

# ① APISIX 门卫：无 token → 401
curl --noproxy '*' -s -o /dev/null -w '%{http_code}\n' \
  http://127.0.0.1:9080/resource/api/tenants/default/sites

# ② 有效 admin token → 200（或业务空列表 JSON，非 401/403）
curl --noproxy '*' -s -o /dev/null -w '%{http_code}\n' \
  -H "Authorization: Bearer $(make -s casdoor-token USER=admin)" \
  http://127.0.0.1:9080/resource/api/tenants/default/sites

# ③ 跨租户 path → 403（token owner=default）
curl --noproxy '*' -s -o /dev/null -w '%{http_code}\n' \
  -H "Authorization: Bearer $(make -s casdoor-token USER=admin)" \
  http://127.0.0.1:9080/resource/api/tenants/other/sites

# ④ viewer 写操作 → 403
curl --noproxy '*' -s -o /dev/null -w '%{http_code}\n' \
  -H "Authorization: Bearer $(make -s casdoor-token USER=viewer)" \
  -H 'Content-Type: application/json' \
  -d '{"name":"x"}' \
  http://127.0.0.1:9080/resource/api/tenants/default/sites

# ⑤ EMS 线不受影响：gateway 仍要 X-API-KEY
curl --noproxy '*' -s -o /dev/null -w '%{http_code}\n' \
  http://127.0.0.1:9080/gateway/api/v1/tenants/default/mappings
# → 401；带 Key 则按 Gateway 是否在跑返回 200/502
```

直连调试（跳过鉴权）：保持 `auth.mode: off`，访问 `http://127.0.0.1:8082/api/tenants/...`（**不要**伪造 `X-Userinfo` 当正式鉴权）。

Claim 自检：`make -s casdoor-token USER=admin DECODE=1` → 看 `mapping_for_c3`。
