package main

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func base() Spec {
	return Spec{
		Backends: map[string]Backend{"forgeos": {HostDefault: "http://x:8080", HostEnv: "FORGEOS_HOST"}},
		Endpoints: []Endpoint{
			{Path: "/api/ping", Method: "GET", Backend: "forgeos", Auth: "public", InputHeaders: []string{"Accept"}},
		},
	}
}

func TestValidate_OK(t *testing.T) {
	if errs := Validate(base()); len(errs) != 0 {
		t.Fatalf("want no errors, got %v", errs)
	}
}

func TestValidate_BadPath(t *testing.T) {
	s := base()
	s.Endpoints[0].Path = "api/ping" // missing leading slash
	assertErrContains(t, Validate(s), "invalid path")
}

func TestValidate_BadMethod(t *testing.T) {
	s := base()
	s.Endpoints[0].Method = "FETCH"
	assertErrContains(t, Validate(s), "unknown method")
}

func TestValidate_UnknownBackend(t *testing.T) {
	s := base()
	s.Endpoints[0].Backend = "ghost"
	assertErrContains(t, Validate(s), `backend "ghost"`)
}

func TestValidate_DuplicateEndpoint(t *testing.T) {
	s := base()
	s.Endpoints = append(s.Endpoints, s.Endpoints[0])
	assertErrContains(t, Validate(s), "duplicate endpoint")
}

func TestValidate_EmptyHeaders(t *testing.T) {
	s := base()
	s.Endpoints[0].InputHeaders = nil
	assertErrContains(t, Validate(s), "input_headers required")
}

func TestValidate_BadAuth(t *testing.T) {
	s := base()
	s.Endpoints[0].Auth = "maybe"
	assertErrContains(t, Validate(s), "invalid auth")
}

func withProducts() Spec {
	s := base()
	s.Products = map[string]Product{
		"platform": {Prefix: "", Backend: "forgeos"},
		"vitxo":    {Prefix: "/vitxo", Backend: "forgeos"},
	}
	s.Endpoints[0].Product = "platform"
	s.Endpoints[0].Backend = ""
	return s
}

func TestValidate_ProductsOK(t *testing.T) {
	if errs := Validate(withProducts()); len(errs) != 0 {
		t.Fatalf("want no errors, got %v", errs)
	}
}

func TestValidate_UnknownProduct(t *testing.T) {
	s := withProducts()
	s.Endpoints[0].Product = "nope"
	assertErrContains(t, Validate(s), `product "nope" not declared`)
}

// Review Focus 5: products present, endpoint omits product.
func TestValidate_ProductRequiredWhenProductsDeclared(t *testing.T) {
	s := withProducts()
	s.Endpoints[0].Product = ""
	assertErrContains(t, Validate(s), "product required")
}

// Review Focus 3: a trailing slash would generate //api/...
func TestValidate_PrefixTrailingSlash(t *testing.T) {
	s := withProducts()
	s.Products["vitxo"] = Product{Prefix: "/vitxo/", Backend: "forgeos"}
	assertErrContains(t, Validate(s), "invalid prefix")
}

func TestValidate_PrefixMissingLeadingSlash(t *testing.T) {
	s := withProducts()
	s.Products["vitxo"] = Product{Prefix: "vitxo", Backend: "forgeos"}
	assertErrContains(t, Validate(s), "invalid prefix")
}

func TestValidate_EmptyPrefixIsValidForThePlatform(t *testing.T) {
	if errs := Validate(withProducts()); len(errs) != 0 {
		t.Fatalf("the platform's empty prefix must be valid, got %v", errs)
	}
}

// WR-02 / T-27-04: an application without a prefix shares the platform's
// namespace, and two applications on one prefix share each other's.
func TestValidate_NonPlatformProductNeedsPrefix(t *testing.T) {
	s := withProducts()
	s.Products["vitxo"] = Product{Prefix: "", Backend: "forgeos"}
	assertErrContains(t, Validate(s), `product[vitxo]: a non-platform product needs a non-empty prefix`)
}

