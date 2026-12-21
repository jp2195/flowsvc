package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLinkedModuleCheck(t *testing.T) {
	for _, ok := range []LinkedModule{
		{ID: "routing", URL: "https://vantage.example.com"},
		{ID: "routing", URL: "http://127.0.0.1:8080/vantage"},
	} {
		if err := ok.Check(); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
	for _, bad := range []LinkedModule{
		{ID: "", URL: "https://vantage.example.com"},
		{ID: "rout ing", URL: "https://vantage.example.com"},
		{ID: "flows", URL: "https://vantage.example.com"},
		{ID: "routing", URL: "vantage.example.com"},
		{ID: "routing", URL: "ftp://vantage.example.com"},
		{ID: "routing", URL: "https://vantage.example.com/"},
		{ID: "routing", URL: "https://u:p@vantage.example.com"},
		{ID: "routing", URL: "https://vantage.example.com?x=1"},
		{ID: "routing", URL: "https://vantage.example.com#top"},
	} {
		if err := bad.Check(); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
	twice := []LinkedModule{{ID: "routing", URL: "https://a.example"}, {ID: "routing", URL: "https://b.example"}}
	if err := CheckLinkedModules(twice); err == nil {
		t.Error("the same module twice: no error")
	}
}

// discovery is a module's GET /v1/module that answers as id, or with
// status, and records the Authorization it was sent.
type discovery struct {
	id     atomic.Value // string
	status atomic.Int32
	auth   atomic.Value // string
	asked  atomic.Int32
}

func newDiscovery(t *testing.T, id string) (*discovery, *httptest.Server) {
	d := &discovery{}
	d.id.Store(id)
	d.status.Store(http.StatusOK)
	d.auth.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.asked.Add(1)
		if r.URL.Path != "/v1/module" {
			http.NotFound(w, r)
			return
		}
		d.auth.Store(r.Header.Get("Authorization"))
		w.WriteHeader(int(d.status.Load()))
		_ = json.NewEncoder(w).Encode(map[string]any{"id": d.id.Load(), "title": "Routing", "version": "v1"})
	}))
	t.Cleanup(srv.Close)
	return d, srv
}

func moduleOf(t *testing.T, s *Server) Module {
	t.Helper()
	rec := send(s, testToken, "GET", "/v1/module", "")
	var m Module
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return m
}

func linkedServer(t *testing.T, modules ...LinkedModule) *Server {
	t.Helper()
	s, err := NewServer(Options{Reference: fakeRef{},
		Tokens:        []Token{{Name: "test", Token: apiToken(testToken)}},
		Tenants:       map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}},
		LinkedModules: modules,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestLinksFollowDiscovery: a linked module is listed only while its own
// discovery answers with its id, and its token is sent.
func TestLinksFollowDiscovery(t *testing.T) {
	d, srv := newDiscovery(t, "routing")
	s := linkedServer(t, LinkedModule{ID: "routing", URL: srv.URL, Token: apiToken("vantage-secret")})
	if got := moduleOf(t, s).Links; len(got) != 0 {
		t.Fatalf("before discovery was asked: %+v", got)
	}
	ctx := context.Background()
	s.links.refresh(ctx)
	if got := moduleOf(t, s).Links; len(got) != 1 || got[0] != (WireModuleLink{ID: "routing", URL: srv.URL}) {
		t.Errorf("confirmed: %+v", got)
	}
	if got := d.auth.Load(); got != "Bearer vantage-secret" {
		t.Errorf("Authorization sent = %q", got)
	}
	for name, change := range map[string]func(){
		"answering 503":        func() { d.status.Store(http.StatusServiceUnavailable) },
		"answering as another": func() { d.id.Store("bmp") },
	} {
		change()
		s.links.refresh(ctx)
		if got := moduleOf(t, s).Links; len(got) != 0 {
			t.Errorf("%s: still linked %+v", name, got)
		}
		d.status.Store(http.StatusOK)
		d.id.Store("routing")
		s.links.refresh(ctx)
		if got := moduleOf(t, s).Links; len(got) != 1 {
			t.Errorf("after %s, answering again: %+v", name, got)
		}
	}
	// A check cut short by the caller is no answer: the link stands.
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	s.links.refresh(stopped)
	if got := moduleOf(t, s).Links; len(got) != 1 {
		t.Errorf("after an interrupted check: %+v", got)
	}

	srv.Close()
	s.links.refresh(ctx)
	if got := moduleOf(t, s).Links; len(got) != 0 {
		t.Errorf("unreachable: still linked %+v", got)
	}
}

// TestLinksRun: run asks at once and again each period until ctx ends;
// with nothing linked it asks nothing and returns.
func TestLinksRun(t *testing.T) {
	d, srv := newDiscovery(t, "routing")
	s := linkedServer(t, LinkedModule{ID: "routing", URL: srv.URL})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.links.run(ctx, 10*time.Millisecond)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for d.asked.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if d.asked.Load() < 3 {
		t.Errorf("asked %d times", d.asked.Load())
	}
	if got := moduleOf(t, s).Links; len(got) != 1 {
		t.Errorf("links = %+v", got)
	}

	none := linkedServer(t)
	finished := make(chan struct{})
	go func() {
		none.links.run(context.Background(), time.Millisecond)
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Error("run with nothing linked did not return")
	}
}

// TestNewServerRefusesBadLinks: a linked module that cannot be used stops
// the server, naming it.
func TestNewServerRefusesBadLinks(t *testing.T) {
	_, err := NewServer(Options{Reference: fakeRef{},
		Tokens:        []Token{{Name: "test", Token: apiToken(testToken)}},
		Tenants:       map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}},
		LinkedModules: []LinkedModule{{ID: "routing", URL: "https://vantage.example.com/"}},
	})
	if err == nil || !strings.Contains(err.Error(), "linked_modules[0]") {
		t.Errorf("err = %v", err)
	}
}
