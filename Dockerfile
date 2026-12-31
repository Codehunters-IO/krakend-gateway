FROM --platform=linux/amd64 krakend/builder:2.13.4 AS plugin-builder

COPY plugins/jwt-headers/ /app/plugins/jwt-headers/
WORKDIR /app/plugins/jwt-headers
RUN go build -buildmode=plugin -o /app/jwt-headers.so .

COPY plugins/trace-context/ /app/plugins/trace-context/
WORKDIR /app/plugins/trace-context
RUN go build -buildmode=plugin -o /app/trace-context.so .

COPY plugins/gateway-timeout/ /app/plugins/gateway-timeout/
WORKDIR /app/plugins/gateway-timeout
RUN go build -buildmode=plugin -o /app/gateway-timeout.so .

COPY plugins/accept-language/ /app/plugins/accept-language/
WORKDIR /app/plugins/accept-language
RUN go build -buildmode=plugin -o /app/accept-language.so .

COPY plugins/session-resolver/ /app/plugins/session-resolver/
WORKDIR /app/plugins/session-resolver
RUN go build -buildmode=plugin -o /app/session-resolver.so .

# The only http-client plugin: it returns auth-bff's 3xx and Set-Cookie to the
# browser instead of following them (CE ignores the Enterprise no-redirect key).
COPY plugins/redirect-passthrough/ /app/plugins/redirect-passthrough/
WORKDIR /app/plugins/redirect-passthrough
RUN go build -buildmode=plugin -o /app/redirect-passthrough.so .

# The route generator gets its own stage. cmd/gen/go.mod declares go 1.26.5,
# and the plugin builder above is pinned to the Go toolchain the KrakenD binary
# was built with (1.25.7, ADR-0009, make plugins-abi) -- bumping it to fit gen
# would break every plugin's ABI. gen is a standalone static binary with no
# plugin ABI to honour, so any Go that satisfies its go.mod will do.
FROM golang:1.26-alpine AS gen-builder

WORKDIR /app
COPY cmd/gen/go.mod cmd/gen/go.sum ./
RUN go mod download
COPY cmd/gen/ ./
RUN CGO_ENABLED=0 go build -o /app/gen .

FROM krakend:2.13.4

COPY --from=plugin-builder /app/jwt-headers.so /opt/krakend/plugins/jwt-headers.so
COPY --from=plugin-builder /app/trace-context.so /opt/krakend/plugins/trace-context.so
COPY --from=plugin-builder /app/gateway-timeout.so /opt/krakend/plugins/gateway-timeout.so
COPY --from=plugin-builder /app/accept-language.so /opt/krakend/plugins/accept-language.so
COPY --from=plugin-builder /app/session-resolver.so /opt/krakend/plugins/session-resolver.so
COPY --from=plugin-builder /app/redirect-passthrough.so /opt/krakend/plugins/redirect-passthrough.so

# The image ships the TEMPLATE and its settings, not a pre-rendered
# krakend.json, and renders at container start. An earlier revision rendered
# the config in a build stage and copied only the resulting JSON: that froze
# every `env "..."` lookup to whatever the *builder* had, which was nothing.
# `internal_secret` and `valkey_password` came out as "" — and an empty
# internal_secret makes the session-resolver plugin reject its own config,
# fail to register, and leave the gateway serving without it, 401ing every
# cookie-only request. Runtime rendering is also the only way the Valkey
# password, the CORS/session origins and the backend hosts can differ per
# environment from one image. Baking the secret in with --build-arg would
# have "fixed" the first symptom by writing a live credential into an image
# layer, which is strictly worse.
COPY config/ /etc/krakend/

# The platform spec ships with the image; application specs are mounted at run
# time (SPEC_DIR) and merged with it by gen before KrakenD renders anything.
# Adding an application route is a new mounted file, never an image rebuild.
COPY endpoints.yaml /etc/krakend/endpoints.yaml
COPY --from=gen-builder /app/gen /usr/local/bin/gen
COPY docker/entrypoint.sh /usr/local/bin/edge-entrypoint.sh
RUN chmod 0755 /usr/local/bin/edge-entrypoint.sh /usr/local/bin/gen

# Fail the build on a broken template or settings file, exactly as
# `make check` does locally. This renders with no env set, which is fine:
# the check validates structure, and the values that must come from the
# environment are supplied at run time.
RUN FC_ENABLE=1 \
    FC_SETTINGS="/etc/krakend/settings" \
    krakend check -d -t -c "/etc/krakend/krakend.tmpl"

ENV FC_ENABLE=1 \
    FC_SETTINGS=/etc/krakend/settings

EXPOSE 8080 8443

# Required at run time (no defaults, by design): INTERNAL_SHARED_SECRET and,
# wherever Valkey is password-protected, VALKEY_PASSWORD.
#
# An entrypoint and not the stock CMD, because KrakenD fails OPEN on a plugin it
# cannot load: with the .so missing or built for another toolchain it logs
# "No plugins registered" at DEBUG level and serves every route with no JWT
# check and no session resolution (measured, see scripts/check-plugins-loaded.sh).
# That gate reads the boot log of an edge that is already serving. The
# entrypoint runs `krakend test-plugin` on every expected .so first and exits
# before `krakend run` if any of them cannot load, then merges the mounted
# application specs (docs/loading-application-routes.md). It ends by exec'ing
# the stock docker-entrypoint.sh, which still drops to uid 1000. Extra
# arguments are appended to `krakend run`.
ENTRYPOINT ["/usr/local/bin/edge-entrypoint.sh"]