func TestValidate_DuplicatePrefixAcrossProducts(t *testing.T) {
	s := withProducts()
	s.Products["vitxo"] = Product{Prefix: "/api", Backend: "forgeos", Origin: "b.yaml"}
	s.Products["acme"] = Product{Prefix: "/api", Backend: "forgeos", Origin: "a.yaml"}
	assertErrContains(t, Validate(s), `b.yaml product[vitxo]: prefix "/api" is already used by product "acme" (a.yaml)`)
}

func TestValidate_ProductSuppliesBackend(t *testing.T) {
	s := withProducts()
	s.Endpoints[0].Backend = "" // resolved from the product
	if errs := Validate(s); len(errs) != 0 {
		t.Fatalf("product backend must satisfy the backend rule, got %v", errs)
	}
}

func TestValidate_ProductBackendMustExist(t *testing.T) {
	s := withProducts()
	s.Products["platform"] = Product{Prefix: "", Backend: "ghost"}
	s.Endpoints[0].Backend = ""
	assertErrContains(t, Validate(s), `backend "ghost" not declared`)
}

// Back-compat: no products block at all stays valid.
func TestValidate_NoProductsBlockStillValid(t *testing.T) {
	if errs := Validate(base()); len(errs) != 0 {
		t.Fatalf("spec without products must stay valid, got %v", errs)
	}
}

// Verifies that a genuine collision (equal prefixes, same path) is still detected.
// Both endpoints resolve to the same exposed path here, so this passes identically
// with and without the prefix in the duplicate key. The differential guard for
// prefix-aware logic is TestValidate_SamePathDifferentPrefixIsNotCollision.
func TestValidate_CrossProductPathCollision(t *testing.T) {
	s := withProducts()
	s.Endpoints[0].Path = "/vitxo/api/ping" // the platform reaches into vitxo's namespace
	s.Endpoints = append(s.Endpoints, Endpoint{
		Path: "/api/ping", Method: "GET", Product: "vitxo", Auth: "public",
		InputHeaders: []string{"Accept"},
	})
	assertErrContains(t, Validate(s), "duplicate endpoint")
}

func TestValidate_SamePathDifferentPrefixIsNotCollision(t *testing.T) {
	s := withProducts()
	s.Endpoints = append(s.Endpoints, Endpoint{
		Path: "/api/ping", Method: "GET", Product: "vitxo", Auth: "public",
		InputHeaders: []string{"Accept"},
	})
	if errs := Validate(s); len(errs) != 0 {
		t.Fatalf("/api/ping and /vitxo/api/ping must coexist, got %v", errs)
	}
}

// Guards the coupling Important 3 (final fix wave) removed: before the
// exposedPath extraction, Validate's collision key and Normalize's Path were
// two independent derivations that only agreed by construction (one guarded
// on `ok`, the other relied on a missing-key zero value). This drives both
// real entry points — not a reimplementation of the formula — from one spec
// with a non-empty prefix, so it fails if either call site stops deriving
// the exposed path the same way as the other.
func TestValidateAndNormalize_AgreeOnExposedPath(t *testing.T) {
	distinct := withProducts()
	distinct.Products["vitxo"] = Product{Prefix: "/vitxo", Backend: "forgeos"}
	distinct.Endpoints = append(distinct.Endpoints, Endpoint{
		Path: "/api/ping", Method: "GET", Product: "vitxo", Auth: "public",
		InputHeaders: []string{"Accept"},
	})
	if errs := Validate(distinct); len(errs) != 0 {
		t.Fatalf("different prefixes must not collide, got %v", errs)
	}
	norm := Normalize(distinct)
	if norm[0].Path == norm[1].Path {
		t.Fatalf("Normalize collapsed two endpoints Validate treated as distinct: both %q", norm[0].Path)
	}

	colliding := withProducts()
	colliding.Endpoints[0].Path = "/vitxo/api/ping" // the platform reaches into vitxo's namespace
	colliding.Endpoints = append(colliding.Endpoints, Endpoint{
		Path: "/api/ping", Method: "GET", Product: "vitxo", Auth: "public",
		InputHeaders: []string{"Accept"},
	})
	assertErrContains(t, Validate(colliding), "duplicate endpoint")
	normColliding := Normalize(colliding)
	if normColliding[0].Path != normColliding[1].Path {
		t.Fatalf("Validate flagged a collision Normalize does not reproduce: %q vs %q",
			normColliding[0].Path, normColliding[1].Path)
	}
}

