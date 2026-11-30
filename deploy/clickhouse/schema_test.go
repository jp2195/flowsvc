package clickhouse

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
	"testing"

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

const insertRow = `INSERT INTO %s.ingest
SELECT
    toDateTime64('2026-11-30 12:00:00.123456789', 9, 'UTC') AS ts,
    toDateTime64('2026-11-30 11:59:50', 9, 'UTC'), toDateTime64('2026-11-30 11:59:59', 9, 'UTC'),
    'edge-1', toIPv6('192.0.2.1'), 5, 'ipfix',
    4500000, 3000, 1000,
    toIPv6('198.51.100.7'), toIPv6('2001:db8::9'), 51515, 443, 6,
    27, 40, 0, 0, 10, 20, 64496, 64511,
    toIPv6('192.0.2.254'), toIPv6('::'), 100, 200, 2048, 1, 64,
    ['sampling_unknown']`

// TestIngestReachesRaw: a row inserted into the Null ingest table arrives in
// raw, every column intact.
func TestIngestReachesRaw(t *testing.T) {
	c, db := chtest.Require(t)
	apply(t, c, Schema(db))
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
	want := "2026-11-30 12:00:00.123456789|2026-11-30 11:59:50.000000000|2026-11-30 11:59:59.000000000|edge-1|" +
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
	apply(t, c, Schema(db))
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
