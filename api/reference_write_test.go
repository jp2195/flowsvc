package api

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

const editorToken = "editor-token-0123456789"

func writeServer(t *testing.T, rec *recWriter) *Server {
	t.Helper()
	s, err := NewServer(Options{Reference: fakeRef{rec: rec},
		Tokens: []Token{
			{Name: "viewer", Token: apiToken(testToken)},
			{Name: "ops-alice", Token: apiToken(editorToken), Role: RoleEditor},
		},
		Tenants: map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestEditRoutesAreEditorsOnly: a reader gets 403 from every route that
// changes data, which the contract documents; an editor gets past it; no
// other route documents a 403 it cannot send. An owned route's 403 is
// driven by TestSavedQueryOwnership, a reference listing's by
// TestTenantWithoutReference.
func TestEditRoutesAreEditorsOnly(t *testing.T) {
	doc := loadContract(t)
	s := writeServer(t, &recWriter{})
	edits := 0
	for _, rt := range s.routes() {
		method, path, _ := strings.Cut(rt.pattern, " ")
		op := doc.Paths.Find(path).GetOperation(method)
		documents := op.Responses.Status(403) != nil
		if !rt.edits {
			if documents != (rt.owned || rt.reference) {
				t.Errorf("%s: documents a 403 %v, but can answer one %v", rt.pattern, documents, rt.owned || rt.reference)
			}
			continue
		}
		edits++
		if !documents {
			t.Errorf("%s is editors only but documents no 403", rt.pattern)
		}
		example := requestExamples[rt.pattern]
		query, payload := "", example
		if strings.HasPrefix(example, "?") {
			query, payload, _ = strings.Cut(example, "\n")
		}
		rec := send(s, testToken, method, path+query, payload)
		if rec.Code != 403 || errorOf(t, rec).Code != ErrForbidden {
			t.Errorf("%s as a reader: %d %s", rt.pattern, rec.Code, rec.Body)
		}
		if rec := send(s, editorToken, method, path+query, payload); rec.Code != 200 {
			t.Errorf("%s as an editor: %d %s", rt.pattern, rec.Code, rec.Body)
		}
	}
	if edits != 9 {
		t.Errorf("%d edit routes, want 9", edits)
	}
}

// TestTenantWithoutReference: a tenant refused reference data gets a 403 from
// every route that reads or changes it, and from no other.
func TestTenantWithoutReference(t *testing.T) {
	s, err := NewServer(Options{
		Tokens: []Token{
			{Name: "all", Token: apiToken(testToken)},
			{Name: "scoped", Token: apiToken("scoped-token"), Tenant: "scoped"}},
		Tenants:   map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}, "scoped": {Query: fakeQuerier{}, NoReference: true}},
		Reference: fakeRef{},
	})
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]int{
		"/v1/reference/prefixes": 403, "/v1/reference/devices": 403, "/v1/reference/interfaces": 403,
		"/v1/reference/imports": 403, "/v1/reference/coverage": 200, "/v1/dimensions": 200,
	} {
		if rec := send(s, "scoped-token", "GET", path, ""); rec.Code != want {
			t.Errorf("%s: %d %s, want %d", path, rec.Code, rec.Body, want)
		}
		if rec := send(s, testToken, "GET", path, ""); rec.Code != 200 {
			t.Errorf("%s for another tenant: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestWritesReachTheStore(t *testing.T) {
	rec := &recWriter{}
	s := writeServer(t, rec)
	for _, c := range []struct {
		method, path, body string
		op, want           string
	}{
		{"PUT", "/v1/reference/prefixes", `{"rows": [{"prefix": "192.0.2.9/24", "site": "ams1"}, {"prefix": "::ffff:198.51.100.0/120", "role": "x"}]}`,
			"set", "prefixes [{192.0.2.0/24 ams1 } {198.51.100.0/24  x}]"},
		{"POST", "/v1/reference/prefixes/delete", `{"keys": [{"prefix": "2001:db8::1/32"}]}`,
			"delete", "prefixes [{2001:db8::/32  }]"},
		{"PUT", "/v1/reference/devices", `{"rows": [{"exporter_ip": "::ffff:192.0.2.1", "name": "edge1"}]}`,
			"set", "devices [{192.0.2.1 edge1  }]"},
		{"POST", "/v1/reference/interfaces/delete", `{"keys": [{"exporter_ip": "192.0.2.1", "if_index": 7}]}`,
			"delete", "interfaces [{192.0.2.1 7   0}]"},
	} {
		*rec = recWriter{}
		r := send(s, editorToken, c.method, c.path, c.body)
		if r.Code != 200 || !strings.Contains(r.Body.String(), `"rows":`) {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.Code, r.Body)
			continue
		}
		got := fmt.Sprintf("%s %v", rec.set.Kind, map[string]any{"prefixes": rec.set.Prefixes, "devices": rec.set.Devices,
			"interfaces": rec.set.Interfaces}[string(rec.set.Kind)])
		if rec.op != c.op || rec.by != "ops-alice" || got != c.want {
			t.Errorf("%s %s: %s by %q: %s, want %s by ops-alice: %s", c.method, c.path, rec.op, rec.by, got, c.op, c.want)
		}
	}
}

func TestWriteRefusals(t *testing.T) {
	rec := &recWriter{}
	s := writeServer(t, rec)
	many := `{"rows": [` + strings.TrimSuffix(strings.Repeat(`{"prefix": "192.0.2.0/24"},`, maxWriteRows+1), ",") + `]}`
	for name, c := range map[string]struct{ path, body, msg string }{
		"not a prefix":    {"/v1/reference/prefixes", `{"rows": [{"prefix": "192.0.2.0/24"}, {"prefix": "192.0.2"}]}`, "rows[1].prefix"},
		"a key twice":     {"/v1/reference/prefixes", `{"rows": [{"prefix": "192.0.2.0/24"}, {"prefix": "192.0.2.7/24"}]}`, ""},
		"no rows":         {"/v1/reference/prefixes", `{"rows": []}`, "1 to 1000"},
		"too many rows":   {"/v1/reference/prefixes", many, "1 to 1000"},
		"unknown field":   {"/v1/reference/prefixes", `{"rows": [{"prefix": "192.0.2.0/24", "vrf": "a"}]}`, "vrf"},
		"site too long":   {"/v1/reference/prefixes", `{"rows": [{"prefix": "192.0.2.0/24", "site": "` + strings.Repeat("s", 256) + `"}]}`, ""},
		"control char":    {"/v1/reference/devices", `{"rows": [{"exporter_ip": "192.0.2.1", "name": "a\u0007b"}]}`, ""},
		"not an address":  {"/v1/reference/devices", `{"rows": [{"exporter_ip": "edge1"}]}`, "rows[0].exporter_ip"},
		"zoned address":   {"/v1/reference/interfaces", `{"rows": [{"exporter_ip": "fe80::1%eth0", "if_index": 1}]}`, ""},
		"delete, bad key": {"/v1/reference/devices/delete", `{"keys": [{"exporter_ip": "x"}]}`, "keys[0].exporter_ip"},
		"delete, no keys": {"/v1/reference/interfaces/delete", `{"keys": []}`, "1 to 1000"},
	} {
		*rec = recWriter{}
		method := "PUT"
		if strings.HasSuffix(c.path, "/delete") {
			method = "POST"
		}
		r := send(s, editorToken, method, c.path, c.body)
		if r.Code != 400 || !strings.Contains(errorOf(t, r).Message, c.msg) {
			t.Errorf("%s: %d %s, want 400 mentioning %q", name, r.Code, r.Body, c.msg)
		}
		if rec.op != "" {
			t.Errorf("%s: the store was asked to %s", name, rec.op)
		}
	}
	rec.err = errors.New("dial tcp 10.0.0.9:9000: connection refused")
	if r := send(s, editorToken, "PUT", "/v1/reference/prefixes", `{"rows": [{"prefix": "192.0.2.0/24"}]}`); r.Code != 500 ||
		strings.Contains(r.Body.String(), "10.0.0.9") {
		t.Errorf("store failure: %d %s", r.Code, r.Body)
	}
}

func TestImport(t *testing.T) {
	rec := &recWriter{}
	s := writeServer(t, rec)
	post := func(query, body string) *httptest.ResponseRecorder {
		*rec = recWriter{warn: rec.warn}
		return send(s, editorToken, "POST", "/v1/reference/prefixes/import"+query, body)
	}
	r := post("?source=ipam", "prefix,site,role\n192.0.2.0/24,ams1,x\n198.51.100.0/24,fra1,\n")
	if r.Code != 200 || rec.op != "import" || rec.source != "ipam" || rec.by != "ops-alice" || len(rec.set.Prefixes) != 2 ||
		!strings.Contains(r.Body.String(), `"generation":"1796170000123456789","rows":2,"warning":null`) {
		t.Errorf("CSV: %d %s; %s %s by %s, %d rows", r.Code, r.Body, rec.op, rec.source, rec.by, len(rec.set.Prefixes))
	}
	if r := post("?source=ipam", `{"prefix": "192.0.2.0/24", "site": "ams1"}`+"\n"); r.Code != 200 || len(rec.set.Prefixes) != 1 {
		t.Errorf("JSON Lines: %d %s", r.Code, r.Body)
	}
	if r := post("?source=ipam&allow_empty=true", "prefix,site\n"); r.Code != 200 || rec.op != "import" || rec.set.Len() != 0 {
		t.Errorf("an empty file, allowed: %d %s", r.Code, r.Body)
	}
	for name, c := range map[string]struct{ query, body, msg string }{
		"no source":          {"", "prefix\n192.0.2.0/24\n", "source"},
		"manual":             {"?source=manual", "prefix\n192.0.2.0/24\n", "reserved"},
		"bad source":         {"?source=IPAM!", "prefix\n192.0.2.0/24\n", "lower case"},
		"empty, not allowed": {"?source=ipam", "prefix,site\n", "allow_empty=true"},
		"bad allow_empty":    {"?source=ipam&allow_empty=yes", "prefix\n", "allow_empty"},
		"unknown parameter":  {"?source=ipam&kind=x", "prefix\n", "kind"},
		"unknown column":     {"?source=ipam", "prefix,vrf\n192.0.2.0/24,a\n", "vrf"},
		"bad row":            {"?source=ipam", "prefix\n192.0.2.0/24\nnot-a-prefix\n", "row 2"},
		"a key twice":        {"?source=ipam", "prefix\n192.0.2.0/24\n192.0.2.5/24\n", ""},
		"too large":          {"?source=ipam", "prefix\n" + strings.Repeat("192.0.2.0/24\n", maxImportBytes/13+1), "larger than"},
	} {
		r := post(c.query, c.body)
		if r.Code != 400 || !strings.Contains(errorOf(t, r).Message, c.msg) {
			t.Errorf("%s: %d %s, want 400 mentioning %q", name, r.Code, r.Body, c.msg)
		}
		if rec.op != "" {
			t.Errorf("%s: the store was asked to %s", name, rec.op)
		}
	}
	rec.warn = errors.New("delete older: timeout")
	if r := post("?source=ipam", "prefix\n192.0.2.0/24\n"); r.Code != 200 || !strings.Contains(r.Body.String(), `"warning":"the import counts`) {
		t.Errorf("a cleanup failure: %d %s", r.Code, r.Body)
	}
}