func assertErrContains(t *testing.T, errs []error, want string) {
	t.Helper()
	for _, e := range errs {
		if strings.Contains(e.Error(), want) {
			return
		}
	}
	t.Fatalf("want an error containing %q, got %v", want, errs)
}

func protectedBase() Spec {
	s := base()
	s.Endpoints[0].Auth = "protected"
	return s
}

func TestValidate_RolesAndWaiverAreMutuallyExclusive(t *testing.T) {
	s := protectedBase()
	s.Endpoints[0].Roles = &RoleRule{Claim: "resource_access.api.roles", AnyOf: []string{"user"}}
	s.Endpoints[0].RolesWaiver = "both at once"
	assertErrContains(t, Validate(s), "mutually exclusive")
}

func TestValidate_RolesNeedsAtLeastOneRole(t *testing.T) {
	s := protectedBase()
	s.Endpoints[0].Roles = &RoleRule{Claim: "resource_access.api.roles"}
	assertErrContains(t, Validate(s), "any_of must list at least one role")
}

func TestValidate_ClaimMustBeADottedPath(t *testing.T) {
	s := protectedBase()
	s.Endpoints[0].Roles = &RoleRule{Claim: "roles", AnyOf: []string{"user"}}
	assertErrContains(t, Validate(s), "not a dotted claim path")
}

// Superseded by TestValidate_ProtectedRolesMustNameTheirClaim below. An
// omitted claim inherits realm_access.roles, so the fallback the spec allowed
// turned out to be a rule that gates nothing; the fallback survives only for
// jwt.json's own literals, which this validator does not see.
func TestValidate_EmptyClaimIsStillAllowedOnAPublicFacingFallback(t *testing.T) {
	s := protectedBase()
	s.Endpoints[0].Auth = "protected"
	s.Endpoints[0].Roles = &RoleRule{Claim: "resource_access.api.roles", AnyOf: []string{"user"}}
	if errs := Validate(s); len(errs) != 0 {
		t.Fatalf("a named client claim must validate, got %v", errs)
	}
}

// Review Focus 5: a public endpoint leaves through skip_paths before the gate
// runs, so a rule on it can never fire. Dead config, caught at build time.
func TestValidate_PublicEndpointsTakeNoRoles(t *testing.T) {
	s := base() // auth: public
	s.Endpoints[0].Roles = &RoleRule{Claim: "resource_access.api.roles", AnyOf: []string{"user"}}
	assertErrContains(t, Validate(s), "public endpoints take neither")
}

func TestValidate_PublicEndpointsTakeNoWaiver(t *testing.T) {
	s := base()
	s.Endpoints[0].RolesWaiver = "pointless here"
	assertErrContains(t, Validate(s), "public endpoints take neither")
}

// I2: an omitted claim falls back to realm_access.roles, which is global by
// construction. A rule that asks for a realm role gates nothing while reading
// as "authorization added", so a protected endpoint must name its claim.
func TestValidate_ProtectedRolesMustNameTheirClaim(t *testing.T) {
	s := protectedBase()
	s.Endpoints[0].Roles = &RoleRule{AnyOf: []string{"user"}}
	assertErrContains(t, Validate(s), "roles.claim is required")
}

// I5: Keycloak allows dots in a clientId, and the extractor walks the claim
// path by splitting on dots with no escape, so resource_access.my.app.roles is
// read as five nested maps and denies every request. The config is accepted by
// the regex, renders correctly, and locks the product out.
func TestValidate_ADottedClientIdIsRejectedWithItsReason(t *testing.T) {
	s := protectedBase()
	s.Endpoints[0].Roles = &RoleRule{Claim: "resource_access.my.app.roles", AnyOf: []string{"user"}}
	assertErrContains(t, Validate(s), "client id containing a dot")
}

func TestValidate_AThreeSegmentResourceAccessClaimIsAccepted(t *testing.T) {
	s := protectedBase()
	s.Endpoints[0].Roles = &RoleRule{Claim: "resource_access.forgeos-api.roles", AnyOf: []string{"user"}}
	if errs := Validate(s); len(errs) != 0 {
		t.Fatalf("want no errors for a normal client claim, got %v", errs)
	}
}

