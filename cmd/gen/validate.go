package main

import (
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
)

// claimPath accepts a dotted claim path of at least two segments:
// "resource_access.forgeos-api.roles" passes, a bare "roles" does not. Client
// ids carry hyphens, so they are legal after the first separator.
var claimPath = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z0-9_-]+)+$`)

var validMethods = map[string]bool{
	"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true,
}

// validPrefix accepts "" or a path starting with "/" and not ending in one.
// A trailing slash would concatenate into "//api/...", a route that looks
// reachable in the config and is not the one anybody meant.
func validPrefix(p string) bool {
	if p == "" {
		return true
	}
	return strings.HasPrefix(p, "/") && !strings.HasSuffix(p, "/")
}

// Validate returns one error per rule violation. Empty slice means the spec is valid.
func Validate(spec Spec) []error {
	var errs []error
	for name, p := range spec.Products {
		if !validPrefix(p.Prefix) {
			errs = append(errs, fmt.Errorf("%sproduct[%s]: invalid prefix %q", originPrefix(p.Origin), name, p.Prefix))
		}
	}
	errs = append(errs, checkPrefixOwnership(spec)...)
	seen := map[string]string{}
	for i, e := range spec.Endpoints {
		where := fmt.Sprintf("endpoint[%d] %s %s", i, e.Method, e.Path)
		if e.Origin != "" {
			where = fmt.Sprintf("%s %s %s", e.Origin, e.Method, e.Path)
		}
		if e.Path == "" || !strings.HasPrefix(e.Path, "/") {
			errs = append(errs, fmt.Errorf("%s: invalid path", where))
		}
		if !validMethods[e.Method] {
			errs = append(errs, fmt.Errorf("%s: unknown method %q", where, e.Method))
		}
		if len(spec.Products) > 0 {
			if e.Product == "" {
				errs = append(errs, fmt.Errorf("%s: product required", where))
			} else if _, ok := spec.Products[e.Product]; !ok {
				errs = append(errs, fmt.Errorf("%s: product %q not declared", where, e.Product))
			}
		}
		if b := effectiveBackend(spec, e); b == "" {
			errs = append(errs, fmt.Errorf("%s: backend not resolvable", where))
		} else if _, ok := spec.Backends[b]; !ok {
			errs = append(errs, fmt.Errorf("%s: backend %q not declared", where, b))
		}
		if len(e.InputHeaders) == 0 {
			errs = append(errs, fmt.Errorf("%s: input_headers required", where))
		}
		errs = append(errs, checkInputHeaders(where, e)...)
		if p := spec.Products[e.Product]; p.NoEdgeCache && effectiveOutputEncoding(spec, e) != "no-op" {
			// lura sets Cache-Control: public, max-age=<cache_ttl> on a response only
			// when it carries decoded data; a no-op endpoint never does, so no-op is
			// the one encoding that cannot be cached at the edge whatever service
			// cache_ttl says.
			errs = append(errs, fmt.Errorf("%s: product %q is no_edge_cache, so output_encoding must be "+
				"no-op (got %q): decoded responses get an edge Cache-Control", where, e.Product,
				effectiveOutputEncoding(spec, e)))
		}
		if e.RedirectPassthrough && effectiveOutputEncoding(spec, e) != "no-op" {
			errs = append(errs, fmt.Errorf("%s: redirect_passthrough needs output_encoding no-op; a "+
				"decoded endpoint turns the backend 3xx into an error", where))
		}
		if e.Auth != "public" && e.Auth != "protected" {
			errs = append(errs, fmt.Errorf("%s: invalid auth %q", where, e.Auth))
		}
		if e.Auth == "protected" && e.Roles == nil && e.RolesWaiver == "" {
			errs = append(errs, fmt.Errorf("%s: protected endpoint needs roles or roles_waiver; without one "+
				"any token the realm signs gets through", where))
		}
		if e.Roles != nil && e.RolesWaiver != "" {
			errs = append(errs, fmt.Errorf("%s: roles and roles_waiver are mutually exclusive", where))
		}
		if e.Auth == "public" && (e.Roles != nil || e.RolesWaiver != "") {
			errs = append(errs, fmt.Errorf("%s: public endpoints take neither roles nor roles_waiver", where))
		}
		if e.Roles != nil {
			if len(e.Roles.AnyOf) == 0 {
				errs = append(errs, fmt.Errorf("%s: roles.any_of must list at least one role", where))
			}
			if e.Roles.Claim != "" && !claimPath.MatchString(e.Roles.Claim) {
				errs = append(errs, fmt.Errorf("%s: roles.claim %q is not a dotted claim path", where, e.Roles.Claim))
			}
			// An omitted claim falls back to the plugin's roles_claim, which is
			// realm_access.roles: a realm role, global by construction, held by
			// everyone in a default realm. A rule that asks for one gates
			// nothing while the diff reads as "authorization added".
			if e.Auth == "protected" && e.Roles.Claim == "" {
				errs = append(errs, fmt.Errorf("%s: roles.claim is required on a protected endpoint "+
					"— an omitted claim falls back to the realm roles claim, which gates nothing", where))
			}
			// Keycloak permits dots in a clientId, and the plugin splits the
			// claim path on dots with no escape, so resource_access.my.app.roles
			// is walked as five nested maps and denies every request with a
			// config that every validator calls correct.
			if strings.HasPrefix(e.Roles.Claim, "resource_access.") && strings.Count(e.Roles.Claim, ".") != 2 {
				errs = append(errs, fmt.Errorf("%s: roles.claim %q names a client id containing a dot; "+
					"the claim path is split on dots with no escape, so this resolves to nothing and "+
					"denies every request", where, e.Roles.Claim))
			}
		}
		// Key on the EXPOSED path (exposedPath, shared with Normalize). Two products
		// can each declare /api/ping as long as their prefixes differ; with equal
		// prefixes it is a real collision, and KrakenD would silently serve whichever
		// endpoint it saw first.
		key := e.Method + " " + exposedPath(spec, e)
		if first, dup := seen[key]; dup {
			errs = append(errs, fmt.Errorf("%s: duplicate endpoint (first declared at %s)", where, first))
		} else {
			seen[key] = where
		}
	}
	errs = append(errs, checkPublicGlobOverlap(spec)...)
	return append(errs, checkRoleOverlap(spec)...)
}

// platformProduct is the one product allowed the empty prefix: the platform's
// own surface (/auth/...) lives at the root.
const platformProduct = "platform"

// checkPrefixOwnership gives every application product its own namespace
// (27-REVIEW WR-02, T-27-04). An empty prefix shares the platform's root and a
// shared prefix shares another application's, which is where a crafted public
// route starts exempting someone else's protected one.
func checkPrefixOwnership(spec Spec) []error {
	names := make([]string, 0, len(spec.Products))
	for name := range spec.Products {
		names = append(names, name)
	}
	sort.Strings(names)
	var errs []error
	owner := map[string]string{}
	for _, name := range names {
		p := spec.Products[name]
		if name == platformProduct {
			continue
		}
		if p.Prefix == "" {
			errs = append(errs, fmt.Errorf("%sproduct[%s]: a non-platform product needs a non-empty prefix",
				originPrefix(p.Origin), name))
			continue
		}
		if first, dup := owner[p.Prefix]; dup {
			errs = append(errs, fmt.Errorf("%sproduct[%s]: prefix %q is already used by product %q (%s)",
				originPrefix(p.Origin), name, p.Prefix, first, spec.Products[first].Origin))
			continue
		}
		owner[p.Prefix] = name
	}
	return errs
}

func originPrefix(origin string) string {
	if origin == "" {
		return ""
	}
	return origin + " "
}

// identityHeaders are the headers the jwt-headers plugin writes from the token:
// claims_to_headers plus ip_header_name in config/settings/jwt.json, lower-cased
// (TestIdentityHeaders_MatchJwtClaimsToHeaders keeps them in sync). The plugin
// writes them only on routes it does not skip, so on a public route whatever
// the caller sent would reach the backend looking like an edge assertion.
var identityHeaders = []string{"x-username", "x-user-roles", "x-user-id", "x-organization-id", "x-org-slug", "x-ip"}

// checkInputHeaders rejects header passthrough the edge cannot vouch for.
// "*" forwards every caller-controlled header, identity ones included, in any
// product. Cookie forwards the session id, which is a bearer credential: only
// the platform's own session flow reads it, on any route of any application.
func checkInputHeaders(where string, e Endpoint) []error {
	var errs []error
	for _, h := range e.InputHeaders {
		name := strings.TrimSpace(h)
		if name == "*" {
			errs = append(errs, fmt.Errorf("%s: input_headers must not contain \"*\"; list each header", where))
		}
		if strings.EqualFold(name, "Cookie") && e.Product != platformProduct {
			errs = append(errs, fmt.Errorf("%s: Cookie must not reach an application backend; the session "+
				"id is a bearer credential", where))
		}
		if e.Auth == "public" && isIdentityHeader(name) {
			errs = append(errs, fmt.Errorf("%s: public endpoint must not forward identity header %q; the "+
				"edge does not set it on a skipped route, so the caller does", where, name))
		}
	}
	return errs
}

func isIdentityHeader(name string) bool {
	for _, h := range identityHeaders {
		if strings.EqualFold(name, h) {
			return true
		}
	}
	return false
}

func effectiveOutputEncoding(spec Spec, e Endpoint) string {
	if e.OutputEncoding != "" {
		return e.OutputEncoding
	}
	return spec.Defaults.OutputEncoding
}

// roleVariant is one distinct rule as the plugin sees it: claim plus sorted roles.
type roleVariant struct {
	Claim string
	AnyOf string
}

var pathParam = regexp.MustCompile(`\{[^}]+\}`)

// checkRoleOverlap fails when two different role rules can match one request.
// The template collapses path parameters into globs (/api/x/{id} -> /api/x/*)
// and plugins/jwt-headers unions every rule whose glob matches, so any_of grants
// the MORE permissive of the two. It runs on the merged set inside the
// generator, where application specs are visible, and is what `make authz-check`
// invokes.
func checkRoleOverlap(spec Spec) []error {
	rules := roleRulesByGlob(spec)
	globs := make([]string, 0, len(rules))
	for g := range rules {
		globs = append(globs, g)
	}
	sort.Strings(globs)
	var errs []error
	for _, g := range globs {
		if len(rules[g]) > 1 {
			errs = append(errs, fmt.Errorf("%s: conflicting rules on one glob: %v; the plugin grants "+
				"the more permissive of them", g, sortedVariants(rules[g])))
		}
	}
	return append(errs, checkRoleSubsumption(globs, rules)...)
}

// roleRulesByGlob groups the distinct rules by the exposed glob they guard,
// prefix included, because that is the string the plugin matches.
func roleRulesByGlob(spec Spec) map[string]map[roleVariant]bool {
	rules := map[string]map[roleVariant]bool{}
	for _, e := range spec.Endpoints {
		if e.Roles == nil {
			continue
		}
		roles := append([]string(nil), e.Roles.AnyOf...)
		sort.Strings(roles)
		glob := pathParam.ReplaceAllString(exposedPath(spec, e), "*")
		if rules[glob] == nil {
			rules[glob] = map[roleVariant]bool{}
		}
		rules[glob][roleVariant{Claim: e.Roles.Claim, AnyOf: strings.Join(roles, ",")}] = true
	}
	return rules
}

// checkRoleSubsumption catches a literal route and a globbed one that match the
// same request while declaring different rules: the same silent widening as a
// conflict on one glob, one step less visible.
func checkRoleSubsumption(globs []string, rules map[string]map[roleVariant]bool) []error {
	var errs []error
	for _, a := range globs {
		for _, b := range globs {
			if a == b || !strings.Contains(b, "*") {
				continue
			}
			if globMatches(b, a) && !reflect.DeepEqual(rules[a], rules[b]) {
				errs = append(errs, fmt.Errorf("%s: also matched by %s, which declares a different rule; "+
					"the union grants the more permissive of the two", a, b))
			}
		}
	}
	return errs
}

// globMatches reports whether pattern matches concrete segment by segment, "*"
// standing for exactly one segment.
func globMatches(pattern, concrete string) bool {
	p := strings.Split(strings.Trim(pattern, "/"), "/")
	c := strings.Split(strings.Trim(concrete, "/"), "/")
	if len(p) != len(c) {
		return false
	}
	for i := range p {
		if p[i] != "*" && p[i] != c[i] {
			return false
		}
	}
	return true
}

func sortedVariants(vs map[roleVariant]bool) []string {
	out := make([]string, 0, len(vs))
	for v := range vs {
		out = append(out, fmt.Sprintf("(%s %s)", v.Claim, v.AnyOf))
	}
	sort.Strings(out)
	return out
}

// compileSkipGlob compiles a derived skip path exactly as the plugins do:
// plugins/jwt-headers/main.go compilePattern and
// plugins/session-resolver/matchers.go compilePattern (identical today). A
// trailing "/*" becomes "(/.*)?", so it covers the bare path and every depth
// below it; any other "*" is one segment. Keep the three in step:
// TestCompileSkipGlob_MatchesPluginSemantics carries the plugin's own cases.
//
// The plugins' semantics are deliberately not changed to make "*" one segment
// everywhere: that would alter the runtime behaviour of every deployed spec.
// Refusing the overlapping spec here closes the gap without touching them.
func compileSkipGlob(glob string) *regexp.Regexp {
	rest := strings.HasSuffix(glob, "/*")
	if rest {
		glob = strings.TrimSuffix(glob, "/*")
	}
	parts := strings.Split(glob, "*")
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}
	expr := "^" + strings.Join(parts, "[^/]+")
	if rest {
		expr += "(/.*)?"
	}
	return regexp.MustCompile(expr + "$")
}

// routeRef is one endpoint as the overlap check sees it: the exposed path as
// declared, the skip glob the template would derive from it, a concrete probe
// path that the route serves, and where it was declared.
type routeRef struct {
	path, glob, probe, where string
	literal                  bool
}

func newRouteRef(spec Spec, e Endpoint) routeRef {
	path := exposedPath(spec, e)
	where := e.Origin
	if where == "" {
		where = e.Method + " " + e.Path
	}
	return routeRef{
		path:    path,
		glob:    pathParam.ReplaceAllString(path, "*"),
		probe:   pathParam.ReplaceAllString(path, "x"),
		where:   where,
		literal: !pathParam.MatchString(path),
	}
}

// checkPublicGlobOverlap fails when a public endpoint's derived skip path would
// switch off JWT and session checks for a protected route (27-REVIEW CR-02).
// Method is ignored on purpose: skip_paths are method-blind, so a public GET
// exempts a protected PUT on the same path. It also fails the other way round,
// when a protected template matches a public literal path, because that request
// leaves through the skip list whichever route KrakenD picks.
func checkPublicGlobOverlap(spec Spec) []error {
	public, protected := splitByAuth(spec)
	var errs []error
	for _, pub := range public {
		re := compileSkipGlob(pub.glob)
		for _, prot := range protected {
			if re.MatchString(prot.probe) {
				errs = append(errs, fmt.Errorf("%s: public skip glob %s also exempts protected %s (declared at %s)",
					pub.where, pub.glob, prot.path, prot.where))
			} else if pub.literal && compileSkipGlob(prot.glob).MatchString(pub.path) {
				errs = append(errs, fmt.Errorf("%s: protected %s also matches public path %s, which is a skip path",
					prot.where, prot.path, pub.path))
			}
		}
	}
	return errs
}

func splitByAuth(spec Spec) (public, protected []routeRef) {
	for _, e := range spec.Endpoints {
		switch e.Auth {
		case "public":
			public = append(public, newRouteRef(spec, e))
		case "protected":
			protected = append(protected, newRouteRef(spec, e))
		}
	}
	return public, protected
}
