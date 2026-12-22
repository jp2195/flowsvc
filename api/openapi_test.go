// Contract parity: what keeps api/openapi.yaml the source of truth.
//
// The path test checks the routing table and the contract agree in both
// directions; it never looks at a body. The schema test validates a golden
// instance of every response type against the contract's own schema; it
// never looks at routing. The auth test reads which operations are public
// from the contract instead of restating them, and the required-property
// test stops the contract itself getting weaker. All of them read the
// embedded contract, the bytes the daemon serves.
package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/jp2195/flowsvc/exports"
	"github.com/jp2195/flowsvc/query"
	"github.com/jp2195/flowsvc/refdata"
)

const testToken = "test-token-0123456789"

func newTestServer(t *testing.T) *Server {
	t.Helper()
	s, err := NewServer(Options{Reference: fakeRef{},
		Tokens:       []Token{{Name: "test", Token: apiToken(testToken), Role: RoleEditor}},
		Version:      "v0.0.0-test",
		Tenants:      map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}},
		Exports:      testExports(newFakeJobs()),
		SavedQueries: stickySaved(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// stickySaved is a fakeSaved whose golden survives any request.
func stickySaved() *fakeSaved {
	f := newFakeSaved()
	f.sticky = true
	return f
}

// pathExamples fills each path parameter in a documented path with a
// value the test server answers for; GET /v1/exports/{id} gets the job
// newFakeJobs holds.
var pathExamples = map[string]string{
	"ip":  "192.0.2.1",
	"dim": "src_as",
	"id":  exampleExportID,
}

// loadContract parses the embedded contract with a real OpenAPI loader.
// kin-openapi is a test-only dependency: the daemon serves the bytes and
// never parses them.
func loadContract(t *testing.T) *openapi3.T {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromData(openapiYAML)
	if err != nil {
		t.Fatalf("load embedded contract: %v", err)
	}
	if doc.Paths == nil || doc.Paths.Len() == 0 {
		t.Fatal("the embedded contract parsed to zero paths")
	}
	return doc
}

// TestContractIsValid: the document is well-formed OpenAPI and its $refs
// resolve.
func TestContractIsValid(t *testing.T) {
	doc := loadContract(t)
	if err := doc.Validate(t.Context()); err != nil {
		t.Fatalf("api/openapi.yaml: %v", err)
	}
}

func documented(t *testing.T, doc *openapi3.T) map[string]map[string]*openapi3.Operation {
	t.Helper()
	out := map[string]map[string]*openapi3.Operation{}
	for path, item := range doc.Paths.Map() {
		ops := item.Operations()
		if len(ops) == 0 {
			t.Errorf("api/openapi.yaml documents %s with no operation", path)
		}
		out[path] = ops
	}
	return out
}

func routed(t *testing.T, s *Server) map[string]map[string]bool {
	t.Helper()
	out := map[string]map[string]bool{}
	for _, p := range s.routePatterns() {
		method, path, ok := strings.Cut(p, " ")
		if !ok {
			t.Fatalf("route pattern %q has no method", p)
		}
		if out[path] == nil {
			out[path] = map[string]bool{}
		}
		if out[path][method] {
			t.Errorf("%s %s is registered twice", method, path)
		}
		out[path][method] = true
	}
	if len(out) == 0 {
		t.Fatal("the routing table is empty")
	}
	return out
}

// TestEveryRouteIsDocumentedAndViceVersa is the path half of parity, in both
// directions, and then drives each documented path through the handler so a
// pattern the mux never actually matches fails too.
func TestEveryRouteIsDocumentedAndViceVersa(t *testing.T) {
	doc := loadContract(t)
	docs := documented(t, doc)
	s := newTestServer(t)
	routes := routed(t, s)

	for path, methods := range routes {
		ops, ok := docs[path]
		if !ok {
			t.Errorf("%s is served but absent from api/openapi.yaml", path)
			continue
		}
		for method := range methods {
			if _, ok := ops[method]; !ok {
				t.Errorf("route %s %s is served but api/openapi.yaml does not document it", method, path)
			}
		}
	}
	for path, ops := range docs {
		for m := range ops {
			if !routes[path][m] {
				t.Errorf("api/openapi.yaml documents %s %s but nothing serves it", m, path)
			}
		}
	}
	// With a token, past the gate, 404 means the mux matched nothing. A
	// path parameter takes its example, which the handler finds, so a 404
	// is never the handler's own.
	for path, ops := range docs {
		for method := range ops {
			req := httptest.NewRequest(method, concrete(t, path), nil)
			req.Header.Set("Authorization", "Bearer "+testToken)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			if rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed {
				t.Errorf("api/openapi.yaml documents %s %s but the mux answers %d", method, path, rec.Code)
			}
		}
	}
}

// TestAuthGateMatchesTheContractsSecurity: an operation with its own
// `security: []` answers without a token and documents no 401; every other
// operation is refused without one and documents the 401 it gets.
func TestAuthGateMatchesTheContractsSecurity(t *testing.T) {
	doc := loadContract(t)
	const scheme = "bearerAuth"
	def := doc.Components.SecuritySchemes[scheme]
	if def == nil || def.Value == nil || def.Value.Type != "http" || def.Value.Scheme != "bearer" {
		t.Fatalf("the contract must define %s as HTTP bearer, which is what api/auth.go implements", scheme)
	}
	if len(doc.Security) != 1 || len(doc.Security[0]) != 1 || doc.Security[0][scheme] == nil {
		t.Fatalf("the document-level security must be exactly [%s], got %v", scheme, doc.Security)
	}
	s := newTestServer(t)
	gated := 0
	for path, ops := range documented(t, doc) {
		for method, op := range ops {
			// A non-nil empty Security overrides the document's; nil
			// inherits it.
			public := op.Security != nil && len(*op.Security) == 0
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, httptest.NewRequest(method, concrete(t, path), nil))
			documents401 := op.Responses.Status(http.StatusUnauthorized) != nil
			switch {
			case public && rec.Code == http.StatusUnauthorized:
				t.Errorf("%s %s has security: [] but the gate refuses it", method, path)
			case public && documents401:
				t.Errorf("%s %s is public but documents a 401", method, path)
			case !public && rec.Code != http.StatusUnauthorized:
				t.Errorf("%s %s requires a token but answered %d without one", method, path, rec.Code)
			case !public && !documents401:
				t.Errorf("%s %s is gated but documents no 401", method, path)
			}
			if !public {
				gated++
			}
		}
	}
	if gated == 0 {
		t.Fatal("no operation was checked as gated")
	}
}

// goldens pairs each component schema with instances of its Go type. The
// test fails on a component without one, so a new schema cannot go
// unchecked.
func goldens() map[string][]any {
	ui := "/ui/flows/"
	full, total := goldenTimeseries(), goldenTotal()
	topn, sankey := goldenTopN(), goldenSankey()
	flows := goldenFlows()
	cov := goldenCoverage()
	vals := goldenValues()
	exporters, view := goldenExporters(), goldenCollectorView()
	exportersResp := ExportersResponse{Data: []WireExporter{}, Meta: newExportersMeta(&exporters, view)}
	for _, e := range exporters.Exporters {
		exportersResp.Data = append(exportersResp.Data, newWireExporter(e, view, exporters.Now))
	}
	noCollectors := ExportersResponse{Data: []WireExporter{newWireExporter(exporters.Exporters[0], collectorView{}, exporters.Now)},
		Meta: newExportersMeta(&exporters, collectorView{})}
	detail := goldenExporterDetail()
	detailResp := ExporterResponse{
		Data: WireExporterDetail{WireExporter: newWireExporter(detail.Exporter, view, detail.Now),
			Series: WireExporterSeries{Granularity: detail.Granularity, Timestamps: []string{"2026-11-30T11:00:00Z"}, FlowsPerSecond: []float64{0.5}}},
		Meta: newExportersMeta(&detail.Exporters, view)}
	ifs := goldenInterfaces()
	prefixRows, _ := fakeRef{}.List(context.Background(), refdata.KindPrefixes)
	deviceRows, _ := fakeRef{}.List(context.Background(), refdata.KindDevices)
	ifRows, _ := fakeRef{}.List(context.Background(), refdata.KindInterfaces)
	importWarn := "the import counts, but ipam's older rows were not cleared yet; the next import clears them"
	prov := RefProvenance{Source: "manual", ChangedBy: "ops-token", ChangedAt: "2026-11-30T12:00:00.000Z", Effective: true}
	emptyTopN := query.TopN{Source: query.SourceRaw, Metric: query.MetricBPS, Dimensions: []string{"dst_port"}, Rows: []query.Row{}}
	emptySankey := query.Sankey{Source: query.SourceRollup1m, Metric: query.MetricBytes, Dimensions: []string{"src_as", "dst_as"},
		Nodes: []query.Node{}, Links: []query.Link{}}
	tr := query.TimeRange{From: goldenTime(), To: goldenTime().Add(time.Hour)}
	queued, done, failed := newWireExport(goldenExport(exports.Queued)), newWireExport(goldenExport(exports.Done)), newWireExport(goldenExport(exports.Failed))
	unfiltered := goldenExport(exports.Running)
	unfiltered.Filter, unfiltered.Format = "", query.ExportCSV
	condition := query.Filter{Dimension: "src_addr", Op: query.OpInCIDR, Values: rawValues("192.0.2.0/24", "2001:db8::/32")}
	tree := query.Filter{And: []query.Filter{
		{Or: []query.Filter{{Dimension: "src_as", Op: query.OpIn, Values: rawValues(64496)}, condition}},
		{Dimension: "dst_site", Op: query.OpNotIn, Values: rawValues("ams1")},
	}}
	return map[string][]any{
		"TimeseriesRequest": {
			query.TimeseriesRequest{TimeRange: tr, Granularity: "5m", Metric: query.MetricBPS,
				Dimensions: []string{"src_as", "dst_site"}, Filter: &tree, Limit: 20},
			map[string]any{"time_range": tr, "granularity": "1h", "metric": "bytes"},
		},
		"TimeRange":          {tr},
		"Granularity":        {"10s", "1d"},
		"Metric":             {"bytes", "pps"},
		"DimensionName":      {"exporter_ip", "flow_type"},
		"Filter":             {tree, condition},
		"FilterAnd":          {tree},
		"FilterOr":           {tree.And[0], query.Filter{Or: []query.Filter{condition}}},
		"FilterCondition":    {condition},
		"TimeseriesResponse": {newTimeseriesResponse(&full), newTimeseriesResponse(&total)},
		"Series":             {newTimeseriesResponse(&full).Data.Series[0], newTimeseriesResponse(&full).Data.Series[2]},
		"QueryMeta":          {newTimeseriesResponse(&full).Meta},
		"CompleteRange":      {newTimeseriesResponse(&full).Meta.CompleteRange},
		"Catalog":            {newCatalog()},
		"TopNRequest": {
			query.TopNRequest{TimeRange: tr, Metric: query.MetricBytes, Dimensions: []string{"src_as", "dst_as", "proto"}, Filter: &tree, Limit: 1000},
			map[string]any{"time_range": tr, "metric": "pps", "dimensions": []string{"dst_port"}},
		},
		"SankeyRequest": {
			query.SankeyRequest{TimeRange: tr, Metric: query.MetricFlows, Dimensions: []string{"src_site", "dst_site", "dst_as", "proto"}, Limit: 500},
			map[string]any{"time_range": tr, "metric": "bytes", "dimensions": []string{"src_as", "dst_as"}, "filter": nil},
		},
		"DimensionKey":      {map[string]any{"src_as": 64496, "dst_addr": "2001:db8::1"}, map[string]any{}},
		"TopNResponse":      {newTopNResponse(&topn), newTopNResponse(&emptyTopN)},
		"SankeyResponse":    {newSankeyResponse(&sankey), newSankeyResponse(&emptySankey)},
		"RangeMeta":         {newTopNResponse(&topn).Meta},
		"FlowsResponse":     {newFlowsResponse(&flows), newFlowsResponse(&query.Flows{Flows: []query.Flow{}})},
		"Flow":              {newFlowsResponse(&flows).Data[0], newFlowsResponse(&flows).Data[1]},
		"ListMeta":          {ListMeta{Total: 1212, Limit: 100, Offset: 0}},
		"RefProvenance":     {prov},
		"RefPrefix":         {newWireRef(refdata.KindPrefixes, prefixRows[0], true), newWireRef(refdata.KindPrefixes, prefixRows[1], false)},
		"RefDevice":         {newWireRef(refdata.KindDevices, deviceRows[0], true)},
		"RefInterface":      {newWireRef(refdata.KindInterfaces, ifRows[0], true)},
		"RefImport":         {WireImport{Kind: "prefixes", Source: "netbox", Generation: "1796170000123456789", Rows: 1194, FinishedAt: "2026-11-30T12:00:00.000Z", ChangedBy: "", Current: false}},
		"RefPrefixInput":    {map[string]any{"prefix": "192.0.2.0/25", "site": "ams1", "role": "x"}, map[string]any{"prefix": "2001:db8::/32"}},
		"RefDeviceInput":    {map[string]any{"exporter_ip": "192.0.2.1", "name": "edge1"}},
		"RefInterfaceInput": {map[string]any{"exporter_ip": "192.0.2.1", "if_index": 7, "speed_bps": 10000000000}},
		"PrefixKey":         {map[string]any{"prefix": "192.0.2.0/25"}},
		"DeviceKey":         {map[string]any{"exporter_ip": "2001:db8::1"}},
		"InterfaceKey":      {map[string]any{"exporter_ip": "192.0.2.1", "if_index": 512}},
		"WriteResponse":     {WriteResponse{Data: WriteResult{Rows: 2}}},
		"CoverageResponse":  {newCoverageResponse(&cov), newCoverageResponse(&query.Coverage{Blocks: []query.Block{}})},
		"NamedCount":        {NamedCount{Seen: 3, Named: 1}},
		"ValuesResponse":    {newValuesResponse(&vals), newValuesResponse(&query.Values{Source: query.SourceRaw, Values: []query.Value{}})},
		"ExportersResponse": {exportersResp, noCollectors, ExportersResponse{Data: []WireExporter{}, Meta: newExportersMeta(&exporters, collectorView{})}},
		"ExporterResponse":  {detailResp},
		"ExportersMeta":     {exportersResp.Meta},
		"ExporterState":     {StateSending, StateSilent, StateNoSamplingRate, StateMissingTemplates},
		"Exporter":          {exportersResp.Data[0], exportersResp.Data[1], noCollectors.Data[0]},
		"ExporterSeries":    {detailResp.Data.Series},
		"InterfacesResponse": {newInterfacesResponse(&ifs),
			newInterfacesResponse(&query.Interfaces{Exporter: ifs.Exporter, Interfaces: []query.Interface{}})},
		"ExporterInterface": {newInterfacesResponse(&ifs).Data[0], newInterfacesResponse(&ifs).Data[1]},
		"ImportResponse": {ImportResponse{Data: WireImportResult{Source: "ipam", Generation: "1796170000123456789", Rows: 1}},
			ImportResponse{Data: WireImportResult{Source: "ipam", Generation: "1", Rows: 0, Warning: &importWarn}}},
		"ExportRequest": {
			map[string]any{"time_range": tr, "format": "parquet", "filter": tree},
			map[string]any{"time_range": tr, "format": "csv", "filter": nil},
			map[string]any{"time_range": tr, "format": "csv"},
		},
		"Export":          {queued, done, failed, newWireExport(unfiltered)},
		"ExportResponse":  {ExportResponse{Data: done}},
		"ExportsResponse": {ExportsResponse{Data: []WireExport{done, failed}}, ExportsResponse{Data: []WireExport{}}},
		"SavedQueryRequest": {
			map[string]any{"name": "Web traffic", "link": "/flows/explore?q=eyJ9&view=top"},
			map[string]any{"name": "Sites", "link": "/flows/sites"},
		},
		"SavedQuery":           {newWireSavedQuery(goldenSavedQuery())},
		"SavedQueryResponse":   {SavedQueryResponse{Data: newWireSavedQuery(goldenSavedQuery())}},
		"SavedQueriesResponse": {SavedQueriesResponse{Data: []WireSavedQuery{newWireSavedQuery(goldenSavedQuery())}}, SavedQueriesResponse{Data: []WireSavedQuery{}}},
		"Module": {
			Module{ID: ModuleID, Title: "Flows", Version: "v1.2.3", APIBase: "/v1", UIEntry: &ui, Capabilities: []string{"example"},
				Links: []WireModuleLink{{ID: "routing", URL: "https://vantage.example.com"}}},
			Module{ID: ModuleID, Title: "Flows", Version: "dev", APIBase: "/v1", UIEntry: nil, Capabilities: []string{}, Links: []WireModuleLink{}},
		},
		"ModuleLink": {WireModuleLink{ID: "routing", URL: "https://vantage.example.com"}},
		"ErrorResponse": {
			ErrorResponse{Error: ErrorBody{Code: ErrUnauthorized, Message: "missing or unrecognized bearer token"}},
			ErrorResponse{Error: ErrorBody{Code: ErrInvalidParam, Message: "granularity: unknown \"2m\""}},
			ErrorResponse{Error: ErrorBody{Code: ErrForbidden, Message: "this token may read but not change reference data"}},
			ErrorResponse{Error: ErrorBody{Code: ErrNotFound, Message: "no flows from 198.51.100.77 in the last 1h; a longer window may find it"}},
			ErrorResponse{Error: ErrorBody{Code: ErrInternal, Message: "internal error; the server log records the cause under ref=0123456789abcdef"}},
			ErrorResponse{Error: ErrorBody{Code: ErrNotFound, Message: "this tenant has no export with that id"}},
			ErrorResponse{Error: ErrorBody{Code: ErrUnavailable, Message: "this server has no export storage configured"}},
		},
	}
}

// TestGoldensMatchTheirSchemas marshals each golden and validates the JSON
// against its schema, which is what catches a renamed field, a nil slice
// marshaled to null, or a value outside an enum.
func TestGoldensMatchTheirSchemas(t *testing.T) {
	doc := loadContract(t)
	g := goldens()
	for name := range doc.Components.Schemas {
		if _, ok := g[name]; !ok {
			t.Errorf("component schema %s has no golden", name)
		}
	}
	for name, values := range g {
		ref := doc.Components.Schemas[name]
		if ref == nil || ref.Value == nil {
			t.Errorf("golden for %s, which the contract does not define", name)
			continue
		}
		for i, v := range values {
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			var generic any
			if err := json.Unmarshal(b, &generic); err != nil {
				t.Fatal(err)
			}
			if err := ref.Value.VisitJSON(generic); err != nil {
				t.Errorf("%s golden %d (%s): %v", name, i, b, err)
			}
		}
	}
}

// TestResponsesMatchTheirSchemas validates what the handlers actually send
// against the operation's documented response, so a handler cannot drift
// from the schema its golden still satisfies.
func TestResponsesMatchTheirSchemas(t *testing.T) {
	doc := loadContract(t)
	s := newTestServer(t)
	checked := 0
	for path, ops := range documented(t, doc) {
		for method, op := range ops {
			var body io.Reader
			example, hasExample := requestExamples[method+" "+path]
			// An example is a query string, a body, or a query string then a
			// newline then a body.
			query, payload := "", example
			if strings.HasPrefix(example, "?") {
				query, payload, _ = strings.Cut(example, "\n")
			}
			if op.RequestBody != nil {
				if !hasExample || payload == "" {
					t.Errorf("%s %s takes a body but requestExamples has none", method, path)
					continue
				}
				validateRequest(t, op, method+" "+path, payload)
				body = strings.NewReader(payload)
			}
			for _, p := range op.Parameters {
				if p.Value.In == "query" && p.Value.Required && query == "" {
					t.Errorf("%s %s has required parameters but requestExamples has no query string", method, path)
					break
				}
			}
			req := httptest.NewRequest(method, concrete(t, path)+query, body)
			req.Header.Set("Authorization", "Bearer "+testToken)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			// The one success status the operation documents: 200, or 202
			// for one that starts work.
			var success []int
			for code := range op.Responses.Map() {
				if n, err := strconv.Atoi(code); err == nil && n/100 == 2 {
					success = append(success, n)
				}
			}
			if len(success) != 1 || rec.Code != success[0] {
				t.Errorf("%s %s answered %d to its example, documenting success as %v: %s", method, path, rec.Code, success, rec.Body)
			}
			resp := op.Responses.Status(rec.Code)
			if resp == nil || resp.Value == nil {
				t.Errorf("%s %s answered %d, which it does not document", method, path, rec.Code)
				continue
			}
			ct := rec.Header().Get("Content-Type")
			mt := resp.Value.Content.Get(ct)
			if mt == nil {
				t.Errorf("%s %s answered %s, which its %d response does not document", method, path, ct, rec.Code)
				continue
			}
			if ct != "application/json" {
				continue
			}
			var got any
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Errorf("%s %s: body is not JSON: %v", method, path, err)
				continue
			}
			if err := mt.Schema.Value.VisitJSON(got); err != nil {
				t.Errorf("%s %s: %v\n%s", method, path, err, rec.Body)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("no JSON response was checked")
	}
}

// TestUnauthorizedMatchesItsSchema checks the gate's own 401 the same way.
func TestUnauthorizedMatchesItsSchema(t *testing.T) {
	doc := loadContract(t)
	resp := doc.Components.Responses["Unauthorized"]
	if resp == nil || resp.Value == nil {
		t.Fatal("the contract has no Unauthorized response")
	}
	rec := httptest.NewRecorder()
	newTestServer(t).Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/v1/module", nil))
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("got %d, WWW-Authenticate %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
	var body any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if err := resp.Value.Content.Get("application/json").Schema.Value.VisitJSON(body); err != nil {
		t.Errorf("401 body: %v\n%s", err, rec.Body)
	}
}

// TestEveryDocumentedPropertyIsRequired: a property left out of its
// schema's required list may be omitted, and nothing else would notice.
// Absence is written as null instead.
func TestEveryDocumentedPropertyIsRequired(t *testing.T) {
	doc := loadContract(t)
	checked := 0
	var walk func(path string, s *openapi3.Schema)
	walk = func(path string, s *openapi3.Schema) {
		if s == nil {
			return
		}
		required := map[string]bool{}
		for _, r := range s.Required {
			required[r] = true
		}
		for name, prop := range s.Properties {
			checked++
			if !required[name] && !optionalByDesign[path+"."+name] {
				t.Errorf("%s.%s is not in its schema's required list", path, name)
			}
			if prop.Ref == "" {
				walk(path+"."+name, prop.Value)
			}
		}
		if s.Items != nil && s.Items.Ref == "" {
			walk(path+".items", s.Items.Value)
		}
	}
	for name, ref := range doc.Components.Schemas {
		walk(name, ref.Value)
	}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			for status, resp := range op.Responses.Map() {
				if resp.Ref != "" || resp.Value == nil {
					continue
				}
				for mime, mt := range resp.Value.Content {
					if mt.Schema != nil && mt.Schema.Ref == "" {
						walk(method+" "+path+" "+status+" "+mime, mt.Schema.Value)
					}
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no property was checked")
	}
}

// optionalByDesign are request properties a caller may leave out. Every
// response property stays required.
var optionalByDesign = map[string]bool{
	"TimeseriesRequest.dimensions":  true,
	"TimeseriesRequest.filter":      true,
	"TimeseriesRequest.limit":       true,
	"TopNRequest.filter":            true,
	"TopNRequest.limit":             true,
	"SankeyRequest.filter":          true,
	"SankeyRequest.limit":           true,
	"RefPrefixInput.site":           true,
	"RefPrefixInput.role":           true,
	"RefDeviceInput.name":           true,
	"RefDeviceInput.site":           true,
	"RefDeviceInput.role":           true,
	"RefInterfaceInput.name":        true,
	"RefInterfaceInput.description": true,
	"RefInterfaceInput.speed_bps":   true,
	"ExportRequest.filter":          true,
}

// requestExamples is a valid body for each operation that takes one.
var requestExamples = map[string]string{
	"POST /v1/query/timeseries": `{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-11-30T01:00:00Z"},
		"granularity": "5m", "metric": "bps", "dimensions": ["src_as"],
		"filter": {"or": [{"dimension": "src_as", "op": "in", "values": [64496]},
		                  {"dimension": "src_addr", "op": "in_cidr", "values": ["192.0.2.0/24"]}]}}`,
	"POST /v1/query/topn": `{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-12-01T00:00:00Z"},
		"metric": "bytes", "dimensions": ["src_as", "dst_as"], "limit": 20,
		"filter": {"dimension": "dst_site", "op": "not_in", "values": ["ams1"]}}`,
	"GET /v1/flows": "?from=2026-11-30T00:00:00Z&to=2026-11-30T01:00:00.5Z&limit=50&filter=" +
		url.QueryEscape(`{"and": [{"dimension": "dst_port", "op": "in", "values": [443]}, {"dimension": "src_addr", "op": "not_in_cidr", "values": ["10.0.0.0/8"]}]}`),
	"POST /v1/query/sankey": `{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-12-01T00:00:00Z"},
		"metric": "flows", "dimensions": ["src_site", "dst_site", "dst_as"]}`,
	"PUT /v1/reference/prefixes":           `{"rows": [{"prefix": "192.0.2.0/25", "site": "ams1", "role": "infrastructure"}, {"prefix": "2001:db8:77::/48"}]}`,
	"POST /v1/reference/prefixes/delete":   `{"keys": [{"prefix": "192.0.2.0/25"}]}`,
	"POST /v1/reference/prefixes/import":   "?source=ipam\nprefix,site,role\n198.51.100.0/24,fra1,customer\n",
	"PUT /v1/reference/devices":            `{"rows": [{"exporter_ip": "192.0.2.1", "name": "edge1-ams1", "site": "ams1"}]}`,
	"POST /v1/reference/devices/delete":    `{"keys": [{"exporter_ip": "192.0.2.1"}]}`,
	"POST /v1/reference/devices/import":    "?source=inventory\n{\"exporter_ip\": \"192.0.2.1\", \"name\": \"edge1-ams1\"}\n",
	"PUT /v1/reference/interfaces":         `{"rows": [{"exporter_ip": "192.0.2.1", "if_index": 512, "name": "et-0/0/2", "speed_bps": 100000000000}]}`,
	"POST /v1/reference/interfaces/delete": `{"keys": [{"exporter_ip": "192.0.2.1", "if_index": 512}]}`,
	"POST /v1/reference/interfaces/import": "?source=snmp&allow_empty=true\nexporter_ip,if_index,name\n",
	"GET /v1/exporters":                    "?window=24h",
	"GET /v1/exporters/{ip}":               "?window=90m",
	"GET /v1/exporters/{ip}/interfaces":    "?window=7d",
	"POST /v1/saved-queries":               `{"name": "Web traffic, last day", "link": "/flows/explore?q=eyJ3aW5kb3ciOiIyNGgifQ&view=top"}`,
	"PUT /v1/saved-queries/{id}":           `{"name": "Sites, TCP", "link": "/flows/sites?q=eyJmaWx0ZXIiOm51bGx9"}`,
	"POST /v1/exports": `{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-11-30T01:00:00.5Z"}, "format": "parquet",
		"filter": {"dimension": "dst_port", "op": "in", "values": [443]}}`,
}

// pathParams returns the {name} segments of a path or route pattern.
func pathParams(path string) []string {
	var out []string
	for seg := range strings.SplitSeq(path, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			out = append(out, strings.TrimSuffix(seg[1:len(seg)-1], "..."))
		}
	}
	return out
}

// concrete fills each of path's parameters from pathExamples.
func concrete(t *testing.T, path string) string {
	t.Helper()
	for _, name := range pathParams(path) {
		v, ok := pathExamples[name]
		if !ok {
			t.Errorf("%s: pathExamples has no value for {%s}", path, name)
			continue
		}
		path = strings.Replace(path, "{"+name+"}", url.PathEscape(v), 1)
	}
	return path
}

// Each query's GET link example is its POST example, as q.
func init() {
	for _, path := range []string{"/v1/query/timeseries", "/v1/query/topn", "/v1/query/sankey"} {
		body := requestExamples["POST "+path]
		requestExamples["GET "+path] = "?q=" + base64.RawURLEncoding.EncodeToString([]byte(body))
	}
}

// validateRequest checks a request body against the operation's schema.
func validateRequest(t *testing.T, op *openapi3.Operation, name, body string) {
	t.Helper()
	mt := op.RequestBody.Value.Content.Get("application/json")
	if mt == nil {
		// A file upload (text/csv): its schema is a string, which any body is.
		if op.RequestBody.Value.Content.Get("text/csv") == nil {
			t.Errorf("%s: neither an application/json nor a text/csv request body", name)
		}
		return
	}
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%s: example is not JSON: %v", name, err)
	}
	if err := mt.Schema.Value.VisitJSON(v); err != nil {
		t.Errorf("%s: example does not match the request schema: %v", name, err)
	}
}

// TestCatalogsMatchTheContract: the contract's enums are exactly the query
// package's catalogs, so neither can offer what the other refuses.
func TestCatalogsMatchTheContract(t *testing.T) {
	doc := loadContract(t)
	enum := func(name string) []string {
		ref := doc.Components.Schemas[name]
		if ref == nil {
			t.Fatalf("no schema %s", name)
		}
		var out []string
		for _, v := range ref.Value.Enum {
			out = append(out, v.(string))
		}
		return out
	}
	var dims, metrics, grans, ops []string
	for _, d := range query.Dimensions() {
		dims = append(dims, d.Name)
	}
	for _, m := range query.Metrics {
		metrics = append(metrics, string(m))
	}
	for _, g := range query.Granularities {
		grans = append(grans, g.Name)
	}
	for op := range query.Ops {
		ops = append(ops, string(op))
	}
	var contractOps []string
	for _, v := range doc.Components.Schemas["FilterCondition"].Value.Properties["op"].Value.Enum {
		contractOps = append(contractOps, v.(string))
	}
	slices.Sort(ops)
	slices.Sort(contractOps)
	for name, pair := range map[string][2][]string{
		"DimensionName":      {enum("DimensionName"), dims},
		"Metric":             {enum("Metric"), metrics},
		"Granularity":        {enum("Granularity"), grans},
		"FilterCondition.op": {contractOps, ops},
	} {
		if !slices.Equal(pair[0], pair[1]) {
			t.Errorf("%s: the contract lists %v, the query package %v", name, pair[0], pair[1])
		}
	}
}

// TestRequestBoundsMatchTheContract: each request's dimension count and
// limit bounds, and its documented default limit, are the query package's.
func TestRequestBoundsMatchTheContract(t *testing.T) {
	doc := loadContract(t)
	for name, b := range query.RequestBounds {
		ref := doc.Components.Schemas[name]
		if ref == nil {
			t.Errorf("no schema %s", name)
			continue
		}
		dims := ref.Value.Properties["dimensions"].Value
		limit := ref.Value.Properties["limit"].Value
		maxDims := -1
		if dims.MaxItems != nil {
			maxDims = int(*dims.MaxItems)
		}
		maxLimit := -1
		if limit.Max != nil {
			maxLimit = int(*limit.Max)
		}
		wantDefault := fmt.Sprintf("Absent means %d.", b.DefaultLimit)
		if int(dims.MinItems) != b.MinDims || maxDims != b.MaxDims || maxLimit != b.MaxLimit ||
			limit.Min == nil || *limit.Min != 1 || !strings.Contains(limit.Description, wantDefault) {
			t.Errorf("%s: contract dimensions %d..%d, limit ..%d (%q); code %+v",
				name, dims.MinItems, maxDims, maxLimit, limit.Description, b)
		}
	}
}

// TestParametersMatchTheContract: each GET that reads query parameters
// takes exactly the ones the contract documents.
func TestParametersMatchTheContract(t *testing.T) {
	doc := loadContract(t)
	for path, takes := range map[string][]string{
		"/v1/flows":                     flowsParams,
		"/v1/reference/prefixes":        refParams,
		"/v1/reference/devices":         refParams,
		"/v1/reference/interfaces":      refParams,
		"/v1/reference/imports":         importsParams,
		"/v1/reference/coverage":        coverageParams,
		"/v1/exporters":                 exportersParams,
		"/v1/exporters/{ip}":            exportersParams,
		"/v1/exporters/{ip}/interfaces": exportersParams,
		"/v1/dimensions/{dim}/values":   valuesParams,
		"/v1/exports":                   exportsParams,
		"/v1/exports/{id}":              nil,
		"/v1/saved-queries":             nil,
	} {
		var documented []string
		for _, p := range doc.Paths.Find(path).Get.Parameters {
			if p.Value.In == "query" {
				documented = append(documented, p.Value.Name)
			}
		}
		if !slices.Equal(documented, takes) {
			t.Errorf("%s: the contract documents %v, the handler takes %v", path, documented, takes)
		}
	}
	// Every route's wildcards are exactly its operation's path parameters,
	// each required, as OpenAPI requires and the mux implies.
	withParams := 0
	for _, rt := range newTestServer(t).routes() {
		method, path, _ := strings.Cut(rt.pattern, " ")
		var documented []string
		for _, p := range doc.Paths.Find(path).GetOperation(method).Parameters {
			if p.Value.In == "path" {
				documented = append(documented, p.Value.Name)
				if !p.Value.Required {
					t.Errorf("%s: path parameter %s is not required", rt.pattern, p.Value.Name)
				}
			}
		}
		if !slices.Equal(documented, pathParams(path)) {
			t.Errorf("%s: the contract documents path parameters %v, the route has %v", rt.pattern, documented, pathParams(path))
		}
		if len(documented) > 0 {
			withParams++
		}
	}
	if withParams == 0 {
		t.Error("no route has a path parameter; the check above checked nothing")
	}
}

// TestPathParametersAreChecked: a route with a path parameter answers a
// malformed value with its documented 400, and an exporter with no flows
// in the window with its documented 404.
// pathParamCases are bad and unseen values for each path parameter, and
// the status each must answer.
var pathParamCases = map[string]map[string]int{
	"ip":  {"not-an-address": 400, "fe80::1%25eth0": 400, "198.51.100.77": 404, "::ffff:198.51.100.77": 404},
	"dim": {"src_mac": 400, "SRC_AS": 400},
	// An id that is not one answers as one that does not exist.
	"id": {"not-an-id": 404, "0123456789ABCDEF0123456789ABCDEF": 404, "ffffffffffffffffffffffffffffffff": 404},
}

func TestPathParametersAreChecked(t *testing.T) {
	doc := loadContract(t)
	s := newTestServer(t)
	checked := 0
	for _, rt := range s.routes() {
		method, path, _ := strings.Cut(rt.pattern, " ")
		if len(pathParams(path)) == 0 {
			continue
		}
		op := doc.Paths.Find(path).GetOperation(method)
		name := pathParams(path)[0]
		cases, ok := pathParamCases[name]
		if !ok {
			t.Errorf("%s: pathParamCases has no cases for {%s}", rt.pattern, name)
			continue
		}
		for value, want := range cases {
			target := strings.Replace(path, "{"+name+"}", value, 1)
			req := httptest.NewRequest(method, target, nil)
			req.Header.Set("Authorization", "Bearer "+testToken)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			if rec.Code != want {
				t.Errorf("%s: %s answered %d, want %d: %s", rt.pattern, target, rec.Code, want, rec.Body)
				continue
			}
			resp := op.Responses.Status(rec.Code)
			if resp == nil || resp.Value == nil {
				t.Errorf("%s answered %d, which it does not document", rt.pattern, rec.Code)
				continue
			}
			var body any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if err := resp.Value.Content.Get("application/json").Schema.Value.VisitJSON(body); err != nil {
				t.Errorf("%s %s: %v", rt.pattern, target, err)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("no route with a path parameter was checked")
	}
}

// TestPathParametersMatchTheContract: each {name} in a documented path is
// a required path parameter of every operation on it and has an example,
// and no operation documents a path parameter its path lacks. Route parity
// compares paths as written, and ServeMux's {name} is the contract's, so
// the routing table follows.
func TestPathParametersMatchTheContract(t *testing.T) {
	doc := loadContract(t)
	wildcard := regexp.MustCompile(`\{([^}]+)\}`)
	used := map[string]bool{}
	for path, ops := range documented(t, doc) {
		var inPath []string
		for _, m := range wildcard.FindAllStringSubmatch(path, -1) {
			inPath = append(inPath, m[1])
			used[m[1]] = true
			if _, ok := pathExamples[m[1]]; !ok {
				t.Errorf("%s: pathExamples has no value for {%s}", path, m[1])
			}
		}
		for method, op := range ops {
			var params []string
			for _, p := range op.Parameters {
				if p.Value.In != "path" {
					continue
				}
				params = append(params, p.Value.Name)
				if !p.Value.Required {
					t.Errorf("%s %s: path parameter %s is not required", method, path, p.Value.Name)
				}
			}
			slices.Sort(params)
			want := slices.Sorted(slices.Values(inPath))
			if !slices.Equal(params, want) {
				t.Errorf("%s %s documents path parameters %v; the path has %v", method, path, params, want)
			}
		}
	}
	for name := range pathExamples {
		if !used[name] {
			t.Errorf("pathExamples has {%s}, which no documented path takes", name)
		}
	}
}

// errQuerier fails every query with err.
type errQuerier struct{ err error }

func (q errQuerier) Timeseries(context.Context, query.TimeseriesRequest) (*query.Timeseries, error) {
	return nil, q.err
}
func (q errQuerier) TopN(context.Context, query.TopNRequest) (*query.TopN, error) { return nil, q.err }
func (q errQuerier) Sankey(context.Context, query.SankeyRequest) (*query.Sankey, error) {
	return nil, q.err
}
func (q errQuerier) Flows(context.Context, query.FlowsRequest) (*query.Flows, error) {
	return nil, q.err
}
func (q errQuerier) Coverage(context.Context, query.CoverageRequest) (*query.Coverage, error) {
	return nil, q.err
}
func (q errQuerier) Values(context.Context, query.ValuesRequest) (*query.Values, error) {
	return nil, q.err
}
func (q errQuerier) Exporters(context.Context, query.ExportersRequest) (*query.Exporters, error) {
	return nil, q.err
}
func (q errQuerier) Exporter(context.Context, query.ExporterRequest) (*query.ExporterDetail, error) {
	return nil, q.err
}
func (q errQuerier) ExporterInterfaces(context.Context, query.InterfacesRequest) (*query.Interfaces, error) {
	return nil, q.err
}
func (q errQuerier) Export(context.Context, query.ExportRequest) (*query.ExportResult, error) {
	return nil, q.err
}

// TestQueryErrorsAreDocumented drives every route that runs queries into
// each kind of query failure, and checks the contract documents the status
// it answers with and its body matches.
func TestQueryErrorsAreDocumented(t *testing.T) {
	doc := loadContract(t)
	failures := map[string]error{
		"invalid": invalidErr,
		"limit":   &query.LimitError{Limit: "memory", Err: errDatabase},
		"quota":   &query.QuotaError{Err: errDatabase},
		"other":   errDatabase,
	}
	checked := 0
	for kind, ferr := range failures {
		s, err := NewServer(Options{Reference: fakeRef{}, Tokens: []Token{{Name: "t", Token: apiToken(testToken)}},
			Tenants: map[string]Tenant{DefaultTenant: {Query: errQuerier{ferr}}}, Logger: slog.New(slog.DiscardHandler),
			Exports: testExports(newFakeJobs())})
		if err != nil {
			t.Fatal(err)
		}
		for _, rt := range s.routes() {
			if !rt.queries {
				continue
			}
			method, path, _ := strings.Cut(rt.pattern, " ")
			example := requestExamples[rt.pattern]
			var req *http.Request
			if strings.HasPrefix(example, "?") {
				req = httptest.NewRequest(method, concrete(t, path)+example, nil)
			} else {
				req = httptest.NewRequest(method, concrete(t, path), strings.NewReader(example))
			}
			req.Header.Set("Authorization", "Bearer "+testToken)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			op := doc.Paths.Find(path).GetOperation(method)
			resp := op.Responses.Status(rec.Code)
			if resp == nil || resp.Value == nil {
				t.Errorf("%s, %s failure: answered %d, which it does not document", rt.pattern, kind, rec.Code)
				continue
			}
			var body any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Errorf("%s, %s failure: %v", rt.pattern, kind, err)
				continue
			}
			if err := resp.Value.Content.Get("application/json").Schema.Value.VisitJSON(body); err != nil {
				t.Errorf("%s, %s failure: %v", rt.pattern, kind, err)
			}
			checked++
		}
	}
	if checked < 4*len(failures) {
		t.Errorf("checked %d responses; expected every query route under every failure", checked)
	}
}

// TestServedContractIsTheEmbeddedOne: GET /v1/openapi.yaml sends exactly
// the compiled-in bytes, as YAML, without a token.
func TestServedContractIsTheEmbeddedOne(t *testing.T) {
	rec := httptest.NewRecorder()
	newTestServer(t).Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/v1/openapi.yaml", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/yaml" ||
		rec.Body.String() != string(openapiYAML) {
		t.Errorf("got %d %q, %d bytes", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
	}
}
