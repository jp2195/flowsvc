package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jp2195/netkit/redact"

	"github.com/jp2195/flowsvc/exports"
	"github.com/jp2195/flowsvc/query"
)

// ExportJobs records export jobs; *exports.Store is the real one.
type ExportJobs interface {
	Put(ctx context.Context, j exports.Job) error
	// Get returns job id, or nil when there is none.
	Get(ctx context.Context, id string) (*exports.Job, error)
	List(ctx context.Context, limit int) ([]exports.Job, error)
}

// ExportOptions configures exports of raw flows to object storage.
type ExportOptions struct {
	// Jobs records each job's state. Without it no export can start and
	// none can be read.
	Jobs ExportJobs
	// Collection is the ClickHouse named collection exports are written
	// to. "" turns starting exports off; jobs already recorded still read.
	Collection string
	// Timeout bounds one export, from its request to its end, waiting for
	// a free slot included. 0 means DefaultExportTimeout.
	Timeout time.Duration
	// Running is how many exports this process runs at once, and Waiting
	// how many more may wait for one of those slots; past that a request
	// is refused. 0 means DefaultExportsRunning and DefaultExportsWaiting.
	Running, Waiting int
}

// Export defaults.
const (
	DefaultExportTimeout  = 10 * time.Minute
	DefaultExportsRunning = 2
	DefaultExportsWaiting = 8
)

// Export-listing limits.
const (
	defaultExportsLimit = 20
	maxExportsLimit     = 100
	// recordTimeout bounds writing a job's state, which happens after
	// the job's own context may have ended.
	recordTimeout = 10 * time.Second
)

// exportsParams are the parameters GET /v1/exports takes; GET
// /v1/exports/{id} takes none.
var exportsParams = []string{"limit"}

// exporter runs exports in the background, a bounded number at once, in the
// order they came.
type exporter struct {
	ExportOptions
	logger *slog.Logger
	now    func() time.Time

	// ctx ends every running export when the server closes.
	ctx  context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup

	// slots holds one value for each export running. Waiting sends are
	// served in order.
	slots chan struct{}

	mu       sync.Mutex
	inFlight int // running and waiting
}

func newExporter(o ExportOptions, logger *slog.Logger) *exporter {
	if o.Timeout <= 0 {
		o.Timeout = DefaultExportTimeout
	}
	if o.Running <= 0 {
		o.Running = DefaultExportsRunning
	}
	if o.Waiting <= 0 {
		o.Waiting = DefaultExportsWaiting
	}
	ctx, stop := context.WithCancel(context.Background())
	return &exporter{ExportOptions: o, logger: logger, now: time.Now, ctx: ctx, stop: stop,
		slots: make(chan struct{}, o.Running)}
}

// enabled reports whether an export may start.
func (e *exporter) enabled() bool { return e.Jobs != nil && e.Collection != "" }

// reserve takes a place for one more export, or reports that there is none
// left or the server is closing. Under mu, as close stops under it: no place
// is taken once close waits.
func (e *exporter) reserve() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.inFlight >= e.Running+e.Waiting || e.ctx.Err() != nil {
		return false
	}
	e.inFlight++
	e.wg.Add(1)
	return true
}

// release gives back a place reserve took.
func (e *exporter) release() {
	e.mu.Lock()
	e.inFlight--
	e.mu.Unlock()
	e.wg.Done()
}

