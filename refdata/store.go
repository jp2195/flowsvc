package refdata

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
)

// Store reads and writes the reference data in one database. Its user
// needs the flow_ref role (roles.sql).
type Store struct {
	c  Conn
	db string
	by string
}

// Conn runs a query: a *ch.Client, or a *chpool.Pool where several
// goroutines share the Store.
type Conn interface {
	Do(ctx context.Context, q ch.Query) error
}

// NewStore returns a Store on database db through c. Its writes record no
// author until As names one.
func NewStore(c Conn, db string) *Store { return &Store{c: c, db: db} }

// As returns a Store whose writes record by as who made them: in
// changed_by on each row written, and on each import recorded.
func (st *Store) As(by string) *Store {
	cp := *st
	cp.by = by
	return &cp
}

func table(k Kind) string { return "ref_" + string(k) }

// Set writes s's rows as an operator's, replacing any earlier ones of the
// same keys.
func (st *Store) Set(ctx context.Context, s Set) error {
	if err := validText("author", st.by); err != nil {
		return err
	}
	if err := s.Normalize(); err != nil {
		return err
	}
	return st.insert(ctx, s, Manual, 0, false)
}

// Delete removes the operator's rows for s's keys; only the keys are read.
// An import's row for the same key shows again.
func (st *Store) Delete(ctx context.Context, s Set) error {
	if err := validText("author", st.by); err != nil {
		return err
	}
	if err := s.Normalize(); err != nil {
		return err
	}
	return st.insert(ctx, s, Manual, 0, true)
}

// ImportResult says what an import did.
type ImportResult struct {
	Generation uint64
	Rows       int
	// CleanupErr is set when the snapshot was recorded but the source's
	// older generations could not be deleted. They no longer count; the
	// next import deletes them.
	CleanupErr error
}

// Import makes s the whole of source's data of s's kind: rows the source
// sent before and does not now send drop out. The snapshot is written, then
// recorded in ref_imports; until it is recorded none of it counts, so an
// import that fails halfway changes nothing.
func (st *Store) Import(ctx context.Context, source string, s Set) (ImportResult, error) {
	if err := ValidSource(source); err != nil {
		return ImportResult{}, err
	}
	if err := validText("author", st.by); err != nil {
		return ImportResult{}, err
	}
	if err := s.Normalize(); err != nil {
		return ImportResult{}, err
	}
	// A generation above every earlier one of this source, even with the
	// clock stepped back.
	var prev proto.ColUInt64
	if err := st.c.Do(ctx, ch.Query{
		Body:       "SELECT max(generation) AS g FROM " + st.db + ".ref_imports WHERE ref = {ref:String} AND source = {src:String}",
		Parameters: ch.Parameters(map[string]any{"ref": string(s.Kind), "src": source}),
		Result:     proto.Results{{Name: "g", Data: &prev}},
	}); err != nil {
		return ImportResult{}, fmt.Errorf("refdata: import %s from %s: %w", s.Kind, source, err)
	}
	gen := uint64(time.Now().UnixNano())
	if prev.Rows() == 1 && prev.Row(0) >= gen {
		gen = prev.Row(0) + 1
	}
	if err := st.insert(ctx, s, source, gen, false); err != nil {
		return ImportResult{}, err
	}
	rec := proto.Input{
		{Name: "ref", Data: lc(string(s.Kind))},
		{Name: "source", Data: lc(source)},
		{Name: "generation", Data: &proto.ColUInt64{gen}},
		{Name: "rows", Data: &proto.ColUInt64{uint64(s.Len())}},
		{Name: "changed_by", Data: lc(st.by)},
	}
	if err := st.c.Do(ctx, ch.Query{Body: "INSERT INTO " + st.db + ".ref_imports " + rec.Columns() + " VALUES", Input: rec}); err != nil {
		return ImportResult{}, fmt.Errorf("refdata: record import %s from %s: %w", s.Kind, source, err)
	}
	res := ImportResult{Generation: gen, Rows: s.Len()}
	if err := st.c.Do(ctx, ch.Query{
		Body:       "DELETE FROM " + st.db + "." + table(s.Kind) + " WHERE source = {src:String} AND generation < {gen:UInt64}",
		Parameters: ch.Parameters(map[string]any{"src": source, "gen": gen}),
	}); err != nil {
		res.CleanupErr = fmt.Errorf("refdata: delete %s's older %s: %w", source, s.Kind, err)
	}
	return res, nil
}

func lc(v ...string) *proto.ColLowCardinality[string] {
	c := new(proto.ColStr).LowCardinality()
	c.AppendArr(v)
	return c
}

func ipv6(a netip.Addr) proto.IPv6 { return proto.ToIPv6(a) }

