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
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/time/rate"

	"github.com/jp2195/flowsvc/query"
	"github.com/jp2195/flowsvc/webui"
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
	// user and request limit. Every token's tenant must be here.
	Tenants map[string]Tenant
	// Reference reads reference data. Required.
	Reference Reference
	// Collectors are flow-collector /status URLs, asked for their view of
	// each exporter (templates, decode errors, template misses) on every
	// exporter request; none leaves those fields null.
	Collectors []string
	// CollectorTimeout bounds how long a request waits for every
	// collector together; 0 is DefaultCollectorTimeout.
	CollectorTimeout time.Duration

	// Exports configures exports of raw flows to object storage; the zero
	// value serves none.
	Exports ExportOptions
	// LinkedModules are the other modules this one links to; see
	// LinkedModule. RunLinks confirms them.
	LinkedModules []LinkedModule
	// LinkClient asks linked modules' discovery; nil is a client with a
	// short timeout.
	LinkClient *http.Client
	// SavedQueries keeps tenants' saved queries; nil keeps none, and
	// saving one answers 503.
	SavedQueries SavedQueries
	// CacheTTL is how long a query answer is reused for the same tenant
	// and request; 0 caches nothing.
	CacheTTL time.Duration
	// Logger records failures; nil means slog.Default().
	Logger *slog.Logger
}

// Server is the HTTP API.
type Server struct {
	opts     Options
	logger   *slog.Logger
	tenantOf map[string]string // token name to tenant
	roleOf   map[string]string // token name to role
	limiters map[string]*rate.Limiter
	cache    *responseCache
	handler  http.Handler
	metrics  *httpMetrics
	exports  *exporter
	now      func() time.Time
	links    *linker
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
	// contract says so. A query route is also limited.
	queries bool
	// limited puts the route behind its caller's tenant's request limit:
	// every route that reads ClickHouse. TestLimitedRoutesDocument429
	// checks the contract documents the 429 it can answer.
	limited bool
	// edits is true for a route that changes data: only an editor token
	// may call it. TestEditRoutesAreEditorsOnly checks the contract
	// documents the 403 a reader gets.
	edits bool
	// owned is true for a route that changes something a token made, which
	// only that token or an editor may: its handler answers the 403, and
	// TestEditRoutesAreEditorsOnly checks the contract documents it.
	owned bool
	// reference is true for a route that reads or changes reference data
	// itself, which a tenant may be refused (Tenant.NoReference).
	reference bool
	handler   http.HandlerFunc
}

// maxCacheEntries and maxCacheBytes bound the response cache.
const (
	maxCacheEntries = 4096
	maxCacheBytes   = 64 << 20
)