// appSpec has the platform product and one application product side by side.
func appSpec() Spec {
	s := base()
	s.Products = map[string]Product{
		"platform": {Prefix: "", Backend: "forgeos"},
		"acme":     {Prefix: "/acme", Backend: "forgeos"},
	}
	s.Endpoints[0].Product = "platform"
	s.Endpoints = append(s.Endpoints, Endpoint{
		Path: "/api/orders", Method: "GET", Product: "acme", Auth: "protected",
		OutputEncoding: "no-op", InputHeaders: []string{"Accept", "Authorization"},
		Roles: &RoleRule{Claim: "resource_access.acme-api.roles", AnyOf: []string{"user"}},
	})
	return s
}

func TestValidate_AppSpecOK(t *testing.T) {
	if errs := Validate(appSpec()); len(errs) != 0 {
		t.Fatalf("want no errors, got %v", errs)
	}
}

func TestValidate_WildcardInputHeader(t *testing.T) {
	platform := appSpec()
	platform.Endpoints[0].InputHeaders = []string{"*"}
	assertErrContains(t, Validate(platform), `input_headers must not contain "*"`)

	app := appSpec()
	app.Endpoints[1].InputHeaders = []string{"Accept", "*"}
	assertErrContains(t, Validate(app), `input_headers must not contain "*"`)
}

func TestValidate_CookieOnAppProtectedEndpoint(t *testing.T) {
	app := appSpec()
	app.Endpoints[1].InputHeaders = []string{"Accept", "cookie"}
	assertErrContains(t, Validate(app), "Cookie must not reach an application backend")

	platform := appSpec()
	platform.Endpoints[0].Auth = "protected"
	platform.Endpoints[0].Roles = &RoleRule{Claim: "resource_access.forgeos-api.roles", AnyOf: []string{"user"}}
	platform.Endpoints[0].InputHeaders = []string{"Accept", "Cookie"}
	if errs := Validate(platform); len(errs) != 0 {
		t.Fatalf("Cookie stays allowed on platform routes, got %v", errs)
	}
}

func TestValidate_NoEdgeCacheRequiresNoop(t *testing.T) {
	s := appSpec()
	s.Products["acme"] = Product{Prefix: "/acme", Backend: "forgeos", NoEdgeCache: true}
	s.Endpoints[1].OutputEncoding = "json"
	assertErrContains(t, Validate(s), "no_edge_cache")

	viaDefaults := appSpec()
	viaDefaults.Products["acme"] = Product{Prefix: "/acme", Backend: "forgeos", NoEdgeCache: true}
	viaDefaults.Endpoints[1].OutputEncoding = ""
	viaDefaults.Defaults.OutputEncoding = "no-op"
	if errs := Validate(viaDefaults); len(errs) != 0 {
		t.Fatalf("no-op from defaults must satisfy no_edge_cache, got %v", errs)
	}
}

// lura turns a backend 3xx into an error on a decoded endpoint, so the
// pass-through client only makes sense where the body is proxied untouched.
func TestValidate_RedirectPassthroughRequiresNoop(t *testing.T) {
	s := base()
	s.Endpoints[0].RedirectPassthrough = true
	s.Endpoints[0].OutputEncoding = "json"
	assertErrContains(t, Validate(s), "redirect_passthrough needs output_encoding no-op")
}

func TestValidate_RedirectPassthroughOnNoopIsValid(t *testing.T) {
	s := base()
	s.Endpoints[0].RedirectPassthrough = true
	s.Endpoints[0].OutputEncoding = "no-op"
	if errs := Validate(s); len(errs) != 0 {
		t.Fatalf("want no errors, got %v", errs)
	}

	viaDefaults := base()
	viaDefaults.Endpoints[0].RedirectPassthrough = true
	viaDefaults.Defaults.OutputEncoding = "no-op"
	if errs := Validate(viaDefaults); len(errs) != 0 {
		t.Fatalf("no-op from defaults must satisfy redirect_passthrough, got %v", errs)
	}
}

