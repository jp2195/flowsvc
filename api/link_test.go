package api

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jp2195/flowsvc/query"
)

func metaQ(t *testing.T, body string) string {
	t.Helper()
	var r struct {
		Meta struct {
			Q string `json:"q"`
		} `json:"meta"`
	}
	if err := json.Unmarshal([]byte(body), &r); err != nil || r.Meta.Q == "" {
		t.Fatalf("no meta.q in %s", body)
	}
	return r.Meta.Q
}

// TestLinks: a query's GET link answers as its POST does, and meta.q is
// one canonical link however the query was written.
func TestLinks(t *testing.T) {
	s := newTestServer(t)
	for path, body := range map[string]string{
		"/v1/query/timeseries": `{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-11-30T01:00:00Z"}, "granularity": "5m", "metric": "bytes", "limit": 0, "dimensions": []}`,
		"/v1/query/topn":       `{"metric": "bps", "dimensions": ["src_as"], "time_range": {"to": "2026-11-30T01:00:00+00:00", "from": "2026-11-30T00:00:00Z"}}`,
		"/v1/query/sankey":     `{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-11-30T01:00:00Z"}, "metric": "flows", "dimensions": ["src_as", "dst_as"], "filter": null}`,
	} {
		post := send(s, testToken, "POST", path, body)
		if post.Code != 200 {
			t.Fatalf("%s POST: %d %s", path, post.Code, post.Body)
		}
		q := metaQ(t, post.Body.String())
		get := send(s, testToken, "GET", path+"?q="+q, "")
		if get.Code != 200 || get.Body.String() != post.Body.String() {
			t.Errorf("%s: GET with meta.q answered %d, not as POST did", path, get.Code)
		}
		// Writing the query differently gives the same link.
		raw := send(s, testToken, "GET", path+"?q="+base64.URLEncoding.EncodeToString([]byte(body)), "")
		if raw.Code != 200 || metaQ(t, raw.Body.String()) != q {
			t.Errorf("%s: a padded, non-canonical q answered %d with another link", path, raw.Code)
		}
		// The link holds no defaults it need not.
		decoded, _ := base64.RawURLEncoding.DecodeString(q)
		for _, absent := range []string{`"limit"`, `"filter"`, `"dimensions":[]`, `"dimensions":null`} {
			if strings.Contains(string(decoded), absent) {
				t.Errorf("%s: link %s carries %s", path, decoded, absent)
			}
		}
	}
}

func TestLinkRefusals(t *testing.T) {
	s := newTestServer(t)
	good := Link(query.TimeseriesRequest{TimeRange: query.TimeRange{From: goldenTime(), To: goldenTime().Add(time.Hour)},
		Granularity: "5m", Metric: query.MetricBytes})
	dup := base64.RawURLEncoding.EncodeToString([]byte(`{"metric": "bytes", "metric": "flows"}`))
	for name, c := range map[string]struct{ query, msg string }{
		"no q":          {"", "required"},
		"empty q":       {"?q=", "required"},
		"not base64":    {"?q=%25%25", "base64url"},
		"another param": {"?q=" + good + "&granularity=1m", "unknown parameter"},
		"q twice":       {"?q=" + good + "&q=" + good, "2 times"},
		"duplicate key": {"?q=" + dup, "twice"},
		"too long":      {"?q=" + strings.Repeat("A", base64.RawURLEncoding.EncodedLen(maxBodyBytes)+1), "longer than"},
		"not a query":   {"?q=" + base64.RawURLEncoding.EncodeToString([]byte(`[1]`)), "q:"},
		"unknown field": {"?q=" + base64.RawURLEncoding.EncodeToString([]byte(`{"granularty": "1m"}`)), "granularty"},
	} {
		rec := send(s, testToken, "GET", "/v1/query/timeseries"+c.query, "")
		if rec.Code != 400 {
			t.Errorf("%s: %d, want 400", name, rec.Code)
			continue
		}
		if e := errorOf(t, rec); !strings.HasPrefix(e.Message, "q: ") || !strings.Contains(e.Message, c.msg) {
			t.Errorf("%s: %q, want a q: message mentioning %q", name, e.Message, c.msg)
		}
	}
}

// TestLinkAndPostShareTheCache: a link and the POST it encodes are one
// query to the cache.
func TestLinkAndPostShareTheCache(t *testing.T) {
	var n atomic.Int64
	s, err := NewServer(Options{Reference: fakeRef{}, Tokens: []Token{{Name: "a", Token: apiToken(testToken)}},
		Tenants: map[string]Tenant{DefaultTenant: {Query: countingQuerier{n: &n}}}, CacheTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-11-30T01:00:00Z"}, "granularity": "5m", "metric": "bytes"}`
	q := metaQ(t, send(s, testToken, "POST", "/v1/query/timeseries", body).Body.String())
	send(s, testToken, "GET", "/v1/query/timeseries?q="+q, "")
	if got := n.Load(); got != 1 {
		t.Errorf("%d queries for one query asked twice", got)
	}
}
