package clickhouse

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"

	"github.com/jp2195/flowsvc/chtest"
)

func TestStatements(t *testing.T) {
	got := Statements("-- a comment\nCREATE A;\n\n  -- another\nCREATE B\n  (x);\nTRAILING")
	want := []string{"CREATE A", "CREATE B\n  (x)", "TRAILING"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("Statements = %q, want %q", got, want)
	}
	// Every statement of the real files ends where it should: a statement
	// that swallowed the next one would contain two CREATEs.
	for _, s := range append(Schema(Database), Roles(Database)...) {
		if strings.Count(s, "CREATE ") > 1 {
			t.Errorf("two statements ran together:\n%s", s)
		}
	}
}

// TestSchemaVersionMatches: the version the file inserts is the one the
// writer expects.
func TestSchemaVersionMatches(t *testing.T) {
	m := regexp.MustCompile(`INSERT INTO flows\.schema_version \(version\)\s+SELECT (\d+) WHERE`).FindStringSubmatch(schemaSQL)
	if m == nil {
		t.Fatal("schema.sql has no conditional version insert")
	}
	if v, _ := strconv.Atoi(m[1]); v != ExpectedSchemaVersion {
		t.Errorf("schema.sql inserts version %d, ExpectedSchemaVersion is %d", v, ExpectedSchemaVersion)
	}
	if !strings.Contains(schemaSQL, "This file\n-- is version "+strconv.Itoa(ExpectedSchemaVersion)+";") {
		t.Errorf("schema.sql's comment does not say version %d", ExpectedSchemaVersion)
	}
}

func apply(t *testing.T, c *ch.Client, stmts []string) {
	t.Helper()
	for _, s := range stmts {
		chtest.Exec(t, c, s)
	}
}

// deploy applies both files, as a deployment does: inserts need roles.sql
// too, for the user the dictionaries read as.
func deploy(t *testing.T, c *ch.Client, db string) {
	t.Helper()
	apply(t, c, Schema(db))
	apply(t, c, Roles(db))
}

func TestSchemaAppliesTwice(t *testing.T) {
	c, db := chtest.Require(t)
	apply(t, c, Schema(db))
	apply(t, c, Schema(db))
	got := chtest.Strings(t, c, "SELECT toString(version) FROM "+db+".schema_version")
	if len(got) != 1 || got[0] != strconv.Itoa(ExpectedSchemaVersion) {
		t.Errorf("schema_version rows = %q, want one row of %d", got, ExpectedSchemaVersion)
	}
}

// TestSchemaVersionInsertIsConditional: applying this file over a database an
// older shape built must not stamp the current version over it, or the
// writer's check would pass against the wrong tables.
func TestSchemaVersionInsertIsConditional(t *testing.T) {
	c, db := chtest.Require(t)
	chtest.Exec(t, c, "CREATE DATABASE "+db)
	chtest.Exec(t, c, "CREATE TABLE "+db+".schema_version (version UInt32, applied_at DateTime DEFAULT now()) ENGINE = MergeTree ORDER BY version")
	chtest.Exec(t, c, "INSERT INTO "+db+".schema_version (version) VALUES (0)")
	apply(t, c, Schema(db))
	if got := chtest.Strings(t, c, "SELECT toString(max(version)) FROM "+db+".schema_version"); got[0] != "0" {
		t.Errorf("version after applying over version 0 = %s, want 0 kept", got[0])
	}
}

// day is when the test row was received: yesterday, inside raw's 14-day
// TTL. A fixed date aged past it, and ClickHouse dropped the row on insert.
var day = time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")

var insertRow = strings.ReplaceAll(`INSERT INTO %s.ingest
SELECT
    toDateTime64('2026-11-30 12:00:00.123456789', 9, 'UTC') AS ts,
    toDateTime64('2026-11-30 11:59:50', 9, 'UTC'), toDateTime64('2026-11-30 11:59:59', 9, 'UTC'),
    'edge-1', toIPv6('192.0.2.1'), 5, 'ipfix',
    4500000, 3000, 1000,
    toIPv6('198.51.100.7'), toIPv6('2001:db8::9'), 51515, 443, 6,
    27, 40, 0, 0, 10, 20, 64496, 64511,
    toIPv6('192.0.2.254'), toIPv6('::'), 100, 200, 2048, 1, 64,
    ['sampling_unknown']`, "2026-11-30", day)

