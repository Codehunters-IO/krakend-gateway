#!/usr/bin/env bash
# 27-REVIEW CR-01: the OIDC hops must hand auth-bff's 3xx to the browser.
#
# lura's default http client follows up to 10 redirects and KrakenD CE ignores
# the Enterprise-only "do not follow" client option. Behind such an edge,
# /auth/login/{provider} 500s chasing a Keycloak URL it cannot reach, the
# callback's __Host-sid Set-Cookie is lost with the intermediate response, and
# /auth/logout consumes the end-session redirect. The fix is the
# krakend-redirect-passthrough client plugin, attached by redirect_passthrough
# in endpoints.yaml; `make check` proves it renders, this proves the BUILT image
# honours it off a real socket.
#
# The backend is a stub standing in for auth-bff: every request gets
#   302 Found
#   Location: http://unreachable.invalid/after?from=<path>
#   Set-Cookie: __Host-sid=smoke-sid; Path=/; Secure; HttpOnly; SameSite=Lax
#   Set-Cookie: JSESSIONID=smoke; Path=/
# and one "METHOD /path" line in its hit log. The Location host does not
# resolve (.invalid, RFC 6761), so an edge that follows it answers an error and
# never the 302.
#
# Asserted, with no redirect following on the client side:
#   GET  /auth/login/keycloak          -> 302, Location from=/auth/login/keycloak
#   GET  /auth/callback?code=c&state=s -> 302, set-cookie __Host-sid=smoke-sid
#                                         with Secure, HttpOnly and Path=/
#   POST /auth/logout                  -> 302, Location from=/auth/logout
# and the stub saw exactly one hit per request.
#
# Usage: smoke-auth-redirects.sh [image]     default: codehunters-gw-krakend
#        PORT=18544 smoke-auth-redirects.sh
set -euo pipefail

IMAGE="${1:-codehunters-gw-krakend}"
PORT="${PORT:-18544}"
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
STUB_IMAGE="busybox:1.37"
VALKEY_IMAGE="valkey/valkey:9-alpine"
# Test-only literals, the same posture as check-plugins-fail-closed.sh: the
# sidecar lives for this run on a private network and holds nothing.
VALKEY_TEST_PASSWORD="auth-redirects-test"
SHARED_SECRET_TEST="auth-redirects-test"
LOCATION_BASE="http://unreachable.invalid/after?from="

RUN_ID="$$"
NET="krakend-rd-net-$RUN_ID"
STUB="krakend-rd-stub-$RUN_ID"
VALKEY="krakend-rd-valkey-$RUN_ID"
EDGE="krakend-rd-edge-$RUN_ID"
# Inside the repo, not $TMPDIR: the handler is bind-mounted, and colima and
# Docker Desktop share only the home directory with their VM by default.
# Ignored by .gitignore (.krakend-rd.*/).
WORK="$(mktemp -d "$ROOT_DIR/.krakend-rd.XXXXXX")"
HEADERS="$WORK/headers"

