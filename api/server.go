// Package api is flow-api's HTTP layer: the routing table, the bearer-token
// gate and the handlers, each held to api/openapi.yaml by this package's
// tests.
//
// The routing table is a value, routes(), and everything else derives from
// it: NewServer builds the mux from it and the contract tests read it back.
// Nothing may register a handler outside NewServer's loop over it, or the
// tests could not see the route; TestNoRouteIsRegisteredOutsideTheTable
// enforces that on the source.
package api

import (
	_ "embed"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
)

// openapiYAML is the contract, compiled in and served at /v1/openapi.yaml,
// so the document a daemon hands out is always the one it was built
// against. The tests read this copy, not the file, for the same reason.
//
//go:embed openapi.yaml
var openapiYAML []byte

// Options configures a Server.
type Options struct {
	// Tokens are the callers the gate admits. At least one is required.
	Tokens []Token
	// Version is the build version /v1/module reports.
	Version string
	// Tenants answer the query endpoints, each under its own ClickHouse
	// user. Every token's tenant must be here.
	Tenants map[string]Querier
	// Logger records failures; nil means slog.Default().
	Logger *slog.Logger
}

// Server is the HTTP API.
type Server struct {
	opts     Options
	logger   *slog.Logger
	tenantOf map[string]string // token name to tenant
	handler  http.Handler
	metrics  *httpMetrics
}

// route is one row of the routing table.
type route struct {
	// pattern is a method-qualified ServeMux pattern ("GET /v1/module"),
	// so a wrong method answers 405.
	pattern string
	// public exempts the route from the token gate. It must agree with the
	// contract's per-operation `security: []`, which
	// TestAuthGateMatchesTheContractsSecurity checks. The zero value gates.
	public bool
	// queries is true for a route that runs a tenant's queries, and so can
	// answer every query error; TestQueryErrorsAreDocumented checks the
	// contract says so.
	queries bool
	handler http.HandlerFunc
}

// routes is the routing table, in contract order.
func (s *Server) routes() []route {
	return []route{
		{pattern: "POST /v1/query/timeseries", queries: true, handler: s.handleTimeseries},
		{pattern: "POST /v1/query/topn", queries: true, handler: s.handleTopN},
		{pattern: "POST /v1/query/sankey", queries: true, handler: s.handleSankey},
		{pattern: "GET /v1/flows", queries: true, handler: s.handleFlows},
		{pattern: "GET /v1/dimensions", handler: s.handleDimensions},
		{pattern: "GET /v1/module", handler: s.handleModule},
		{pattern: "GET /v1/openapi.yaml", public: true, handler: s.serveOpenAPI},
	}
}

// NewServer builds the API. It fails if the token list does, or without a
// Querier.
func NewServer(opts Options) (*Server, error) {
	auth, err := newAuth(opts.Tokens)
	if err != nil {
		return nil, fmt.Errorf("api: %w", err)
	}
	s := &Server{opts: opts, logger: opts.Logger, tenantOf: map[string]string{}}
	for _, t := range opts.Tokens {
		if opts.Tenants[t.tenant()] == nil {
			return nil, fmt.Errorf("api: token %q: no tenant %q", t.Name, t.tenant())
		}
		s.tenantOf[t.Name] = t.tenant()
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	mux := http.NewServeMux()
	public := map[string]bool{}
	for _, rt := range s.routes() {
		mux.Handle(rt.pattern, rt.handler)
		if rt.public {
			public[rt.pattern] = true
		}
	}
	s.metrics = newHTTPMetrics(mux)
	s.handler = s.metrics.wrap(securityHeaders(gate(public, auth, mux)))
	return s, nil
}

// tenant returns the tenant and Querier of an authenticated request.
func (s *Server) tenant(r *http.Request) (string, Querier) {
	name := s.tenantOf[Caller(r.Context())]
	return name, s.opts.Tenants[name]
}

// Handler returns the routed, authenticated handler to serve.
func (s *Server) Handler() http.Handler { return s.handler }

// Metrics returns the request counter and latency histogram, for the caller
// to register where /metrics serves them.
func (s *Server) Metrics() prometheus.Collector { return s.metrics }

// routePatterns returns the table's patterns, for the contract tests.
func (s *Server) routePatterns() []string {
	rs := s.routes()
	out := make([]string, 0, len(rs))
	for _, rt := range rs {
		out = append(out, rt.pattern)
	}
	return out
}

// gate puts the auth middleware in front of the whole mux, and lets through
// unauthenticated only the exact method and path of a public route. A route
// registered by mistake outside the table is therefore still gated, and any
// variation on a public path (a trailing slash, an encoded dot, another
// method) falls to the authenticated branch.
func gate(public map[string]bool, auth func(http.Handler) http.Handler, mux http.Handler) http.Handler {
	authenticated := auth(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if public[r.Method+" "+r.URL.Path] {
			mux.ServeHTTP(w, r)
			return
		}
		authenticated.ServeHTTP(w, r)
	})
}

// securityHeaders sets hardening headers on every response, the gate's 401
// included. The API serves no HTML, so the policy allows nothing.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// handleModule answers GET /v1/module.
func (s *Server) handleModule(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, Module{
		ID:           ModuleID,
		Title:        "Flows",
		Version:      s.opts.Version,
		APIBase:      "/v1",
		UIEntry:      nil,
		Capabilities: []string{},
	})
}

// serveOpenAPI answers GET /v1/openapi.yaml. It is public so a caller can
// read how to authenticate before it holds a token.
func (s *Server) serveOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/yaml")
	_, _ = w.Write(openapiYAML)
}
