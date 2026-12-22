package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jp2195/flowsvc/savedqueries"
)

// SavedQueries keeps the saved queries; *savedqueries.Store is the real
// one.
type SavedQueries interface {
	Put(ctx context.Context, q savedqueries.Query) error
	// Get returns saved query id, or nil when there is none, a deleted one
	// included.
	Get(ctx context.Context, id string) (*savedqueries.Query, error)
	// List returns the saved queries by name, at most limit.
	List(ctx context.Context, limit int) ([]savedqueries.Query, error)
}

// savedQueryRequest is the body POST /v1/saved-queries and PUT
// /v1/saved-queries/{id} take.
type savedQueryRequest struct {
	Name string `json:"name"`
	Link string `json:"link"`
}

// SavedQueryResponse answers one saved query.
type SavedQueryResponse struct {
	Data WireSavedQuery `json:"data"`
}

// SavedQueriesResponse is GET /v1/saved-queries' answer.
type SavedQueriesResponse struct {
	Data []WireSavedQuery `json:"data"`
}

// WireSavedQuery is one saved query.
type WireSavedQuery struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Link      string `json:"link"`
	CreatedBy string `json:"created_by"`
	CreatedAt string `json:"created_at"`
	UpdatedBy string `json:"updated_by"`
	UpdatedAt string `json:"updated_at"`
}

func newWireSavedQuery(q savedqueries.Query) WireSavedQuery {
	return WireSavedQuery{
		ID: q.ID, Name: q.Name, Link: q.Link,
		CreatedBy: q.CreatedBy, CreatedAt: q.CreatedAt.UTC().Format(milliFormat),
		UpdatedBy: q.UpdatedBy, UpdatedAt: q.UpdatedAt.UTC().Format(milliFormat),
	}
}

// savedOff answers 503 when the server keeps no saved queries, and reports
// whether it did.
func (s *Server) savedOff(w http.ResponseWriter) bool {
	if s.opts.SavedQueries != nil {
		return false
	}
	writeError(w, http.StatusServiceUnavailable, ErrUnavailable, "this server keeps no saved queries")
	return true
}

// checkSavedQuery cleans and checks a request's name and link, answering
// 400 when either will not do.
func checkSavedQuery(w http.ResponseWriter, body *savedQueryRequest) bool {
	name, err := savedqueries.CleanName(body.Name)
	if err == nil {
		err = savedqueries.CheckLink(body.Link)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, "body: "+err.Error())
		return false
	}
	body.Name = name
	return true
}

// handleSavedQueries answers GET /v1/saved-queries: every saved query,
// by name.
func (s *Server) handleSavedQueries(w http.ResponseWriter, r *http.Request) {
	if _, err := params(r, nil); err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	out := SavedQueriesResponse{Data: []WireSavedQuery{}}
	if s.opts.SavedQueries != nil {
		ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
		defer cancel()
		qs, err := s.opts.SavedQueries.List(ctx, savedqueries.Max)
		if err != nil {
			s.writeQueryError(w, r, err)
			return
		}
		for _, q := range qs {
			out.Data = append(out.Data, newWireSavedQuery(q))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleSaveQuery answers POST /v1/saved-queries. Any token may
// save one, up to savedqueries.Max.
func (s *Server) handleSaveQuery(w http.ResponseWriter, r *http.Request) {
	if s.savedOff(w) {
		return
	}
	var body savedQueryRequest
	if !s.decode(w, r, &body) || !checkSavedQuery(w, &body) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	existing, err := s.opts.SavedQueries.List(ctx, savedqueries.Max)
	if err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	if len(existing) >= savedqueries.Max {
		writeError(w, http.StatusUnprocessableEntity, ErrLimitExceeded,
			fmt.Sprintf("there are %d saved queries, the most there may be; delete one first", savedqueries.Max))
		return
	}
	now, by := s.now().UTC(), Caller(r.Context())
	q := savedqueries.Query{
		ID: savedqueries.NewID(), Name: body.Name, Link: body.Link,
		CreatedBy: by, CreatedAt: now, UpdatedBy: by, UpdatedAt: now,
	}
	if err := s.opts.SavedQueries.Put(ctx, q); err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	w.Header().Set("Location", "/v1/saved-queries/"+q.ID)
	writeJSON(w, http.StatusCreated, SavedQueryResponse{Data: newWireSavedQuery(q)})
}

// ownSavedQuery returns the saved query the path names, when the caller
// may change it: its creator, or an editor. It answers 404 when there is
// none and 403 for one the caller may not change, and then returns nil.
func (s *Server) ownSavedQuery(ctx context.Context, w http.ResponseWriter, r *http.Request) *savedqueries.Query {
	id := r.PathValue("id")
	var q *savedqueries.Query
	if s.opts.SavedQueries != nil && savedqueries.ValidID(id) {
		var err error
		if q, err = s.opts.SavedQueries.Get(ctx, id); err != nil {
			s.writeQueryError(w, r, err)
			return nil
		}
	}
	if q == nil {
		writeError(w, http.StatusNotFound, ErrNotFound, "no saved query with that id")
		return nil
	}
	caller := Caller(r.Context())
	if q.CreatedBy != caller && s.roleOf[caller] != RoleEditor {
		writeError(w, http.StatusForbidden, ErrForbidden,
			"only the token that saved this query, or one with role editor, may change or delete it")
		return nil
	}
	return q
}

// handleUpdateSavedQuery answers PUT /v1/saved-queries/{id}: a new name, a
// new link, or both.
func (s *Server) handleUpdateSavedQuery(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	q := s.ownSavedQuery(ctx, w, r)
	if q == nil {
		return
	}
	var body savedQueryRequest
	if !s.decode(w, r, &body) || !checkSavedQuery(w, &body) {
		return
	}
	q.Name, q.Link, q.UpdatedBy = body.Name, body.Link, Caller(r.Context())
	stampSaved(q, s.now())
	if err := s.opts.SavedQueries.Put(ctx, *q); err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, SavedQueryResponse{Data: newWireSavedQuery(*q)})
}

// handleDeleteSavedQuery answers DELETE /v1/saved-queries/{id} with the
// query as it was, so a client can offer to put it back.
func (s *Server) handleDeleteSavedQuery(w http.ResponseWriter, r *http.Request) {
	if _, err := params(r, nil); err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	q := s.ownSavedQuery(ctx, w, r)
	if q == nil {
		return
	}
	was := *q
	q.Deleted, q.UpdatedBy = true, Caller(r.Context())
	stampSaved(q, s.now())
	if err := s.opts.SavedQueries.Put(ctx, *q); err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, SavedQueryResponse{Data: newWireSavedQuery(was)})
}

// stampSaved sets q's updated_at to now, and past its previous one: a
// query's rows are ordered by it, so each must be newer than the last.
func stampSaved(q *savedqueries.Query, now time.Time) {
	now = now.UTC()
	if !now.After(q.UpdatedAt) {
		now = q.UpdatedAt.Add(time.Nanosecond)
	}
	q.UpdatedAt = now
}
