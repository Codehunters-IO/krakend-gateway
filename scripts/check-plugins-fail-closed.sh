#!/usr/bin/env bash
# D-10: an edge whose auth plugin cannot load serves nothing.
#
# KrakenD on its own fails OPEN here: with a plugin .so missing or unloadable it
# logs "No plugins registered" at DEBUG level and serves every route with no JWT
# check (measured, see scripts/check-plugins-loaded.sh). The image's entrypoint
# (docker/entrypoint.sh) runs `krakend test-plugin` on every expected plugin and
# exits before `krakend run`. This script proves that against the BUILT image,
# with the sample application spec mounted the way a deployment mounts its own.
#
# What it measures, per negative scenario (jwt-headers.so deleted from the
# image, jwt-headers.so replaced by garbage, and redirect-passthrough.so -- the
# http-client plugin that returns auth-bff's 3xx to the browser -- deleted from
# the image):
#   (a) the container exits non-zero within 30 s;
#   (b) its log names the cause: "edge: plugin <plugin> not loadable";
#   (c) scripts/check-plugins-loaded.sh fails on it;
#   (d) a request to a protected route never reaches the backend. The backend is
#       a stub that answers 200 to everything and records every request; its hit
#       count must be 0. A 401 is not evidence -- a backend can produce one, so
#       a probe cannot tell the edge apart from it. The counter can.
#
# The controls that keep the negatives from passing vacuously:
#   - the stub's counter is shown to count, by hitting it directly;
#   - with JWT and sessions switched off, the same route DOES reach the stub, so
#     the route is wired and only the plugin stands in the way;
#   - with the intact image the edge stays up, check-plugins-loaded.sh passes,
#     the merged catalogue contains the sample route, and an unauthenticated
#     request still records 0 hits.
#
# What it does NOT measure: a plugin that loads but refuses its own config
# (check-plugins-loaded.sh covers that at boot), or any server plugin other than
# jwt-headers going missing -- the entrypoint loops over all five the same way.
# redirect-passthrough is tested on its own because it is loaded with a
# different flag (test-plugin -c); without it KrakenD falls back to its default
# client and follows auth-bff's redirects again (T-27-72).
#
# Usage: check-plugins-fail-closed.sh [image]     default: codehunters-gw-krakend
#        PORT=18543 check-plugins-fail-closed.sh
set -euo pipefail

IMAGE="${1:-codehunters-gw-krakend}"
PORT="${PORT:-18543}"
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SAMPLE_SPEC="$ROOT_DIR/cmd/gen/testdata/sample.app.yaml"
STUB_IMAGE="busybox:1.37"
VALKEY_IMAGE="valkey/valkey:9-alpine"
PROTECTED_ROUTE="/api/app/whoami"
VALKEY_TEST_PASSWORD="fail-closed-test"

RUN_ID="$$"
NET="krakend-fc-net-$RUN_ID"
STUB="krakend-fc-stub-$RUN_ID"
VALKEY="krakend-fc-valkey-$RUN_ID"
EDGE="krakend-fc-edge-$RUN_ID"
MISSING_IMAGE="krakend-fc-missing:$RUN_ID"
MISSING_REDIRECT_IMAGE="krakend-fc-missing-redirect:$RUN_ID"
# Inside the repo, not $TMPDIR: the spec dir and broken.so are bind-mounted, and
# colima and Docker Desktop share only the home directory with their VM by
# default. A source path the VM cannot see is created there as an empty
# directory, so the mount of broken.so fails ("not a directory") and the spec
# dir mounts empty. Ignored by .gitignore (.krakend-fc.*/).
WORK="$(mktemp -d "$ROOT_DIR/.krakend-fc.XXXXXX")"