// acquire waits for a slot until ctx ends. The caller gives it back with
// leave when acquire returns nil.
func (e *exporter) acquire(ctx context.Context) error {
	select {
	case e.slots <- struct{}{}:
		// The slot may have come as the deadline passed: the export spent
		// its time waiting all the same.
		if err := ctx.Err(); err != nil {
			e.leave()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// leave gives back a slot acquire took.
func (e *exporter) leave() { <-e.slots }

// stamp sets j's updated_at to now, and past its previous one: a job's
// rows are ordered by it, so each must be newer than the last.
func (e *exporter) stamp(j *exports.Job) {
	now := e.now().UTC()
	if !now.After(j.UpdatedAt) {
		now = j.UpdatedAt.Add(time.Nanosecond)
	}
	j.UpdatedAt = now
}

// record writes j's new state, logging a failure: a job whose state cannot
// be written still runs, and reads as failed once past its deadline.
func (e *exporter) record(j *exports.Job) {
	e.stamp(j)
	ctx, cancel := context.WithTimeout(context.Background(), recordTimeout)
	defer cancel()
	if err := e.Jobs.Put(ctx, *j); err != nil {
		e.logger.Error("export: record job state", "id", j.ID, "state", j.State, "err", redact.Err(err))
	}
}

// run carries out job, already recorded as queued and holding a place
// from reserve.
func (e *exporter) run(j exports.Job, q Querier, req query.ExportRequest) {
	defer e.release()
	ctx, cancel := context.WithDeadline(e.ctx, j.Deadline)
	defer cancel()
	if err := e.acquire(ctx); err != nil {
		e.fail(ctx, &j, err, "waiting for a free export slot")
		return
	}
	defer e.leave()
	j.State, j.StartedAt = exports.Running, e.now().UTC()
	e.record(&j)
	res, err := q.Export(ctx, req)
	if err != nil {
		e.fail(ctx, &j, err, "")
		return
	}
	j.State, j.FinishedAt, j.Rows, j.Bytes = exports.Done, e.now().UTC(), res.Rows, res.Bytes
	e.record(&j)
}

// fail records j as failed for err, with a reason fit to show the caller:
// never ClickHouse's text. Anything not the request's or a limit's doing is logged under a ref the reason names.
func (e *exporter) fail(ctx context.Context, j *exports.Job, err error, waiting string) {
	var limit *query.LimitError
	var quota *query.QuotaError
	var denied *query.DeniedError
	reason := ""
	switch {
	case e.ctx.Err() != nil:
		reason = exports.Abandoned
	case errors.Is(ctx.Err(), context.DeadlineExceeded) && waiting != "":
		reason = fmt.Sprintf("the export spent its %s %s and did not start; try again later", e.Timeout, waiting)
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		reason = fmt.Sprintf("the export did not finish within %s; narrow its time range or filter", e.Timeout)
	case query.IsInvalid(err):
		reason = err.Error()
	case errors.As(err, &limit):
		reason = "the export exceeded the " + limit.Limit + " limit; narrow its time range or filter"
	case errors.As(err, &quota):
		reason = "the query quota was used up, or too many queries were running; try again later"
	case errors.As(err, &denied):
		reason = "flow-api's ClickHouse user may not write exports: it needs the flow_export role and the export storage's grants"
	default:
		var b [8]byte
		_, _ = rand.Read(b[:])
		ref := hex.EncodeToString(b[:])
		e.logger.Error("export failed", "ref", ref, "id", j.ID, "caller", j.CreatedBy, "err", redact.Err(err))
		reason = "internal error; the server log records the cause under ref=" + ref
	}
	j.State, j.Error, j.FinishedAt = exports.Failed, reason, e.now().UTC()
	e.record(j)
}

// close ends every running export, each recorded as failed, and waits for
// them until ctx ends.
func (e *exporter) close(ctx context.Context) error {
	e.mu.Lock()
	e.stop()
	e.mu.Unlock()
	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("api: exports still recording after shutdown: %w", ctx.Err())
	}
}

// Close stops the server's background work: it ends every running export,
// recording each as failed, and waits for that until ctx ends. Call it
// once the HTTP server has shut down.
func (s *Server) Close(ctx context.Context) error { return s.exports.close(ctx) }

// exportRequest is POST /v1/exports' body.
type exportRequest struct {
	TimeRange query.TimeRange    `json:"time_range"`
	Filter    *query.Filter      `json:"filter"`
	Format    query.ExportFormat `json:"format"`
}

// handleStartExport answers POST /v1/exports.
func (s *Server) handleStartExport(w http.ResponseWriter, r *http.Request) {
	e := s.exports
	if !e.enabled() {
		writeError(w, http.StatusServiceUnavailable, ErrUnavailable, "this server has no export storage configured")
		return
	}
	var body exportRequest
	if !s.decode(w, r, &body) {
		return
	}
	if body.Format == "" {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, "format: required")
		return
	}
	if err := query.CheckExport(body.TimeRange, body.Filter, body.Format); err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	if !e.reserve() {
		writeError(w, http.StatusTooManyRequests, ErrRateLimited, "this server is running as many exports as it can; try again later")
		return
	}
	now := e.now().UTC()
	j := exports.Job{
		ID: exports.NewID(), CreatedBy: Caller(r.Context()), State: exports.Queued, Format: body.Format,
		From: body.TimeRange.From.UTC(), To: body.TimeRange.To.UTC(), CreatedAt: now, Deadline: now.Add(e.Timeout),
	}
	if body.Filter != nil {
		b, _ := json.Marshal(body.Filter)
		j.Filter = string(b)
	}
	j.ObjectKey = exports.ObjectKey(now, j.ID, j.Format)
	e.stamp(&j)
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	if err := e.Jobs.Put(ctx, j); err != nil {
		e.release()
		s.writeQueryError(w, r, err)
		return
	}
	req := query.ExportRequest{TimeRange: body.TimeRange, Filter: body.Filter, Format: body.Format,
		Collection: e.Collection, Key: j.ObjectKey}
	go e.run(j, s.opts.Query, req)
	w.Header().Set("Location", "/v1/exports/"+j.ID)
	writeJSON(w, http.StatusAccepted, ExportResponse{Data: newWireExport(j)})
}

// handleExport answers GET /v1/exports/{id}.
func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	if _, err := params(r, nil); err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	id := r.PathValue("id")
	var j *exports.Job
	if s.exports.Jobs != nil && exports.ValidID(id) {
		ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
		defer cancel()
		var err error
		if j, err = s.exports.Jobs.Get(ctx, id); err != nil {
			s.writeQueryError(w, r, err)
			return
		}
	}
	if j == nil {
		writeError(w, http.StatusNotFound, ErrNotFound, "no export with that id")
		return
	}
	writeJSON(w, http.StatusOK, ExportResponse{Data: newWireExport(j.At(s.exports.now()))})
}

