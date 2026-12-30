#!/bin/sh
# The edge image's entrypoint. Three things happen before KrakenD serves a single
# request, and any one of them failing stops the container with exit 1:
#
#   1. Every expected plugin is loaded with `krakend test-plugin` (-s for the
#      server plugins, -c for the redirect-passthrough client plugin), the same
#      loader `krakend run` uses. KrakenD itself fails OPEN here: with a .so
#      missing or built by another Go toolchain it logs "No plugins registered"
#      at DEBUG level and serves every route with no JWT check and no session
#      resolution. scripts/check-plugins-loaded.sh catches that from the boot
#      log, but only once the edge is already serving; this refuses to start.
#   2. session-resolver refuses an empty internal_secret, and KrakenD then
#      serves without it. An empty INTERNAL_SHARED_SECRET is refused here.
#   3. The platform spec baked into the image is merged with every *.yaml in
#      SPEC_DIR and filtered by PRODUCTS (cmd/gen). A spec that breaks any edge
#      rule stops the container instead of being served half-loaded
#      (docs/loading-application-routes.md).
#
# Then it hands over to the stock docker-entrypoint.sh, which drops from root to
# uid 1000. Arguments are appended to `krakend run`.
set -eu

PLUGIN_DIR=/opt/krakend/plugins
PLATFORM_SPEC=/etc/krakend/endpoints.yaml
BAKED_SETTINGS=/etc/krakend/settings
SETTINGS=/tmp/settings

fail() {
  echo "edge: $*" >&2
  exit 1
}

# Each plugin is loaded with the flag of its own kind: -s for the http-server
# plugins, -c for redirect-passthrough, the one http-client plugin. Loading a
# client plugin with -s fails even when it is fine; not loading it at all would
# let KrakenD fall back to its default client, which follows auth-bff's
# redirects inside the container again (login 500, session cookie dropped).
plugin_kind() {
  case "$1" in
    redirect-passthrough) echo client ;;
    *) echo server ;;
  esac
}

test_plugin() {
  if [ "$(plugin_kind "$1")" = client ]; then
    krakend test-plugin -c "$2"
  else
    krakend test-plugin -s "$2"
  fi
}

check_plugins() {
  for p in ${EDGE_PLUGINS:-jwt-headers session-resolver trace-context accept-language gateway-timeout redirect-passthrough}; do
    so="$PLUGIN_DIR/$p.so"
    if ! out="$(test_plugin "$p" "$so" 2>&1)"; then
      printf '%s\n' "$out" >&2
      fail "plugin $p not loadable ($so); refusing to serve without it"
    fi
  done
}

# SESSION_ENABLED=false is the only way to switch session-resolver off from the
# environment, so anything else requires the secret, even when session.json
# alone would have disabled it. Failing on a secret nobody needed costs a
# restart; serving without session-resolver costs every cookie-only request.
check_secret() {
  [ "${SESSION_ENABLED:-}" = "false" ] && return 0
  [ -n "${INTERNAL_SHARED_SECRET:-}" ] ||
    fail "INTERNAL_SHARED_SECRET is empty; session-resolver would refuse its config and the edge would serve without it"
}

# A SPEC_DIR that is set but missing or empty is a mount that went wrong, not a
# deployment with no application routes: failing beats serving none of them.
check_spec_dir() {
  [ -d "$SPEC_DIR" ] || fail "SPEC_DIR=$SPEC_DIR is not a directory (is the spec volume mounted?)"
  for f in "$SPEC_DIR"/*.yaml; do
    [ -f "$f" ] && return 0
  done
  fail "SPEC_DIR=$SPEC_DIR contains no *.yaml spec"
}

# The baked settings stay read-only; the merged endpoints.json is written to a
# copy. The files are made world-readable because krakend runs as uid 1000
# after the stock entrypoint drops privileges, and this script runs as root.
merge_specs() {
  rm -rf "$SETTINGS"
  cp -R "$BAKED_SETTINGS" "$SETTINGS" || fail "cannot copy $BAKED_SETTINGS to $SETTINGS"
  set -- -spec "$PLATFORM_SPEC"
  if [ -n "${SPEC_DIR:-}" ]; then
    check_spec_dir
    set -- "$@" -spec-dir "$SPEC_DIR"
  fi
  if [ -n "${PRODUCTS:-}" ]; then
    set -- "$@" -products "$PRODUCTS"
  fi
  /usr/local/bin/gen "$@" "$SETTINGS/endpoints.json" ||
    fail "the route specs failed validation; refusing to serve a partial edge"
  chmod -R a+rX "$SETTINGS"
}

check_plugins
check_secret
merge_specs

export FC_ENABLE=1
export FC_SETTINGS="$SETTINGS"
exec docker-entrypoint.sh krakend run -c /etc/krakend/krakend.tmpl "$@"
