#!/usr/bin/env bash
# Guards the OIDC hops against the edge following auth-bff redirects
# (27-REVIEW CR-01). lura's default http client follows up to 10 redirects, and
# KrakenD CE silently ignores the Enterprise-only "do not follow" client option,
# so the only CE fix is the krakend-redirect-passthrough client plugin on the
# backend of each hop. Without it: login 500s on the Keycloak URL the edge
# cannot reach, the callback drops the __Host-sid Set-Cookie, and logout
# consumes the end-session redirect.
#
# This renders the Flexible Configuration and asserts:
#   (a) /auth/login/{provider}, /auth/callback and /auth/logout carry
#       plugin/http-client krakend-redirect-passthrough on their backend;
#   (b) no object anywhere has a no_redirect key — it does nothing on CE and
#       would only read as a fix.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SETTINGS_DIR="$ROOT_DIR/config/settings"
TEMPLATE="$ROOT_DIR/config/krakend.tmpl"
PLUGIN="krakend-redirect-passthrough"
ROUTES=("/auth/login/{provider}" "/auth/callback" "/auth/logout")

if ! command -v jq >/dev/null 2>&1; then
  echo "check-auth-redirect-passthrough: jq is required but not found on PATH" >&2
  exit 1
fi

# Rendered inside the repo for the same reason as check-plugin-chain-order.sh:
# a containerised krakend only sees the workspace, mounted at an identical path.
OUT_FILE="$(mktemp "$ROOT_DIR/.krakend-redirect-check.XXXXXX.json")"
trap 'rm -f "$OUT_FILE"' EXIT

FC_ENABLE=1 \
FC_SETTINGS="$SETTINGS_DIR" \
FC_OUT="$OUT_FILE" \
"$ROOT_DIR/scripts/krakend-check.sh" "$TEMPLATE" >/dev/null

failed=0
for route in "${ROUTES[@]}"; do
  got=$(jq -r --arg r "$route" '
    [.endpoints[] | select(.endpoint == $r)] as $m
    | if ($m | length) == 0 then "<route not rendered>"
      else ($m[0].backend[0].extra_config["plugin/http-client"].name // "<no plugin/http-client>")
      end' "$OUT_FILE")
  if [[ "$got" != "$PLUGIN" ]]; then
    echo "check-auth-redirect-passthrough: FAILED $route plugin/http-client is $got, want $PLUGIN" >&2
    failed=1
  fi
done

if [[ "$(jq '[.. | objects | has("no_redirect")] | any' "$OUT_FILE")" == "true" ]]; then
  echo "check-auth-redirect-passthrough: FAILED config renders a no_redirect key;" \
    "KrakenD CE ignores it — use redirect_passthrough in endpoints.yaml" >&2
  failed=1
fi

if [[ "$failed" -ne 0 ]]; then
  exit 1
fi
echo "check-auth-redirect-passthrough: OK (${#ROUTES[@]} routes)"