# Only what this run created, by the names it gave them.
cleanup() {
  docker rm -f "$EDGE" "$STUB" "$VALKEY" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

fail=0
failed() { echo "  FAILED $*" >&2; fail=1; }
ok() { echo "  ok     $*"; }

preflight() {
  if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
    echo "smoke-auth-redirects: no image $IMAGE. Run: make build" >&2
    exit 1
  fi
  if [[ ! -s "$ROOT_DIR/certs/server.crt" || ! -s "$ROOT_DIR/certs/server.key" ]]; then
    echo "smoke-auth-redirects: no certificate at certs/server.{crt,key}." >&2
    echo "  TLS is enabled in config/settings/tls.json. Run: make tls-dev-cert" >&2
    exit 1
  fi
}

# The stub's per-connection handler: read the request line, drain headers and
# any body, log the hit, answer the 302. Connection: close, so every request is
# a fresh connection and a fresh handler.
write_handler() {
  cat >"$WORK/handler.sh" <<'HANDLER'
#!/bin/sh
cr="$(printf '\r')"
read -r method target _
path="${target%%\?*}"
len=0
while IFS= read -r line; do
  line="${line%"$cr"}"
  [ -z "$line" ] && break
  case "$line" in
    [Cc]ontent-[Ll]ength:*) len="$(echo "${line#*:}" | tr -d ' ')" ;;
  esac
done
[ "$len" -gt 0 ] 2>/dev/null && head -c "$len" >/dev/null
echo "$method $path" >>/tmp/hits
printf 'HTTP/1.1 302 Found\r\n'
printf 'Location: http://unreachable.invalid/after?from=%s\r\n' "$path"
printf 'Set-Cookie: __Host-sid=smoke-sid; Path=/; Secure; HttpOnly; SameSite=Lax\r\n'
printf 'Set-Cookie: JSESSIONID=smoke; Path=/\r\n'
printf 'Content-Length: 0\r\nConnection: close\r\n\r\n'
HANDLER
  chmod 0755 "$WORK/handler.sh"
}

start_backends() {
  docker network create "$NET" >/dev/null
  docker run -d --name "$STUB" --network "$NET" \
    -v "$WORK/handler.sh:/handler.sh:ro" "$STUB_IMAGE" sh -c \
    ': >/tmp/hits; while true; do nc -l -p 80 -e /handler.sh; done' >/dev/null
  docker run -d --name "$VALKEY" --network "$NET" --network-alias valkey "$VALKEY_IMAGE" \
    valkey-server --requirepass "$VALKEY_TEST_PASSWORD" --appendonly no >/dev/null
}

hits() {
  docker exec "$STUB" sh -c 'grep -cE "^[A-Z]+ /" /tmp/hits 2>/dev/null || true'
}

reset_hits() { docker exec "$STUB" sh -c ': >/tmp/hits'; }

# The intact image, started like the positive control of
# check-plugins-fail-closed.sh, with auth-bff pointed at the stub.
start_edge() {
  docker run -d --name "$EDGE" --network "$NET" -p "$PORT:8090" \
    --user "$(id -u):$(id -g)" \
    -v "$ROOT_DIR/certs:/etc/krakend/certs:ro" \
    -e AUTH_BFF_HOST="http://$STUB:80" \
    -e VALKEY_ADDR=valkey:6379 \
    -e VALKEY_PASSWORD="$VALKEY_TEST_PASSWORD" \
    -e INTERNAL_SHARED_SECRET="$SHARED_SECRET_TEST" \
    "$IMAGE" >/dev/null
}

is_running() { [[ "$(docker inspect -f '{{.State.Running}}' "$EDGE" 2>/dev/null)" == "true" ]]; }

wait_healthy() {
  for _ in $(seq 1 60); do
    is_running || return 1
    [[ "$(curl -ks -o /dev/null -w '%{http_code}' "https://localhost:$PORT/__health" || true)" == "200" ]] &&
      return 0
    sleep 0.5
  done
  return 1
}

# request METHOD PATH -> prints the status; response headers land in $HEADERS.
# curl does not follow redirects unless told to (-L), which is the point.
request() {
  curl -ks -X "$1" -D "$HEADERS" -o /dev/null -w '%{http_code}' --max-time 10 \
    "https://localhost:$PORT$2" || true
}

header_values() {
  grep -i "^$1:" "$HEADERS" | cut -d: -f2- | sed -e 's/^ *//' -e 's/\r$//' || true
}

expect_status() {
  local route="$1" got="$2"
  if [[ "$got" == "302" ]]; then
    ok "$route -> 302"
  else
    failed "$route status got $got want 302"
  fi
}

expect_location() {
  local route="$1" want="$LOCATION_BASE$2" got
  got="$(header_values location | head -1)"
  if [[ "$got" == "$want" ]]; then
    ok "$route Location $got"
  else
    failed "$route Location got ${got:-<none>} want $want"
  fi
}

expect_sid_cookie() {
  local route="$1" cookie
  cookie="$(header_values set-cookie | grep '^__Host-sid=smoke-sid' | head -1 || true)"
  if [[ -z "$cookie" ]]; then
    failed "$route set-cookie got <no __Host-sid> want __Host-sid=smoke-sid"
    return
  fi
  local attr
  for attr in Secure HttpOnly Path=/; do
    if grep -qiE "(^|; *)$attr(;|$)" <<<"$cookie"; then
      ok "$route __Host-sid carries $attr"
    else
      failed "$route __Host-sid attribute got '$cookie' want $attr"
    fi
  done
}

expect_one_hit() {
  local route="$1" got
  got="$(hits)"
  if [[ "$got" == "1" ]]; then
    ok "$route reached the stub once"
  else
    failed "$route stub hits got $got want 1"
  fi
  reset_hits
}

check_login() {
  local route="/auth/login/keycloak"
  expect_status "GET $route" "$(request GET "$route")"
  expect_location "GET $route" "$route"
  expect_one_hit "GET $route"
}

check_callback() {
  local route="/auth/callback"
  expect_status "GET $route" "$(request GET "$route?code=c&state=s")"
  expect_location "GET $route" "$route"
  expect_sid_cookie "GET $route"
  expect_one_hit "GET $route"
}

check_logout() {
  local route="/auth/logout"
  expect_status "POST $route" "$(request POST "$route")"
  expect_location "POST $route" "$route"
  expect_one_hit "POST $route"
}

echo "smoke-auth-redirects: $IMAGE on :$PORT"
preflight
write_handler
start_backends
start_edge
if ! wait_healthy; then
  echo "smoke-auth-redirects: FAILED the edge never became healthy" >&2
  docker logs "$EDGE" 2>&1 | tail -20 >&2
  exit 1
fi
reset_hits
check_login
check_callback
check_logout

if (( fail )); then
  echo "smoke-auth-redirects: FAILED" >&2
  docker logs "$EDGE" 2>&1 | tail -20 >&2
  exit 1
fi
echo "smoke-auth-redirects: OK (login, callback and logout return the auth-bff 302 with Location and Set-Cookie)"