// insert writes s's rows under source and generation. updated_at is left to
// the server's clock, the same one every edit is ordered by.
func (st *Store) insert(ctx context.Context, s Set, source string, gen uint64, deleted bool) error {
	n := s.Len()
	if n == 0 {
		return nil
	}
	src, g, del, by := new(proto.ColStr).LowCardinality(), new(proto.ColUInt64), new(proto.ColUInt8), new(proto.ColStr).LowCardinality()
	var d uint8
	if deleted {
		d = 1
	}
	for range n {
		src.Append(source)
		g.Append(gen)
		del.Append(d)
		by.Append(st.by)
	}
	var in proto.Input
	switch s.Kind {
	case KindPrefixes:
		p, site, role := new(proto.ColStr), new(proto.ColStr).LowCardinality(), new(proto.ColStr).LowCardinality()
		for _, r := range s.Prefixes {
			p.Append(r.Prefix.String())
			site.Append(r.Site)
			role.Append(r.Role)
		}
		in = proto.Input{{Name: "prefix", Data: p}, {Name: "site", Data: site}, {Name: "role", Data: role}}
	case KindDevices:
		a, name, site, role := new(proto.ColIPv6), new(proto.ColStr).LowCardinality(), new(proto.ColStr).LowCardinality(), new(proto.ColStr).LowCardinality()
		for _, r := range s.Devices {
			a.Append(ipv6(r.Exporter))
			name.Append(r.Name)
			site.Append(r.Site)
			role.Append(r.Role)
		}
		in = proto.Input{{Name: "exporter_ip", Data: a}, {Name: "name", Data: name}, {Name: "site", Data: site}, {Name: "role", Data: role}}
	case KindInterfaces:
		a, idx, name, desc, speed := new(proto.ColIPv6), new(proto.ColUInt32), new(proto.ColStr), new(proto.ColStr), new(proto.ColUInt64)
		for _, r := range s.Interfaces {
			a.Append(ipv6(r.Exporter))
			idx.Append(r.IfIndex)
			name.Append(r.Name)
			desc.Append(r.Description)
			speed.Append(r.SpeedBps)
		}
		in = proto.Input{{Name: "exporter_ip", Data: a}, {Name: "if_index", Data: idx}, {Name: "name", Data: name},
			{Name: "description", Data: desc}, {Name: "speed_bps", Data: speed}}
	default:
		return fmt.Errorf("refdata: unknown kind %q", s.Kind)
	}
	in = append(in, proto.InputColumn{Name: "source", Data: src}, proto.InputColumn{Name: "generation", Data: g},
		proto.InputColumn{Name: "deleted", Data: del}, proto.InputColumn{Name: "changed_by", Data: by})
	// Not Input.Into, which would quote "db.table" as one name.
	if err := st.c.Do(ctx, ch.Query{Body: "INSERT INTO " + st.db + "." + table(s.Kind) + " " + in.Columns() + " VALUES", Input: in}); err != nil {
		return fmt.Errorf("refdata: write %s: %w", s.Kind, err)
	}
	return nil
}

// Row is one row as List returns it: the data, and where it came from.
type Row struct {
	Source     string
	Generation uint64
	// ChangedBy names who wrote the row ("" unknown), ChangedAt when.
	ChangedBy string
	ChangedAt time.Time
	Prefix    Prefix
	Device    Device
	Interface Interface
}

