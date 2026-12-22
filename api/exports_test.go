package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jp2195/flowsvc/exports"
	"github.com/jp2195/flowsvc/query"
)

// blockQuerier's exports wait until the test releases them, with the
// error to fail with or nil, or until their context ends.
type blockQuerier struct {
	fakeQuerier
	started chan query.ExportRequest
	release chan error
}

func newBlockQuerier() blockQuerier {
	return blockQuerier{started: make(chan query.ExportRequest, 16), release: make(chan error, 16)}
}

func (b blockQuerier) Export(ctx context.Context, r query.ExportRequest) (*query.ExportResult, error) {
	b.started <- r
	select {
	case err := <-b.release:
		if err != nil {
			return nil, err
		}
		return &query.ExportResult{Rows: 7, Bytes: 99}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

const otherToken = "other-token-0123456789"

// exportServer has two tenants: default, whose token is testToken (a
// reader), and other, whose token is otherToken.
func exportServer(t *testing.T, q Querier, o ExportOptions, logger *slog.Logger) *Server {
	t.Helper()
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	s, err := NewServer(Options{Reference: fakeRef{},
		Tokens:  []Token{{Name: "reader", Token: apiToken(testToken)}, {Name: "theirs", Token: apiToken(otherToken), Tenant: "other"}},
		Tenants: map[string]Tenant{DefaultTenant: {Query: q}, "other": {Query: q}},
		Exports: o, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s
}

const exportBody = `{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-11-30T01:00:00Z"}, "format": "csv",
	"filter": {"dimension": "dst_port", "op": "in", "values": [443]}}`

func startExport(t *testing.T, s *Server, token, body string) WireExport {
	t.Helper()
	rec := send(s, token, "POST", "/v1/exports", body)
	if rec.Code != 202 {
		t.Fatalf("POST /v1/exports = %d %s", rec.Code, rec.Body)
	}
	var resp ExportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if loc := rec.Header().Get("Location"); loc != "/v1/exports/"+resp.Data.ID {
		t.Errorf("Location = %q, id %q", loc, resp.Data.ID)
	}
	return resp.Data
}

func getExport(t *testing.T, s *Server, token, id string) (int, WireExport) {
	t.Helper()
	rec := send(s, token, "GET", "/v1/exports/"+id, "")
	var resp ExportResponse
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, resp.Data
}

// waitState polls GET /v1/exports/{id} until the job is in state.
func waitState(t *testing.T, s *Server, token, id string, state exports.State) WireExport {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		code, j := getExport(t, s, token, id)
		if code == 200 && j.State == string(state) {
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s: %d %+v, want %s", id, code, j, state)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestExportLifecycle: a reader's export is queued, runs as its tenant
// with the request it made, the server's collection and a key of the
// tenant's, and ends done with what it wrote. Each state is recorded in
// order, each newer than the last.
func TestExportLifecycle(t *testing.T) {
	q := newBlockQuerier()
	jobs := newFakeJobs()
	s := exportServer(t, q, testExports(jobs), nil)
	j := startExport(t, s, testToken, exportBody)
	if j.State != "queued" || j.Format != "csv" || j.CreatedBy != "reader" || j.ObjectKey != nil || j.Rows != nil ||
		j.TimeRange.From != "2026-11-30T00:00:00Z" || string(j.Filter) != `{"dimension":"dst_port","op":"in","values":[443]}` ||
		!exports.ValidID(j.ID) {
		t.Errorf("queued = %+v", j)
	}
	r := <-q.started
	key := "default/" + time.Now().UTC().Format("2006-01-02") + "/" + j.ID + ".csv"
	if r.Collection != "flowsvc_exports" || r.Key != key || r.Format != query.ExportCSV || r.Filter == nil ||
		r.Filter.Dimension != "dst_port" || !r.TimeRange.To.Equal(time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)) {
		t.Errorf("export request = %+v", r)
	}
	running := waitState(t, s, testToken, j.ID, exports.Running)
	if running.StartedAt == nil || running.FinishedAt != nil {
		t.Errorf("running = %+v", running)
	}
	q.release <- nil
	done := waitState(t, s, testToken, j.ID, exports.Done)
	if done.ObjectKey == nil || *done.ObjectKey != key || *done.Rows != 7 || *done.Bytes != 99 || done.FinishedAt == nil || done.Error != nil {
		t.Errorf("done = %+v", done)
	}
	var states []exports.State
	var last time.Time
	for _, p := range jobs.puts {
		if p.ID != j.ID {
			continue
		}
		states = append(states, p.State)
		if !p.UpdatedAt.After(last) {
			t.Errorf("%s's updated_at %s is not after the previous %s", p.State, p.UpdatedAt, last)
		}
		last = p.UpdatedAt
		if p.Tenant != DefaultTenant || p.CreatedBy != "reader" || !p.Deadline.Equal(p.CreatedAt.Add(DefaultExportTimeout)) {
			t.Errorf("recorded %+v", p)
		}
	}
	if fmt.Sprint(states) != "[queued running done]" {
		t.Errorf("recorded states %v", states)
	}
}

// TestExportsAreTheTenants: another tenant's job is not found, the same as
// none; each tenant lists only its own.
func TestExportsAreTheTenants(t *testing.T) {
	jobs := newFakeJobs()
	s := exportServer(t, fakeQuerier{}, testExports(jobs), nil)
	mine := startExport(t, s, testToken, exportBody)
	waitState(t, s, testToken, mine.ID, exports.Done)
	theirs := startExport(t, s, otherToken, exportBody)
	waitState(t, s, otherToken, theirs.ID, exports.Done)
	if j := jobs.get("other", theirs.ID); !strings.HasPrefix(j.ObjectKey, "other/") {
		t.Errorf("other's key %q", j.ObjectKey)
	}
	for _, c := range []struct{ token, id string }{
		{otherToken, mine.ID}, {testToken, theirs.ID}, {otherToken, exampleExportID},
		{testToken, exports.NewID()}, {testToken, "not-an-id"}, {testToken, strings.ToUpper(mine.ID)},
	} {
		rec := send(s, c.token, "GET", "/v1/exports/"+c.id, "")
		if rec.Code != 404 || errorOf(t, rec).Code != ErrNotFound {
			t.Errorf("GET %s with %s: %d %s", c.id, c.token, rec.Code, rec.Body)
		}
	}
	if rec := send(s, testToken, "GET", "/v1/exports/"+mine.ID+"?x=1", ""); rec.Code != 400 {
		t.Errorf("an unknown parameter: %d", rec.Code)
	}
	list := func(token, query string) []string {
		rec := send(s, token, "GET", "/v1/exports"+query, "")
		var resp ExportsResponse
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &resp) != nil {
			t.Fatalf("GET /v1/exports%s: %d %s", query, rec.Code, rec.Body)
		}
		var ids []string
		for _, j := range resp.Data {
			ids = append(ids, j.ID)
		}
		return ids
	}
	if got := list(testToken, ""); len(got) != 2 || got[0] != mine.ID || got[1] != exampleExportID {
		t.Errorf("default's list = %v", got)
	}
	if got := list(testToken, "?limit=1"); len(got) != 1 || got[0] != mine.ID {
		t.Errorf("default's list, limit 1 = %v", got)
	}
	if got := list(otherToken, ""); len(got) != 1 || got[0] != theirs.ID {
		t.Errorf("other's list = %v", got)
	}
	for _, q := range []string{"?limit=0", "?limit=101", "?limit=x", "?offset=1"} {
		if rec := send(s, testToken, "GET", "/v1/exports"+q, ""); rec.Code != 400 {
			t.Errorf("GET /v1/exports%s: %d", q, rec.Code)
		}
	}
}

func TestExportRefusals(t *testing.T) {
	s := exportServer(t, fakeQuerier{}, testExports(newFakeJobs()), nil)
	week := `{"time_range": {"from": "2026-11-01T00:00:00Z", "to": "2026-11-08T00:00:01Z"}, "format": "csv"}`
	for name, c := range map[string]struct{ body, msg string }{
		"no format":      {`{"time_range": {"from": "2026-11-30T00:00:00Z", "to": "2026-11-30T01:00:00Z"}}`, "format: required"},
		"unknown format": {strings.Replace(exportBody, `"csv"`, `"xlsx"`, 1), `format: unknown "xlsx"`},
		"over a week":    {week, "more than 7 days"},
		"backwards":      {strings.Replace(exportBody, "01:00:00Z", "00:00:00Z", 1), "from must be before to"},
		"bad filter":     {strings.Replace(exportBody, "dst_port", "nope", 1), `unknown dimension "nope"`},
		"unknown field":  {strings.Replace(exportBody, `"format"`, `"limit": 5, "format"`, 1), "unknown field"},
		"a key":          {strings.Replace(exportBody, `"format"`, `"object_key": "x", "format"`, 1), "unknown field"},
		"duplicate key":  {strings.Replace(exportBody, `"format": "csv"`, `"format": "csv", "format": "parquet"`, 1), "twice"},
	} {
		rec := send(s, testToken, "POST", "/v1/exports", c.body)
		if rec.Code != 400 || errorOf(t, rec).Code != ErrInvalidParam || !strings.Contains(errorOf(t, rec).Message, c.msg) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	exactlyAWeek := strings.Replace(week, "2026-11-08T00:00:01Z", "2026-11-08T00:00:00Z", 1)
	if rec := send(s, testToken, "POST", "/v1/exports", exactlyAWeek); rec.Code != 202 {
		t.Errorf("exactly a week: %d %s", rec.Code, rec.Body)
	}
}

// TestExportsOff: without a collection, or without a job store, no export
// starts and /v1/module does not offer them; recorded jobs still read.
func TestExportsOff(t *testing.T) {
	module := func(s *Server) string { return send(s, testToken, "GET", "/v1/module", "").Body.String() }
	on := exportServer(t, fakeQuerier{}, testExports(newFakeJobs()), nil)
	if m := module(on); !strings.Contains(m, `"capabilities":["exports"]`) {
		t.Errorf("module with exports: %s", m)
	}
	for name, o := range map[string]ExportOptions{
		"no collection": {Jobs: newFakeJobs()},
		"no store":      {Collection: "flowsvc_exports"},
	} {
		s := exportServer(t, fakeQuerier{}, o, nil)
		rec := send(s, testToken, "POST", "/v1/exports", exportBody)
		if rec.Code != 503 || errorOf(t, rec).Code != ErrUnavailable {
			t.Errorf("%s: POST = %d %s", name, rec.Code, rec.Body)
		}
		if m := module(s); !strings.Contains(m, `"capabilities":[]`) {
			t.Errorf("%s: module %s", name, m)
		}
		code, _ := getExport(t, s, testToken, exampleExportID)
		if want := map[bool]int{true: 200, false: 404}[o.Jobs != nil]; code != want {
			t.Errorf("%s: GET the example = %d, want %d", name, code, want)
		}
	}
	if _, err := NewServer(Options{Reference: fakeRef{}, Tokens: []Token{{Name: "a", Token: apiToken(testToken)}},
		Tenants: map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}},
		Exports: ExportOptions{Jobs: newFakeJobs(), Collection: "x, url = 'http://example.com/'"}}); err == nil {
		t.Error("a collection name that is not an identifier was accepted")
	}
}

// TestExportFailureReasons: a failed export says why in words of its own,
// never the driver's: the tenant's limits and quota, missing grants, a
// timeout; anything else is logged under a ref the reason names.
func TestExportFailureReasons(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"limit":    {fmt.Errorf("query: export: %w", &query.LimitError{Limit: "rows read", Err: errDatabase}), "the export exceeded this tenant's rows read limit"},
		"quota":    {&query.QuotaError{Err: errDatabase}, "quota was used up"},
		"denied":   {&query.DeniedError{Err: errDatabase}, "may not write exports"},
		"invalid":  {invalidErr, invalidErr.Error()},
		"database": {errDatabase, "internal error; the server log records the cause under ref="},
	} {
		var log bytes.Buffer
		s := exportServer(t, errQuerier{c.err}, testExports(newFakeJobs()), slog.New(slog.NewTextHandler(&log, nil)))
		j := startExport(t, s, testToken, exportBody)
		failed := waitState(t, s, testToken, j.ID, exports.Failed)
		if failed.Error == nil || !strings.Contains(*failed.Error, c.want) || strings.Contains(*failed.Error, "10.0.0.9") ||
			failed.ObjectKey != nil || failed.Rows != nil || failed.FinishedAt == nil {
			t.Errorf("%s: %+v", name, failed)
			continue
		}
		if name == "database" {
			ref := strings.TrimPrefix(*failed.Error, "internal error; the server log records the cause under ref=")
			if len(ref) != 16 || !strings.Contains(log.String(), "ref="+ref) || strings.Contains(log.String(), "hunter2") {
				t.Errorf("ref %q, log %s", ref, log.String())
			}
		} else if log.Len() != 0 {
			t.Errorf("%s: logged %s", name, log.String())
		}
	}
}

// TestExportsAreBounded: a process runs at most Running exports and lets
// Waiting more wait; past that it refuses, and a freed place is used again.
func TestExportsAreBounded(t *testing.T) {
	q := newBlockQuerier()
	o := testExports(newFakeJobs())
	o.Running, o.Waiting = 1, 1
	s := exportServer(t, q, o, nil)
	first := startExport(t, s, testToken, exportBody)
	<-q.started
	second := startExport(t, s, otherToken, exportBody)
	rec := send(s, testToken, "POST", "/v1/exports", exportBody)
	if rec.Code != 429 || errorOf(t, rec).Code != ErrRateLimited || rec.Header().Get("Retry-After") != "" {
		t.Errorf("a third export: %d %s", rec.Code, rec.Body)
	}
	waitState(t, s, testToken, first.ID, exports.Running)
	select {
	case <-q.started:
		t.Fatal("the second export started while the first held the one slot")
	case <-time.After(100 * time.Millisecond):
	}
	if _, j := getExport(t, s, otherToken, second.ID); j.State != "queued" {
		t.Errorf("the second, waiting: %+v", j)
	}
	q.release <- nil
	<-q.started
	waitState(t, s, otherToken, second.ID, exports.Running)
	third := startExport(t, s, testToken, exportBody)
	q.release <- nil
	<-q.started
	q.release <- nil
	waitState(t, s, testToken, third.ID, exports.Done)
	waitState(t, s, otherToken, second.ID, exports.Done)
}

// TestExportsAreShared: one tenant's exports leave the other's share of the
// slots and places free, and a tenant alone on the server has them all.
func TestExportsAreShared(t *testing.T) {
	q := newBlockQuerier()
	o := testExports(newFakeJobs())
	o.Running, o.Waiting = 2, 4
	s := exportServer(t, q, o, nil)
	var mine []string
	for range 3 {
		mine = append(mine, startExport(t, s, testToken, exportBody).ID)
	}
	if rec := send(s, testToken, "POST", "/v1/exports", exportBody); rec.Code != 429 || !strings.Contains(rec.Body.String(), "this tenant has 3 exports") {
		t.Errorf("past its share: %d %s", rec.Code, rec.Body)
	}
	<-q.started
	select {
	case <-q.started:
		t.Fatal("one tenant took both slots")
	case <-time.After(100 * time.Millisecond):
	}
	// The other tenant's starts at once, ahead of the two waiting.
	theirs := startExport(t, s, otherToken, exportBody)
	<-q.started
	waitState(t, s, otherToken, theirs.ID, exports.Running)
	for range 4 {
		q.release <- nil
	}
	for _, id := range mine {
		waitState(t, s, testToken, id, exports.Done)
	}
	waitState(t, s, otherToken, theirs.ID, exports.Done)
	e := s.exports
	e.wg.Wait()
	if e.inFlight != 0 || len(e.of) != 0 || len(e.running) != 0 || len(e.waiting) != 0 || e.free != 2 {
		t.Errorf("all done, yet %d in flight, %v, %v running, %d waiting, %d slots free", e.inFlight, e.of, e.running, len(e.waiting), e.free)
	}

	alone := newExporter(o, 1, slog.New(slog.DiscardHandler))
	for range 6 {
		if why := alone.reserve("only"); why != "" {
			t.Fatal(why)
		}
	}
	for range 2 {
		if err := alone.acquire(context.Background(), "only"); err != nil {
			t.Fatal(err)
		}
	}
}

// TestExportTimeout: an export is cut off at its timeout, running or
// still waiting for a slot, and says which.
func TestExportTimeout(t *testing.T) {
	q := newBlockQuerier()
	o := testExports(newFakeJobs())
	o.Running, o.Timeout = 1, 100*time.Millisecond
	s := exportServer(t, q, o, nil)
	running := startExport(t, s, testToken, exportBody)
	<-q.started
	j := waitState(t, s, testToken, running.ID, exports.Failed)
	if !strings.Contains(*j.Error, "did not finish within 100ms") {
		t.Errorf("running: %s", *j.Error)
	}

	// The slot is held past the deadline by an export that does not stop
	// when told, so the second never gets it.
	held := newBlockQuerier()
	o.Timeout = time.Hour
	s = exportServer(t, stubbornQuerier{held}, o, nil)
	startExport(t, s, testToken, exportBody)
	<-held.started
	s.exports.Timeout = 100 * time.Millisecond
	waiting := startExport(t, s, testToken, exportBody)
	j = waitState(t, s, testToken, waiting.ID, exports.Failed)
	if !strings.Contains(*j.Error, "waiting for a free export slot and did not start") || j.StartedAt != nil {
		t.Errorf("waiting: %+v %s", j, *j.Error)
	}
	held.release <- nil
}

// stubbornQuerier's exports wait for the test's release whatever their
// context says.
type stubbornQuerier struct{ blockQuerier }

func (b stubbornQuerier) Export(_ context.Context, r query.ExportRequest) (*query.ExportResult, error) {
	b.started <- r
	if err := <-b.release; err != nil {
		return nil, err
	}
	return &query.ExportResult{}, nil
}

// TestCloseFailsRunningExports: closing the server ends its exports, each
// recorded as failed, and starts no more.
func TestCloseFailsRunningExports(t *testing.T) {
	q := newBlockQuerier()
	s := exportServer(t, q, testExports(newFakeJobs()), nil)
	j := startExport(t, s, testToken, exportBody)
	<-q.started
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, got := getExport(t, s, testToken, j.ID); got.State != "failed" || *got.Error != exports.Abandoned {
		t.Errorf("after Close: %+v", got)
	}
	if rec := send(s, testToken, "POST", "/v1/exports", exportBody); rec.Code != 429 {
		t.Errorf("POST after Close: %d", rec.Code)
	}
}

// TestLeftBehindExportsReadAsFailed: a job some flow-api left queued or
// running reads as failed once past its deadline and grace, in both reads.
func TestLeftBehindExportsReadAsFailed(t *testing.T) {
	jobs := newFakeJobs()
	stale := goldenExport(exports.Running)
	stale.ID = exports.NewID()
	stale.Deadline = time.Now().Add(-exports.Grace - time.Second)
	fresh := goldenExport(exports.Queued)
	fresh.ID = exports.NewID()
	fresh.Deadline = time.Now().Add(time.Minute)
	for _, j := range []exports.Job{stale, fresh} {
		_ = jobs.Put(context.Background(), j)
	}
	s := exportServer(t, fakeQuerier{}, testExports(jobs), nil)
	if _, j := getExport(t, s, testToken, stale.ID); j.State != "failed" || *j.Error != exports.Abandoned || j.FinishedAt == nil {
		t.Errorf("stale: %+v", j)
	}
	if _, j := getExport(t, s, testToken, fresh.ID); j.State != "queued" {
		t.Errorf("fresh: %+v", j)
	}
	var resp ExportsResponse
	_ = json.Unmarshal(send(s, testToken, "GET", "/v1/exports", "").Body.Bytes(), &resp)
	for _, j := range resp.Data {
		if j.ID == stale.ID && j.State != "failed" {
			t.Errorf("stale, listed: %+v", j)
		}
	}
}

// TestExportJobStoreFailures: a job that cannot be recorded is not
// started, and its place is given back; a store that cannot be read
// answers 500 with a ref.
func TestExportJobStoreFailures(t *testing.T) {
	jobs := newFakeJobs()
	jobs.err = errDatabase
	o := testExports(jobs)
	o.Running, o.Waiting = 1, 1
	q := newBlockQuerier()
	s := exportServer(t, q, o, nil)
	// More than the two places: each failure gives its place back.
	for range 5 {
		if rec := send(s, testToken, "POST", "/v1/exports", exportBody); rec.Code != 500 || strings.Contains(rec.Body.String(), "10.0.0.9") {
			t.Errorf("POST with a failing store: %d %s", rec.Code, rec.Body)
		}
	}
	select {
	case <-q.started:
		t.Error("an export started that was never recorded")
	default:
	}
	for _, path := range []string{"/v1/exports", "/v1/exports/" + exampleExportID} {
		if rec := send(s, testToken, "GET", path, ""); rec.Code != 500 || errorOf(t, rec).Code != ErrInternal {
			t.Errorf("GET %s with a failing store: %d %s", path, rec.Code, rec.Body)
		}
	}
	jobs.mu.Lock()
	jobs.err = nil
	jobs.mu.Unlock()
	startExport(t, s, testToken, exportBody)
}

// TestStampOrdersAJobsRows: each state a job records is newer than the
// last, even when the clock has not moved, or has moved back.
func TestStampOrdersAJobsRows(t *testing.T) {
	e := newExporter(ExportOptions{}, 1, slog.New(slog.DiscardHandler))
	t0 := goldenTime()
	e.now = func() time.Time { return t0 }
	var j exports.Job
	e.stamp(&j)
	first := j.UpdatedAt
	e.stamp(&j)
	e.now = func() time.Time { return t0.Add(-time.Hour) }
	e.stamp(&j)
	if !first.Equal(t0) || !j.UpdatedAt.Equal(t0.Add(2*time.Nanosecond)) {
		t.Errorf("stamps: %s then %s", first, j.UpdatedAt)
	}
}
