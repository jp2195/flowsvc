package refdata

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"

	"github.com/jp2195/flowsvc/chtest"
	"github.com/jp2195/flowsvc/deploy/clickhouse"
)

func TestNormalize(t *testing.T) {
	s := Set{Kind: KindPrefixes, Prefixes: []Prefix{
		{Prefix: netip.MustParsePrefix("192.0.2.77/24")},
		{Prefix: netip.MustParsePrefix("::ffff:198.51.100.0/120")},
		{Prefix: netip.MustParsePrefix("2001:db8::1/32")},
	}}
	if err := s.Normalize(); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range s.Prefixes {
		got = append(got, p.Prefix.String())
	}
	if strings.Join(got, " ") != "192.0.2.0/24 198.51.100.0/24 2001:db8::/32" {
		t.Errorf("canonical prefixes: %v", got)
	}

	for name, s := range map[string]Set{
		"the same prefix twice, written two ways": {Kind: KindPrefixes, Prefixes: []Prefix{
			{Prefix: netip.MustParsePrefix("192.0.2.0/24")}, {Prefix: netip.MustParsePrefix("192.0.2.9/24")}}},
		"a mapped prefix shorter than the mapping": {Kind: KindPrefixes, Prefixes: []Prefix{{Prefix: netip.MustParsePrefix("::ffff:0:0/90")}}},
		"no prefix":           {Kind: KindPrefixes, Prefixes: []Prefix{{}}},
		"a control character": {Kind: KindPrefixes, Prefixes: []Prefix{{Prefix: netip.MustParsePrefix("192.0.2.0/24"), Site: "a\nb"}}},
		"a long name":         {Kind: KindDevices, Devices: []Device{{Exporter: netip.MustParseAddr("192.0.2.1"), Name: strings.Repeat("x", MaxText+1)}}},
		"one exporter twice, mapped and not": {Kind: KindDevices, Devices: []Device{
			{Exporter: netip.MustParseAddr("192.0.2.1")}, {Exporter: netip.MustParseAddr("::ffff:192.0.2.1")}}},
		"one interface twice": {Kind: KindInterfaces, Interfaces: []Interface{
			{Exporter: netip.MustParseAddr("192.0.2.1"), IfIndex: 3}, {Exporter: netip.MustParseAddr("192.0.2.1"), IfIndex: 3}}},
		"a zoned address": {Kind: KindDevices, Devices: []Device{{Exporter: netip.MustParseAddr("fe80::1%eth0")}}},
		"no kind":         {},
	} {
		if err := s.Normalize(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, src := range []string{Manual, "", "NetBox", "9lives", "a b", strings.Repeat("a", 64)} {
		if ValidSource(src) == nil {
			t.Errorf("source %q accepted", src)
		}
	}
	if err := ValidSource("netbox-prod_2"); err != nil {
		t.Error(err)
	}
}

func TestParseFile(t *testing.T) {
	csvFile := "\xef\xbb\xbfPrefix,site,role\n192.0.2.0/24,dc1,servers\n\"2001:db8::/32\",\"lab, east\",\n"
	s, err := ParseFile(KindPrefixes, strings.NewReader(csvFile))
	if err != nil || len(s.Prefixes) != 2 || s.Prefixes[1].Site != "lab, east" || s.Prefixes[0].Role != "servers" {
		t.Fatalf("CSV: %+v, %v", s, err)
	}
	jsonFile := `{"exporter_ip": "192.0.2.1", "if_index": 7, "name": "xe-0/0/1", "speed_bps": 10000000000}

{"exporter_ip": "2001:db8::1", "if_index": "8", "description": null}
`
	s, err = ParseFile(KindInterfaces, strings.NewReader(jsonFile))
	if err != nil || len(s.Interfaces) != 2 || s.Interfaces[0].SpeedBps != 10_000_000_000 || s.Interfaces[1].IfIndex != 8 {
		t.Fatalf("JSON Lines: %+v, %v", s, err)
	}
	for name, tc := range map[string]struct {
		k    Kind
		file string
	}{
		"empty":               {KindPrefixes, ""},
		"an unknown column":   {KindPrefixes, "prefix,sight\n192.0.2.0/24,x\n"},
		"a column twice":      {KindPrefixes, "prefix,site,site\n192.0.2.0/24,x,y\n"},
		"no key":              {KindPrefixes, "prefix,site\n,x\n"},
		"no key column":       {KindPrefixes, "site\nx\n"},
		"a ragged row":        {KindPrefixes, "prefix,site\n192.0.2.0/24\n"},
		"not a prefix":        {KindPrefixes, "prefix\n192.0.2.0\n"},
		"no if_index":         {KindInterfaces, `{"exporter_ip": "192.0.2.1"}`},
		"if_index too large":  {KindInterfaces, `{"exporter_ip": "192.0.2.1", "if_index": 4294967296}`},
		"an unknown JSON key": {KindDevices, `{"exporter_ip": "192.0.2.1", "hostname": "x"}`},
		"a JSON array value":  {KindDevices, `{"exporter_ip": "192.0.2.1", "name": ["x"]}`},
		"broken JSON":         {KindDevices, `{"exporter_ip": `},
		"a negative speed":    {KindInterfaces, `{"exporter_ip": "192.0.2.1", "if_index": 1, "speed_bps": -1}`},
	} {
		if _, err := ParseFile(tc.k, strings.NewReader(tc.file)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// liveStore deploys the schema and returns a Store whose user holds only
// flow_ref, and an admin client for checking.
func liveStore(t *testing.T) (*Store, *ch.Client, string) {
	t.Helper()
	c, db := chtest.Require(t)
	for _, s := range append(clickhouse.Schema(db), clickhouse.Roles(db)...) {
		chtest.Exec(t, c, s)
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	user, pass := "fr_"+hex.EncodeToString(b[:]), hex.EncodeToString(b[:])+"Aa1!"
	chtest.Exec(t, c, "CREATE USER "+user+" IDENTIFIED WITH sha256_password BY '"+pass+"'")
	t.Cleanup(func() {
		if c2, err := ch.Dial(context.Background(), chtest.Options()); err == nil {
			_ = c2.Do(context.Background(), ch.Query{Body: "DROP USER IF EXISTS " + user})
			c2.Close()
		}
	})
	chtest.Exec(t, c, "GRANT flow_ref TO "+user)
	chtest.Exec(t, c, "SET DEFAULT ROLE flow_ref TO "+user)
	o := chtest.Options()
	o.User, o.Password = user, pass
	rc, err := ch.Dial(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rc.Close() })
	return NewStore(rc, db), c, db
}

func listed(t *testing.T, st *Store, k Kind) string {
	t.Helper()
	rows, err := st.List(context.Background(), k)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		switch k {
		case KindPrefixes:
			out = append(out, fmt.Sprintf("%s %s/%s by %s", r.Prefix.Prefix, r.Prefix.Site, r.Prefix.Role, r.Source))
		case KindDevices:
			out = append(out, fmt.Sprintf("%s %s@%s by %s", r.Device.Exporter, r.Device.Name, r.Device.Site, r.Source))
		case KindInterfaces:
			out = append(out, fmt.Sprintf("%s#%d %s %d by %s", r.Interface.Exporter, r.Interface.IfIndex, r.Interface.Name, r.Interface.SpeedBps, r.Source))
		}
	}
	return strings.Join(out, "; ")
}

// TestStore: an operator's edits and two imports, as a user with only the
// flow_ref role, and what the enrichment dictionary then resolves.
func TestStore(t *testing.T) {
	st, admin, db := liveStore(t)
	ctx := context.Background()
	pfx := func(p, site, role string) Prefix {
		return Prefix{Prefix: netip.MustParsePrefix(p), Site: site, Role: role}
	}

	if err := st.Set(ctx, Set{Kind: KindPrefixes, Prefixes: []Prefix{pfx("192.0.2.9/24", "dc1", "servers")}}); err != nil {
		t.Fatal(err)
	}
	first, err := st.Import(ctx, "csv", Set{Kind: KindPrefixes, Prefixes: []Prefix{
		pfx("192.0.2.0/24", "imported", "x"), pfx("198.51.100.0/24", "branch", "users")}})
	if err != nil || first.CleanupErr != nil || first.Rows != 2 {
		t.Fatalf("first import: %+v, %v", first, err)
	}
	if got, want := listed(t, st, KindPrefixes), "192.0.2.0/24 dc1/servers by manual; 192.0.2.0/24 imported/x by csv; 198.51.100.0/24 branch/users by csv"; got != want {
		t.Errorf("after the first import:\n%s\nwant\n%s", got, want)
	}

	// The next snapshot no longer holds 192.0.2.0/24 and changes the other.
	second, err := st.Import(ctx, "csv", Set{Kind: KindPrefixes, Prefixes: []Prefix{pfx("198.51.100.0/24", "branch-2", "users")}})
	if err != nil || second.CleanupErr != nil || second.Generation <= first.Generation {
		t.Fatalf("second import: %+v (first %d), %v", second, first.Generation, err)
	}
	if got, want := listed(t, st, KindPrefixes), "192.0.2.0/24 dc1/servers by manual; 198.51.100.0/24 branch-2/users by csv"; got != want {
		t.Errorf("after the second import:\n%s\nwant\n%s", got, want)
	}
	// The first snapshot's rows are gone from the table, not just hidden.
	if n := chtest.Strings(t, admin, "SELECT toString(count()) FROM "+db+".ref_prefixes WHERE source = 'csv'"); n[0] != "1" {
		t.Errorf("%s csv rows left in ref_prefixes, want 1", n[0])
	}

	// The dictionary resolves the operator's row over the import's.
	chtest.Exec(t, admin, "SYSTEM RELOAD DICTIONARY "+db+".prefixes_dict")
	site := func(addr string) string {
		return chtest.Strings(t, admin, "SELECT dictGetOrDefault('"+db+".prefixes_dict', 'site', toIPv6('"+addr+"'), '-')")[0]
	}
	if s1, s2 := site("192.0.2.200"), site("198.51.100.1"); s1 != "dc1" || s2 != "branch-2" {
		t.Errorf("dictionary: %s, %s; want dc1, branch-2", s1, s2)
	}

	// Deleting the operator's row: nothing else holds that prefix now.
	if err := st.Delete(ctx, Set{Kind: KindPrefixes, Prefixes: []Prefix{pfx("192.0.2.0/24", "", "")}}); err != nil {
		t.Fatal(err)
	}
	if got, want := listed(t, st, KindPrefixes), "198.51.100.0/24 branch-2/users by csv"; got != want {
		t.Errorf("after the delete: %s, want %s", got, want)
	}

	// Devices and interfaces, keyed by exporter, IPv4-mapped or not.
	dev := Set{Kind: KindDevices, Devices: []Device{{Exporter: netip.MustParseAddr("::ffff:192.0.2.1"), Name: "edge-1", Site: "dc1"}}}
	ifs := Set{Kind: KindInterfaces, Interfaces: []Interface{
		{Exporter: netip.MustParseAddr("192.0.2.1"), IfIndex: 7, Name: "xe-0/0/1", SpeedBps: 10_000_000_000}}}
	if err := st.Set(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Import(ctx, "snmp", ifs); err != nil {
		t.Fatal(err)
	}
	if got, want := listed(t, st, KindDevices), "192.0.2.1 edge-1@dc1 by manual"; got != want {
		t.Errorf("devices: %s, want %s", got, want)
	}
	if got, want := listed(t, st, KindInterfaces), "192.0.2.1#7 xe-0/0/1 10000000000 by snmp"; got != want {
		t.Errorf("interfaces: %s, want %s", got, want)
	}

	// An import under the operator's name, or of bad rows, writes nothing.
	if _, err := st.Import(ctx, Manual, dev); err == nil {
		t.Error("import as manual accepted")
	}
	if _, err := st.Import(ctx, "csv", Set{Kind: KindPrefixes, Prefixes: []Prefix{{}}}); err == nil {
		t.Error("import of an invalid prefix accepted")
	}
	if got := listed(t, st, KindPrefixes); got != "198.51.100.0/24 branch-2/users by csv" {
		t.Errorf("a refused import changed the data: %s", got)
	}
}

// TestStoreRecordsAuthor: every write names who made it, on the row and on
// a recorded import, and List returns it with the time.
func TestStoreRecordsAuthor(t *testing.T) {
	st, admin, db := liveStore(t)
	ctx := context.Background()
	p := Set{Kind: KindPrefixes, Prefixes: []Prefix{{Prefix: netip.MustParsePrefix("192.0.2.0/24"), Site: "dc1"}}}
	before := time.Now().Add(-time.Minute)
	if err := st.As("alice").Set(ctx, p); err != nil {
		t.Fatal(err)
	}
	imp := Set{Kind: KindPrefixes, Prefixes: []Prefix{{Prefix: netip.MustParsePrefix("198.51.100.0/24"), Site: "branch"}}}
	if _, err := st.As("nightly-job").Import(ctx, "csv", imp); err != nil {
		t.Fatal(err)
	}
	rows, err := st.List(ctx, KindPrefixes)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	for i, want := range []string{"alice", "nightly-job"} {
		if rows[i].ChangedBy != want || rows[i].ChangedAt.Before(before) || rows[i].ChangedAt.After(time.Now().Add(time.Minute)) {
			t.Errorf("row %d: changed by %q at %s, want %q now", i, rows[i].ChangedBy, rows[i].ChangedAt, want)
		}
	}
	if got := chtest.Strings(t, admin, "SELECT CAST(changed_by AS String) FROM "+db+".ref_imports"); len(got) != 1 || got[0] != "nightly-job" {
		t.Errorf("ref_imports changed_by = %q, want nightly-job", got)
	}
	// A delete records its author on the row that removes.
	if err := st.As("bob").Delete(ctx, p); err != nil {
		t.Fatal(err)
	}
	if got := chtest.Strings(t, admin, "SELECT CAST(changed_by AS String) FROM "+db+".ref_prefixes WHERE deleted = 1"); len(got) != 1 || got[0] != "bob" {
		t.Errorf("the delete's changed_by = %q, want bob", got)
	}
	// A Store with no author writes '' (unknown), as rows from before it did.
	if err := st.Set(ctx, p); err != nil {
		t.Fatal(err)
	}
	if rows, _ := st.List(ctx, KindPrefixes); rows[0].ChangedBy != "" {
		t.Errorf("no author recorded as %q", rows[0].ChangedBy)
	}
	// An author with a control character is refused, and writes nothing.
	n := chtest.Strings(t, admin, "SELECT toString(count()) FROM "+db+".ref_prefixes")[0]
	if err := st.As("eve\n").Set(ctx, p); err == nil {
		t.Error("an author with a newline was accepted")
	}
	if _, err := st.As("eve\x00").Import(ctx, "csv", imp); err == nil {
		t.Error("an import by an author with a NUL was accepted")
	}
	if err := st.As(strings.Repeat("x", MaxText+1)).Delete(ctx, p); err == nil {
		t.Error("a delete by an over-long author was accepted")
	}
	if m := chtest.Strings(t, admin, "SELECT toString(count()) FROM "+db+".ref_prefixes")[0]; m != n {
		t.Errorf("refused writes changed ref_prefixes from %s to %s rows", n, m)
	}
}

// TestImports: the import history, newest first, with the snapshot that
// counts for each kind and source marked current.
func TestImports(t *testing.T) {
	st, _, _ := liveStore(t)
	ctx := context.Background()
	pfx := Set{Kind: KindPrefixes, Prefixes: []Prefix{{Prefix: netip.MustParsePrefix("192.0.2.0/24"), Site: "dc1"}}}
	dev := Set{Kind: KindDevices, Devices: []Device{{Exporter: netip.MustParseAddr("192.0.2.1"), Name: "edge-1"}}}
	for _, step := range []struct {
		by, source string
		set        Set
	}{{"job", "csv", pfx}, {"job", "netbox", dev}, {"job", "netbox", pfx}, {"alice", "csv", pfx}} {
		if _, err := st.As(step.by).Import(ctx, step.source, step.set); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond) // finished_at is to the millisecond
	}
	got, err := st.Imports(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, im := range got {
		lines = append(lines, fmt.Sprintf("%s/%s by %s rows=%d current=%v", im.Kind, im.Source, im.ChangedBy, im.Rows, im.Current))
	}
	// Current is per kind and source: netbox's prefixes are current though
	// csv's are newer.
	want := "prefixes/csv by alice rows=1 current=true; prefixes/netbox by job rows=1 current=true; " +
		"devices/netbox by job rows=1 current=true; prefixes/csv by job rows=1 current=false"
	if s := strings.Join(lines, "; "); s != want {
		t.Errorf("imports:\n%s\nwant\n%s", s, want)
	}
	if got[0].Generation <= got[3].Generation || got[0].FinishedAt.IsZero() {
		t.Errorf("generations %d, %d; finished %s", got[0].Generation, got[3].Generation, got[0].FinishedAt)
	}
	if two, _ := st.Imports(ctx, 2); len(two) != 2 {
		t.Errorf("limit 2 returned %d", len(two))
	}
}
