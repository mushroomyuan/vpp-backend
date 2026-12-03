#!/usr/bin/env bash
# Idempotent creation of east-west service clients (client_credentials) in
# Casdoor. One application per service; the client_id doubles as the azp that
# the inbound allowlist checks.
#
# Usage: ./deploy/casdoor/init_service_clients.sh
# Env:   CASDOOR_URL (default http://127.0.0.1:8000)
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CASDOOR_URL="${CASDOOR_URL:-http://127.0.0.1:8000}"
ADMIN_ORG="${CASDOOR_ADMIN_ORG:-built-in}"
ADMIN_USER="${CASDOOR_ADMIN_USER:-admin}"
ADMIN_PASS="${CASDOOR_ADMIN_PASS:-123}"
ADMIN_APP="${CASDOOR_ADMIN_APP:-app-built-in}"
COOKIE_JAR="$(mktemp)"
trap 'rm -f "${COOKIE_JAR}"' EXIT

CURL=(curl --noproxy '*')

# Services that call other services (or are reserved for the promotion phase).
SERVICES=(resource gateway telemetry dispatch decision)

login_admin() {
  local body status
  body="$("${CURL[@]}" -sS -c "${COOKIE_JAR}" -b "${COOKIE_JAR}" \
    -X POST "${CASDOOR_URL}/api/login" \
    -H 'Content-Type: application/json' \
    -d "{\"application\":\"${ADMIN_APP}\",\"organization\":\"${ADMIN_ORG}\",\"username\":\"${ADMIN_USER}\",\"password\":\"${ADMIN_PASS}\",\"type\":\"login\",\"autoSignin\":true}")"
  status="$(echo "${body}" | python3 -c 'import sys,json; print(json.load(sys.stdin).get("status",""))' 2>/dev/null || true)"
  if [[ "${status}" != "ok" ]]; then
    echo "ERROR: built-in admin login failed: ${body}" >&2
    return 1
  fi
  echo "OK logged in as ${ADMIN_ORG}/${ADMIN_USER}"
}

api_post_json() {
  local path=$1
  "${CURL[@]}" -sS -b "${COOKIE_JAR}" -c "${COOKIE_JAR}" \
    -X POST "${CASDOOR_URL}${path}" \
    -H 'Content-Type: application/json' \
    --data-binary @-
}

# Emits the application JSON for a service client (client_id = vpp-<svc>-svc).
app_json() {
  local svc="$1" client_id="vpp-${svc}-svc"
  CLIENT_ID="${client_id}" python3 - <<'PY'
import json, os
client_id = os.environ["CLIENT_ID"]
app = {
    "owner": "admin",
    "name": client_id,
    "displayName": "VPP Service Client (%s)" % client_id,
    "description": "East-west client_credentials identity.",
    "organization": "default",
    "cert": "cert-vpp",
    "enablePassword": False,
    "enableSignUp": False,
    "disableSignin": False,
    "clientId": client_id,
    "clientSecret": client_id + "-secret",
    "providers": [],
    "signinMethods": [],
    "signupItems": [],
    "grantTypes": ["client_credentials"],
    "redirectUris": [],
    "tokenFormat": "JWT-Custom",
    "tokenFields": ["Owner", "Name", "Id", "IsAdmin", "Roles"],
    "expireInHours": 24,
    "refreshExpireInHours": 168,
    "failedSigninLimit": 20,
    "failedSigninFrozenTime": 15,
}
print(json.dumps(app))
PY
}

ensure_service_app() {
  local svc="$1" client_id="vpp-${svc}-svc"
  local wrap status
  wrap="$("${CURL[@]}" -sS -b "${COOKIE_JAR}" -c "${COOKIE_JAR}" \
    "${CASDOOR_URL}/api/get-application?id=admin/${client_id}" || true)"
  if echo "${wrap}" | grep -q '"clientId"[ ]*:[ ]*"'"${client_id}"'"'; then
    echo "OK service app ${client_id} already exists"
    return 0
  fi
  echo "Creating service app ${client_id}..."
  status="$(app_json "${svc}" | api_post_json "/api/add-application" \
    | python3 -c 'import sys,json; print(json.load(sys.stdin).get("status",""))' 2>/dev/null || true)"
  if [[ "${status}" != "ok" ]]; then
    echo "ERROR: add-application ${client_id} failed (status=${status:-none})" >&2
    return 1
  fi
  echo "OK created ${client_id}"
}

main() {
  login_admin
  for svc in "${SERVICES[@]}"; do
    ensure_service_app "${svc}"
  done
  echo "Service clients ready."
}

main "$@"
