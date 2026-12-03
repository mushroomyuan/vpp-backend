#!/usr/bin/env bash
# Idempotent APISIX Admin API bootstrap.
#
# Phase 0: transparent proxy for gateway + resource
# Phase 1: key-auth + limit-req on /gateway/* (EMS / simulator)
# Phase 2: openid-connect bearer_only on /resource/* (Casdoor OIDC)
# Phase 2b / C10b: openid-connect on /gateway/.../mappings* (human-managed mappings)
# User reads: dispatch/telemetry over HTTP (+OIDC); control writes stay gRPC-only.
# Alarm management API (list/read + ack/close) over HTTP (+OIDC).
#
# Requires APISIX Admin API (default host :9181 → container :9180).
# Casdoor should be reachable from the APISIX container at host.docker.internal:8000.
#
# Mixed topology (default): business services run in kind; APISIX stays in
# compose and hairpins to kind extraPortMappings via host.docker.internal:300xx.
# Host-side `make run-*` still listens on :8082/:8083/:5003/:5006 — override
# the four UPSTREAM vars below and re-run this script to point APISIX back.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
APISIX_ADMIN_URL="${APISIX_ADMIN_URL:-http://127.0.0.1:9181}"
APISIX_ADMIN_KEY="${APISIX_ADMIN_KEY:-edd1c9f034335f136f87ad84b625c8f1}"

# Dev EMS/simulator API key (see deploy/apisix/conf/consumers.yaml).
SIMULATOR_CONSUMER="${SIMULATOR_CONSUMER:-simulator_default}"
SIMULATOR_API_KEY="${SIMULATOR_API_KEY:-vpp-dev-simulator-key}"

# Casdoor OIDC (see deploy/casdoor/conf/credentials.yaml).
OIDC_CLIENT_ID="${OIDC_CLIENT_ID:-vpp-resource-dev-client}"
OIDC_CLIENT_SECRET="${OIDC_CLIENT_SECRET:-vpp-resource-dev-secret}"
# Must be reachable FROM the APISIX container (not 127.0.0.1).
OIDC_DISCOVERY="${OIDC_DISCOVERY:-http://host.docker.internal:8000/.well-known/openid-configuration}"

# Kind NodePort hairpin (see deploy/k8s/kind-cluster.yaml extraPortMappings).
# Host-side override example:
#   GATEWAY_UPSTREAM=host.docker.internal:8083 \
#   RESOURCE_UPSTREAM=host.docker.internal:8082 \
#   DISPATCH_UPSTREAM=host.docker.internal:5006 \
#   TELEMETRY_UPSTREAM=host.docker.internal:5003 \
#   ALARM_HTTP_UPSTREAM=host.docker.internal:8087 \
#   make apisix-init
GATEWAY_UPSTREAM="${GATEWAY_UPSTREAM:-host.docker.internal:30083}"
RESOURCE_UPSTREAM="${RESOURCE_UPSTREAM:-host.docker.internal:30082}"
DISPATCH_UPSTREAM="${DISPATCH_UPSTREAM:-host.docker.internal:30006}"
TELEMETRY_UPSTREAM="${TELEMETRY_UPSTREAM:-host.docker.internal:30003}"
DISPATCH_HTTP_UPSTREAM="${DISPATCH_HTTP_UPSTREAM:-host.docker.internal:30005}"
TELEMETRY_HTTP_UPSTREAM="${TELEMETRY_HTTP_UPSTREAM:-host.docker.internal:30004}"
ALARM_HTTP_UPSTREAM="${ALARM_HTTP_UPSTREAM:-host.docker.internal:30087}"

if [[ -z "${APISIX_ADMIN_KEY}" && -f "${SCRIPT_DIR}/conf/config.yaml" ]]; then
  APISIX_ADMIN_KEY="$(awk '/key:/{print $2; exit}' "${SCRIPT_DIR}/conf/config.yaml")"
fi

# Bypass local HTTP proxies (common on WSL/dev machines).
CURL=(curl --noproxy '*')

admin_curl() {
  "${CURL[@]}" -sfS \
    -H "X-API-KEY: ${APISIX_ADMIN_KEY}" \
    -H "Content-Type: application/json" \
    "$@"
}