// routes is the routing table, in contract order.
func (s *Server) routes() []route {
	return []route{
		{pattern: "POST /v1/query/timeseries", queries: true, handler: s.handleTimeseries},
		{pattern: "GET /v1/query/timeseries", queries: true, handler: s.handleTimeseries},
		{pattern: "POST /v1/query/topn", queries: true, handler: s.handleTopN},
		{pattern: "GET /v1/query/topn", queries: true, handler: s.handleTopN},
		{pattern: "POST /v1/query/sankey", queries: true, handler: s.handleSankey},
		{pattern: "GET /v1/query/sankey", queries: true, handler: s.handleSankey},
		{pattern: "GET /v1/flows", queries: true, handler: s.handleFlows},
		{pattern: "GET /v1/dimensions", handler: s.handleDimensions},
		{pattern: "GET /v1/dimensions/{dim}/values", queries: true, handler: s.handleValues},
		{pattern: "GET /v1/reference/prefixes", reference: true, limited: true, handler: s.handlePrefixes},
		{pattern: "GET /v1/reference/devices", reference: true, limited: true, handler: s.handleDevices},
		{pattern: "GET /v1/reference/interfaces", reference: true, limited: true, handler: s.handleInterfaces},
		{pattern: "PUT /v1/reference/prefixes", reference: true, edits: true, handler: s.handleSetPrefixes},
		{pattern: "POST /v1/reference/prefixes/delete", reference: true, edits: true, handler: s.handleDeletePrefixes},
		{pattern: "POST /v1/reference/prefixes/import", reference: true, edits: true, handler: s.handleImportPrefixes},
		{pattern: "PUT /v1/reference/devices", reference: true, edits: true, handler: s.handleSetDevices},
		{pattern: "POST /v1/reference/devices/delete", reference: true, edits: true, handler: s.handleDeleteDevices},
		{pattern: "POST /v1/reference/devices/import", reference: true, edits: true, handler: s.handleImportDevices},
		{pattern: "PUT /v1/reference/interfaces", reference: true, edits: true, handler: s.handleSetInterfaces},
		{pattern: "POST /v1/reference/interfaces/delete", reference: true, edits: true, handler: s.handleDeleteInterfaces},
		{pattern: "POST /v1/reference/interfaces/import", reference: true, edits: true, handler: s.handleImportInterfaces},
		{pattern: "GET /v1/reference/imports", reference: true, limited: true, handler: s.handleImports},
		{pattern: "GET /v1/reference/coverage", queries: true, handler: s.handleCoverage},
		// Exporters: traffic from ClickHouse as the tenant, health from
		// the collectors.
		{pattern: "GET /v1/exporters", queries: true, handler: s.handleExporters},
		{pattern: "GET /v1/exporters/{ip}", queries: true, handler: s.handleExporter},
		{pattern: "GET /v1/exporters/{ip}/interfaces", queries: true, handler: s.handleExporterInterfaces},
		// Exports: an export runs as its tenant, so starting one is a
		// query; reading jobs reads ClickHouse, so it is limited too.
		{pattern: "POST /v1/exports", queries: true, handler: s.handleStartExport},
		{pattern: "GET /v1/exports", limited: true, handler: s.handleExports},
		{pattern: "GET /v1/exports/{id}", limited: true, handler: s.handleExport},
		// Saved queries: flow-api's own bookkeeping, read and written
		// through the reference connection; any token of the tenant may
		// save one, and its creator or an editor change or delete it.
		{pattern: "GET /v1/saved-queries", limited: true, handler: s.handleSavedQueries},
		{pattern: "POST /v1/saved-queries", limited: true, handler: s.handleSaveQuery},
		{pattern: "PUT /v1/saved-queries/{id}", limited: true, owned: true, handler: s.handleUpdateSavedQuery},
		{pattern: "DELETE /v1/saved-queries/{id}", limited: true, owned: true, handler: s.handleDeleteSavedQuery},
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
	if opts.Reference == nil {
		return nil, errors.New("api: no Reference")
	}
	s := &Server{opts: opts, logger: opts.Logger, tenantOf: map[string]string{}, roleOf: map[string]string{}, limiters: map[string]*rate.Limiter{}, now: time.Now}
	for _, t := range opts.Tokens {
		if opts.Tenants[t.tenant()].Query == nil {
			return nil, fmt.Errorf("api: token %q: no tenant %q", t.Name, t.tenant())
		}
		s.tenantOf[t.Name] = t.tenant()
		s.roleOf[t.Name] = t.role()
	}
	for name, t := range opts.Tenants {
		lim, err := t.newLimiter()
		if err != nil {
			return nil, fmt.Errorf("api: tenant %q: %w", name, err)
		}
		s.limiters[name] = lim
	}
	if opts.CacheTTL > 0 {
		s.cache = newResponseCache(opts.CacheTTL, maxCacheEntries, maxCacheBytes)
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	if opts.Exports.Collection != "" && !query.ValidCollection(opts.Exports.Collection) {
		return nil, fmt.Errorf("api: export named collection %q is not an identifier", opts.Exports.Collection)
	}
	s.exports = newExporter(opts.Exports, len(opts.Tenants), s.logger)
	if err := CheckLinkedModules(opts.LinkedModules); err != nil {
		return nil, fmt.Errorf("api: %w", err)
	}
	s.links = newLinker(opts.LinkedModules, opts.LinkClient, s.logger)
	mux := http.NewServeMux()
	public := map[string]bool{}
	for _, rt := range s.routes() {
		h := rt.handler
		if rt.edits {
			h = s.requireEditor(h)
		}
		if rt.reference {
			h = s.requireReference(h)
		}
		if rt.queries || rt.limited || rt.edits {
			h = s.limit(h)
		}
		mux.Handle(rt.pattern, h)
		if rt.public {
			public[rt.pattern] = true
		}
	}
	s.metrics = newHTTPMetrics(mux)
	s.handler = s.metrics.wrap(securityHeaders(uiFallback(gate(public, auth, mux))))
	return s, nil
}

// tenant returns the tenant and Querier of an authenticated request.
func (s *Server) tenant(r *http.Request) (string, Querier) {
	name := s.tenantOf[Caller(r.Context())]
	return name, s.opts.Tenants[name].Query
}

// requireEditor answers 403 to a token whose role is not editor.
func (s *Server) requireEditor(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.roleOf[Caller(r.Context())] != RoleEditor {
			writeError(w, http.StatusForbidden, ErrForbidden,
				"this token may read but not change reference data; changing it takes a token with role editor")
			return
		}
		next(w, r)
	}
}

// requireReference answers 403 to a token whose tenant is refused reference
// data.
func (s *Server) requireReference(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.opts.Tenants[s.tenantOf[Caller(r.Context())]].NoReference {
			writeError(w, http.StatusForbidden, ErrForbidden, "this token's tenant may not read reference data")
			return
		}
		next(w, r)
	}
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

// uiFallback sends every request outside /v1 to the built UI, and /v1 to the
// gate. The UI is public on purpose: it has to load before a token exists,
// since it is where an operator types one. It ships no data; every byte it
// shows comes from a later, gated /v1 call. isV1Path is what keeps /v1
// behind the gate for shapes a plain prefix test misses.
func uiFallback(api http.Handler) http.Handler {
	ui := webui.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isV1Path(r.URL.Path) {
			api.ServeHTTP(w, r)
			return
		}
		ui.ServeHTTP(w, r)
	})
}

