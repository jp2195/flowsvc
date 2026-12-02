package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jp2195/flowsvc/query"
)

const validBody = `{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-11-30T01:00:00Z"}, "granularity": "5m", "metric": "bytes"`

func post(s *Server, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/v1/query/timeseries", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func errorOf(t *testing.T, rec *httptest.ResponseRecorder) ErrorBody {
	t.Helper()
	var e ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("not an ErrorResponse: %s", rec.Body)
	}
	return e.Error
}

func TestTimeseriesBadRequests(t *testing.T) {
	s := newTestServer(t)
	for name, c := range map[string]struct{ body, msg string }{
		"not JSON":         {"{", "body:"},
		"unknown field":    {validBody + `, "granularty": "1m"}`, "granularty"},
		"trailing data":    {validBody + `} {}`, "after the JSON object"},
		"duplicate key":    {validBody + `, "metric": "flows"}`, "twice"},
		"wrong type":       {validBody + `, "limit": "ten"}`, "body:"},
		"too large":        {validBody + `, "dimensions": ["` + strings.Repeat("x", maxBodyBytes) + `"]}`, "larger than"},
		"query refuses it": {validBody + `, "limit": 49}`, "granularity"},
	} {
		rec := post(s, c.body)
		if rec.Code != 400 {
			t.Errorf("%s: %d, want 400", name, rec.Code)
			continue
		}
		if e := errorOf(t, rec); e.Code != ErrInvalidParam || !strings.Contains(e.Message, c.msg) {
			t.Errorf("%s: %+v, want invalid_param mentioning %q", name, e, c.msg)
		}
	}
}

func TestCheckDuplicateKeys(t *testing.T) {
	for body, dup := range map[string]bool{
		`{"a": 1, "b": 2}`:                          false,
		`{"a": 1, "a": 2}`:                          true,
		`{"a": {"b": 1}, "b": {"b": 2}}`:            false,
		`{"a": {"b": 1, "b": 2}}`:                   true,
		`{"a": [{"b": 1}, {"b": 2}], "c": "a"}`:     false,
		`{"a": [{"b": 1, "b": 2}]}`:                 true,
		`{"a": [1, "a", {"a": 1}], "b": 1, "b": 1}`: true,
		`{"a": "b", "b": "a"}`:                      false,
		`{"a": {}, "a": []}`:                        true,
		`[{"a": 1}, {"a": 1}]`:                      false,
	} {
		if err := checkDuplicateKeys([]byte(body)); (err != nil) != dup {
			t.Errorf("%s: %v, want duplicate=%v", body, err, dup)
		}
	}
}

// TestLimitsAndQuotas: a query stopped at a tenant's limit answers 422, and
// one refused by its quota 429; neither carries ClickHouse's text.
func TestLimitsAndQuotas(t *testing.T) {
	s := newTestServer(t)
	for limit, want := range map[int]struct {
		code int
		err  string
		msg  string
	}{
		48: {422, ErrLimitExceeded, "rows read limit"},
		47: {429, ErrRateLimited, "quota"},
	} {
		rec := post(s, validBody+fmt.Sprintf(`, "limit": %d}`, limit))
		e := errorOf(t, rec)
		if rec.Code != want.code || e.Code != want.err || !strings.Contains(e.Message, want.msg) || strings.Contains(e.Message, "10.0.0.9") {
			t.Errorf("limit %d: %d %+v, want %d %s", limit, rec.Code, e, want.code, want.err)
		}
	}
}

