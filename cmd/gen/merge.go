package main

import (
	"errors"
	"fmt"
)

// NamedSpec is one route spec file: the platform's endpoints.yaml or an
// application's own catalogue. Name is what every violation is reported against.
type NamedSpec struct {
	Name string
	Raw  []byte
}

// GenerateSpecs merges several route specs under one set of rules and emits
// endpoints.json. Each file is decoded strictly and normalized with its own
// defaults; ownership is per file (an endpoint may only use the product and
// backend its own file declares), so one spec cannot attach routes to another
// team's product or override another team's host. The merged set then goes
// through Validate, which sees every route at once: duplicate exposed routes and
// overlapping role rules are cross-file problems.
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
	backendOwner := map[string]string{}
	var errs []error
	for _, ns := range specs {
		s, err := decodeStrict(ns.Raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", ns.Name, err))
			continue
		}
		errs = append(errs, checkOwnership(ns.Name, s)...)
		errs = append(errs, mergeProducts(&merged, ns.Name, s.Products)...)
		errs = append(errs, mergeBackends(&merged, backendOwner, ns.Name, s.Backends)...)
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

// mergeBackends adds a file's backends; a key already owned by another file
// would silently override that file's host.
func mergeBackends(merged *Spec, owner map[string]string, name string, backends map[string]Backend) []error {
	var errs []error
	for key, b := range backends {
		if prev, dup := owner[key]; dup {
			errs = append(errs, fmt.Errorf("%s: backend %q is already declared in %s", name, key, prev))
			continue
		}
		owner[key] = name
		merged.Backends[key] = b
	}
	return errs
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
