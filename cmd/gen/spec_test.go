package main

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestParseSampleYAML(t *testing.T) {
	raw, err := os.ReadFile("testdata/sample.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec Spec
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(spec.Endpoints) != 4 {
		t.Fatalf("endpoints: got %d want 4", len(spec.Endpoints))
	}
	if spec.Endpoints[0].Path != "/api/ping" {
		t.Errorf("path: got %q", spec.Endpoints[0].Path)
	}
	if !spec.Endpoints[2].DisableHostSanitize || spec.Endpoints[2].Timeout != "3600s" {
		t.Errorf("sse endpoint: sanitize=%v timeout=%q",
			spec.Endpoints[2].DisableHostSanitize, spec.Endpoints[2].Timeout)
	}
	b, ok := spec.Backends["forgeos"]
	if !ok || b.HostEnv != "FORGEOS_HOST" {
		t.Errorf("backend forgeos: got %+v ok=%v", b, ok)
	}
}

const strictEndpointHead = `
backends:
  b: {host_default: "http://host.docker.internal:9999", host_env: B_HOST}
endpoints:
  - path: /api/ping
    method: GET
    backend: b
    auth: public
    input_headers: [Accept]
`

func TestDecode_UnknownEndpointKeyRejected(t *testing.T) {
	_, err := decodeStrict([]byte(strictEndpointHead + "    cache_ttl: 60s\n"))
	if err == nil || !strings.Contains(err.Error(), "cache_ttl") {
		t.Fatalf("want an error naming cache_ttl, got %v", err)
	}
}

func TestDecode_HttpcacheRejected(t *testing.T) {
	_, err := decodeStrict([]byte(strictEndpointHead + "    extra_config: {qos/http-cache: {}}\n"))
	if err == nil || !strings.Contains(err.Error(), "extra_config") {
		t.Fatalf("want an error naming extra_config, got %v", err)
	}
}

func TestDecode_UnknownTopLevelKeyRejected(t *testing.T) {
	_, err := decodeStrict([]byte(strictEndpointHead + "cache: {ttl: 60s}\n"))
	if err == nil || !strings.Contains(err.Error(), `unknown top-level key "cache"`) {
		t.Fatalf("want unknown top-level key \"cache\", got %v", err)
	}
}

func TestDecode_XAnchorsAccepted(t *testing.T) {
	raw, err := os.ReadFile("../../endpoints.yaml")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := decodeStrict(raw)
	if err != nil {
		t.Fatalf("strict decode of endpoints.yaml: %v", err)
	}
	if len(spec.Endpoints) == 0 || len(spec.Endpoints[0].InputHeaders) == 0 {
		t.Fatalf("x-header-sets anchors not resolved: %+v", spec.Endpoints)
	}
	if _, ok := spec.Extensions["x-header-sets"]; !ok {
		t.Errorf("x-header-sets not kept as an extension: %v", spec.Extensions)
	}
}

func TestDecode_NoEdgeCacheFlag(t *testing.T) {
	raw := "products: {app: {prefix: /api, backend: b, no_edge_cache: true}}\n" + strictEndpointHead
	spec, err := decodeStrict([]byte(raw))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !spec.Products["app"].NoEdgeCache {
		t.Errorf("no_edge_cache not set: %+v", spec.Products["app"])
	}
}

func TestDecodeStrict_AcceptsRedirectPassthrough(t *testing.T) {
	spec, err := decodeStrict([]byte(strictEndpointHead + "    redirect_passthrough: true\n"))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !spec.Endpoints[0].RedirectPassthrough {
		t.Errorf("redirect_passthrough not set: %+v", spec.Endpoints[0])
	}
}