// TestIngestReachesRaw: a row inserted into the Null ingest table arrives in
// raw, every column intact.
func TestIngestReachesRaw(t *testing.T) {
	c, db := chtest.Require(t)
	deploy(t, c, db)
	chtest.Exec(t, c, strings.Replace(insertRow, "%s", db, 1))

	if n := chtest.Strings(t, c, "SELECT toString(count()) FROM "+db+".ingest"); n[0] != "0" {
		t.Errorf("ingest kept %s rows; a Null table keeps none", n[0])
	}
	got := chtest.Strings(t, c, `SELECT concat_ws('|',
		toString(ts), toString(flow_start), toString(flow_end), collector_id, toString(exporter_ip),
		toString(observation_domain_id), toString(flow_type), toString(bytes), toString(packets),
		toString(sampling_rate), toString(src_addr), toString(dst_addr), toString(src_port),
		toString(dst_port), toString(proto), toString(tcp_flags), toString(ip_tos), toString(in_if),
		toString(out_if), toString(src_as), toString(dst_as), toString(next_hop), toString(bgp_next_hop),
		toString(src_vlan), toString(dst_vlan), toString(etype), toString(flow_direction),
		toString(forwarding_status), arrayStringConcat(parse_flags, ','))
		FROM `+db+".raw")
	want := day + " 12:00:00.123456789|" + day + " 11:59:50.000000000|" + day + " 11:59:59.000000000|edge-1|" +
		"::ffff:192.0.2.1|5|ipfix|4500000|3000|1000|::ffff:198.51.100.7|2001:db8::9|51515|443|6|27|40|10|20|" +
		"64496|64511|::ffff:192.0.2.254|::|100|200|2048|1|64|sampling_unknown"
	if len(got) != 1 || got[0] != want {
		t.Errorf("raw rows:\n got %q\nwant %q", got, want)
	}
}