func gated(method, path string, roles ...string) Endpoint {
	return Endpoint{
		Path: path, Method: method, Backend: "forgeos", Auth: "protected", InputHeaders: []string{"Accept"},
		Roles: &RoleRule{Claim: "resource_access.acme-api.roles", AnyOf: roles},
	}
}

// The jwt-headers plugin unions every rule
// whose glob matches a request, so differing rules on overlapping routes widen
// each other; identical rules do not.
func TestValidate_RoleOverlap(t *testing.T) {
	sameGlob := base()
	sameGlob.Endpoints = []Endpoint{gated("GET", "/api/x/{id}", "user"), gated("PUT", "/api/x/{key}", "admin")}
	assertErrContains(t, Validate(sameGlob), "conflicting rules on one glob")

	subsumed := base()
	subsumed.Endpoints = []Endpoint{gated("GET", "/api/x/me", "admin"), gated("GET", "/api/x/{id}", "user")}
	assertErrContains(t, Validate(subsumed), "also matched by /api/x/*")

	identical := base()
	identical.Endpoints = []Endpoint{
		gated("GET", "/api/x/{id}", "user"), gated("POST", "/api/x/{id}", "user"), gated("GET", "/api/x/me", "user"),
	}
	if errs := Validate(identical); len(errs) != 0 {
		t.Fatalf("identical rules on overlapping routes are harmless, got %v", errs)
	}
}

// --- Gap 3 (27-REVIEW CR-02, WR-03, WR-01): protected stays protected ---

// TestCompileSkipGlob_MatchesPluginSemantics copies the cases of
// plugins/jwt-headers/matchers_test.go: the validator is only as good as its
// agreement with the matcher the plugins run.
func TestCompileSkipGlob_MatchesPluginSemantics(t *testing.T) {
	cases := []struct {
		glob, path string
		want       bool
	}{
		{"/api/*", "/api", true},
		{"/api/*", "/api/a", true},
		{"/api/*", "/api/a/b", true},
		{"/auth/login/*", "/auth/login/keycloak", true},
		{"/a/*/b", "/a/x/b", true},
		{"/a/*/b", "/a/x/y/b", false},
		{"/vitxo-ms-auth/api/v1/*/managers/*", "/vitxo-ms-auth/api/v1/2f1c/managers/register", true},
		{"/vitxo-ms-auth/api/v1/*/managers/*", "/vitxo-ms-auth/api/v1/2f1c/managers", true},
		{"/vitxo-ms-auth/api/v1/*/managers/*", "/vitxo-ms-auth/api/v1/a/b/managers/register", false},
		{"/vitxo-ms-auth/api/v1/*/managers/*", "/vitxo-ms-auth/api/v1/2f1c/bettors/register", false},
		{"/vitxo-ms-auth/swagger-ui.html", "/vitxo-ms-auth/swagger-uiXhtml", false},
		{"/auth/session", "/auth/session", true},
		{"/auth/session", "/auth/session/x", false},
	}
	for _, tc := range cases {
		if got := compileSkipGlob(tc.glob).MatchString(tc.path); got != tc.want {
			t.Errorf("compileSkipGlob(%q).Match(%q) = %v, want %v", tc.glob, tc.path, got, tc.want)
		}
	}
}

func appEndpoint(product, path, auth string) Endpoint {
	e := Endpoint{
		Path: path, Method: "GET", Product: product, Auth: auth, OutputEncoding: "no-op",
		InputHeaders: []string{"Accept"},
	}
	if auth == "protected" {
		e.Roles = &RoleRule{Claim: "resource_access.app-api.roles", AnyOf: []string{"user"}}
	}
	return e
}

func twoApps(endpoints ...Endpoint) Spec {
	return Spec{
		Products: map[string]Product{
			"evil": {Prefix: "/api", Backend: "forgeos"},
			"flow": {Prefix: "/api/flow", Backend: "forgeos"},
		},
		Backends:  map[string]Backend{"forgeos": {HostDefault: "http://x:8080", HostEnv: "FORGEOS_HOST"}},
		Endpoints: endpoints,
	}
}

