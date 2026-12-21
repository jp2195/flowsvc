package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jp2195/flowsvc/savedqueries"
)

// Tokens of savedServer: two readers and an editor of the default tenant,
// and a reader of another.
const (
	aliceToken = "alice-token-0123456789"
	bobToken   = "bob-token-0123456789"
	leadToken  = "lead-token-0123456789"
	carolToken = "carol-token-0123456789"
)

func savedServer(t *testing.T, saved SavedQueries) *Server {
	t.Helper()
	s, err := NewServer(Options{Reference: fakeRef{},
		Tokens: []Token{
			{Name: "alice", Token: apiToken(aliceToken)},
			{Name: "bob", Token: apiToken(bobToken)},
			{Name: "lead", Token: apiToken(leadToken), Role: RoleEditor},
			{Name: "carol", Token: apiToken(carolToken), Tenant: "other"},
		},
		Tenants:      map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}, "other": {Query: fakeQuerier{}}},
		SavedQueries: saved,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func savedOf(t *testing.T, body []byte) WireSavedQuery {
	t.Helper()
	var r SavedQueryResponse
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatalf("not a SavedQueryResponse: %s", body)
	}
	return r.Data
}

func listOf(t *testing.T, s *Server, token string) []string {
	t.Helper()
	rec := send(s, token, "GET", "/v1/saved-queries", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	var r SavedQueriesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, q := range r.Data {
		names = append(names, q.Name)
	}
	return names
}

// TestSavedQueryLifecycle: saved, listed by name, renamed and deleted, the
// name trimmed and each change recorded with who made it.
func TestSavedQueryLifecycle(t *testing.T) {
	f := newFakeSaved()
	s := savedServer(t, f)
	t0 := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return t0 }

	rec := send(s, aliceToken, "POST", "/v1/saved-queries", `{"name": "  all sites  ", "link": "/flows/sites?q=eyJ9"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	q := savedOf(t, rec.Body.Bytes())
	if q.Name != "all sites" || q.Link != "/flows/sites?q=eyJ9" || q.CreatedBy != "alice" || q.UpdatedBy != "alice" ||
		q.CreatedAt != "2026-12-21T09:00:00.000Z" || !savedqueries.ValidID(q.ID) {
		t.Errorf("saved = %+v", q)
	}
	if got := rec.Header().Get("Location"); got != "/v1/saved-queries/"+q.ID {
		t.Errorf("Location = %q", got)
	}
	// By name, ignoring case: "all sites" before the golden "Web traffic...".
	if got := listOf(t, s, bobToken); len(got) != 2 || got[0] != "all sites" {
		t.Errorf("list = %q", got)
	}

	// The clock has not moved: the rename is still ordered after the save.
	rec = send(s, aliceToken, "PUT", "/v1/saved-queries/"+q.ID, `{"name": "All sites, TCP", "link": "/flows/sites?q=eyJ0Y3AiOjF9"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body)
	}
	renamed := savedOf(t, rec.Body.Bytes())
	if renamed.Name != "All sites, TCP" || renamed.Link != "/flows/sites?q=eyJ0Y3AiOjF9" || renamed.CreatedAt != q.CreatedAt {
		t.Errorf("renamed = %+v", renamed)
	}
	last := f.puts[len(f.puts)-1]
	if !last.UpdatedAt.After(t0) {
		t.Errorf("a change at the same instant has updated_at %v, not after %v", last.UpdatedAt, t0)
	}

	rec = send(s, aliceToken, "DELETE", "/v1/saved-queries/"+q.ID, "")
	if rec.Code != http.StatusOK || savedOf(t, rec.Body.Bytes()).Name != "All sites, TCP" {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if got := listOf(t, s, aliceToken); len(got) != 1 {
		t.Errorf("list after delete = %q", got)
	}
	if rec := send(s, aliceToken, "DELETE", "/v1/saved-queries/"+q.ID, ""); rec.Code != http.StatusNotFound {
		t.Errorf("deleting again: %d %s", rec.Code, rec.Body)
	}
}

// TestSavedQueryOwnership: its creator or an editor may change a saved
// query; another reader gets 403, and another tenant does not find it.
func TestSavedQueryOwnership(t *testing.T) {
	s := savedServer(t, newFakeSaved())
	q := savedOf(t, send(s, aliceToken, "POST", "/v1/saved-queries", `{"name": "mine", "link": "/flows/explore"}`).Body.Bytes())
	path := "/v1/saved-queries/" + q.ID
	body := `{"name": "theirs", "link": "/flows/explore"}`

	for _, method := range []string{"PUT", "DELETE"} {
		rec := send(s, bobToken, method, path, body)
		if rec.Code != http.StatusForbidden || errorOf(t, rec).Code != ErrForbidden {
			t.Errorf("%s by another reader: %d %s", method, rec.Code, rec.Body)
		}
		rec = send(s, carolToken, method, path, body)
		if rec.Code != http.StatusNotFound || errorOf(t, rec).Code != ErrNotFound {
			t.Errorf("%s by another tenant: %d %s", method, rec.Code, rec.Body)
		}
	}
	if got := listOf(t, s, carolToken); len(got) != 0 {
		t.Errorf("another tenant lists %q", got)
	}
	if rec := send(s, leadToken, "PUT", path, body); rec.Code != http.StatusOK || savedOf(t, rec.Body.Bytes()).UpdatedBy != "lead" {
		t.Errorf("PUT by an editor: %d %s", rec.Code, rec.Body)
	}
	if rec := send(s, leadToken, "DELETE", path, ""); rec.Code != http.StatusOK {
		t.Errorf("DELETE by an editor: %d %s", rec.Code, rec.Body)
	}
}

// TestSavedQueryRefusals: a name or link that will not do, an unknown
// field, the tenant's limit, and a server that keeps none.
func TestSavedQueryRefusals(t *testing.T) {
	s := savedServer(t, newFakeSaved())
	for _, body := range []string{
		`{"name": "", "link": "/flows/explore"}`,
		`{"name": "x", "link": "https://example.com/flows/explore"}`,
		`{"name": "x", "link": "/flows/../routing/as/1"}`,
		`{"name": "x", "link": "/routing/as/64496"}`,
		`{"name": "x"}`,
		`{"name": "x", "link": "/flows/explore", "shared": true}`,
		`{"name": "a\u0000b", "link": "/flows/explore"}`,
	} {
		rec := send(s, aliceToken, "POST", "/v1/saved-queries", body)
		if rec.Code != http.StatusBadRequest || errorOf(t, rec).Code != ErrInvalidParam {
			t.Errorf("POST %s: %d %s", body, rec.Code, rec.Body)
		}
	}
	golden := "/v1/saved-queries/" + exampleExportID
	if rec := send(s, leadToken, "PUT", golden, `{"name": "x", "link": "/flows"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("PUT with a bad link: %d %s", rec.Code, rec.Body)
	}
	if rec := send(s, aliceToken, "GET", "/v1/saved-queries?limit=5", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("GET with a parameter: %d %s", rec.Code, rec.Body)
	}

	full := newFakeSaved()
	for i := range savedqueries.MaxPerTenant - 1 {
		_ = full.Put(t.Context(), savedqueries.Query{Tenant: DefaultTenant, ID: fmt.Sprintf("%032x", i+1), Name: "n", Link: "/flows/explore"})
	}
	s = savedServer(t, full)
	rec := send(s, aliceToken, "POST", "/v1/saved-queries", `{"name": "one more", "link": "/flows/explore"}`)
	if rec.Code != http.StatusUnprocessableEntity || errorOf(t, rec).Code != ErrLimitExceeded {
		t.Errorf("past the limit: %d %s", rec.Code, rec.Body)
	}
	// The limit is the tenant's own.
	if rec := send(s, carolToken, "POST", "/v1/saved-queries", `{"name": "x", "link": "/flows/explore"}`); rec.Code != http.StatusCreated {
		t.Errorf("another tenant: %d %s", rec.Code, rec.Body)
	}

	s = savedServer(t, nil)
	if got := listOf(t, s, aliceToken); len(got) != 0 {
		t.Errorf("a server with none lists %q", got)
	}
	rec = send(s, aliceToken, "POST", "/v1/saved-queries", `{"name": "x", "link": "/flows/explore"}`)
	if rec.Code != http.StatusServiceUnavailable || errorOf(t, rec).Code != ErrUnavailable {
		t.Errorf("saving on a server that keeps none: %d %s", rec.Code, rec.Body)
	}
	if rec := send(s, aliceToken, "DELETE", golden, ""); rec.Code != http.StatusNotFound {
		t.Errorf("deleting on a server that keeps none: %d %s", rec.Code, rec.Body)
	}
}

// TestSavedQueryStoreFailure: a store that fails answers 500 without its
// error's text.
func TestSavedQueryStoreFailure(t *testing.T) {
	f := newFakeSaved()
	f.err = errors.New("dial tcp 10.0.0.9:9000: connection refused")
	s := savedServer(t, f)
	for _, r := range [][3]string{
		{"GET", "/v1/saved-queries", ""},
		{"POST", "/v1/saved-queries", `{"name": "x", "link": "/flows/explore"}`},
		{"PUT", "/v1/saved-queries/" + exampleExportID, `{"name": "x", "link": "/flows/explore"}`},
		{"DELETE", "/v1/saved-queries/" + exampleExportID, ""},
	} {
		rec := send(s, leadToken, r[0], r[1], r[2])
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "10.0.0.9") {
			t.Errorf("%s %s: %d %s", r[0], r[1], rec.Code, rec.Body)
		}
	}
}