// handleExports answers GET /v1/exports: the newest exports.
func (s *Server) handleExports(w http.ResponseWriter, r *http.Request) {
	q, err := params(r, exportsParams)
	var limit int
	if err == nil {
		limit, err = intParam(q.Get("limit"), "limit", defaultExportsLimit, 1, maxExportsLimit)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	out := ExportsResponse{Data: []WireExport{}}
	if s.exports.Jobs != nil {
		ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
		defer cancel()
		jobs, err := s.exports.Jobs.List(ctx, limit)
		if err != nil {
			s.writeQueryError(w, r, err)
			return
		}
		now := s.exports.now()
		for _, j := range jobs {
			out.Data = append(out.Data, newWireExport(j.At(now)))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ExportResponse is POST /v1/exports' and GET /v1/exports/{id}'s answer.
type ExportResponse struct {
	Data WireExport `json:"data"`
}

// ExportsResponse is GET /v1/exports' answer.
type ExportsResponse struct {
	Data []WireExport `json:"data"`
}

// WireExport is one export job.
type WireExport struct {
	ID         string          `json:"id"`
	State      string          `json:"state"`
	Format     string          `json:"format"`
	TimeRange  WireTimeRange   `json:"time_range"`
	Filter     json.RawMessage `json:"filter"`
	CreatedBy  string          `json:"created_by"`
	CreatedAt  string          `json:"created_at"`
	StartedAt  *string         `json:"started_at"`
	FinishedAt *string         `json:"finished_at"`
	ObjectKey  *string         `json:"object_key"`
	Rows       *uint64         `json:"rows"`
	Bytes      *uint64         `json:"bytes"`
	Error      *string         `json:"error"`
}

func newWireExport(j exports.Job) WireExport {
	at := func(t time.Time) *string {
		if t.IsZero() {
			return nil
		}
		s := t.UTC().Format(milliFormat)
		return &s
	}
	w := WireExport{
		ID: j.ID, State: string(j.State), Format: string(j.Format),
		TimeRange: WireTimeRange{From: j.From.UTC().Format(time.RFC3339Nano), To: j.To.UTC().Format(time.RFC3339Nano)},
		CreatedBy: j.CreatedBy, CreatedAt: j.CreatedAt.UTC().Format(milliFormat),
		StartedAt: at(j.StartedAt), FinishedAt: at(j.FinishedAt),
	}
	if j.Filter != "" {
		w.Filter = json.RawMessage(j.Filter)
	}
	switch j.State {
	case exports.Done:
		key, rows, bytes := j.ObjectKey, j.Rows, j.Bytes
		w.ObjectKey, w.Rows, w.Bytes = &key, &rows, &bytes
	case exports.Failed:
		reason := j.Error
		w.Error = &reason
	}
	return w
}
