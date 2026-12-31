package main

import (
	"errors"
	"fmt"
	"strings"
)

// NamedSpec is one route spec file: the platform's endpoints.yaml or an
// application's own catalogue. Name is what every violation is reported against.
type NamedSpec struct {
	Name string
	Raw  []byte
}

// GenerateSpecs merges several route specs under one set of rules and emits
// endpoints.json. Each file is decoded strictly and normalized with its own
// defaults. What the merge enforces:
//   - product and backend keys have one owning file, and an endpoint may only
//     use the product and backend its own file declares;
//   - a backend host_env has one owning file, so two files cannot route
//     through one variable;
//   - an application file cannot use a variable the platform reads for itself
//     (reservedHostEnv: AUTH_BFF_HOST, VALKEY_*, KEYCLOAK_*, ...).
//
// What it does not: host_default values are not compared. A default only
// applies while its variable is unset, so two files may name the same default
// host without either one controlling the other.
//
// The merged set then goes through Validate, which sees every route at once:
// duplicate exposed routes, prefix ownership, public globs over protected routes
// and overlapping role rules are cross-file problems.
func GenerateSpecs(specs []NamedSpec, products []string) ([]byte, error) {
	merged, err := mergeSpecs(specs)
	if err != nil {
		return nil, err
	}
	if errs := Validate(merged); len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return render(merged, products)
}

// mergeSpecs decodes every file and folds it into one Spec. The merged Defaults
// stay empty: each file's defaults were already applied to its own endpoints.
func mergeSpecs(specs []NamedSpec) (Spec, error) {
	merged := Spec{Products: map[string]Product{}, Backends: map[string]Backend{}}
	own := owners{backend: map[string]string{}, hostEnv: map[string]string{}}
	var errs []error
	for _, ns := range specs {
		s, err := decodeStrict(ns.Raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", ns.Name, err))
			continue
		}
		errs = append(errs, checkOwnership(ns.Name, s)...)
		errs = append(errs, mergeProducts(&merged, ns.Name, s.Products)...)
		errs = append(errs, mergeBackends(&merged, own, specFile{name: ns.Name, spec: s})...)
		merged.Endpoints = append(merged.Endpoints, fileEndpoints(ns.Name, s)...)
	}
	return merged, errors.Join(errs...)
}

// checkOwnership rejects an endpoint whose product or backend is not declared
// in the same file.
func checkOwnership(name string, s Spec) []error {
	var errs []error
	for i, e := range s.Endpoints {
		where := fmt.Sprintf("%s endpoint[%d] %s %s", name, i, e.Method, e.Path)
		if _, ok := s.Products[e.Product]; e.Product != "" && !ok {
			errs = append(errs, fmt.Errorf("%s: product %q is not declared in this file", where, e.Product))
		}
		if b := effectiveBackend(s, e); b != "" {
			if _, ok := s.Backends[b]; !ok {
				errs = append(errs, fmt.Errorf("%s: backend %q is not declared in this file", where, b))
			}
		}
	}
	return errs
}

// mergeProducts adds a file's products; a name already owned by another file
// is two owners of one prefix.
func mergeProducts(merged *Spec, name string, products map[string]Product) []error {
	var errs []error
	for key, p := range products {
		if prev, dup := merged.Products[key]; dup {
			errs = append(errs, fmt.Errorf("%s: product %q is already declared in %s", name, key, prev.Origin))
			continue
		}
		p.Origin = name
		merged.Products[key] = p
	}
	return errs
}

// owners records which file claimed each backend key and each host_env.
type owners struct {
	backend, hostEnv map[string]string
}

// specFile is one decoded spec and the file name it is reported against.
type specFile struct {
	name string
	spec Spec
}

// isPlatform reports whether the file declares the platform product; only that
// file may read the platform's own variables.
func (f specFile) isPlatform() bool {
	_, ok := f.spec.Products[platformProduct]
	return ok
}

// mergeBackends adds a file's backends; a key already owned by another file
// would silently override that file's host, and so would a host_env another
// file already reads.
func mergeBackends(merged *Spec, own owners, f specFile) []error {
	var errs []error
	for key, b := range f.spec.Backends {
		if prev, dup := own.backend[key]; dup {
			errs = append(errs, fmt.Errorf("%s: backend %q is already declared in %s", f.name, key, prev))
			continue
		}
		if err := claimHostEnv(own, f, key, b.HostEnv); err != nil {
			errs = append(errs, err)
			continue
		}
		own.backend[key] = f.name
		merged.Backends[key] = b
	}
	return errs
}

// claimHostEnv records f as the owner of env, refusing a variable another file
// owns or, for an application file, one the platform reads for itself.
func claimHostEnv(own owners, f specFile, key, env string) error {
	if !f.isPlatform() && isReservedHostEnv(env) {
		return fmt.Errorf("%s: backend %q: host_env %q is reserved for the platform; the edge reads it "+
			"for itself", f.name, key, env)
	}
	if prev, dup := own.hostEnv[env]; dup && prev != f.name {
		return fmt.Errorf("%s: backend %q: host_env %q is already claimed by %s", f.name, key, env, prev)
	}
	if env != "" {
		own.hostEnv[env] = f.name
	}
	return nil
}

// reservedHostEnv lists the variables the edge reads for itself: every literal
// env name in config/krakend.tmpl, docker/entrypoint.sh and docker-compose.yml,
// plus the platform backend's host. An application backend naming one would
// hand the router a secret or a platform host as its upstream.
// TestReservedHostEnv_CoversTemplateEnv keeps it in sync with those files.
var reservedHostEnv = map[string]bool{
	"AUTH_BFF_HOST": true, "INTERNAL_SHARED_SECRET": true, "KEYCLOAK_ISSUER": true, "KEYCLOAK_JWKS_URL": true,
	"SESSION_KEY_PREFIX": true, "ACCEPT_LANGUAGE_ENABLED": true, "CORS_ALLOW_ORIGINS": true,
	"GATEWAY_TIMEOUT_ENABLED": true, "GATEWAY_TIMEOUT_MIN_ELAPSED": true, "HSTS_SECONDS": true,
	"LOG_LEVEL": true, "SECURITY_HEADERS_ENABLED": true, "TRACE_CONTEXT_ENABLED": true,
	"PLATFORM_SPEC": true, "SPEC_DIR": true, "PRODUCTS": true, "SETTINGS": true, "BAKED_SETTINGS": true,
	"PLUGIN_DIR": true,
}

// reservedHostEnvPrefixes cover variable families the platform owns whole.
var reservedHostEnvPrefixes = []string{"VALKEY_", "JWT_", "SESSION_", "EDGE_", "KEYCLOAK_", "AUTH_BFF_", "FC_"}

func isReservedHostEnv(env string) bool {
	if reservedHostEnv[env] {
		return true
	}
	for _, p := range reservedHostEnvPrefixes {
		if strings.HasPrefix(env, p) {
			return true
		}
	}
	return false
}

// fileEndpoints applies the file's own defaults and records where each endpoint
// came from.
func fileEndpoints(name string, s Spec) []Endpoint {
	out := make([]Endpoint, len(s.Endpoints))
	for i, e := range s.Endpoints {
		e = withDefaults(e, s.Defaults)
		e.Origin = fmt.Sprintf("%s endpoint[%d]", name, i)
		out[i] = e
	}
	return out
}