// List returns every row of kind k that counts: the operator's, and each
// importer's latest recorded snapshot, ordered by key. Within a key the row
// that wins comes first: the operator's, then the newest import's.
func (st *Store) List(ctx context.Context, k Kind) ([]Row, error) {
	var cols, order string
	switch k {
	case KindPrefixes:
		cols, order = "prefix, site, role", "prefix"
	case KindDevices:
		cols, order = "exporter_ip, name, site, role", "exporter_ip"
	case KindInterfaces:
		cols, order = "exporter_ip, if_index, name, description, speed_bps", "exporter_ip, if_index"
	default:
		return nil, fmt.Errorf("refdata: unknown kind %q", k)
	}
	var (
		source             = new(proto.ColStr).LowCardinality()
		changedBy          = new(proto.ColStr).LowCardinality()
		changedAt          = new(proto.ColDateTime64).WithPrecision(proto.PrecisionMilli)
		gen                proto.ColUInt64
		pfx, desc          proto.ColStr
		site, role, nameLC = new(proto.ColStr).LowCardinality(), new(proto.ColStr).LowCardinality(), new(proto.ColStr).LowCardinality()
		nameStr            proto.ColStr
		addr               proto.ColIPv6
		idx                proto.ColUInt32
		speed              proto.ColUInt64
		res                proto.Results
		rows               []Row
	)
	switch k {
	case KindPrefixes:
		res = proto.Results{{Name: "prefix", Data: &pfx}, {Name: "site", Data: site}, {Name: "role", Data: role}}
	case KindDevices:
		res = proto.Results{{Name: "exporter_ip", Data: &addr}, {Name: "name", Data: nameLC}, {Name: "site", Data: site}, {Name: "role", Data: role}}
	case KindInterfaces:
		res = proto.Results{{Name: "exporter_ip", Data: &addr}, {Name: "if_index", Data: &idx}, {Name: "name", Data: &nameStr},
			{Name: "description", Data: &desc}, {Name: "speed_bps", Data: &speed}}
	}
	res = append(res, proto.ResultColumn{Name: "source", Data: source}, proto.ResultColumn{Name: "generation", Data: &gen},
		proto.ResultColumn{Name: "changed_by", Data: changedBy}, proto.ResultColumn{Name: "updated_at", Data: changedAt})
	q := ch.Query{
		Body: "SELECT " + cols + ", source, generation, changed_by, updated_at FROM " + st.db + "." + table(k) + " FINAL " +
			"WHERE source = {manual:String} OR (source, generation) IN " +
			"(SELECT source, max(generation) FROM " + st.db + ".ref_imports WHERE ref = {ref:String} GROUP BY source) " +
			"ORDER BY " + order + ", source != {manual:String}, generation DESC, source",
		Parameters: ch.Parameters(map[string]any{"manual": Manual, "ref": string(k)}),
		Result:     res,
		OnResult: func(context.Context, proto.Block) error {
			for i := range gen.Rows() {
				r := Row{Source: source.Row(i), Generation: gen.Row(i), ChangedBy: changedBy.Row(i), ChangedAt: changedAt.Row(i).UTC()}
				switch k {
				case KindPrefixes:
					p, err := netip.ParsePrefix(pfx.Row(i))
					if err != nil {
						continue // left from before the prefix constraint; the dictionary skips it too
					}
					r.Prefix = Prefix{Prefix: p, Site: site.Row(i), Role: role.Row(i)}
				case KindDevices:
					r.Device = Device{Exporter: addr.Row(i).ToIP().Unmap(), Name: nameLC.Row(i), Site: site.Row(i), Role: role.Row(i)}
				case KindInterfaces:
					r.Interface = Interface{Exporter: addr.Row(i).ToIP().Unmap(), IfIndex: idx.Row(i), Name: nameStr.Row(i),
						Description: desc.Row(i), SpeedBps: speed.Row(i)}
				}
				rows = append(rows, r)
			}
			for _, c := range res {
				c.Data.Reset()
			}
			return nil
		},
	}
	if err := st.c.Do(ctx, q); err != nil {
		return nil, fmt.Errorf("refdata: list %s: %w", k, err)
	}
	return rows, nil
}

// Import is one recorded import.
type Import struct {
	Kind       Kind
	Source     string
	Generation uint64
	Rows       uint64
	FinishedAt time.Time
	ChangedBy  string
	// Current is true for the newest import of its kind and source: the
	// snapshot that counts.
	Current bool
}

// Imports returns the recorded imports, newest first, at most limit.
func (st *Store) Imports(ctx context.Context, limit int) ([]Import, error) {
	var (
		ref, source, by = new(proto.ColStr).LowCardinality(), new(proto.ColStr).LowCardinality(), new(proto.ColStr).LowCardinality()
		gen, rows       proto.ColUInt64
		at              = new(proto.ColDateTime64).WithPrecision(proto.PrecisionMilli)
		current         proto.ColUInt8
		out             []Import
	)
	res := proto.Results{{Name: "ref", Data: ref}, {Name: "source", Data: source}, {Name: "generation", Data: &gen},
		{Name: "rows", Data: &rows}, {Name: "finished_at", Data: at}, {Name: "changed_by", Data: by}, {Name: "current", Data: &current}}
	q := ch.Query{
		Body: "SELECT ref, source, generation, rows, finished_at, changed_by, " +
			"toUInt8(generation = max(generation) OVER (PARTITION BY ref, source)) AS current " +
			"FROM " + st.db + ".ref_imports ORDER BY finished_at DESC, ref, source LIMIT " + fmt.Sprint(max(limit, 0)),
		Result: res,
		OnResult: func(context.Context, proto.Block) error {
			for i := range gen.Rows() {
				out = append(out, Import{Kind: Kind(ref.Row(i)), Source: source.Row(i), Generation: gen.Row(i), Rows: rows.Row(i),
					FinishedAt: at.Row(i).UTC(), ChangedBy: by.Row(i), Current: current.Row(i) == 1})
			}
			for _, c := range res {
				c.Data.Reset()
			}
			return nil
		},
	}
	if err := st.c.Do(ctx, q); err != nil {
		return nil, fmt.Errorf("refdata: list imports: %w", err)
	}
	return out, nil
}
