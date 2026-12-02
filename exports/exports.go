// Package exports records flow-api's exports of raw flows to object
// storage: each job's state, in the export_jobs table.
//
// A job moves queued, running, then done or failed, and each step is
// written as a whole new row; the table is a ReplacingMergeTree on
// updated_at, so the newest row is the job. The file itself is written by
// ClickHouse (query.Export); this package only keeps the books.
package exports

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"

	"github.com/jp2195/flowsvc/query"
)

// State is where a job is.
type State string

const (
	Queued  State = "queued"
	Running State = "running"
	Done    State = "done"
	Failed  State = "failed"
)

// Over reports whether s is final.
func (s State) Over() bool { return s == Done || s == Failed }

// Grace is how long past its deadline a job may still be unfinished: its
// flow-api cuts it off at the deadline and then records why. A job queued
// or running later than that was left behind by a flow-api that stopped.
const Grace = time.Minute

// Abandoned is the reason a left-behind job reads as failed.
const Abandoned = "flow-api stopped before the export finished; start it again"

// Job is one export.
type Job struct {
	Tenant    string
	ID        string
	CreatedBy string
	State     State
	Format    query.ExportFormat
	From, To  time.Time
	// Filter is the request's filter tree as JSON, "" for none.
	Filter string
	// ObjectKey is where the file goes, under the named collection's URL.
	ObjectKey string
	// Rows and Bytes are what a done job wrote.
	Rows, Bytes uint64
	// Error is a failed job's reason, fit to show the caller: never
	// ClickHouse's own text.
	Error string
	// StartedAt and FinishedAt are zero until the job gets there.
	CreatedAt, StartedAt, FinishedAt time.Time
	// Deadline is when the job must be over.
	Deadline time.Time
	// UpdatedAt orders a job's rows: the newest is the job.
	UpdatedAt time.Time
}

// At returns j as it stands at now: a job still queued or running Grace
// past its deadline reads as failed.
func (j Job) At(now time.Time) Job {
	if !j.State.Over() && now.After(j.Deadline.Add(Grace)) {
		j.State, j.Error, j.FinishedAt = Failed, Abandoned, j.Deadline
	}
	return j
}

// NewID returns a random job id: 32 hex digits, 128 bits, so one tenant
// cannot guess another's.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

var idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ValidID reports whether id is shaped like one NewID returns.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// ObjectKey is where job id of tenant, created at t, is written:
// tenant/YYYY-MM-DD/id.ext. A tenant's name is used as it is when it is
// only letters, digits, '-' and '_', and is otherwise written as '~' and
// its bytes in hex: no name can climb out of its prefix or reach another
// tenant's, and the key needs no escaping in a URL, where a store could
// decode '%' or resolve "..".
func ObjectKey(tenant string, t time.Time, id string, f query.ExportFormat) string {
	return keySegment(tenant) + "/" + t.UTC().Format("2006-01-02") + "/" + id + "." + f.Extension()
}

var plainSegment = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func keySegment(s string) string {
	if plainSegment.MatchString(s) {
		return s
	}
	return "~" + hex.EncodeToString([]byte(s))
}

// Conn runs a query: a *ch.Client, or a *chpool.Pool shared by goroutines.
type Conn interface {
	Do(ctx context.Context, q ch.Query) error
}

// Store reads and writes export_jobs in one database. Its user needs the
// flow_ref role (roles.sql).
type Store struct {
	c  Conn
	db string
}

// NewStore returns a Store on database db through c. db must be an
// identifier; it is written into SQL.
func NewStore(c Conn, db string) *Store { return &Store{c: c, db: db} }

// Put records j as it now is.
func (s *Store) Put(ctx context.Context, j Job) error {
	str := func(v ...string) *proto.ColStr {
		c := new(proto.ColStr)
		c.AppendArr(v)
		return c
	}
	lc := func(v string) *proto.ColLowCardinality[string] {
		c := new(proto.ColStr).LowCardinality()
		c.Append(v)
		return c
	}
	enum := func(v string) *proto.ColEnum {
		c := new(proto.ColEnum)
		c.Append(v)
		return c
	}
	at := func(p proto.Precision, t time.Time) *proto.ColDateTime64 {
		c := new(proto.ColDateTime64).WithPrecision(p).WithLocation(time.UTC)
		if t.IsZero() {
			t = time.Unix(0, 0)
		}
		c.Append(t)
		return c
	}
	u64 := func(v uint64) *proto.ColUInt64 {
		c := new(proto.ColUInt64)
		c.Append(v)
		return c
	}
	in := proto.Input{
		{Name: "tenant", Data: lc(j.Tenant)},
		{Name: "id", Data: str(j.ID)},
		{Name: "created_by", Data: lc(j.CreatedBy)},
		{Name: "state", Data: enum(string(j.State))},
		{Name: "format", Data: enum(string(j.Format))},
		{Name: "range_from", Data: at(proto.PrecisionNano, j.From)},
		{Name: "range_to", Data: at(proto.PrecisionNano, j.To)},
		{Name: "filter", Data: str(j.Filter)},
		{Name: "object_key", Data: str(j.ObjectKey)},
		{Name: "rows", Data: u64(j.Rows)},
		{Name: "bytes", Data: u64(j.Bytes)},
		{Name: "error", Data: str(j.Error)},
		{Name: "created_at", Data: at(proto.PrecisionMilli, j.CreatedAt)},
		{Name: "started_at", Data: at(proto.PrecisionMilli, j.StartedAt)},
		{Name: "finished_at", Data: at(proto.PrecisionMilli, j.FinishedAt)},
		{Name: "deadline", Data: at(proto.PrecisionMilli, j.Deadline)},
		{Name: "updated_at", Data: at(proto.PrecisionNano, j.UpdatedAt)},
	}
	// Not Input.Into, which would quote "db.table" as one name.
	if err := s.c.Do(ctx, ch.Query{Body: "INSERT INTO " + s.db + ".export_jobs " + in.Columns() + " VALUES", Input: in}); err != nil {
		return fmt.Errorf("exports: record job: %w", err)
	}
	return nil
}

