package api

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/jp2195/netkit/secret"

	"github.com/jp2195/flowsvc/query"
)

func apiToken(s string) secret.APIToken { return secret.NewAPIToken(s) }

func serve(s *Server, method, path string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Add(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestNewServerRefusesBadTokens(t *testing.T) {
	for name, tokens := range map[string][]Token{
		"none":           nil,
		"empty name":     {{Name: "", Token: apiToken("a")}},
		"empty token":    {{Name: "a", Token: apiToken("")}},
		"unset token":    {{Name: "a"}},
		"duplicate name": {{Name: "a", Token: apiToken("s3cr3t-1")}, {Name: "a", Token: apiToken("s3cr3t-2")}},
		"shared token":   {{Name: "a", Token: apiToken("s3cr3t-1")}, {Name: "b", Token: apiToken("s3cr3t-1")}},
		"unknown role":   {{Name: "a", Token: apiToken("s3cr3t-1"), Role: "admin"}},
	} {
		// Everything else valid, so a refusal can only be the tokens'.
		_, err := NewServer(Options{Reference: fakeRef{}, Tokens: tokens, Tenants: map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}}})
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("%s: the error shows the token: %v", name, err)
		}
	}
	// The control: the same server with sound tokens of both roles starts.
	if _, err := NewServer(Options{Reference: fakeRef{}, Tenants: map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}},
		Tokens: []Token{{Name: "a", Token: apiToken("s3cr3t-1")}, {Name: "b", Token: apiToken("s3cr3t-2"), Role: RoleEditor},
			{Name: "c", Token: apiToken("s3cr3t-3"), Role: RoleReader}}}); err != nil {
		t.Errorf("sound tokens refused: %v", err)
	}
}

