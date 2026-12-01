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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

const testToken = "test-token-0123456789"

func newTestServer(t *testing.T) *Server {
	t.Helper()
	s, err := NewServer(Options{
		Tokens:  []Token{{Name: "test", Token: apiToken(testToken)}},
		Version: "v0.0.0-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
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

func routed(t *testing.T, s *Server) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, p := range s.routePatterns() {
		method, path, ok := strings.Cut(p, " ")
		if !ok {
			t.Fatalf("route pattern %q has no method", p)
		}
		if prev, dup := out[path]; dup {
			t.Errorf("path %s is registered twice (%s and %s)", path, prev, method)
		}
		out[path] = method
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

	for path, method := range routes {
		ops, ok := docs[path]
		if !ok {
			t.Errorf("route %s %s is served but absent from api/openapi.yaml", method, path)
			continue
		}
		if _, ok := ops[method]; !ok {
			t.Errorf("route %s %s is served but api/openapi.yaml documents another method", method, path)
		}
	}
	for path, ops := range docs {
		method, ok := routes[path]
		if !ok {
			t.Errorf("api/openapi.yaml documents %s but nothing serves it", path)
			continue
		}
		for m := range ops {
			if m != method {
				t.Errorf("api/openapi.yaml documents %s %s but the mux serves %s", m, path, method)
			}
		}
	}
	// With a token, past the gate, 404 means the mux matched nothing.
	for path, ops := range docs {
		for method := range ops {
			req := httptest.NewRequest(method, path, nil)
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
			s.Handler().ServeHTTP(rec, httptest.NewRequest(method, path, nil))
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
	return map[string][]any{
		"Module": {
			Module{ID: ModuleID, Title: "Flows", Version: "v1.2.3", APIBase: "/v1", UIEntry: &ui, Capabilities: []string{"example"}},
			Module{ID: ModuleID, Title: "Flows", Version: "dev", APIBase: "/v1", UIEntry: nil, Capabilities: []string{}},
		},
		"ErrorResponse": {
			ErrorResponse{Error: ErrorBody{Code: ErrUnauthorized, Message: "missing or unrecognized bearer token"}},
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
			req := httptest.NewRequest(method, path, nil)
			req.Header.Set("Authorization", "Bearer "+testToken)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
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
			var body any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Errorf("%s %s: body is not JSON: %v", method, path, err)
				continue
			}
			if err := mt.Schema.Value.VisitJSON(body); err != nil {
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
			if !required[name] {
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