// Get returns tenant's job id, or nil when tenant has none of that id.
func (s *Store) Get(ctx context.Context, tenant, id string) (*Job, error) {
	if !ValidID(id) {
		return nil, nil
	}
	jobs, err := s.read(ctx, "tenant = {tenant:String} AND id = {id:String}", 1,
		query.StringParam("tenant", tenant), query.StringParam("id", id))
	if err != nil || len(jobs) == 0 {
		return nil, err
	}
	return &jobs[0], nil
}

// List returns tenant's newest jobs, at most limit.
func (s *Store) List(ctx context.Context, tenant string, limit int) ([]Job, error) {
	return s.read(ctx, "tenant = {tenant:String}", limit, query.StringParam("tenant", tenant))
}

// read returns the jobs matching where, newest first. FINAL leaves each
// job's newest row; the table holds a few rows per export, so it is small.
func (s *Store) read(ctx context.Context, where string, limit int, ps ...proto.Parameter) ([]Job, error) {
	var (
		tenant, id, by, state, format proto.ColStr
		filter, key, errText          proto.ColStr
		from, to, created, started    proto.ColInt64
		finished, deadline, updated   proto.ColInt64
		rows, bytes                   proto.ColUInt64
		out                           []Job
	)
	res := proto.Results{
		{Name: "tenant", Data: &tenant}, {Name: "id", Data: &id}, {Name: "created_by", Data: &by},
		{Name: "state", Data: &state}, {Name: "format", Data: &format},
		{Name: "range_from", Data: &from}, {Name: "range_to", Data: &to}, {Name: "filter", Data: &filter},
		{Name: "object_key", Data: &key}, {Name: "rows", Data: &rows}, {Name: "bytes", Data: &bytes},
		{Name: "error", Data: &errText}, {Name: "created_at", Data: &created}, {Name: "started_at", Data: &started},
		{Name: "finished_at", Data: &finished}, {Name: "deadline", Data: &deadline}, {Name: "updated_at", Data: &updated},
	}
	nanos := func(c *proto.ColInt64, i int) time.Time {
		if c.Row(i) == 0 {
			return time.Time{}
		}
		return time.Unix(0, c.Row(i)).UTC()
	}
	// The f_ aliases leave the columns themselves to WHERE and ORDER BY.
	body := "SELECT CAST(tenant AS String) AS f_tenant, id AS f_id, CAST(created_by AS String) AS f_created_by, " +
		"CAST(state AS String) AS f_state, CAST(format AS String) AS f_format, " +
		"toUnixTimestamp64Nano(range_from) AS f_range_from, toUnixTimestamp64Nano(range_to) AS f_range_to, " +
		"filter AS f_filter, object_key AS f_object_key, rows AS f_rows, bytes AS f_bytes, error AS f_error, " +
		"toUnixTimestamp64Nano(created_at) AS f_created_at, toUnixTimestamp64Nano(started_at) AS f_started_at, " +
		"toUnixTimestamp64Nano(finished_at) AS f_finished_at, toUnixTimestamp64Nano(deadline) AS f_deadline, " +
		"toUnixTimestamp64Nano(updated_at) AS f_updated_at " +
		"FROM " + s.db + ".export_jobs FINAL WHERE " + where +
		" ORDER BY created_at DESC, id LIMIT " + fmt.Sprint(max(limit, 0))
	for i := range res {
		res[i].Name = "f_" + res[i].Name
	}
	err := s.c.Do(ctx, ch.Query{
		Body: body, Parameters: ps, Result: res,
		OnResult: func(context.Context, proto.Block) error {
			for i := range id.Rows() {
				out = append(out, Job{
					Tenant: tenant.Row(i), ID: id.Row(i), CreatedBy: by.Row(i),
					State: State(state.Row(i)), Format: query.ExportFormat(format.Row(i)),
					From: time.Unix(0, from.Row(i)).UTC(), To: time.Unix(0, to.Row(i)).UTC(),
					Filter: filter.Row(i), ObjectKey: key.Row(i), Rows: rows.Row(i), Bytes: bytes.Row(i), Error: errText.Row(i),
					CreatedAt: nanos(&created, i), StartedAt: nanos(&started, i), FinishedAt: nanos(&finished, i),
					Deadline: nanos(&deadline, i), UpdatedAt: nanos(&updated, i),
				})
			}
			for _, c := range res {
				c.Data.Reset()
			}
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("exports: read jobs: %w", err)
	}
	return out, nil
}
