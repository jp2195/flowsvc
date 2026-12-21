// Package savedqueries keeps each tenant's saved queries: a name and the
// link that opens the view, in the saved_queries table.
//
// A saved query is a view of the flow UI as its URL carries it, a path
// under /flows/ and its query string, so opening one is following its
// link and every screen that round-trips through a URL can be saved. A
// change, deletion included, is written as a whole new row; the table is a
// ReplacingMergeTree on updated_at with deleted as its is_deleted column,
// so the newest row is the query, and a deleted one is gone from FINAL.
package savedqueries

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"

	"github.com/jp2195/flowsvc/query"
)

// Limits on what a tenant may keep.
const (
	// MaxPerTenant is how many saved queries one tenant may keep.
	MaxPerTenant = 500
	// MaxNameRunes bounds a name, which a menu shows on one line.
	MaxNameRunes = 120
	// MaxLinkBytes bounds a link: a long filter is a long q.
	MaxLinkBytes = 8192
)

// Prefix is where every link points: the flow UI's routes, as the
// cross-module URL contract writes them.
const Prefix = "/flows/"

// Query is one saved query.
type Query struct {
	Tenant string
	ID     string
	Name   string
	// Link is the view: a path under Prefix and its query string.
	Link      string
	CreatedBy string
	CreatedAt time.Time
	UpdatedBy string
	// UpdatedAt orders a query's rows: the newest is the query.
	UpdatedAt time.Time
	// Deleted marks the row that removes the query.
	Deleted bool
}

// NewID returns a random id: 32 hex digits, 128 bits, so one tenant cannot
// guess another's.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

var idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ValidID reports whether id is shaped like one NewID returns.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// CleanName returns name with surrounding space trimmed, or why it cannot
// be one: empty, too long, or holding a control character.
func CleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", errors.New("name: required")
	case !utf8.ValidString(name):
		return "", errors.New("name: not valid UTF-8")
	case utf8.RuneCountInString(name) > MaxNameRunes:
		return "", fmt.Errorf("name: at most %d characters", MaxNameRunes)
	case strings.ContainsFunc(name, unicode.IsControl):
		return "", errors.New("name: no control characters")
	}
	return name, nil
}

// CheckLink reports why link cannot be saved, or nil. It must be a path
// under Prefix with an optional query string, and nothing a browser could
// resolve to another origin or another module: no scheme, host or
// fragment, no backslash, no empty, "." or ".." segment.
func CheckLink(link string) error {
	switch {
	case link == "":
		return errors.New("link: required")
	case len(link) > MaxLinkBytes:
		return fmt.Errorf("link: at most %d bytes", MaxLinkBytes)
	case !strings.HasPrefix(link, Prefix):
		return fmt.Errorf("link: must start with %s", Prefix)
	case strings.ContainsFunc(link, func(r rune) bool { return r == '\\' || r == '#' || unicode.IsControl(r) || unicode.IsSpace(r) }):
		return errors.New("link: no spaces, control characters, backslash or fragment")
	}
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" || u.User != nil {
		return errors.New("link: not a path and query string")
	}
	for seg := range strings.SplitSeq(strings.TrimPrefix(u.Path, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return errors.New(`link: no empty, "." or ".." path segment`)
		}
	}
	if _, err := url.ParseQuery(u.RawQuery); err != nil {
		return errors.New("link: query string does not parse")
	}
	return nil
}

// Conn runs a query: a *ch.Client, or a *chpool.Pool shared by goroutines.
type Conn interface {
	Do(ctx context.Context, q ch.Query) error
}

// Store reads and writes saved_queries in one database. Its user needs the
// flow_ref role (roles.sql).
type Store struct {
	c  Conn
	db string
}

// NewStore returns a Store on database db through c. db must be an
// identifier; it is written into SQL.
func NewStore(c Conn, db string) *Store { return &Store{c: c, db: db} }

