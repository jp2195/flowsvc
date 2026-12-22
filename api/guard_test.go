package api

import (
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/jp2195/flowsvc/query"
)

// countingQuerier counts the queries that reach it.
type countingQuerier struct {
	fakeQuerier
	n *atomic.Int64
}

func (q countingQuerier) Timeseries(ctx context.Context, r query.TimeseriesRequest) (*query.Timeseries, error) {
	q.n.Add(1)
	return q.fakeQuerier.Timeseries(ctx, r)
}

func (q countingQuerier) TopN(ctx context.Context, r query.TopNRequest) (*query.TopN, error) {
	q.n.Add(1)
	return q.fakeQuerier.TopN(ctx, r)
}

func (q countingQuerier) Flows(ctx context.Context, r query.FlowsRequest) (*query.Flows, error) {
	q.n.Add(1)
	return q.fakeQuerier.Flows(ctx, r)
}

func send(s *Server, token, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestRateLimit(t *testing.T) {
	s, err := NewServer(Options{Reference: fakeRef{},
		Tokens: []Token{
			{Name: "a", Token: apiToken("a-token"), Tenant: "slow"},
			{Name: "b", Token: apiToken("b-token"), Tenant: "slow"},
			{Name: "c", Token: apiToken("c-token")},
		},
		Tenants: map[string]Tenant{
			"slow":        {Query: fakeQuerier{}, RequestsPerSecond: 0.01, Burst: 2},
			DefaultTenant: {Query: fakeQuerier{}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	body := validBody + "}"
	// The burst is the tenant's, shared by its tokens.
	for i, token := range []string{"a-token", "b-token"} {
		if rec := send(s, token, "POST", "/v1/query/timeseries", body); rec.Code != 200 {
			t.Fatalf("request %d: %d", i+1, rec.Code)
		}
	}
	rec := send(s, "a-token", "POST", "/v1/query/topn", `{}`)
	if rec.Code != 429 {
		t.Fatalf("over the limit: %d %s", rec.Code, rec.Body)
	}
	if e := errorOf(t, rec); e.Code != ErrRateLimited || !strings.Contains(e.Message, "0.01 a second") {
		t.Errorf("429 body: %+v", e)
	}
	if secs, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || secs < 90 || secs > 100 {
		t.Errorf("Retry-After %q, want about 100 s", rec.Header().Get("Retry-After"))
	}
	if h := loadContract(t).Components.Responses["RateLimited"].Value.Headers["Retry-After"]; h == nil {
		t.Error("the contract's RateLimited response does not document Retry-After")
	}
	// Another tenant, and routes that run no queries, are not limited.
	if rec := send(s, "c-token", "POST", "/v1/query/timeseries", body); rec.Code != 200 {
		t.Errorf("another tenant: %d", rec.Code)
	}
	if rec := send(s, "a-token", "GET", "/v1/dimensions", ""); rec.Code != 200 {
		t.Errorf("a route with no query: %d", rec.Code)
	}
	if got := testutil.ToFloat64(s.metrics.rejected.WithLabelValues("slow")); got != 1 {
		t.Errorf("rate_limited_total{slow} = %v", got)
	}
}

func TestBadLimitsAreRefused(t *testing.T) {
	for name, tn := range map[string]Tenant{
		"negative rate": {Query: fakeQuerier{}, RequestsPerSecond: -1, Burst: 1},
		"no burst":      {Query: fakeQuerier{}, RequestsPerSecond: 1},
	} {
		_, err := NewServer(Options{Reference: fakeRef{}, Tokens: []Token{{Name: "a", Token: apiToken("t")}},
			Tenants: map[string]Tenant{DefaultTenant: tn}})
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCache(t *testing.T) {
	var n atomic.Int64
	s, err := NewServer(Options{Reference: fakeRef{},
		Tokens: []Token{
			{Name: "a", Token: apiToken("a-token")},
			{Name: "b", Token: apiToken("b-token")},
			{Name: "c", Token: apiToken("c-token"), Tenant: "other"},
		},
		Tenants: map[string]Tenant{
			DefaultTenant: {Query: countingQuerier{n: &n}},
			"other":       {Query: countingQuerier{n: &n}},
		},
		CacheTTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.cache.now = func() time.Time { return now }
	asked := func(token, path, body string) int64 {
		t.Helper()
		before := n.Load()
		if rec := send(s, token, "POST", path, body); rec.Code != 200 && rec.Code != 500 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return n.Load() - before
	}
	q := `{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-11-30T01:00:00Z"}, "granularity": "5m", "metric": "bytes"}`
	same := `{"metric":"bytes","granularity":"5m","time_range":{"to":"2026-11-30T01:00:00Z","from":"2026-11-30T00:00:00Z"}}`
	for _, c := range []struct {
		name, token, path, body string
		want                    int64
	}{
		{"first", "a-token", "/v1/query/timeseries", q, 1},
		{"again", "a-token", "/v1/query/timeseries", q, 0},
		{"another token, same tenant", "b-token", "/v1/query/timeseries", q, 0},
		{"the same, written differently", "a-token", "/v1/query/timeseries", same, 0},
		{"seconds apart, the same buckets", "a-token", "/v1/query/timeseries",
			strings.NewReplacer("00:00:00Z", "00:00:07Z", "01:00:00Z", "00:58:07Z").Replace(q), 0},
		{"another tenant", "c-token", "/v1/query/timeseries", q, 1},
		{"another endpoint", "a-token", "/v1/query/topn", `{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-11-30T01:00:00Z"}, "metric": "bytes", "dimensions": ["src_as"]}`, 1},
		{"another request", "a-token", "/v1/query/timeseries", strings.Replace(q, "5m", "1m", 1), 1},
		{"a failure", "a-token", "/v1/query/timeseries", strings.Replace(q, `"bytes"`, `"bytes", "limit": 50`, 1), 1},
		{"the failure again", "a-token", "/v1/query/timeseries", strings.Replace(q, `"bytes"`, `"bytes", "limit": 50`, 1), 1},
	} {
		if got := asked(c.token, c.path, c.body); got != c.want {
			t.Errorf("%s: %d queries, want %d", c.name, got, c.want)
		}
	}
	now = now.Add(30 * time.Second)
	if got := asked("a-token", "/v1/query/timeseries", q); got != 1 {
		t.Errorf("after the TTL: %d queries, want 1", got)
	}
	// Flow pages are never cached.
	for range 2 {
		before := n.Load()
		send(s, "a-token", "GET", "/v1/flows?from=2026-11-30T00:00:00Z&to=2026-11-30T01:00:00Z", "")
		if n.Load()-before != 1 {
			t.Error("a flows page came from the cache")
		}
	}
	if hits := testutil.ToFloat64(s.metrics.cache.WithLabelValues("hit")); hits != 4 {
		t.Errorf("cache hits = %v, want 4", hits)
	}
}

func TestCacheFull(t *testing.T) {
	c := newResponseCache(time.Minute, 2, 1000)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	c.put("a", []byte("A"))
	c.put("b", []byte("B"))
	c.put("c", []byte("C")) // full of live answers: not stored
	if _, ok := c.get("c"); ok {
		t.Error("stored past the cap")
	}
	now = now.Add(time.Minute)
	c.put("c", []byte("C")) // a and b have expired, so c fits
	if b, ok := c.get("c"); !ok || string(b) != "C" || len(c.entries) != 1 {
		t.Errorf("after expiry: %q %v, %d entries", b, ok, len(c.entries))
	}
}

// TestCacheBytes: what is held stays under the byte bound, however an entry
// leaves or is replaced.
func TestCacheBytes(t *testing.T) {
	c := newResponseCache(time.Minute, 100, 100)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	body := func(n int) []byte { return make([]byte, n) }
	c.put("a", body(59))
	c.put("b", body(59)) // 120 bytes in all: not stored
	if _, ok := c.get("b"); ok || c.bytes != 60 {
		t.Errorf("stored past the bound: %v, %d bytes", ok, c.bytes)
	}
	c.put("a", body(89)) // in place of the first
	if b, ok := c.get("a"); !ok || len(b) != 89 || c.bytes != 90 {
		t.Errorf("replaced: %d bytes of body, %d held", len(b), c.bytes)
	}
	now = now.Add(time.Minute)
	c.put("b", body(99))
	if _, ok := c.get("b"); !ok || c.bytes != 100 {
		t.Errorf("after expiry: %v, %d bytes", ok, c.bytes)
	}
	now = now.Add(time.Minute)
	if _, ok := c.get("b"); ok || c.bytes != 0 {
		t.Errorf("an expired entry still counts: %d bytes", c.bytes)
	}
}

// TestLimitedRoutesDocument429: every route behind the request limit
// answers 429 once its tenant is over it, and the contract documents that
// 429 with Retry-After; no other route documents one it cannot send.
func TestLimitedRoutesDocument429(t *testing.T) {
	doc := loadContract(t)
	s, err := NewServer(Options{Reference: fakeRef{},
		Tokens:  []Token{{Name: "a", Token: apiToken(testToken)}},
		Tenants: map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}, RequestsPerSecond: 0.001, Burst: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	limited := 0
	for _, rt := range s.routes() {
		method, path, _ := strings.Cut(rt.pattern, " ")
		op := doc.Paths.Find(path).GetOperation(method)
		documents := op.Responses.Status(429) != nil
		if !rt.queries && !rt.limited && !rt.edits {
			if documents {
				t.Errorf("%s documents a 429 but is not limited", rt.pattern)
			}
			continue
		}
		limited++
		if !documents {
			t.Errorf("%s is limited but documents no 429", rt.pattern)
		}
		// Spend the tenant's whole bucket, then ask again.
		s, _ = NewServer(Options{Reference: fakeRef{}, Tokens: []Token{{Name: "a", Token: apiToken(testToken)}},
			Tenants: map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}, RequestsPerSecond: 0.001, Burst: 1}}})
		send(s, testToken, method, concrete(t, path), "")
		if rec := send(s, testToken, method, concrete(t, path), ""); rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
			t.Errorf("%s over the limit: %d, Retry-After %q", rt.pattern, rec.Code, rec.Header().Get("Retry-After"))
		}
	}
	if limited == 0 {
		t.Fatal("no limited route")
	}
}
