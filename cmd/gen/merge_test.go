package main

import (
	"encoding/json"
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
  globex: {prefix: "", backend: globex_svc}
backends:
  globex_svc: {host_default: "http://host.docker.internal:9003", host_env: GLOBEX_HOST}
endpoints:
  - {path: /api/acme/whoami, method: GET, product: globex, auth: public, input_headers: [Accept]}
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