// isV1Path reports whether path names the /v1 API. A plain
// strings.HasPrefix(path, "/v1/") misses the bare "/v1" and doubled leading
// slashes ("//v1/flows"), which would send them to the UI, past the gate.
// Only leading slashes are collapsed: resolving "." or ".." here could turn
// "/v1/../x", which reaches the gate today, into a path that skips it.
func isV1Path(path string) bool {
	for strings.HasPrefix(path, "//") {
		path = path[1:]
	}
	return path == "/v1" || strings.HasPrefix(path, "/v1/")
}

// contentSecurityPolicy is the policy every response carries, the API's and
// the UI's alike.
//
// The built UI is one module script and stylesheets, all loaded from this
// origin by URL: index.html has no inline script or style, and Vue applies
// :style bindings through the CSSOM, which style-src does not govern. So
// neither 'unsafe-inline' nor 'unsafe-eval' is needed. img-src and font-src
// add data: because Vite inlines small assets as data: URIs in the built
// CSS, and neither kind can run code.
const contentSecurityPolicy = "default-src 'self'; img-src 'self' data:; " +
	"font-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"

// securityHeaders sets hardening headers on every response: the UI, every
// /v1 answer and the gate's 401 alike. frame-ancestors and X-Frame-Options
// say the same thing to new and old browsers: no page may frame this one,
// which closes clickjacking against the token prompt.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// UIEntry is where this module's screens are served when the binary embeds
// the UI: the /flows prefix of the module's URL contract.
const UIEntry = "/flows"

// uiEntry is /v1/module's ui_entry: UIEntry, or nil when this binary was
// built without the UI.
func uiEntry() *string {
	if !webui.Present() {
		return nil
	}
	e := UIEntry
	return &e
}

// handleModule answers GET /v1/module.
func (s *Server) handleModule(w http.ResponseWriter, _ *http.Request) {
	caps := []string{}
	if s.exports.enabled() {
		caps = append(caps, CapabilityExports)
	}
	writeJSON(w, http.StatusOK, Module{
		ID:           ModuleID,
		Title:        "Flows",
		Version:      s.opts.Version,
		APIBase:      "/v1",
		UIEntry:      uiEntry(),
		Capabilities: caps,
		Links:        s.links.links(),
	})
}

// serveOpenAPI answers GET /v1/openapi.yaml. It is public so a caller can
// read how to authenticate before it holds a token.
func (s *Server) serveOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/yaml")
	_, _ = w.Write(openapiYAML)
}