// Put records q as it now is: created, changed, or with Deleted, removed.
func (s *Store) Put(ctx context.Context, q Query) error {
	str := func(v string) *proto.ColStr {
		c := new(proto.ColStr)
		c.Append(v)
		return c
	}
	lc := func(v string) *proto.ColLowCardinality[string] {
		c := new(proto.ColStr).LowCardinality()
		c.Append(v)
		return c
	}
	at := func(p proto.Precision, t time.Time) *proto.ColDateTime64 {
		c := new(proto.ColDateTime64).WithPrecision(p).WithLocation(time.UTC)
		c.Append(t)
		return c
	}
	deleted := new(proto.ColUInt8)
	if q.Deleted {
		deleted.Append(1)
	} else {
		deleted.Append(0)
	}
	in := proto.Input{
		{Name: "tenant", Data: lc(q.Tenant)},
		{Name: "id", Data: str(q.ID)},
		{Name: "name", Data: str(q.Name)},
		{Name: "link", Data: str(q.Link)},
		{Name: "created_by", Data: lc(q.CreatedBy)},
		{Name: "created_at", Data: at(proto.PrecisionMilli, q.CreatedAt)},
		{Name: "updated_by", Data: lc(q.UpdatedBy)},
		{Name: "updated_at", Data: at(proto.PrecisionNano, q.UpdatedAt)},
		{Name: "deleted", Data: deleted},
	}
	// Not Input.Into, which would quote "db.table" as one name.
	if err := s.c.Do(ctx, ch.Query{Body: "INSERT INTO " + s.db + ".saved_queries " + in.Columns() + " VALUES", Input: in}); err != nil {
		return fmt.Errorf("savedqueries: record: %w", err)
	}
	return nil
}

// Get returns tenant's saved query id, or nil when tenant has none of that
// id, a deleted one included.
func (s *Store) Get(ctx context.Context, tenant, id string) (*Query, error) {
	if !ValidID(id) {
		return nil, nil
	}
	qs, err := s.read(ctx, "tenant = {tenant:String} AND id = {id:String}", 1,
		query.StringParam("tenant", tenant), query.StringParam("id", id))
	if err != nil || len(qs) == 0 {
		return nil, err
	}
	return &qs[0], nil
}

// List returns tenant's saved queries by name, at most limit.
func (s *Store) List(ctx context.Context, tenant string, limit int) ([]Query, error) {
	return s.read(ctx, "tenant = {tenant:String}", limit, query.StringParam("tenant", tenant))
}

// read returns the live queries matching where, by name. FINAL leaves each
// query's newest row and drops those whose newest row deletes it; the
// table holds a few rows per saved query, so it is small. deleted = 0 says
// the same again, for a server that reads is_deleted rows.
func (s *Store) read(ctx context.Context, where string, limit int, ps ...proto.Parameter) ([]Query, error) {
	var (
		tenant, id, name, link, cby, uby proto.ColStr
		created, updated                 proto.ColInt64
		out                              []Query
	)
	res := proto.Results{
		{Name: "f_tenant", Data: &tenant}, {Name: "f_id", Data: &id}, {Name: "f_name", Data: &name},
		{Name: "f_link", Data: &link}, {Name: "f_created_by", Data: &cby}, {Name: "f_created_at", Data: &created},
		{Name: "f_updated_by", Data: &uby}, {Name: "f_updated_at", Data: &updated},
	}
	// The f_ aliases leave the columns themselves to WHERE and ORDER BY.
	body := "SELECT CAST(tenant AS String) AS f_tenant, id AS f_id, name AS f_name, link AS f_link, " +
		"CAST(created_by AS String) AS f_created_by, toUnixTimestamp64Nano(created_at) AS f_created_at, " +
		"CAST(updated_by AS String) AS f_updated_by, toUnixTimestamp64Nano(updated_at) AS f_updated_at " +
		"FROM " + s.db + ".saved_queries FINAL WHERE " + where + " AND deleted = 0" +
		" ORDER BY lower(name), name, id LIMIT " + fmt.Sprint(max(limit, 0))
	err := s.c.Do(ctx, ch.Query{
		Body: body, Parameters: ps, Result: res,
		OnResult: func(context.Context, proto.Block) error {
			for i := range id.Rows() {
				out = append(out, Query{
					Tenant: tenant.Row(i), ID: id.Row(i), Name: name.Row(i), Link: link.Row(i),
					CreatedBy: cby.Row(i), CreatedAt: time.Unix(0, created.Row(i)).UTC(),
					UpdatedBy: uby.Row(i), UpdatedAt: time.Unix(0, updated.Row(i)).UTC(),
				})
			}
			for _, c := range res {
				c.Data.Reset()
			}
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("savedqueries: read: %w", err)
	}
	return out, nil
}