wait_for_admin() {
  local attempts="${1:-30}"
  local i code
  for ((i = 1; i <= attempts; i++)); do
    code="$("${CURL[@]}" -s -o /dev/null -w '%{http_code}' \
      "${APISIX_ADMIN_URL}/apisix/admin/routes" \
      -H "X-API-KEY: ${APISIX_ADMIN_KEY}" \
      --connect-timeout 2 || true)"
    if [[ "${code}" == "200" ]]; then
      echo "APISIX Admin API is ready."
      return 0
    fi
    echo "Waiting for APISIX Admin API (${i}/${attempts}, last_http=${code:-none})..."
    sleep 2
  done
  echo "ERROR: APISIX Admin API not reachable at ${APISIX_ADMIN_URL}" >&2
  return 1
}

put_upstream() {
  local id=$1
  local host_port=$2
  local scheme=${3:-http}
  admin_curl -X PUT "${APISIX_ADMIN_URL}/apisix/admin/upstreams/${id}" -d "{
    \"type\": \"roundrobin\",
    \"scheme\": \"${scheme}\",
    \"nodes\": {
      \"${host_port}\": 1
    },
    \"timeout\": {
      \"connect\": 5,
      \"send\": 30,
      \"read\": 30
    }
  }"
  echo
  echo "Upstream ${id} -> ${host_port} (scheme=${scheme})"
}

put_consumer_key_auth() {
  local username=$1
  local api_key=$2
  admin_curl -X PUT "${APISIX_ADMIN_URL}/apisix/admin/consumers/${username}" -d "{
    \"username\": \"${username}\",
    \"plugins\": {
      \"key-auth\": {
        \"key\": \"${api_key}\"
      }
    }
  }"
  echo
  echo "Consumer ${username} (key-auth)"
}

put_resource_route() {
  # Path C: bearer_only + JWKS verify + X-Userinfo only (no Lua / no X-Roles split).
  local body
  body="$(OIDC_CLIENT_ID="${OIDC_CLIENT_ID}" \
    OIDC_CLIENT_SECRET="${OIDC_CLIENT_SECRET}" \
    OIDC_DISCOVERY="${OIDC_DISCOVERY}" \
    python3 - <<'PY'
import json, os
doc = {
  "uri": "/resource/*",
  "methods": ["GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"],
  "upstream_id": "resource-backend",
  "plugins": {
    "proxy-rewrite": {
      "regex_uri": ["^/resource/(.*)", "/$1"]
    },
    "openid-connect": {
      "client_id": os.environ["OIDC_CLIENT_ID"],
      "client_secret": os.environ["OIDC_CLIENT_SECRET"],
      "discovery": os.environ["OIDC_DISCOVERY"],
      "bearer_only": True,
      "realm": "vpp",
      "use_jwks": True,
      "ssl_verify": False,
      "set_userinfo_header": True,
      "set_access_token_header": True,
      "access_token_in_authorization_header": True,
      "set_id_token_header": False,
    },
    "limit-req": {
      "rate": 30,
      "burst": 50,
      "key": "remote_addr",
      "rejected_code": 429,
    },
  },
}
print(json.dumps(doc))
PY
)"
  admin_curl -X PUT "${APISIX_ADMIN_URL}/apisix/admin/routes/resource-proxy" -d "${body}"
  echo
  echo "Route resource-proxy: /resource/* -> resource-backend (openid-connect bearer_only + limit-req)"
}

put_gateway_route() {
  admin_curl -X PUT "${APISIX_ADMIN_URL}/apisix/admin/routes/gateway-proxy" -d '{
    "uri": "/gateway/*",
    "priority": 0,
    "methods": ["GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"],
    "upstream_id": "gateway-backend",
    "plugins": {
      "proxy-rewrite": {
        "regex_uri": ["^/gateway/(.*)", "/$1"]
      },
      "key-auth": {
        "header": "X-API-KEY"
      },
      "limit-req": {
        "rate": 100,
        "burst": 200,
        "key": "remote_addr",
        "rejected_code": 429
      }
    }
  }'
  echo
  echo "Route gateway-proxy: /gateway/* -> gateway-backend (key-auth + limit-req, priority 0)"
}