func TestNewServerRequiresEachTokensTenant(t *testing.T) {
	for name, opts := range map[string]Options{
		"no tenants":     {Tokens: []Token{{Name: "a", Token: apiToken("t")}}},
		"unknown tenant": {Tokens: []Token{{Name: "a", Token: apiToken("t"), Tenant: "noc"}}, Tenants: map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}}},
		"no default":     {Tokens: []Token{{Name: "a", Token: apiToken("t")}}, Tenants: map[string]Tenant{"noc": {Query: fakeQuerier{}}}},
	} {
		if _, err := NewServer(opts); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// recordingQuerier remembers that it was asked.
type recordingQuerier struct {
	fakeQuerier
	asked *string
	name  string
}

func (q recordingQuerier) Timeseries(ctx context.Context, r query.TimeseriesRequest) (*query.Timeseries, error) {
	*q.asked = q.name
	return q.fakeQuerier.Timeseries(ctx, r)
}

// TestTokensQueryAsTheirTenant: each token's queries go to its tenant.
func TestTokensQueryAsTheirTenant(t *testing.T) {
	var asked string
	s, err := NewServer(Options{Reference: fakeRef{},
		Tokens: []Token{
			{Name: "ops", Token: apiToken("ops-token")},
			{Name: "grafana", Token: apiToken("grafana-token"), Tenant: "noc"},
		},
		Tenants: map[string]Tenant{
			DefaultTenant: {Query: recordingQuerier{asked: &asked, name: DefaultTenant}},
			"noc":         {Query: recordingQuerier{asked: &asked, name: "noc"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for token, want := range map[string]string{"ops-token": DefaultTenant, "grafana-token": "noc"} {
		asked = ""
		req := httptest.NewRequest("POST", "/v1/query/timeseries", strings.NewReader(validBody+"}"))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 || asked != want {
			t.Errorf("%s: %d, asked %q, want %q", token, rec.Code, asked, want)
		}
	}
}

func TestGate(t *testing.T) {
	s, err := NewServer(Options{Reference: fakeRef{}, Tenants: map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}}, Tokens: []Token{
		{Name: "alpha", Token: apiToken("alpha-token")},
		{Name: "beta", Token: apiToken("beta-token")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		header []string
		want   int
	}{
		"first token":          {[]string{"Authorization", "Bearer alpha-token"}, 200},
		"second token":         {[]string{"Authorization", "Bearer beta-token"}, 200},
		"scheme in any case":   {[]string{"Authorization", "bEaReR alpha-token"}, 200},
		"several spaces":       {[]string{"Authorization", "Bearer   alpha-token"}, 200},
		"no header":            {nil, 401},
		"unknown token":        {[]string{"Authorization", "Bearer gamma-token"}, 401},
		"prefix of a token":    {[]string{"Authorization", "Bearer alpha"}, 401},
		"token with suffix":    {[]string{"Authorization", "Bearer alpha-token2"}, 401},
		"basic scheme":         {[]string{"Authorization", "Basic alpha-token"}, 401},
		"no scheme":            {[]string{"Authorization", "alpha-token"}, 401},
		"empty bearer":         {[]string{"Authorization", "Bearer "}, 401},
		"tab separator":        {[]string{"Authorization", "Bearer\talpha-token"}, 401},
		"trailing space":       {[]string{"Authorization", "Bearer alpha-token "}, 401},
		"two headers, both ok": {[]string{"Authorization", "Bearer alpha-token", "Authorization", "Bearer beta-token"}, 401},
	} {
		rec := serve(s, "GET", "/v1/module", tc.header...)
		if rec.Code != tc.want {
			t.Errorf("%s: %d, want %d", name, rec.Code, tc.want)
		}
		if b := rec.Body.String(); strings.Contains(b, "alpha") || strings.Contains(b, "beta") || strings.Contains(b, "gamma") {
			t.Errorf("%s: 401 body echoes the request: %s", name, rec.Body)
		}
	}
}

// TestGateNamesTheCaller: a handler behind the gate sees the matching
// token's name, whichever position it holds in the list.
func TestGateNamesTheCaller(t *testing.T) {
	tokens := []Token{{Name: "alpha", Token: apiToken("alpha-token")}, {Name: "beta", Token: apiToken("beta-token")}}
	auth, err := newAuth(tokens)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	h := auth(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = Caller(r.Context()) }))
	for _, tok := range tokens {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Authorization", "Bearer "+tok.Token.RevealSecret())
		h.ServeHTTP(httptest.NewRecorder(), req)
		if got != tok.Name {
			t.Errorf("caller %q, want %q", got, tok.Name)
		}
	}
	if Caller(httptest.NewRequest("GET", "/", nil).Context()) != "" {
		t.Error("Caller of an ungated request is not empty")
	}
}

// TestPublicRouteIsExactlyItsPattern: only the exact public method and path
// skip the gate; an unknown path is refused, not reported missing.
func TestPublicRouteIsExactlyItsPattern(t *testing.T) {
	s := newTestServer(t)
	if rec := serve(s, "GET", "/v1/openapi.yaml"); rec.Code != 200 {
		t.Errorf("GET /v1/openapi.yaml: %d", rec.Code)
	}
	for _, r := range [][2]string{
		{"POST", "/v1/openapi.yaml"},
		{"GET", "/v1/openapi.yaml/"},
		{"GET", "/v1//openapi.yaml"},
		{"GET", "/v1/nope"},
		// "/" is the UI's (TestUIServesWithoutAToken); the bare /v1 is not.
		{"GET", "/v1"},
	} {
		if rec := serve(s, r[0], r[1]); rec.Code != 401 {
			t.Errorf("%s %s without a token: %d, want 401", r[0], r[1], rec.Code)
		}
	}
	auth := []string{"Authorization", "Bearer " + testToken}
	if rec := serve(s, "GET", "/v1/nope", auth...); rec.Code != 404 {
		t.Errorf("unknown path with a token: %d, want 404", rec.Code)
	}
	if rec := serve(s, "POST", "/v1/module", auth...); rec.Code != 405 {
		t.Errorf("wrong method with a token: %d, want 405", rec.Code)
	}
}

func TestModule(t *testing.T) {
	rec := serve(newTestServer(t), "GET", "/v1/module", "Authorization", "Bearer "+testToken)
	var m Module
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.ID != "flows" || m.Version != "v0.0.0-test" || m.APIBase != "/v1" || !sameEntry(m.UIEntry, uiEntry()) || m.Capabilities == nil {
		t.Errorf("module = %+v", m)
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	s := newTestServer(t)
	for _, rec := range []*httptest.ResponseRecorder{
		serve(s, "GET", "/v1/module", "Authorization", "Bearer "+testToken),
		serve(s, "GET", "/v1/module"),
		serve(s, "GET", "/v1/openapi.yaml"),
		serve(s, "GET", "/v1/nope", "Authorization", "Bearer "+testToken),
		serve(s, "GET", "/"),
		serve(s, "GET", "/flows/explore"),
	} {
		for _, h := range []string{"Content-Security-Policy", "X-Content-Type-Options", "Referrer-Policy", "X-Frame-Options"} {
			if rec.Header().Get(h) == "" {
				t.Errorf("%d response lacks %s", rec.Code, h)
			}
		}
	}
}

// TestMetricsLabelRoutesByPattern: requests are counted under the matched
// pattern, and every unmatched path under one label.
func TestMetricsLabelRoutesByPattern(t *testing.T) {
	s := newTestServer(t)
	serve(s, "GET", "/v1/module", "Authorization", "Bearer "+testToken)
	serve(s, "GET", "/v1/module")
	serve(s, "GET", "/v1/a", "Authorization", "Bearer "+testToken)
	serve(s, "GET", "/v1/b")
	m := s.metrics
	for _, c := range []struct {
		route, code string
		want        float64
	}{
		{"GET /v1/module", "200", 1},
		{"GET /v1/module", "401", 1},
		{"unmatched", "404", 1},
		{"unmatched", "401", 1},
	} {
		if got := testutil.ToFloat64(m.requests.WithLabelValues(c.route, c.code)); got != c.want {
			t.Errorf("requests{%s,%s} = %v, want %v", c.route, c.code, got, c.want)
		}
	}
}

// TestNoRouteIsRegisteredOutsideTheTable parses this package's source and
// fails on any Handle or HandleFunc call other than NewServer's loop, since
// the contract tests can only see routes in routes().
func TestNoRouteIsRegisteredOutsideTheTable(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	calls := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
					return true
				}
				calls++
				if fn.Name.Name != "NewServer" {
					t.Errorf("%s: %s called in %s; register routes in routes() only",
						fset.Position(call.Pos()), sel.Sel.Name, fn.Name.Name)
				}
				return true
			})
		}
	}
	if calls != 1 {
		t.Errorf("found %d Handle calls, want exactly NewServer's one", calls)
	}
}

// sameEntry compares two ui_entry values, nil included.
func sameEntry(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
