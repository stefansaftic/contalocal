#!/usr/bin/env bash
# End-to-end smoke test for a ContaLocal build.
#
# It starts a throwaway emulator (memory store, noop runtime, instant state
# transitions), exercises the API areas that regressions tend to hit, then
# repeats the role checks in strict-auth mode. If the S3 admin endpoint can
# reach a gateway, it also writes, lists, downloads and deletes a real object.
#
# Requirements: curl, jq. The binary is built by `make smoke`.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
BIN=${SMOKE_BIN:-$ROOT/bin/contalocal}
PORT=${SMOKE_PORT:-4655}
STRICT_PORT=$((PORT + 1))
RID=4f1d4e0a-8d3c-4b0e-9c5b-1a2b3c4d5e6f
TMP=$(mktemp -d "${TMPDIR:-/tmp}/contalocal-smoke.XXXXXX")
SERVER_PID=""
TOKEN=""

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
pass() { printf 'ok   %s\n' "$*"; }
trap 'stop_server; rm -rf "$TMP"' EXIT

command -v curl >/dev/null || fail "curl is required"
command -v jq >/dev/null || fail "jq is required"
[ -x "$BIN" ] || fail "$BIN not found; run make build first"

stop_server() {
  if [ -n "$SERVER_PID" ]; then
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
    SERVER_PID=""
  fi
}

start_server() { # port data-dir [strict]
  local port=$1 dir=$2 strict=${3:-}
  local -a envs=(
    CONTA_LOCAL_ADDR="127.0.0.1:$port"
    CONTA_LOCAL_RUNTIME=noop
    CONTA_LOCAL_LATENCY=0
    CONTA_LOCAL_STORE=memory
    CONTA_LOCAL_DATA_DIR="$dir"
    CONTA_LOCAL_API_USER=owner@example.com
    CONTA_LOCAL_API_PASSWORD=pw
    CONTA_LOCAL_CLIENT_ID=cid
    CONTA_LOCAL_CLIENT_SECRET=csecret
  )
  if [ -n "$strict" ]; then
    envs+=(CONTA_LOCAL_STRICT_AUTH=true)
  fi
  env "${envs[@]}" "$BIN" >"$TMP/server-$port.log" 2>&1 &
  SERVER_PID=$!
  for _ in $(seq 1 80); do
    curl -sf "http://127.0.0.1:$port/_contalocal/health" >/dev/null 2>&1 && return 0
    sleep 0.1
  done
  cat "$TMP/server-$port.log" >&2
  fail "server on port $port did not become healthy"
}

token_for() { # base username password
  curl -sS -X POST "$1/auth/realms/contalocal/protocol/openid-connect/token" \
    -d grant_type=password -d "username=$2" -d "password=$3" \
    -d client_id=cid -d client_secret=csecret | jq -r .access_token
}

req() { # method path [body]
  local method=$1 path=$2 body=${3-}
  if [ -n "$body" ]; then
    curl -sS -o "$TMP/resp" -w '%{http_code}' -X "$method" \
      -H "Authorization: Bearer $TOKEN" -H "x-request-id: $RID" \
      -H 'Content-Type: application/json' -d "$body" "$BASE$path"
  else
    curl -sS -o "$TMP/resp" -w '%{http_code}' -X "$method" \
      -H "Authorization: Bearer $TOKEN" -H "x-request-id: $RID" "$BASE$path"
  fi
}

expect() { # status label method path [body]
  local want=$1 label=$2; shift 2
  local got
  got=$(req "$@")
  [ "$got" = "$want" ] || fail "$label: HTTP $got $(cat "$TMP/resp")"
  pass "$label"
}

body() { jq -r "$1" "$TMP/resp"; }

# ---------------------------------------------------------------------------
# Default mode
# ---------------------------------------------------------------------------
start_server "$PORT" "$TMP/data-default"

if curl -sf "http://127.0.0.1:$PORT/_contalocal/health" | jq -e '.status == "ok"' >/dev/null; then
  pass "health"
