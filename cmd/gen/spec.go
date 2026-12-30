package main

import (
	"bytes"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Backend maps a logical key to a default host and the envvar that overrides it.
type Backend struct {
	HostDefault string `yaml:"host_default" json:"host_default"`
	HostEnv     string `yaml:"host_env" json:"host_env"`
}

// Product groups endpoints that belong to one application. Prefix is prepended to
// the exposed path only, never to url_pattern, so the backend never sees it.
// Backend is the default for the product's endpoints; an endpoint may override it.
// NoEdgeCache marks a product whose responses must never be cacheable at the
// edge; Validate then requires every endpoint of it to be output_encoding no-op.
type Product struct {
	Prefix      string `yaml:"prefix"`
	Backend     string `yaml:"backend"`
	NoEdgeCache bool   `yaml:"no_edge_cache"`
	// Origin names the spec file that declared the product; set by the merge.
	Origin string `yaml:"-"`
}

// Defaults are applied to endpoints that omit the corresponding field.
type Defaults struct {
	OutputEncoding string `yaml:"output_encoding"`
	Encoding       string `yaml:"encoding"`
	Timeout        string `yaml:"timeout"`
}

// RateLimit is an optional per-endpoint qos/ratelimit/router config.
type RateLimit struct {
	MaxRate       float64 `yaml:"max_rate" json:"max_rate"`
	ClientMaxRate float64 `yaml:"client_max_rate" json:"client_max_rate"`
	Strategy      string  `yaml:"strategy" json:"strategy"`
}

// RoleRule is the optional per-endpoint authorization decision. Claim is a
// dot-notation claim path; empty inherits the plugin's global roles_claim.
// AnyOf is satisfied when the token holds at least one of the listed roles --
// the gate is coarse on purpose, one decision per application surface.
type RoleRule struct {
	Claim string   `yaml:"claim" json:"claim"`
	AnyOf []string `yaml:"any_of" json:"any_of"`
}

// Endpoint is one route. Fields with json:"-" are consumed during normalize
// and not emitted; the rest are emitted into endpoints.json in this order.
type Endpoint struct {
	Path                string `yaml:"path" json:"path"`
	Method              string `yaml:"method" json:"method"`
	Backend             string `yaml:"backend" json:"-"`
	Product             string `yaml:"product" json:"-"`
	Auth                string `yaml:"auth" json:"auth"`
	URLPattern          string `yaml:"url_pattern" json:"url_pattern"`
	OutputEncoding      string `yaml:"output_encoding" json:"output_encoding"`
	Encoding            string `yaml:"encoding" json:"encoding"`
	HostEnv             string `yaml:"-" json:"host_env"`
	HostDefault         string `yaml:"-" json:"host_default"`
	DisableHostSanitize bool   `yaml:"disable_host_sanitize" json:"disable_host_sanitize"`
	// RedirectPassthrough attaches the krakend-redirect-passthrough http-client
	// plugin to the backend. lura's default client follows up to 10 redirects,
	// and KrakenD CE ignores the Enterprise-only "do not follow" client option,
	// so an OIDC hop that answers 302 + Location + Set-Cookie would otherwise be
	// followed inside the edge and never reach the browser.
	RedirectPassthrough bool       `yaml:"redirect_passthrough" json:"redirect_passthrough"`
	InputHeaders        []string   `yaml:"input_headers" json:"input_headers"`
	InputQueryStrings   []string   `yaml:"input_query_strings" json:"input_query_strings"`
	Timeout             string     `yaml:"timeout" json:"timeout"`
	RateLimit           *RateLimit `yaml:"rate_limit" json:"rate_limit"`
	Roles               *RoleRule  `yaml:"roles" json:"roles"`
	RolesWaiver         string     `yaml:"roles_waiver" json:"-"`
	// Origin locates the endpoint in its spec file ("app.yaml endpoint[2]") so a
	// violation in a merged set names the file to fix; set by the merge.
	Origin string `yaml:"-" json:"-"`
}

// Spec is the full endpoints.yaml document. Extensions collects every top-level
// key the struct does not name; decodeStrict accepts only x-* keys there (anchor
// scaffolding such as x-header-sets) and rejects anything else.
type Spec struct {
	Extensions map[string]any     `yaml:",inline"`
	Products   map[string]Product `yaml:"products"`
	Backends   map[string]Backend `yaml:"backends"`
	Defaults   Defaults           `yaml:"defaults"`
	Endpoints  []Endpoint         `yaml:"endpoints"`
}

// decodeStrict decodes a route spec and fails on any key it does not know.
// A plain yaml.Unmarshal accepted `cache_ttl: 60s` on an endpoint with no error
// (probed 2026-12-23): an edge-cache setting that reads as applied while the
// generator dropped it. KnownFields turns that into a build failure; the inline
// Extensions map is the one escape hatch, and only for x-* keys.
func decodeStrict(raw []byte) (Spec, error) {
	var s Spec
	d := yaml.NewDecoder(bytes.NewReader(raw))
	d.KnownFields(true)
	if err := d.Decode(&s); err != nil {
		return Spec{}, err
	}
	for k := range s.Extensions {
		if !strings.HasPrefix(k, "x-") {
			return Spec{}, fmt.Errorf("unknown top-level key %q", k)
		}
	}
	return s, nil
}
