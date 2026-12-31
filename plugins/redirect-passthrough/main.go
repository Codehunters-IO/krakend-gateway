// Package main is a KrakenD http-client plugin that executes the backend
// request WITHOUT following redirects.
//
// Why it exists: KrakenD CE's default backend client follows 3xx itself. On the
// auth-bff OIDC hops that means the edge, not the browser, follows the 302 to
// Keycloak (login answers 500), swallows the Set-Cookie on /auth/callback, and
// consumes the logout redirect. The "no redirect" key of `backend/http/client`
// would fix it, but it is a KrakenD Enterprise option: CE 2.13.4 reads only
// `send_body_on_redirect` from that namespace and ignores the rest silently.
//
// Attached per backend with
// "extra_config": {"plugin/http-client": {"name": "krakend-redirect-passthrough"}}.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
)

var pluginName = "krakend-redirect-passthrough"

var logger = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})).
	With("plugin", pluginName)

// ClientRegisterer is the symbol KrakenD looks for to load an http-client plugin.
var ClientRegisterer = registerer(pluginName)

// client never follows a redirect: the 3xx, its Location and its Set-Cookie
// lines go back to the caller. The transport is a clone so no global is mutated.
var client = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport:     http.DefaultTransport.(*http.Transport).Clone(),
}

// hopByHop are connection-scoped headers (RFC 9110 7.6.1) that must not be
// relayed from the backend connection to the client one.
var hopByHop = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Transfer-Encoding": true, "Upgrade": true,
	"Proxy-Authenticate": true, "Proxy-Authorization": true, "Proxy-Connection": true,
	"Te": true, "Trailer": true,
}

type registerer string

// RegisterClients logs "plugin loaded" here, at load time, and not in the
// factory: the factory only runs for backends that reference the plugin, and
// scripts/check-plugins-loaded.sh must see the line on every boot.
func (r registerer) RegisterClients(f func(
	name string,
	handler func(context.Context, map[string]interface{}) (http.Handler, error),
)) {
	logger.Info("plugin loaded", "feature", "backend-3xx-passthrough")
	f(string(r), r.registerClients)
}

// RegisterLogger is accepted for KrakenD's loader; the plugin keeps its own
// JSON logger so its lines match the other plugins'.
func (registerer) RegisterLogger(interface{}) {}

func (r registerer) registerClients(_ context.Context, extra map[string]interface{}) (http.Handler, error) {
	if name, _ := extra["name"].(string); name != string(r) {
		return nil, fmt.Errorf("%s: config addressed to %q", r, name)
	}
	return http.HandlerFunc(passThrough), nil
}

func passThrough(w http.ResponseWriter, req *http.Request) {
	out := req.Clone(req.Context())
	out.RequestURI = ""
	resp, err := client.Do(out)
	if err != nil {
		answerError(w, req, err)
		return
	}
	defer resp.Body.Close()
	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// copyHeaders appends rather than sets, so multi-valued Set-Cookie survives.
func copyHeaders(dst, src http.Header) {
	for k, vs := range src {
		if hopByHop[http.CanonicalHeaderKey(k)] {
			continue
		}
		dst[k] = append(dst[k], vs...)
	}
}

// answerError logs host and path only: the query of an OIDC hop carries `code`
// and `state`. The body is fixed so nothing about the backend reaches the caller.
func answerError(w http.ResponseWriter, req *http.Request, err error) {
	status := statusForError(err)
	logger.Warn("backend request failed",
		"method", req.Method, "host", req.URL.Host, "path", req.URL.Path, "status", status,
		"timeout", errors.Is(err, context.DeadlineExceeded))
	http.Error(w, http.StatusText(status), status)
}

func statusForError(err error) int {
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

func main() {}
