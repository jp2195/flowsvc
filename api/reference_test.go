package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jp2195/flowsvc/query"
)

func refList(t *testing.T, s *Server, path string) (int, []map[string]any, ListMeta) {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	var body struct {
		Data []map[string]any `json:"data"`
		Meta ListMeta         `json:"meta"`
	}
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, body.Data, body.Meta
}

func keys(rows []map[string]any, field string) string {
	var out []string
	for _, r := range rows {
		mark := ""
		if r["effective"] == false {
			mark = " (overridden)"
		}
		out = append(out, fmt.Sprint(r[field])+mark)
	}
	return strings.Join(out, ", ")
}

func TestReferenceListing(t *testing.T) {
	s := newTestServer(t)
	for name, c := range map[string]struct {
		query string
		want  string
		total int
	}{
		"everything":        {"", "192.0.2.0/25, 192.0.2.0/25 (overridden), 198.51.100.0/24, 2001:db8:10::/48, 2001:db8:40::/48", 5},
		"an address":        {"?q=192.0.2.77", "192.0.2.0/25, 192.0.2.0/25 (overridden)", 2},
		"an IPv6 address":   {"?q=2001:db8:40::9", "2001:db8:40::/48", 1},
		"a covering prefix": {"?q=" + url.QueryEscape("2001:db8::/32"), "2001:db8:10::/48, 2001:db8:40::/48", 2},
		"text":              {"?q=AMS1", "192.0.2.0/25, 2001:db8:10::/48", 2},
		"who changed it":    {"?q=ops-token", "192.0.2.0/25", 1},
		"a source":          {"?source=netbox", "192.0.2.0/25 (overridden), 198.51.100.0/24, 2001:db8:10::/48", 3},
		"your own":          {"?source=manual", "192.0.2.0/25, 2001:db8:40::/48", 2},
		"a page":            {"?limit=2&offset=1", "192.0.2.0/25 (overridden), 198.51.100.0/24", 5},
		"past the end":      {"?offset=10", "", 5},
		"filter and page":   {"?source=netbox&limit=1&offset=1", "198.51.100.0/24", 3},
		"nothing":           {"?q=no-such-site", "", 0},
	} {
		code, rows, meta := refList(t, s, "/v1/reference/prefixes"+c.query)
		if code != 200 {
			t.Errorf("%s: %d", name, code)
			continue
		}
		if got := keys(rows, "prefix"); got != c.want || meta.Total != c.total {
			t.Errorf("%s: %q total %d, want %q total %d", name, got, meta.Total, c.want, c.total)
		}
	}
	_, rows, _ := refList(t, s, "/v1/reference/devices?q=192.0.2.1")
	if keys(rows, "name") != "edge1-ams1" {
		t.Errorf("devices by address: %v", rows)
	}
	_, rows, _ = refList(t, s, "/v1/reference/interfaces?q=transit")
	if keys(rows, "name") != "et-0/0/2" || rows[0]["speed_bps"] != float64(100_000_000_000) {
		t.Errorf("interfaces by description: %v", rows)
	}
}

func TestReferenceRefusals(t *testing.T) {
	s := newTestServer(t)
	for _, q := range []string{"?limit=0", "?limit=1001", "?offset=-1", "?limit=x", "?site=ams1", "?q=a&q=b"} {
		if code, _, _ := refList(t, s, "/v1/reference/prefixes"+q); code != 400 {
			t.Errorf("%s: %d, want 400", q, code)
		}
	}
	for _, q := range []string{"?limit=0", "?limit=501", "?q=x"} {
		if code, _, _ := refList(t, s, "/v1/reference/imports"+q); code != 400 {
			t.Errorf("imports %s: %d, want 400", q, code)
		}
	}
	broken, err := NewServer(Options{Reference: fakeRef{err: errors.New("dial tcp: refused")},
		Tokens: []Token{{Name: "t", Token: apiToken(testToken)}}, Tenants: map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/reference/prefixes", "/v1/reference/imports"} {
		if code, _, _ := refList(t, broken, path); code != 500 {
			t.Errorf("%s with the store down: %d, want 500", path, code)
		}
	}
}

func TestImportsWireShape(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/reference/imports?limit=1", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	newTestServer(t).Handler().ServeHTTP(rec, req)
	want := `{"data":[{"kind":"prefixes","source":"netbox","generation":"1796170000123456789","rows":1194,"finished_at":"2026-11-30T12:00:00.000Z","changed_by":"flowctl","current":true}]}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Errorf("imports:\n%s\nwant\n%s", got, want)
	}
}

func TestNewServerRequiresReference(t *testing.T) {
	if _, err := NewServer(Options{Tokens: []Token{{Name: "a", Token: apiToken("t")}},
		Tenants: map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}}}); err == nil {
		t.Error("accepted no Reference")
	}
}

func TestCoverageWire(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest("GET", "/v1/reference/coverage?hours=24&unmatched=5", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	for _, want := range []string{
		`"bytes":1700,"src_site_known":0.8235294117647058,"dst_site_known":0.17647058823529413`,
		`"exporters":{"seen":2,"named":1},"interfaces":{"seen":3,"named":1}`,
		`"blocks":[{"prefix":"203.0.113.0/24","bytes":1400},{"prefix":"2001:db8:77::/48","bytes":300}]`,
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("coverage lacks %s:\n%s", want, rec.Body)
		}
	}
	empty := newCoverageResponse(&query.Coverage{Blocks: []query.Block{}})
	if empty.Data.SrcSiteKnown != nil || empty.Data.DstSiteKnown != nil || empty.Data.Unmatched.Blocks == nil {
		t.Errorf("no traffic: %+v", empty.Data)
	}
	for _, q := range []string{"?hours=0", "?hours=721", "?unmatched=101", "?site=x"} {
		if code, _, _ := refList(t, s, "/v1/reference/coverage"+q); code != 400 {
			t.Errorf("%s: %d, want 400", q, code)
		}
	}
	if code, _, _ := refList(t, s, "/v1/reference/coverage?hours=13"); code != 500 {
		t.Errorf("a database failure: %d", code)
	}
}

func TestValuesEndpoint(t *testing.T) {
	s := newTestServer(t)
	rec := send(s, testToken, "GET", "/v1/dimensions/exporter_ip/values?q=edge&limit=5", "")
	for _, want := range []string{`{"value":"192.0.2.1","label":"edge1-ams1","bytes":3510}`, `{"value":64496,"label":null,"bytes":3000}`, `"source":"rollup_1h"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("values lack %s:\n%s", want, rec.Body)
		}
	}
	for _, q := range []string{"?limit=0", "?limit=51", "?dim=src_as", "?q=a&q=b"} {
		if r := send(s, testToken, "GET", "/v1/dimensions/src_as/values"+q, ""); r.Code != 400 {
			t.Errorf("%s: %d, want 400", q, r.Code)
		}
	}
	if r := send(s, testToken, "GET", "/v1/dimensions/src_as/values?q=fail", ""); r.Code != 500 {
		t.Errorf("a database failure: %d", r.Code)
	}
}
