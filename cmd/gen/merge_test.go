package main

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

const platformSpec = `
products:
  platform: {prefix: "", backend: core}
backends:
  core: {host_default: "http://host.docker.internal:9001", host_env: CORE_HOST}
defaults: {output_encoding: no-op, encoding: no-op, timeout: null}
endpoints:
  - path: /auth/session
    method: GET
    product: platform
    auth: public
    input_headers: [Accept, Cookie]
`

const acmeSpec = `
products:
  acme: {prefix: /api, backend: acme_svc}
backends:
  acme_svc: {host_default: "http://host.docker.internal:9002", host_env: ACME_HOST}
endpoints:
  - path: /acme/whoami
    url_pattern: /whoami
    method: GET
    product: acme
    auth: public
    input_headers: [Accept]
`

func mergeErr(t *testing.T, specs []NamedSpec, want ...string) {
	t.Helper()
	_, err := GenerateSpecs(specs, nil)
	if err == nil {
		t.Fatalf("want an error containing %q, got nil", want)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Fatalf("want an error containing %q, got %v", w, err)
		}
	}
}

func decodeOutput(t *testing.T, j []byte) []map[string]any {
	t.Helper()
	var doc struct {
		Endpoints []map[string]any `json:"endpoints"`
	}
	if err := json.Unmarshal(j, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return doc.Endpoints
}

func TestMerge_DuplicateProduct(t *testing.T) {
	globex := strings.Replace(acmeSpec, "acme_svc: {", "globex_svc: {", 1)
	globex = strings.Replace(globex, "/acme/whoami", "/globex/whoami", 1)
	globex = strings.Replace(globex, "backend: acme_svc}", "backend: globex_svc}", 1)
	mergeErr(t, []NamedSpec{{"acme.yaml", []byte(acmeSpec)}, {"globex.yaml", []byte(globex)}},
		`product "acme"`, "acme.yaml", "globex.yaml")
}

func TestMerge_DuplicateBackend(t *testing.T) {
	globex := `
products:
  globex: {prefix: /api, backend: acme_svc}
backends:
  acme_svc: {host_default: "http://host.docker.internal:9003", host_env: GLOBEX_HOST}
endpoints:
  - {path: /globex/whoami, method: GET, product: globex, auth: public, input_headers: [Accept]}
`
	mergeErr(t, []NamedSpec{{"acme.yaml", []byte(acmeSpec)}, {"globex.yaml", []byte(globex)}},
		`backend "acme_svc"`, "acme.yaml", "globex.yaml")
}

func TestMerge_ForeignProduct(t *testing.T) {
	globex := `
backends:
  globex_svc: {host_default: "http://host.docker.internal:9003", host_env: GLOBEX_HOST}
endpoints:
  - {path: /acme/extra, method: GET, product: acme, backend: globex_svc, auth: public, input_headers: [Accept]}
`
	mergeErr(t, []NamedSpec{{"acme.yaml", []byte(acmeSpec)}, {"globex.yaml", []byte(globex)}},
		"globex.yaml", `product "acme" is not declared in this file`)
}

func TestMerge_ForeignBackend(t *testing.T) {
	globex := `
products:
  globex: {prefix: /api, backend: acme_svc}
endpoints:
  - {path: /globex/whoami, method: GET, product: globex, auth: public, input_headers: [Accept]}
`
	mergeErr(t, []NamedSpec{{"acme.yaml", []byte(acmeSpec)}, {"globex.yaml", []byte(globex)}},
		"globex.yaml", `backend "acme_svc" is not declared in this file`)
}

func TestMerge_DuplicateExposedRoute(t *testing.T) {
	globex := `
products:
  globex: {prefix: /api/acme, backend: globex_svc}
backends:
  globex_svc: {host_default: "http://host.docker.internal:9003", host_env: GLOBEX_HOST}
endpoints:
  - {path: /whoami, method: GET, product: globex, auth: public, input_headers: [Accept]}
`
	mergeErr(t, []NamedSpec{{"acme.yaml", []byte(acmeSpec)}, {"globex.yaml", []byte(globex)}},
		"duplicate endpoint", "acme.yaml", "globex.yaml")
}

func TestMerge_PerFileDefaults(t *testing.T) {
	j, err := GenerateSpecs([]NamedSpec{{"platform.yaml", []byte(platformSpec)}, {"acme.yaml", []byte(acmeSpec)}}, nil)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	eps := decodeOutput(t, j)
	if len(eps) != 2 {
		t.Fatalf("want 2 endpoints, got %d", len(eps))
	}
	if eps[0]["output_encoding"] != "no-op" {
		t.Errorf("platform endpoint lost its file's default: %v", eps[0]["output_encoding"])
	}
	if eps[1]["output_encoding"] != "" {
		t.Errorf("acme endpoint borrowed another file's default: %v", eps[1]["output_encoding"])
	}
	if eps[1]["path"] != "/api/acme/whoami" || eps[1]["url_pattern"] != "/whoami" {
		t.Errorf("acme route: path=%v url_pattern=%v", eps[1]["path"], eps[1]["url_pattern"])
	}
}

func TestMerge_ProductsFilterAfterMerge(t *testing.T) {
	specs := []NamedSpec{{"platform.yaml", []byte(platformSpec)}, {"acme.yaml", []byte(acmeSpec)}}
	j, err := GenerateSpecs(specs, []string{"platform"})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	eps := decodeOutput(t, j)
	if len(eps) != 1 || eps[0]["path"] != "/auth/session" {
		t.Fatalf("want only the platform route, got %v", eps)
	}
	if _, err := GenerateSpecs(specs, []string{"ghost"}); err == nil {
		t.Fatal("want an error for an unknown product, got nil")
	}
}

// globexSpec is a second application file whose backend reads hostEnv.
func globexSpec(hostEnv string) string {
	return `
products:
  globex: {prefix: /globex, backend: globex_svc}
backends:
  globex_svc: {host_default: "http://host.docker.internal:9003", host_env: ` + hostEnv + `}
endpoints:
  - {path: /whoami, method: GET, product: globex, auth: public, input_headers: [Accept]}
`
}

// WR-02 / T-27-04: two backend keys on one variable means whoever sets it
// routes both files' traffic, so the second file to claim it is refused.
func TestMerge_HostEnvClaimedByAnotherFile(t *testing.T) {
	mergeErr(t, []NamedSpec{{"acme.yaml", []byte(acmeSpec)}, {"globex.yaml", []byte(globexSpec("ACME_HOST"))}},
		`globex.yaml: backend "globex_svc": host_env "ACME_HOST" is already claimed by acme.yaml`)
}

func TestMerge_AppBackendCannotUsePlatformEnv(t *testing.T) {
	for _, env := range []string{"AUTH_BFF_HOST", "VALKEY_PASSWORD", "INTERNAL_SHARED_SECRET", "KEYCLOAK_JWKS_URL"} {
		mergeErr(t, []NamedSpec{{"platform.yaml", []byte(platformSpec)}, {"globex.yaml", []byte(globexSpec(env))}},
			`globex.yaml: backend "globex_svc": host_env "`+env+`" is reserved for the platform`)
	}
}

func TestMerge_PlatformFileMayUseAuthBffHost(t *testing.T) {
	if _, err := GenerateSpecs([]NamedSpec{readSpec(t, "../../endpoints.yaml")}, nil); err != nil {
		t.Fatalf("the platform spec must merge on its own, got %v", err)
	}
}

// Every variable the edge reads for itself is off limits as an application's
// host_env: the template would hand its value to the router as a backend host.
func TestReservedHostEnv_CoversTemplateEnv(t *testing.T) {
	sources := map[string]*regexp.Regexp{
		"../../config/krakend.tmpl":  regexp.MustCompile(`env "([A-Z][A-Z0-9_]*)"`),
		"../../docker/entrypoint.sh": regexp.MustCompile(`\$\{?([A-Z][A-Z0-9_]*)`),
		"../../docker-compose.yml":   regexp.MustCompile(`(?m)^\s*- ([A-Z][A-Z0-9_]*)=`),
	}
	for path, re := range sources {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
			if !isReservedHostEnv(m[1]) {
				t.Errorf("%s reads %s, which reservedHostEnv does not cover", path, m[1])
			}
		}
	}
	if len(reservedHostEnv) == 0 {
		t.Fatal("reservedHostEnv is empty")
	}
}
