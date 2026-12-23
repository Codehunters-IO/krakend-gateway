# Loading application routes at startup

The image ships the platform's own routes (`endpoints.yaml`, baked in at
`/etc/krakend/endpoints.yaml`). An application's routes are **not** built into
the image: the application keeps its route spec in its own repository, the
deployment mounts it, and the edge merges it at startup. Adding or changing an
application route is a restart with a new file, never an image rebuild.

## How a deployment mounts its spec

```yaml
# The deployment's compose file (not this repository's docker-compose.yml)
services:
  edge:
    image: codehunters-gw-krakend:<tag>
    volumes:
      - ./myapp-gw-kraken:/etc/krakend/apps:ro    # holds endpoints.myapp.yaml
      - ./certs:/etc/krakend/certs:ro
    environment:
      - SPEC_DIR=/etc/krakend/apps
      - PRODUCTS=platform,myapp
      - MYAPP_SVC_HOST=http://myapp-svc:8080       # the spec's backends.<name>.host_env
      - INTERNAL_SHARED_SECRET=${INTERNAL_SHARED_SECRET:?}
      - SESSION_KEY_PREFIX=myrealm:v1:             # must equal auth-bff's prefix
```

| Variable | Effect |
|----------|--------|
| `SPEC_DIR` | Every `*.yaml` in it is merged after the platform spec, in file-name order. Unset means platform routes only. Set to a missing or empty directory, the container exits: that is a mount that went wrong, not a deployment with no routes. |
| `PRODUCTS` | Comma-separated product names to serve (`platform,myapp`). Empty serves every product found. |
| `SESSION_KEY_PREFIX` | The Valkey key prefix session-resolver reads (`{prefix}session:{sid}`). It must equal auth-bff's own prefix byte for byte, or every cookie request is a session miss. Empty keeps `config/settings/session.json`. |
| `EDGE_PLUGINS` | The plugins the pre-flight requires. Leave it unset; the default is all five. |

Each backend in a mounted spec names the variable that carries its host
(`host_env`) and a `host_default`. Pass that variable in the deployment.

## What happens at startup

`docker/entrypoint.sh` runs before KrakenD and exits 1, printing `edge: <cause>`,
on the first failure:

1. **Plugin pre-flight.** `krakend test-plugin -s` loads every expected `.so`.
   KrakenD on its own fails open here: with a plugin missing or built by another
   Go toolchain it logs `No plugins registered` at DEBUG level and serves every
   route with no JWT check. A plugin that cannot load stops the container
   before it listens.
2. **Secret.** An empty `INTERNAL_SHARED_SECRET` stops the container unless
   `SESSION_ENABLED=false`, because session-resolver refuses an empty secret
   and KrakenD would then serve without it.
3. **Merge and validation.** `gen` merges the platform spec with `SPEC_DIR`,
   filters by `PRODUCTS`, validates, and writes the merged `endpoints.json` to
   `/tmp/settings`. Any violation stops the container. The edge never serves a
   partly loaded catalogue.

Only then does it exec the stock `docker-entrypoint.sh krakend run`, which drops
to uid 1000.

## The rules a mounted spec must pass

The same rules `make gen` applies to the platform spec, plus the ones that only
make sense across files:

- **Strict decoding.** Unknown keys fail, at the top level and on endpoints.
  `x-*` top-level keys are allowed for YAML anchors. In particular `cache_ttl`,
  `extra_config` and `httpcache` are rejected: the edge does not cache
  application responses.
- **Ownership.** An endpoint can only use a product and a backend declared in
  its own file. A file cannot add routes to the platform or to another
  application.
- **No collisions.** Two files cannot declare the same product, the same
  backend or the same method and exposed path.
- **Headers.** `*` is never allowed in `input_headers`, and protected routes of
  any product other than `platform` cannot forward `Cookie`: the session id is a
  bearer credential that no service needs.
- **`no_edge_cache` products.** Every endpoint must use `output_encoding: no-op`,
  so KrakenD never adds its own `Cache-Control` to the response.
- **Role rules.** A protected endpoint declares `roles` (a dotted claim and at
  least one role) or an explicit `roles_waiver`, and two role rules on the
  merged set cannot overlap, because jwt-headers would union them.

Check a spec before deploying it, without starting anything:

```bash
cd cmd/gen && go run . -check -spec ../../endpoints.yaml -spec /path/to/endpoints.myapp.yaml
```

or, against the image that will serve it:

```bash
docker run --rm -v "$PWD:/specs:ro" --entrypoint gen codehunters-gw-krakend \
  -check -spec /etc/krakend/endpoints.yaml -spec-dir /specs
```

## How CI covers this

CI cannot see any application repository, so `cmd/gen/testdata/sample.app.yaml`
stands in for one: a prefixed product, explicit backend paths,
`no_edge_cache` and an `x-` anchor.

- `make gen-sample` merges it with the platform spec through `gen -check`.
- `make plugins-fail-closed` starts the built image with the sample mounted as
  `SPEC_DIR`, once with `jwt-headers.so` missing and once with it replaced by
  garbage. It asserts the container exits non-zero, the plugins-loaded gate
  fails, and a stub backend behind the sample's route recorded zero requests.
  A positive control with the intact image proves the negatives cannot pass
  vacuously.

## This repository's docker-compose.yml

The local compose runs the stock `krakend` image with `./config` and
`./plugins/build` mounted, not the built image, so it never runs this
entrypoint. `SPEC_DIR` and `PRODUCTS` are passed there only so the variable list
stays the same everywhere; locally, `make gen PRODUCTS=...` is what selects the
products.