put_gateway_mappings_route() {
  # C10b: mappings use OIDC + X-Userinfo; higher priority than key-auth catch-all.
  local body
  body="$(OIDC_CLIENT_ID="${OIDC_CLIENT_ID}" \
    OIDC_CLIENT_SECRET="${OIDC_CLIENT_SECRET}" \
    OIDC_DISCOVERY="${OIDC_DISCOVERY}" \
    python3 - <<'PY'
import json, os
doc = {
  "uri": "/gateway/api/v1/tenants/*/mappings*",
  "priority": 100,
  "methods": ["GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"],
  "upstream_id": "gateway-backend",
  "plugins": {
    "proxy-rewrite": {
      "regex_uri": ["^/gateway/(.*)", "/$1"]
    },
    "openid-connect": {
      "client_id": os.environ["OIDC_CLIENT_ID"],
      "client_secret": os.environ["OIDC_CLIENT_SECRET"],
      "discovery": os.environ["OIDC_DISCOVERY"],
      "bearer_only": True,
      "realm": "vpp",
      "use_jwks": True,
      "ssl_verify": False,
      "set_userinfo_header": True,
      "set_access_token_header": True,
      "access_token_in_authorization_header": True,
      "set_id_token_header": False,
    },
    "limit-req": {
      "rate": 30,
      "burst": 50,
      "key": "remote_addr",
      "rejected_code": 429,
    },
  },
}
print(json.dumps(doc))
PY
)"
  admin_curl -X PUT "${APISIX_ADMIN_URL}/apisix/admin/routes/gateway-mappings" -d "${body}"
  echo
  echo "Route gateway-mappings: /gateway/.../mappings* -> gateway-backend (openid-connect, priority 100)"
}

put_oidc_plugins_json() {
  # Shared Path C plugin block (no proxy-rewrite x-userinfo remove — see plan).
  OIDC_CLIENT_ID="${OIDC_CLIENT_ID}" \
    OIDC_CLIENT_SECRET="${OIDC_CLIENT_SECRET}" \
    OIDC_DISCOVERY="${OIDC_DISCOVERY}" \
    python3 - <<'PY'
import json, os
print(json.dumps({
  "openid-connect": {
    "client_id": os.environ["OIDC_CLIENT_ID"],
    "client_secret": os.environ["OIDC_CLIENT_SECRET"],
    "discovery": os.environ["OIDC_DISCOVERY"],
    "bearer_only": True,
    "realm": "vpp",
    "use_jwks": True,
    "ssl_verify": False,
    "set_userinfo_header": True,
    "set_access_token_header": True,
    "access_token_in_authorization_header": True,
    "set_id_token_header": False,
  },
  "limit-req": {
    "rate": 30,
    "burst": 50,
    "key": "remote_addr",
    "rejected_code": 429,
  },
}))
PY
}

put_dispatch_route() {
  # User-facing dispatch read API over HTTP (GetTask). SubmitTask/CancelTask
  # stay gRPC-only (in-cluster). OIDC forwards the user JWT to the service PEP.
  local plugins body
  plugins="$(put_oidc_plugins_json)"
  body="$(PLUGINS="${plugins}" python3 - <<'PY'
import json, os
plugins = json.loads(os.environ["PLUGINS"])
plugins["proxy-rewrite"] = {"regex_uri": ["^/dispatch/(.*)", "/$1"]}
doc = {
  "uri": "/dispatch/*",
  "methods": ["GET"],
  "upstream_id": "dispatch-backend",
  "plugins": plugins,
}
print(json.dumps(doc))
PY
)"
  admin_curl -X PUT "${APISIX_ADMIN_URL}/apisix/admin/routes/dispatch-http" -d "${body}"
  echo
  echo "Route dispatch-http: /dispatch/* -> dispatch-backend (OIDC, GET only)"
}

put_telemetry_route() {
  # User-facing telemetry read APIs over HTTP. Ingest stays gRPC-only.
  local plugins body
  plugins="$(put_oidc_plugins_json)"
  body="$(PLUGINS="${plugins}" python3 - <<'PY'
import json, os
plugins = json.loads(os.environ["PLUGINS"])
plugins["proxy-rewrite"] = {"regex_uri": ["^/telemetry/(.*)", "/$1"]}
doc = {
  "uri": "/telemetry/*",
  "methods": ["GET"],
  "upstream_id": "telemetry-backend",
  "plugins": plugins,
}
print(json.dumps(doc))
PY
)"
  admin_curl -X PUT "${APISIX_ADMIN_URL}/apisix/admin/routes/telemetry-http" -d "${body}"
  echo
  echo "Route telemetry-http: /telemetry/* -> telemetry-backend (OIDC, GET only)"
}