func TestValidate_PublicCatchAllExemptsProtected(t *testing.T) {
	s := twoApps(appEndpoint("evil", "/{anything}", "public"), appEndpoint("flow", "/whoami", "protected"))
	assertErrContains(t, Validate(s), "also exempts protected /api/flow/whoami")
}

func TestValidate_PublicParamPrefixExemptsDeeperProtected(t *testing.T) {
	s := twoApps(appEndpoint("flow", "/files/{id}", "public"), appEndpoint("flow", "/files/{id}/content", "protected"))
	assertErrContains(t, Validate(s), "also exempts protected /api/flow/files/{id}/content")
}

func TestValidate_ProtectedTemplateCoversPublicLiteral(t *testing.T) {
	s := twoApps(appEndpoint("flow", "/x/{id}", "protected"), appEndpoint("flow", "/x/abc", "public"))
	assertErrContains(t, Validate(s), "also matches public path /api/flow/x/abc")
}

func TestValidate_DisjointPublicAndProtectedPass(t *testing.T) {
	s := twoApps(appEndpoint("evil", "/ping", "public"), appEndpoint("evil", "/projects", "protected"))
	if errs := Validate(s); len(errs) != 0 {
		t.Fatalf("disjoint public and protected routes must pass, got %v", errs)
	}
}

func TestValidate_ProtectedNeedsRolesOrWaiver(t *testing.T) {
	s := protectedBase()
	assertErrContains(t, Validate(s), "protected endpoint needs roles or roles_waiver")

	waived := protectedBase()
	waived.Endpoints[0].RolesWaiver = "machine-to-machine route, the service checks the client"
	if errs := Validate(waived); len(errs) != 0 {
		t.Fatalf("a waiver must satisfy the rule, got %v", errs)
	}
}

func TestValidate_CookieOnAnyAppEndpoint(t *testing.T) {
	app := twoApps(appEndpoint("evil", "/ping", "public"))
	app.Endpoints[0].InputHeaders = []string{"Accept", "Cookie"}
	assertErrContains(t, Validate(app), "Cookie must not reach an application backend")

	platform := appSpec()
	platform.Endpoints[0].InputHeaders = []string{"Accept", "Cookie"}
	if errs := Validate(platform); len(errs) != 0 {
		t.Fatalf("Cookie stays allowed on public platform routes, got %v", errs)
	}
}

func TestValidate_IdentityHeaderOnPublicEndpoint(t *testing.T) {
	s := appSpec()
	s.Endpoints[0].InputHeaders = []string{"Accept", "X-User-Id"}
	assertErrContains(t, Validate(s), `public endpoint must not forward identity header "X-User-Id"`)
}

// The plugin injects these headers only on routes it does not skip. On a public
// route it skips, so whatever the caller sent reaches the backend unchanged.
func TestIdentityHeaders_MatchJwtClaimsToHeaders(t *testing.T) {
	raw, err := os.ReadFile("../../config/settings/jwt.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		ClaimsToHeaders []struct {
			Header string `json:"header"`
		} `json:"claims_to_headers"`
		IPHeaderName string `json:"ip_header_name"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	want := []string{strings.ToLower(cfg.IPHeaderName)}
	for _, c := range cfg.ClaimsToHeaders {
		want = append(want, strings.ToLower(c.Header))
	}
	sort.Strings(want)
	got := append([]string(nil), identityHeaders...)
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("identityHeaders %v drifted from jwt.json claims_to_headers + ip_header_name %v", got, want)
	}
}

func readSpec(t *testing.T, path string) NamedSpec {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return NamedSpec{Name: path, Raw: raw}
}

func TestGenerateSpecs_CraftedCatchAllRejected(t *testing.T) {
	mergeErr(t, []NamedSpec{readSpec(t, "../../endpoints.yaml"), readSpec(t, "testdata/crafted.catchall.app.yaml")},
		"also exempts protected /api/norole/{id}", "needs roles or roles_waiver")
}

func TestGenerateSpecs_RealCatalogueAccepted(t *testing.T) {
	specs := []NamedSpec{readSpec(t, "../../endpoints.yaml"), readSpec(t, "testdata/sample.app.yaml")}
	if _, err := GenerateSpecs(specs, nil); err != nil {
		t.Fatalf("the sample catalogue must pass, got %v", err)
	}
}