else
  fail "health"
fi
[ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/_admin/")" = 200 ] || fail "console index"
[ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/_admin/app.js")" = 200 ] || fail "console app.js"
curl -s "http://127.0.0.1:$PORT/_admin/app.js" | grep -q 'user-save' || fail "console assets are stale"
pass "console assets"

BASE="http://127.0.0.1:$PORT"
TOKEN=$(token_for "$BASE" owner@example.com pw)
[ -n "$TOKEN" ] && [ "$TOKEN" != null ] || fail "token"
pass "token"

expect 201 "create tag" POST /v1/tags '{"name":"smoke","color":"#123456"}'
TAG=$(body '.data[0].tagId')
expect 200 "get tag" GET "/v1/tags/$TAG"
expect 204 "delete tag" DELETE "/v1/tags/$TAG"

expect 201 "create secret" POST /v1/secrets '{"name":"smoke","type":"password","value":"Abcdef1!@x"}'
SECRET=$(body '.data[0].secretId')
expect 204 "delete secret" DELETE "/v1/secrets/$SECRET"

expect 201 "create instance" POST /v1/compute/instances \
  '{"imageId":"afecbb85-e2fc-46f0-9684-b46b1faf00bb","productId":"V153","period":1}'
INSTANCE=$(body '.data[0].instanceId')
expect 200 "get instance" GET "/v1/compute/instances/$INSTANCE"
[ "$(body '.data[0].status')" = running ] || fail "instance status: $(body '.data[0].status')"
pass "instance running"

expect 201 "troubleshooting check" POST /v1/troubleshooting/checks \
  "{\"objectType\":\"vserver\",\"objectId\":\"$INSTANCE\",\"checkTemplateId\":1}"
[ "$(body '.data[0].status')" = successful ] || fail "check status: $(body '.data[0].status')"
pass "check status"
expect 201 "troubleshooting collection" POST /v1/troubleshooting/check-collections \
  "{\"objectType\":\"vserver\",\"objectId\":\"$INSTANCE\",\"checkCollectionTemplateId\":1}"
COLLECTION=$(body '.data[0].checkCollectionId')
[ "$(body '.data[0].checks | length')" = 3 ] || fail "collection checks"
pass "collection checks"
expect 200 "cancel collection" PATCH "/v1/troubleshooting/check-collections/$COLLECTION" '{"status":"cancelled"}'
expect 201 "remedy" POST /v1/troubleshooting/remedies \
  "{\"objectType\":\"vserver\",\"objectId\":\"$INSTANCE\",\"remedyTemplateId\":1}"
[ "$(body '.data[0].status')" = successful ] || fail "remedy status"

# ---------------------------------------------------------------------------
# S3 (real gateway when one is reachable, skipped otherwise)
# ---------------------------------------------------------------------------
s3_status=$(curl -s -o "$TMP/s3.json" -w '%{http_code}' "$BASE/_contalocal/s3/buckets" || true)
if [ "$s3_status" = 200 ]; then
  BUCKET="smoke-$$"
  expect 201 "create object storage" POST /v1/object-storages \
    '{"region":"EU","totalPurchasedSpaceTB":0.25,"displayName":"Smoke"}'
  STORAGE=$(body '.data[0].objectStorageId')
  expect 204 "create bucket" PUT "/_contalocal/s3/buckets/$BUCKET"
  [ "$(curl -s -o "$TMP/up" -w '%{http_code}' -X PUT \
     --data-binary 'smoke object' -H 'Content-Type: text/plain' \
     "$BASE/_contalocal/s3/buckets/$BUCKET/object?key=dir/smoke.txt")" = 204 ] || fail "upload object"
  pass "upload object"
  expect 200 "list objects" GET "/_contalocal/s3/buckets/$BUCKET/objects?prefix=dir%2F"
  [ "$(body '.objects[0].key')" = "dir/smoke.txt" ] || fail "listed key: $(cat "$TMP/resp")"
  [ "$(curl -s "$BASE/_contalocal/s3/buckets/$BUCKET/object?key=dir%2Fsmoke.txt")" = "smoke object" ] || fail "download object"
  pass "download object"
  expect 200 "storage stats" GET "/v1/object-storages/$STORAGE/stats"
  [ "$(body '.data[0].numberOfObjects')" -ge 1 ] || fail "objects counted: $(cat "$TMP/resp")"
  expect 204 "delete object" DELETE "/_contalocal/s3/buckets/$BUCKET/object?key=dir%2Fsmoke.txt"
  expect 204 "delete bucket" DELETE "/_contalocal/s3/buckets/$BUCKET"
  expect 200 "cancel object storage" PATCH "/v1/object-storages/$STORAGE/cancel" '{"cancelDate":null}'