put_alarm_route() {
  # Alarm management API: reads (GET) plus ack/close (POST). Alarms are
  # produced by the Kafka ingress, never by HTTP, so there is no write
  # endpoint other than the two lifecycle actions. OPTIONS keeps browser
  # preflight reachable (the service PEP skips it too).
  local plugins body
  plugins="$(put_oidc_plugins_json)"
  body="$(PLUGINS="${plugins}" python3 - <<'PY'
import json, os
plugins = json.loads(os.environ["PLUGINS"])
plugins["proxy-rewrite"] = {"regex_uri": ["^/alarm/(.*)", "/$1"]}
doc = {
  "uri": "/alarm/*",
  "methods": ["GET", "POST", "OPTIONS"],
  "upstream_id": "alarm-backend",
  "plugins": plugins,
}
print(json.dumps(doc))
PY
)"
  admin_curl -X PUT "${APISIX_ADMIN_URL}/apisix/admin/routes/alarm-http" -d "${body}"
  echo
  echo "Route alarm-http: /alarm/* -> alarm-backend (OIDC, GET+POST+OPTIONS)"
}

main() {
  wait_for_admin

  put_upstream "gateway-backend" "${GATEWAY_UPSTREAM}"
  put_upstream "resource-backend" "${RESOURCE_UPSTREAM}"
  put_upstream "dispatch-backend" "${DISPATCH_HTTP_UPSTREAM}"
  put_upstream "telemetry-backend" "${TELEMETRY_HTTP_UPSTREAM}"
  put_upstream "alarm-backend" "${ALARM_HTTP_UPSTREAM}"

  put_consumer_key_auth "${SIMULATOR_CONSUMER}" "${SIMULATOR_API_KEY}"

  put_gateway_route
  put_gateway_mappings_route
  put_resource_route
  put_dispatch_route
  put_telemetry_route
  put_alarm_route

  # Remove the old northbound gRPC routes (superseded by HTTP reads).
  for old in dispatch-grpc telemetry-grpc-read dispatch-grpc-gate0; do
    "${CURL[@]}" -s -o /dev/null -w '' \
      -X DELETE "${APISIX_ADMIN_URL}/apisix/admin/routes/${old}" \
      -H "X-API-KEY: ${APISIX_ADMIN_KEY}" || true
  done

  echo ""
  echo "Phase 0+1+2(+C10b)+read/alarm HTTP routes installed."
  echo ""
  echo "Smoke test:"
  echo "  # EMS ingest still needs API key (not OIDC)"
  echo "  curl --noproxy '*' -s -o /dev/null -w '%{http_code}\\n' \\"
  echo "    http://127.0.0.1:9080/gateway/api/v1/tenants/default/telemetry:ingest"
  echo "  # mappings without Bearer → 401 (OIDC)"
  echo "  curl --noproxy '*' -s -o /dev/null -w '%{http_code}\\n' \\"
  echo "    http://127.0.0.1:9080/gateway/api/v1/tenants/default/mappings"
  echo "  # mappings with Casdoor token"
  echo "  curl --noproxy '*' -s -o /dev/null -w '%{http_code}\\n' \\"
  echo "    -H \"Authorization: Bearer \$(make -s casdoor-token)\" \\"
  echo "    http://127.0.0.1:9080/gateway/api/v1/tenants/default/mappings"
  echo "  # resource 401 without Bearer"
  echo "  curl --noproxy '*' -s -o /dev/null -w '%{http_code}\\n' \\"
  echo "    http://127.0.0.1:9080/resource/api/tenants/default/sites"
  echo "  # dispatch read without Bearer → 401 (OIDC)"
  echo "  curl --noproxy '*' -s -o /dev/null -w '%{http_code}\\n' \\"
  echo "    http://127.0.0.1:9080/dispatch/api/tenants/default/tasks/t1"
  echo "  # telemetry read with Casdoor token"
  echo "  curl --noproxy '*' -s -o /dev/null -w '%{http_code}\\n' \\"
  echo "    -H \"Authorization: Bearer \$(make -s casdoor-token)\" \\"
  echo "    http://127.0.0.1:9080/telemetry/api/tenants/default/snapshots"
  echo "  # alarm list without Bearer → 401 (OIDC)"
  echo "  curl --noproxy '*' -s -o /dev/null -w '%{http_code}\\n' \\"
  echo "    http://127.0.0.1:9080/alarm/api/v1/tenants/default/alarms"
  echo "  # alarm list with Casdoor token"
  echo "  curl --noproxy '*' -s -o /dev/null -w '%{http_code}\\n' \\"
  echo "    -H \"Authorization: Bearer \$(make -s casdoor-token)\" \\"
  echo "    http://127.0.0.1:9080/alarm/api/v1/tenants/default/alarms"
  echo "  # Gate 0 / gRPC OIDC probe: make apisix-gate0-probe"
}

main "$@"