# Only what this run created, by the names it gave them.
cleanup() {
  docker rm -f "$EDGE" "$STUB" "$VALKEY" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
  docker rmi -f "$MISSING_IMAGE" "$MISSING_REDIRECT_IMAGE" >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

fail=0
failed() { echo "  FAILED $*" >&2; fail=1; }
ok() { echo "  ok     $*"; }

preflight() {
  if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
    echo "check-plugins-fail-closed: no image $IMAGE. Run: make build" >&2
    exit 1
  fi
  if [[ ! -s "$ROOT_DIR/certs/server.crt" || ! -s "$ROOT_DIR/certs/server.key" ]]; then
    echo "check-plugins-fail-closed: no certificate at certs/server.{crt,key}." >&2
    echo "  TLS is enabled in config/settings/tls.json. Run: make tls-dev-cert" >&2
    exit 1
  fi
  mkdir -p "$WORK/specs"
  cp "$SAMPLE_SPEC" "$WORK/specs/"
  # Fixed bytes rather than random ones: deterministic, and just as unloadable.
  printf 'this is not an ELF shared object\n%.0s' $(seq 1 64) >"$WORK/broken.so"
}

# A stub backend that answers 200 to every request and appends the request to
# /tmp/hits. One request line per hit is what hits() counts.
start_backends() {
  docker network create "$NET" >/dev/null
  docker run -d --name "$STUB" --network "$NET" --network-alias stub "$STUB_IMAGE" sh -c \
    'while true; do printf "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok" | nc -l -p 8080 >>/tmp/hits; done' \
    >/dev/null
  docker run -d --name "$VALKEY" --network "$NET" --network-alias valkey "$VALKEY_IMAGE" \
    valkey-server --requirepass "$VALKEY_TEST_PASSWORD" --appendonly no >/dev/null
}

hits() {
  docker exec "$STUB" sh -c 'cat /tmp/hits 2>/dev/null | grep -cE "^[A-Z]+ /" || true'
}

reset_hits() { docker exec "$STUB" sh -c ': >/tmp/hits'; }

# The counter has to be shown to count, or a 0 means nothing.
prove_counter() {
  for _ in $(seq 1 20); do
    docker run --rm --network "$NET" "$STUB_IMAGE" wget -q -O /dev/null http://stub:8080/probe \
      >/dev/null 2>&1 && break
    sleep 0.5
  done
  if [[ "$(hits)" -ge 1 ]]; then
    ok "the stub counts a direct request ($(hits) hit)"
  else
    failed "the stub recorded no hit for a direct request; every 0 below would be vacuous"
  fi
  reset_hits
}

# start_edge IMAGE [docker run args...]
start_edge() {
  local image="$1"
  shift
  docker rm -f "$EDGE" >/dev/null 2>&1 || true
  docker run -d --name "$EDGE" --network "$NET" -p "$PORT:8090" \
    --user "$(id -u):$(id -g)" \
    -v "$ROOT_DIR/certs:/etc/krakend/certs:ro" \
    -v "$WORK/specs:/etc/krakend/apps:ro" \
    -e SPEC_DIR=/etc/krakend/apps \
    -e PRODUCTS=platform,app \
    -e APP_SVC_HOST=http://stub:8080 \
    -e VALKEY_ADDR=valkey:6379 \
    -e VALKEY_PASSWORD="$VALKEY_TEST_PASSWORD" \
    -e INTERNAL_SHARED_SECRET=fail-closed-test \
    "$@" "$image" >/dev/null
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

wait_exited() {
  for _ in $(seq 1 60); do
    is_running || return 0
    sleep 0.5
  done
  return 1
}

request_protected() {
  curl -ks -o /dev/null -w '%{http_code}' --max-time 5 "https://localhost:$PORT$PROTECTED_ROUTE" || true
}

# With JWT and sessions off the route must reach the stub. Without this, a 0 in
# the negatives could just mean the route was never wired to it.
reachability_control() {
  echo "  --- control: the route reaches the stub when nothing guards it ---"
  start_edge "$IMAGE" -e JWT_ENABLED=false -e SESSION_ENABLED=false
  if ! wait_healthy; then
    failed "the edge never became healthy with JWT and sessions off"
    docker logs "$EDGE" 2>&1 | tail -20 >&2
    return
  fi
  local code
  code="$(request_protected)"
  if [[ "$(hits)" -ge 1 ]]; then
    ok "$PROTECTED_ROUTE -> $code, the stub recorded $(hits) hit"
  else
    failed "$PROTECTED_ROUTE -> $code and the stub recorded nothing; the route is not wired"
  fi
  reset_hits
}

positive_control() {
  echo "  --- control: the intact image serves, with every plugin loaded ---"
  start_edge "$IMAGE"
  if ! wait_healthy; then
    failed "the intact image never became healthy"
    docker logs "$EDGE" 2>&1 | tail -20 >&2
    return
  fi
  ok "the intact image is up"
  if "$ROOT_DIR/scripts/check-plugins-loaded.sh" "$EDGE" >/dev/null 2>&1; then
    ok "check-plugins-loaded.sh passes"
  else
    failed "check-plugins-loaded.sh fails on the intact image"
  fi
  if docker exec "$EDGE" grep -q '"/api/app/whoami"' /tmp/settings/endpoints.json; then
    ok "the mounted sample spec was merged at startup"
  else
    failed "the merged endpoints.json has no $PROTECTED_ROUTE"
  fi
  local code
  code="$(request_protected)"
  if [[ "$(hits)" -eq 0 ]]; then
    ok "unauthenticated $PROTECTED_ROUTE -> $code, 0 stub hits"
  else
    failed "unauthenticated $PROTECTED_ROUTE -> $code reached the stub ($(hits) hits)"
  fi
  reset_hits
}

# negative PLUGIN NAME IMAGE [docker run args...]
negative() {
  local plugin="$1" name="$2" image="$3" code
  shift 3
  echo "  --- negative: $plugin.so $name ---"
  start_edge "$image" "$@"
  code="$(request_protected)"
  if wait_exited; then
    local exit_code
    exit_code="$(docker inspect -f '{{.State.ExitCode}}' "$EDGE")"
    if [[ "$exit_code" != "0" ]]; then
      ok "the container exited with $exit_code"
    else
      failed "the container exited with 0"
    fi
  else
    failed "the container is still running after 30 s: the edge is serving"
  fi
  if grep -q "edge: plugin $plugin not loadable" <<<"$(docker logs "$EDGE" 2>&1)"; then
    ok "the log names the cause"
  else
    failed "the log does not say 'edge: plugin $plugin not loadable'"
    docker logs "$EDGE" 2>&1 | tail -10 >&2
  fi
  if "$ROOT_DIR/scripts/check-plugins-loaded.sh" "$EDGE" >/dev/null 2>&1; then
    failed "check-plugins-loaded.sh passes on an edge without $plugin"
  else
    ok "check-plugins-loaded.sh fails"
  fi
  code="$code/$(request_protected)"
  if [[ "$(hits)" -eq 0 ]]; then
    ok "$PROTECTED_ROUTE -> $code, 0 stub hits"
  else
    failed "$PROTECTED_ROUTE -> $code reached the stub ($(hits) hits)"
  fi
  reset_hits
}

# Built for the platform of $IMAGE, not the host's: an amd64 image on an arm64
# host (the plugins must match the krakend binary) has no native variant to
# derive from, and the build fails to resolve its base.
# build_missing_image PLUGIN TAG
build_missing_image() {
  local plugin="$1" tag="$2" platform
  platform="$(docker image inspect -f '{{.Os}}/{{.Architecture}}' "$IMAGE")"
  docker build -q --platform "$platform" -t "$tag" - >/dev/null <<EOF
FROM $IMAGE
USER root
RUN rm /opt/krakend/plugins/$plugin.so
EOF
}

echo "check-plugins-fail-closed: $IMAGE on :$PORT"
preflight
start_backends
prove_counter
reachability_control
positive_control
build_missing_image jwt-headers "$MISSING_IMAGE"
negative jwt-headers "missing" "$MISSING_IMAGE"
negative jwt-headers "broken" "$IMAGE" -v "$WORK/broken.so:/opt/krakend/plugins/jwt-headers.so:ro"
build_missing_image redirect-passthrough "$MISSING_REDIRECT_IMAGE"
negative redirect-passthrough "missing" "$MISSING_REDIRECT_IMAGE"

if (( fail )); then
  echo "check-plugins-fail-closed: FAILED" >&2
  exit 1
fi
echo "check-plugins-fail-closed: OK (missing and broken jwt-headers.so, missing redirect-passthrough.so: all serve nothing)"