else
  pass "S3 gateway not reachable; skipped storage checks ($s3_status)"
fi

stop_server

# ---------------------------------------------------------------------------
# Strict mode: owner bypass, tag-scoped role, forbidden cross-resource access
# ---------------------------------------------------------------------------
start_server "$STRICT_PORT" "$TMP/data-strict" strict
BASE="http://127.0.0.1:$STRICT_PORT"
TOKEN=$(token_for "$BASE" owner@example.com pw)
[ -n "$TOKEN" ] && [ "$TOKEN" != null ] || fail "strict token"

mk_instance() {
  req POST /v1/compute/instances '{"imageId":"afecbb85-e2fc-46f0-9684-b46b1faf00bb","productId":"V153","period":1}' >/dev/null
  body '.data[0].instanceId'
}
INSTANCE_A=$(mk_instance)
INSTANCE_B=$(mk_instance)
expect 201 "strict tag" POST /v1/tags '{"name":"allowed"}'
TAG=$(body '.data[0].tagId')
expect 201 "assign tag" POST "/v1/tags/$TAG/assignments/instance/$INSTANCE_A"

expect 201 "strict role" POST /v1/roles "{\"name\":\"Smoke reader\",\"admin\":false,\"accessAllResources\":false,\"permissions\":[
  {\"apiName\":\"/v1/compute/instances/:instanceId\",\"actions\":[\"READ\"],\"resources\":[$TAG]},
  {\"apiName\":\"/v1/compute/instances\",\"actions\":[\"READ\"],\"resources\":[$TAG]}]}"
ROLE=$(body '.data[0].roleId')
expect 201 "strict user" POST /v1/users \
  "{\"firstName\":\"Smoke\",\"lastName\":\"Reader\",\"email\":\"smoke@example.com\",\"enabled\":true,\"totp\":false,\"locale\":\"en\",\"roles\":[$ROLE]}"

READER_TOKEN=$(req POST /v1/me/action/switchAccount \
  "{\"tenantId\":\"DE\",\"customerId\":\"12345678\",\"email\":\"smoke@example.com\"}" >/dev/null; body '.data[0].token')
[ -n "$READER_TOKEN" ] && [ "$READER_TOKEN" != null ] || fail "switch account token"
pass "switch account token"

as_reader() { # status label method path [body]
  local want=$1 label=$2 method=$3 path=$4 payload=${5-}
  local -a args=(-sS -o "$TMP/resp" -w '%{http_code}' -X "$method"
    -H "Authorization: Bearer $READER_TOKEN" -H "x-request-id: $RID")
  if [ -n "$payload" ]; then
    args+=(-H 'Content-Type: application/json' -d "$payload")
  fi
  local got
  got=$(curl "${args[@]}" "$BASE$path" 2>/dev/null || true)
  [ "$got" = "$want" ] || fail "$label: HTTP $got $(cat "$TMP/resp")"
  pass "$label"
}
as_reader 200 "tagged instance allowed" GET "/v1/compute/instances/$INSTANCE_A"
as_reader 403 "untagged instance denied" GET "/v1/compute/instances/$INSTANCE_B"
as_reader 403 "other API denied" GET /v1/secrets

stop_server
printf '\nSMOKE PASS\n'