// TestRetriedInsertIsStoredOnce: the writer's retry of a block, same token,
// lands in raw once; a different block with a different token lands too.
func TestRetriedInsertIsStoredOnce(t *testing.T) {
	c, db := chtest.Require(t)
	deploy(t, c, db)
	insert := func(token string) {
		t.Helper()
		err := c.Do(context.Background(), ch.Query{
			Body: strings.Replace(insertRow, "%s", db, 1),
			Settings: []ch.Setting{
				ch.SettingInt("deduplicate_blocks_in_dependent_materialized_views", 1),
				{Key: "insert_deduplication_token", Value: token},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	insert("1-10")
	insert("1-10") // the retry
	insert("11-20")
	if n := chtest.Strings(t, c, "SELECT toString(count()) FROM "+db+".raw"); n[0] != "2" {
		t.Errorf("raw has %s rows after a block, its retry and another block; want 2", n[0])
	}
	// The rollups count the two blocks, not the retry.
	for _, r := range []string{"rollup_1m", "rollup_1h"} {
		got := chtest.Strings(t, c, "SELECT concat_ws(' ', toString(sum(flows)), toString(sum(bytes)), toString(sum(packets))) FROM "+db+"."+r)
		if got[0] != "2 9000000 6000" {
			t.Errorf("%s holds %s (flows bytes packets), want 2 9000000 6000", r, got[0])
		}
	}
}

// TestRawKeysAndTTL: raw is partitioned, sorted and expired on ts, the
// collector's clock.
func TestRawKeysAndTTL(t *testing.T) {
	c, db := chtest.Require(t)
	apply(t, c, Schema(db))
	got := chtest.Strings(t, c, "SELECT concat_ws('|', partition_key, sorting_key, engine_full) FROM system.tables WHERE database = '"+db+"' AND name = 'raw'")
	if len(got) != 1 {
		t.Fatalf("raw not found in system.tables")
	}
	parts := strings.SplitN(got[0], "|", 3)
	if parts[0] != "toDate(ts)" || parts[1] != "toStartOfMinute(ts), exporter_ip, in_if, out_if" ||
		!strings.Contains(parts[2], "TTL toDateTime(ts) + toIntervalDay(14)") {
		t.Errorf("partition %q, sort %q, engine %q", parts[0], parts[1], parts[2])
	}
}

// TestWriterRoleInsertsOnlyIntoIngest: a user with only the flow_writer role
// can insert into ingest, and the view still fills raw, but the user can
// neither read raw nor write it directly.
func TestWriterRoleInsertsOnlyIntoIngest(t *testing.T) {
	c, db := chtest.Require(t)
	// A user named after the role takes its grants (see roles.sql); say so
	// rather than fail below with a puzzling ACCESS_DENIED.
	if n := chtest.Strings(t, c, "SELECT toString(count()) FROM system.users WHERE name = 'flow_writer'"); n[0] != "0" {
		t.Fatal("this server has a user named flow_writer, so roles.sql's grants go to that user, not the role: rename the user")
	}
	apply(t, c, Schema(db))
	apply(t, c, Roles(db))
	var b [6]byte
	_, _ = rand.Read(b[:])
	user, pass := "fw_"+hex.EncodeToString(b[:]), hex.EncodeToString(b[:])+"Aa1!"
	chtest.Exec(t, c, "CREATE USER "+user+" IDENTIFIED WITH sha256_password BY '"+pass+"'")
	t.Cleanup(func() {
		if c2, err := ch.Dial(context.Background(), chtest.Options()); err == nil {
			_ = c2.Do(context.Background(), ch.Query{Body: "DROP USER IF EXISTS " + user})
			c2.Close()
		}
	})
	chtest.Exec(t, c, "GRANT flow_writer TO "+user)
	chtest.Exec(t, c, "SET DEFAULT ROLE flow_writer TO "+user)

	o := chtest.Options()
	o.User, o.Password = user, pass
	w, err := ch.Dial(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ctx := context.Background()
	if err := w.Do(ctx, ch.Query{Body: strings.Replace(insertRow, "%s", db, 1)}); err != nil {
		t.Fatalf("writer insert into ingest: %v", err)
	}
	if n := chtest.Strings(t, c, "SELECT toString(count()) FROM "+db+".raw"); n[0] != "1" {
		t.Errorf("raw has %s rows after the writer's insert, want 1", n[0])
	}
	// Each must fail with ACCESS_DENIED specifically: any other error (a
	// client-side decode failure closes the connection and fails the next
	// query too) would make this check pass for the wrong reason.
	var count proto.ColUInt64
	err = w.Do(ctx, ch.Query{Body: "SELECT count() FROM " + db + ".raw", Result: proto.Results{{Name: "count()", Data: &count}}})
	if !ch.IsErr(err, proto.ErrAccessDenied) {
		t.Errorf("writer reading raw: %v, want ACCESS_DENIED", err)
	}
	err = w.Do(ctx, ch.Query{Body: strings.Replace(strings.Replace(insertRow, "%s", db, 1), ".ingest", ".raw", 1)})
	if !ch.IsErr(err, proto.ErrAccessDenied) {
		t.Errorf("writer inserting into raw: %v, want ACCESS_DENIED", err)
	}
}

// reload makes the dictionaries read their sources now rather than within
// their lifetime.
func reload(t *testing.T, c *ch.Client, db string) {
	t.Helper()
	for _, d := range []string{"prefixes_dict", "devices_dict", "interfaces_dict", "rib_dict"} {
		chtest.Exec(t, c, "SYSTEM RELOAD DICTIONARY "+db+"."+d)
	}
}

// enrichedRow inserts insertRow with the exporter's AS numbers replaced,
// and returns the enriched columns of raw's newest row for that pair.
func enrichedRow(t *testing.T, c *ch.Client, db string, srcAS, dstAS int) string {
	t.Helper()
	q := strings.Replace(insertRow, "%s", db, 1)
	q = strings.Replace(q, "64496, 64511", strconv.Itoa(srcAS)+", "+strconv.Itoa(dstAS), 1)
	chtest.Exec(t, c, "TRUNCATE TABLE "+db+".raw")
	chtest.Exec(t, c, q)
	got := chtest.Strings(t, c, "SELECT concat_ws('|', toString(src_as), toString(dst_as), toString(dst_as_path), "+
		"toString(dst_communities), src_site, dst_site, src_role, dst_role, exporter_name, exporter_site) FROM "+db+".raw")
	if len(got) != 1 {
		t.Fatalf("raw has %d rows, want 1", len(got))
	}
	return got[0]
}

// TestEnrichment: the insert view's AS precedence, and reference data
// resolved by precedence: an operator's row over any import, only recorded
// import generations, the newest of those.
func TestEnrichment(t *testing.T) {
	c, db := chtest.Require(t)
	deploy(t, c, db)

	// Nothing known yet: the exporter's AS numbers stand, an absent one
	// stays 0, and every name is empty.
	reload(t, c, db)
	if got, want := enrichedRow(t, c, db, 0, 64511), "0|64511|[]|[]||||||"; got != want {
		t.Errorf("with no reference data: %s, want %s", got, want)
	}

	for _, s := range []string{
		// The RIB: the source 198.51.100.7 and destination 2001:db8::9.
		"INSERT INTO %s.rib_routes VALUES ('198.51.100.0/24', 64501, [64500, 64501], []), " +
			"('2001:db8::/32', 64502, [64500, 64502], [4259840100])",
		// An import, recorded as generation 5, and its later run, generation
		// 9, which never finished: invisible.
		"INSERT INTO %s.ref_prefixes (prefix, site, role, source, generation) VALUES " +
			"('198.51.100.0/24', 'imported-site', 'imported-role', 'csv', 5), ('2001:db8::/32', 'branch', 'users', 'csv', 5), " +
			"('2001:db8::/32', 'WRONG', 'WRONG', 'csv', 9)",
		"INSERT INTO %s.ref_imports (ref, source, generation, rows) VALUES ('prefixes', 'csv', 5, 2)",
		// An operator's row for the first prefix, over the import's.
		"INSERT INTO %s.ref_prefixes (prefix, site, role, source, generation) VALUES ('198.51.100.0/24', 'dc1', 'servers', 'manual', 0)",
		"INSERT INTO %s.ref_devices (exporter_ip, name, site, role, source, generation) VALUES (toIPv6('192.0.2.1'), 'edge-1', 'dc1', 'edge', 'manual', 0)",
	} {
		chtest.Exec(t, c, strings.ReplaceAll(s, "%s", db))
	}
	// Prefixes no dictionary could parse are refused at insert, in both
	// tables a dictionary reads them from: one would fail the dictionary's
	// load, and every flow insert with it.
	for _, table := range []string{"ref_prefixes", "rib_routes"} {
		for _, bad := range []string{"not-a-prefix", "10.0.0.0/33", "2001:db8::/129", "10.0.0.0/", "1.2.3/8", "192.0.2.0/24/1"} {
			cols := "(prefix, site, role, source, generation) VALUES ('" + bad + "', 'x', 'x', 'manual', 0)"
			if table == "rib_routes" {
				cols = "(prefix) VALUES ('" + bad + "')"
			}
			err := c.Do(context.Background(), ch.Query{Body: "INSERT INTO " + db + "." + table + " " + cols})
			if err == nil || !strings.Contains(err.Error(), "prefix_valid") {
				t.Errorf("%s accepted %q: %v", table, bad, err)
			}
		}
	}
	reload(t, c, db)

	// The exporter sent no AS: both come from the RIB.
	want := "64501|64502|[64500,64502]|[4259840100]|dc1|branch|servers|users|edge-1|dc1"
	if got := enrichedRow(t, c, db, 0, 0); got != want {
		t.Errorf("enriched: %s\nwant      %s", got, want)
	}
	// The exporter sent both: its numbers win, the path is still the RIB's.
	want = "64496|64511|[64500,64502]|[4259840100]|dc1|branch|servers|users|edge-1|dc1"
	if got := enrichedRow(t, c, db, 64496, 64511); got != want {
		t.Errorf("exporter's AS: %s\nwant          %s", got, want)
	}

	// 23456 stands for a 4-byte AS the exporter could not send: it is no
	// AS, so the RIB answers.
	want = "64501|64502|[64500,64502]|[4259840100]|dc1|branch|servers|users|edge-1|dc1"
	if got := enrichedRow(t, c, db, 23456, 23456); got != want {
		t.Errorf("AS_TRANS: %s\nwant      %s", got, want)
	}

	// Deleting the operator's row brings the import's back.
	chtest.Exec(t, c, "INSERT INTO "+db+".ref_prefixes (prefix, site, role, source, generation, deleted) "+
		"VALUES ('198.51.100.0/24', '', '', 'manual', 0, 1)")
	reload(t, c, db)
	if got := enrichedRow(t, c, db, 0, 0); !strings.Contains(got, "|imported-site|branch|imported-role|users|") {
		t.Errorf("after deleting the override: %s", got)
	}

	// A newer recorded generation replaces the import wholesale: the prefix
	// it no longer reports drops out.
	chtest.Exec(t, c, "INSERT INTO "+db+".ref_prefixes (prefix, site, role, source, generation) VALUES ('2001:db8::/32', 'branch-2', 'users', 'csv', 12)")
	chtest.Exec(t, c, "INSERT INTO "+db+".ref_imports (ref, source, generation, rows) VALUES ('prefixes', 'csv', 12, 1)")
	reload(t, c, db)
	if got := enrichedRow(t, c, db, 0, 0); !strings.Contains(got, "|[4259840100]||branch-2||users|") {
		t.Errorf("after generation 12: %s", got)
	}
}

// TestIPv6DefaultRouteIsNotIPv4s: an IPv6 default route, in the RIB and in
// reference data, says nothing about an IPv4 address, while an IPv4 one does.
func TestIPv6DefaultRouteIsNotIPv4s(t *testing.T) {
	c, db := chtest.Require(t)
	deploy(t, c, db)
	chtest.Exec(t, c, "INSERT INTO "+db+".rib_routes VALUES ('::/0', 64510, [64510], [])")
	chtest.Exec(t, c, "INSERT INTO "+db+".ref_prefixes (prefix, site, role, source, generation) VALUES ('::/0', 'internet-v6', '', 'manual', 0)")
	reload(t, c, db)
	// The source is IPv4, the destination IPv6.
	if got, want := enrichedRow(t, c, db, 0, 0), "0|64510|[64510]|[]||internet-v6||||"; got != want {
		t.Errorf("with an IPv6 default only: %s, want %s", got, want)
	}
	chtest.Exec(t, c, "INSERT INTO "+db+".rib_routes VALUES ('0.0.0.0/0', 64499, [64499], [])")
	chtest.Exec(t, c, "INSERT INTO "+db+".ref_prefixes (prefix, site, role, source, generation) VALUES ('0.0.0.0/0', 'internet-v4', '', 'manual', 0)")
	reload(t, c, db)
	if got, want := enrichedRow(t, c, db, 0, 0), "64499|64510|[64510]|[]|internet-v4|internet-v6||||"; got != want {
		t.Errorf("with both defaults: %s, want %s", got, want)
	}
}

// shape describes every object in db as the server sees it: each table's,
// view's and dictionary's CREATE with the database name taken out, and
// every column with its position and type.
func shape(t *testing.T, c *ch.Client, db string) []string {
	t.Helper()
	norm := func(s string) string {
		s = strings.ReplaceAll(s, db+".", "DB.")
		// Settings are listed in the order they were set; the order means
		// nothing.
		if head, settings, ok := strings.Cut(s, " SETTINGS "); ok {
			list := strings.Split(settings, ", ")
			slices.Sort(list)
			s = head + " SETTINGS " + strings.Join(list, ", ")
		}
		return s
	}
	var out []string
	for _, s := range chtest.Strings(t, c, "SELECT concat(name, ' ', create_table_query) FROM system.tables WHERE database = '"+db+"' ORDER BY name") {
		out = append(out, norm(s))
	}
	out = append(out, chtest.Strings(t, c, "SELECT concat(table, ' ', toString(position), ' ', name, ' ', type) FROM system.columns "+
		"WHERE database = '"+db+"' ORDER BY table, position")...)
	return out
}

// TestMigrationMatchesFresh: a version 1 database moved forward by every
// migration has exactly the shape a fresh schema.sql builds, keeps its rows,
// and running the migrations again changes nothing.
func TestMigrationMatchesFresh(t *testing.T) {
	c, fresh := chtest.Require(t)
	deploy(t, c, fresh)

	_, old := chtest.Require(t)
	v1, err := os.ReadFile("testdata/schema-v1.sql")
	if err != nil {
		t.Fatal(err)
	}
	apply(t, c, Statements(inDatabase(string(v1), old)))
	chtest.Exec(t, c, strings.Replace(insertRow, "%s", old, 1))
	migrations, err := filepath.Glob("migrations/*.sql")
	if err != nil || len(migrations) == 0 {
		t.Fatalf("no migrations: %v", err)
	}
	for range 2 {
		for _, m := range migrations {
			b, err := os.ReadFile(m)
			if err != nil {
				t.Fatal(err)
			}
			apply(t, c, Statements(inDatabase(string(b), old)))
		}
		apply(t, c, Roles(old))
	}

	got, want := shape(t, c, old), shape(t, c, fresh)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		for i := range max(len(got), len(want)) {
			var g, w string
			if i < len(got) {
				g = got[i]
			}
			if i < len(want) {
				w = want[i]
			}
			if g != w {
				t.Errorf("first difference:\nmigrated: %s\nfresh:    %s", g, w)
				break
			}
		}
	}
	versions := "[1"
	for v := 2; v <= ExpectedSchemaVersion; v++ {
		versions += "," + strconv.Itoa(v)
	}
	versions += "]"
	if v := chtest.Strings(t, c, "SELECT toString(groupArray(version)) FROM (SELECT version FROM "+old+".schema_version ORDER BY version)"); v[0] != versions {
		t.Errorf("versions after migrating twice: %s, want %s", v[0], versions)
	}
	reload(t, c, old)
	chtest.Exec(t, c, strings.Replace(insertRow, "%s", old, 1))
	if n := chtest.Strings(t, c, "SELECT toString(count()) FROM "+old+".raw"); n[0] != "2" {
		t.Errorf("raw has %s rows after migrating and inserting again, want 2", n[0])
	}
}

// TestRIBFeed: feeds/rib_vantage.sql takes the reference router's current
// Loc-RIB from Vantage's table, and when Vantage goes away rib_routes keeps
// the last RIB and inserts carry on.
func TestRIBFeed(t *testing.T) {
	c, db := chtest.Require(t)
	_, vdb := chtest.Require(t)
	deploy(t, c, db)
	chtest.Exec(t, c, "CREATE DATABASE "+vdb)
	read := func(f string) string {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(inDatabase(string(b), db), "vantage.", vdb+".")
	}
	apply(t, c, Statements(read("testdata/vantage-route-unicast-current.sql")))
	const a, b = "toIPv6('192.0.2.1')", "toIPv6('192.0.2.200')"
	for _, row := range []string{
		// Router A, the lowest address, current session 2.
		"'c1', " + a + ", 'loc_rib', 2, 5, '198.51.100.0/24', 0, [64500, 64501], [1]",
		"'c1', " + a + ", 'loc_rib', 2, 3, '198.51.100.0/24', 0, [65000], []", // an older version
		"'c1', " + a + ", 'loc_rib', 2, 6, '2001:db8::/32', 0, [64500, 64502], []",
		"'c1', " + a + ", 'loc_rib', 2, 7, '10.0.0.0/8', 0, [], []", // originated locally
		"'c1', " + a + ", 'loc_rib', 2, 8, '203.0.113.0/24', 0, [64500, 64503], []",
		"'c1', " + a + ", 'loc_rib', 2, 9, '203.0.113.0/24', 1, [], []", // then withdrawn
		"'c1', " + a + ", 'loc_rib', 2, 10, 'not-a-prefix', 0, [64500], []",
		// Router A's previous session, and its Adj-RIB-In: neither counts.
		"'c1', " + a + ", 'loc_rib', 1, 1, '192.0.2.0/24', 0, [64999], []",
		"'c1', " + a + ", 'in_pre', 2, 11, '100.64.0.0/10', 0, [64998], []",
		// Router B, not the reference.
		"'c1', " + b + ", 'loc_rib', 4, 1, '172.16.0.0/12', 0, [64997], []",
	} {
		chtest.Exec(t, c, "INSERT INTO "+vdb+".route_unicast_current (collector_id, router_ip, rib, session_id, seq, prefix, is_withdraw, as_path, communities) VALUES ("+row+")")
	}
	apply(t, c, Statements(read("feeds/rib_vantage.sql")))
	refresh := func() {
		chtest.Exec(t, c, "SYSTEM REFRESH VIEW "+db+".rib_feed")
		chtest.Exec(t, c, "SYSTEM WAIT VIEW "+db+".rib_feed")
	}
	refresh()
	want := "10.0.0.0/8 0 [] []|198.51.100.0/24 64501 [64500,64501] [1]|2001:db8::/32 64502 [64500,64502] []"
	rib := func() string {
		return strings.Join(chtest.Strings(t, c, "SELECT concat_ws(' ', prefix, toString(origin_as), toString(as_path), toString(communities)) FROM "+db+".rib_routes ORDER BY prefix"), "|")
	}
	if got := rib(); got != want {
		t.Errorf("rib_routes:\n%s\nwant\n%s", got, want)
	}

	// Vantage goes away: the refresh fails, the RIB stays, and enrichment
	// still uses it.
	chtest.Exec(t, c, "DROP TABLE "+vdb+".route_unicast_current")
	_ = c.Do(context.Background(), ch.Query{Body: "SYSTEM REFRESH VIEW " + db + ".rib_feed"})
	_ = c.Do(context.Background(), ch.Query{Body: "SYSTEM WAIT VIEW " + db + ".rib_feed"})
	if got := rib(); got != want {
		t.Errorf("rib_routes after Vantage went away:\n%s\nwant it kept", got)
	}
	reload(t, c, db)
	if got := enrichedRow(t, c, db, 0, 0); !strings.HasPrefix(got, "64501|64502|[64500,64502]|") {
		t.Errorf("enrichment after Vantage went away: %s", got)
	}
}

// TestTieredStorage: storage/tiered.sql puts rollup_1h on flowsvc_tiered and
// moves what is over 30 days old to its cold volume. It needs that policy on
// the server (deploy/dev/clickhouse-storage.xml); CI installs it and sets
// FLOWSVC_REQUIRE_TIERED, so there it cannot be skipped.
func TestTieredStorage(t *testing.T) {
	c, db := chtest.Require(t)
	if n := chtest.Strings(t, c, "SELECT toString(count()) FROM system.storage_policies WHERE policy_name = 'flowsvc_tiered'"); n[0] == "0" {
		if os.Getenv("FLOWSVC_REQUIRE_TIERED") != "" {
			t.Fatal("FLOWSVC_REQUIRE_TIERED is set and the server has no flowsvc_tiered storage policy")
		}
		t.Skip("the server has no flowsvc_tiered storage policy (deploy/dev/clickhouse-storage.xml)")
	}
	deploy(t, c, db)
	b, err := os.ReadFile("storage/tiered.sql")
	if err != nil {
		t.Fatal(err)
	}
	apply(t, c, Statements(inDatabase(string(b), db)))
	if p := chtest.Strings(t, c, "SELECT storage_policy FROM system.tables WHERE database = '"+db+"' AND name = 'rollup_1h'"); p[0] != "flowsvc_tiered" {
		t.Fatalf("rollup_1h's storage policy: %s", p[0])
	}
	chtest.Exec(t, c, "INSERT INTO "+db+".rollup_1h (ts, bytes) VALUES (toStartOfHour(now()) - INTERVAL 40 DAY, 1), (toStartOfHour(now()), 2)")
	chtest.Exec(t, c, "ALTER TABLE "+db+".rollup_1h MATERIALIZE TTL SETTINGS mutations_sync = 2")
	got := chtest.Strings(t, c, "SELECT concat(toString(sum(rows)), ' ', disk_name) FROM system.parts WHERE database = '"+db+
		"' AND table = 'rollup_1h' AND active GROUP BY disk_name ORDER BY disk_name")
	if strings.Join(got, "|") != "1 cold_local|1 default" {
		t.Errorf("rows by disk: %v, want the 40-day-old one on cold_local and the new one on default", got)
	}
}
