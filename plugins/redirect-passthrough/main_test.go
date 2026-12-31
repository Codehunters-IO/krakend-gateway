package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const unreachableLocation = "http://unreachable.invalid/x"

// newHandler builds the handler exactly as KrakenD does: through the factory
// handed to RegisterClients, with the backend's extra_config map.
func newHandler(t *testing.T) http.Handler {
	t.Helper()
	var factory func(context.Context, map[string]interface{}) (http.Handler, error)
	ClientRegisterer.RegisterClients(func(
		name string,
		f func(context.Context, map[string]interface{}) (http.Handler, error),
	) {
		if name == pluginName {
			factory = f
		}
	})
	if factory == nil {
		t.Fatalf("RegisterClients did not register %q", pluginName)
	}
	h, err := factory(context.Background(), map[string]interface{}{"name": pluginName})
	if err != nil {
		t.Fatalf("factory refused its own name: %v", err)
	}
	return h
}

func serve(t *testing.T, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	newHandler(t).ServeHTTP(rec, req)
	return rec
}

func TestHandler_Returns302WithLocationWhenBackendRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
	}))
	defer target.Close()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/after-login", http.StatusFound)
	}))
	defer backend.Close()

	rec := serve(t, httptest.NewRequest(http.MethodGet, backend.URL+"/auth/login", nil))

	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != target.URL+"/after-login" {
		t.Fatalf("Location = %q", got)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("the redirect target was followed server-side (%d hits)", targetHits.Load())
	}
}

func TestHandler_ReturnsUnresolvableLocationVerbatim(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", unreachableLocation)
		w.WriteHeader(http.StatusSeeOther)
	}))
	defer backend.Close()

	rec := serve(t, httptest.NewRequest(http.MethodGet, backend.URL+"/auth/logout", nil))

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != unreachableLocation {
		t.Fatalf("got %d Location=%q, want 303 %q", rec.Code, rec.Header().Get("Location"), unreachableLocation)
	}
}

func TestHandler_KeepsEverySetCookieWhenBackendRedirects(t *testing.T) {
	cookies := []string{"__Host-sid=a; Path=/; Secure; HttpOnly", "JSESSIONID=b; Path=/"}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Set-Cookie", cookies[0])
		w.Header().Add("Set-Cookie", cookies[1])
		w.Header().Set("Location", unreachableLocation)
		w.WriteHeader(http.StatusFound)
	}))
	defer backend.Close()

	rec := serve(t, httptest.NewRequest(http.MethodGet, backend.URL+"/auth/callback?code=c&state=s", nil))

	got := rec.Header().Values("Set-Cookie")
	if len(got) != 2 || got[0] != cookies[0] || got[1] != cookies[1] {
		t.Fatalf("Set-Cookie = %q, want %q", got, cookies)
	}
}

func TestHandler_ForwardsMethodBodyAndHeaders(t *testing.T) {
	var method, body, cookie string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, body, cookie = r.Method, string(b), r.Header.Get("Cookie")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	req := httptest.NewRequest(http.MethodPost, backend.URL+"/auth/logout", strings.NewReader("x=1"))
	req.Header.Set("Cookie", "__Host-sid=a")

	serve(t, req)

	if method != http.MethodPost || body != "x=1" || cookie != "__Host-sid=a" {
		t.Fatalf("backend saw method=%q body=%q cookie=%q", method, body, cookie)
	}
}

func TestHandler_Passes200BodyAndHeadersUnchanged(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Backend", "yes")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer backend.Close()

	rec := serve(t, httptest.NewRequest(http.MethodGet, backend.URL+"/auth/me", nil))

	if rec.Code != http.StatusOK || rec.Body.String() != `{"ok":true}` || rec.Header().Get("X-Backend") != "yes" {
		t.Fatalf("got %d %q X-Backend=%q", rec.Code, rec.Body.String(), rec.Header().Get("X-Backend"))
	}
}

func TestHandler_Passes401Unchanged(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer backend.Close()

	rec := serve(t, httptest.NewRequest(http.MethodGet, backend.URL+"/auth/me", nil))

	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("got %d WWW-Authenticate=%q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
}

func TestHandler_DropsHopByHopHeaders(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Keep-Alive", "timeout=5")
		w.Header().Set("Proxy-Authenticate", "Basic")
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	rec := serve(t, httptest.NewRequest(http.MethodGet, backend.URL+"/auth/me", nil))

	if rec.Header().Get("Keep-Alive") != "" || rec.Header().Get("Proxy-Authenticate") != "" {
		t.Fatalf("hop-by-hop headers leaked: %v", rec.Header())
	}
}

func TestHandler_Answers502WhenBackendUnreachable(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	addr := backend.URL
	backend.Close()

	rec := serve(t, httptest.NewRequest(http.MethodGet, addr+"/auth/callback?code=secret", nil))

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), addr) {
		t.Fatalf("body leaks backend detail: %q", rec.Body.String())
	}
}

func TestHandler_StopsWhenContextDeadlineExceeded(t *testing.T) {
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-release
	}))
	defer backend.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, backend.URL+"/auth/login", nil).WithContext(ctx)

	start := time.Now()
	rec := serve(t, req)

	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("handler took %v, past the deadline", elapsed)
	}
	if rec.Code != http.StatusGatewayTimeout && rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 504 or 502", rec.Code)
	}
}

func TestFactory_RejectsConfigWithOtherName(t *testing.T) {
	var factory func(context.Context, map[string]interface{}) (http.Handler, error)
	ClientRegisterer.RegisterClients(func(
		_ string,
		f func(context.Context, map[string]interface{}) (http.Handler, error),
	) {
		factory = f
	})

	if _, err := factory(context.Background(), map[string]interface{}{"name": "krakend-other"}); err == nil {
		t.Fatal("factory accepted a config addressed to another plugin")
	}
}