// TestInternalErrorsGoToTheLog: a database failure answers 500 with a
// reference, and only the log, under that reference, holds the cause.
func TestInternalErrorsGoToTheLog(t *testing.T) {
	var log bytes.Buffer
	s, err := NewServer(Options{Reference: fakeRef{},
		Tokens:  []Token{{Name: "ops", Token: apiToken(testToken)}},
		Tenants: map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}}, Logger: slog.New(slog.NewTextHandler(&log, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := post(s, validBody+`, "limit": 50}`)
	if rec.Code != 500 {
		t.Fatalf("%d, want 500", rec.Code)
	}
	e := errorOf(t, rec)
	m := regexp.MustCompile(`^internal error; the server log records the cause under ref=([0-9a-f]{16})$`).FindStringSubmatch(e.Message)
	if e.Code != ErrInternal || m == nil {
		t.Fatalf("%+v", e)
	}
	if strings.Contains(rec.Body.String(), "10.0.0.9") {
		t.Errorf("the response carries the cause: %s", rec.Body)
	}
	line := log.String()
	if !strings.Contains(line, "ref="+m[1]) || !strings.Contains(line, "10.0.0.9:9000") || !strings.Contains(line, "caller=ops") {
		t.Errorf("log lacks the ref, cause or caller: %s", line)
	}
	if strings.Contains(line, "hunter2") {
		t.Errorf("log carries a password: %s", line)
	}
}

func TestTimeseriesWireShape(t *testing.T) {
	ts := goldenTimeseries()
	r := newTimeseriesResponse(&ts)
	b, _ := json.Marshal(r)
	for _, want := range []string{
		`"timestamps":["2026-11-30T12:00:00Z","2026-11-30T12:05:00Z"]`,
		`"key":{"exporter_ip":"192.0.2.1","src_as":64496}`,
		`"key":null,"other":true`,
		`"time_range":{"from":"2026-11-30T12:00:00Z","to":"2026-11-30T12:10:00Z"}`,
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("response lacks %s:\n%s", want, b)
		}
	}
	total := query.Timeseries{Dimensions: []string{}, Timestamps: []time.Time{goldenTime()},
		Series: []query.Series{{Key: []any{}, Values: []float64{1}}}}
	b, _ = json.Marshal(newTimeseriesResponse(&total))
	if !strings.Contains(string(b), `"key":{}`) {
		t.Errorf("a total series' key is not {}: %s", b)
	}
}

func TestCatalog(t *testing.T) {
	c := newCatalog()
	ops := map[string]string{}
	for _, d := range c.Dimensions {
		ops[d.Name] = strings.Join(d.Ops, ",")
	}
	if ops["src_addr"] != "in,not_in,in_cidr,not_in_cidr" || ops["src_as"] != "in,not_in" || ops["src_site"] != "in,not_in" {
		t.Errorf("ops = %v", ops)
	}
	if c.MaxRawRangeSecond != 7*24*3600 || len(c.Granularities) == 0 || len(c.Metrics) != 5 {
		t.Errorf("catalog = %+v", c)
	}
}

func TestTopNAndSankeyWireShape(t *testing.T) {
	topn := goldenTopN()
	b, _ := json.Marshal(newTopNResponse(&topn))
	for _, want := range []string{
		`"rows":[{"key":{"dst_addr":"203.0.113.1","src_as":64496},"value":3000}`,
		`"other":12.5,"total":3512.5`,
		`"meta":{"source":"rollup_1h","metric":"bytes","dimensions":["src_as","dst_addr"]`,
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("top-N lacks %s:\n%s", want, b)
		}
	}
	sk := goldenSankey()
	b, _ = json.Marshal(newSankeyResponse(&sk))
	for _, want := range []string{
		`"nodes":[{"dimension":"src_site","value":"ams1"},{"dimension":"dst_as","value":64511}]`,
		`"links":[{"source":0,"target":1,"value":7}]`,
		`"other":null,"total":7`,
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("Sankey lacks %s:\n%s", want, b)
		}
	}
}

func TestTopNAndSankeyErrors(t *testing.T) {
	s := newTestServer(t)
	for path, c := range map[string]struct {
		body string
		code int
	}{
		"/v1/query/topn":   {`{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-11-30T01:00:00Z"}, "metric": "bytes", "dimensions": ["src_as"], "limit": 999}`, 500},
		"/v1/query/sankey": {`{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-11-30T01:00:00Z"}, "metric": "bytes", "dimensions": ["src_as", "dst_as"], "limit": 499}`, 400},
	} {
		req := httptest.NewRequest("POST", path, strings.NewReader(c.body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != c.code {
			t.Errorf("%s: %d, want %d: %s", path, rec.Code, c.code, rec.Body)
		}
	}
}

func getFlows(s *Server, query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/v1/flows"+query, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestFlowsParameters(t *testing.T) {
	s := newTestServer(t)
	const r = "from=2026-11-30T00:00:00Z&to=2026-11-30T01:00:00Z"
	if rec := getFlows(s, "?"+r); rec.Code != 200 {
		t.Fatalf("valid: %d %s", rec.Code, rec.Body)
	}
	for name, c := range map[string]struct{ query, msg string }{
		"no from":           {"?to=2026-11-30T01:00:00Z", "from:"},
		"bad time":          {"?from=yesterday&to=2026-11-30T01:00:00Z", "from:"},
		"unknown parameter": {"?" + r + "&granularity=1m", "granularity"},
		"repeated":          {"?" + r + "&limit=5&limit=6", "2 times"},
		"bad limit":         {"?" + r + "&limit=0", "limit"},
		"filter not JSON":   {"?" + r + "&filter=" + url.QueryEscape("{"), "filter:"},
		"filter field":      {"?" + r + "&filter=" + url.QueryEscape(`{"dim": "src_as"}`), "filter:"},
		"filter duplicate":  {"?" + r + "&filter=" + url.QueryEscape(`{"dimension": "src_as", "dimension": "dst_as", "op": "in", "values": [1]}`), "twice"},
		"filter trailing":   {"?" + r + "&filter=" + url.QueryEscape(`{"and": []} 1`), "after"},
	} {
		rec := getFlows(s, c.query)
		if rec.Code != 400 {
			t.Errorf("%s: %d, want 400", name, rec.Code)
			continue
		}
		if e := errorOf(t, rec); e.Code != ErrInvalidParam || !strings.Contains(e.Message, c.msg) {
			t.Errorf("%s: %+v, want a message mentioning %q", name, e, c.msg)
		}
	}
	if rec := getFlows(s, "?"+r+"&limit=999"); rec.Code != 500 {
		t.Errorf("database failure: %d", rec.Code)
	}
}

func TestFlowsWireShape(t *testing.T) {
	f := goldenFlows()
	b, _ := json.Marshal(newFlowsResponse(&f))
	for _, want := range []string{
		`"ts":"2026-11-30T12:00:00.123456789Z"`,
		`"src_addr":"198.51.100.7","dst_addr":"2001:db8::9","src_port":51515`,
		`"next_cursor":"eyJ0IjoxfQ"`,
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("flows lack %s:\n%s", want, b)
		}
	}
	last := query.Flows{Flows: []query.Flow{}}
	b, _ = json.Marshal(newFlowsResponse(&last))
	if !strings.Contains(string(b), `"data":[],"meta":{"next_cursor":null`) {
		t.Errorf("last page: %s", b)
	}
}
