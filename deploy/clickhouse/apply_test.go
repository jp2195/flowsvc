package clickhouse

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"

	"github.com/jp2195/flowsvc/chtest"
)

// TestMigrationFiles: the embedded files are one per version step, from 1 to
// ExpectedSchemaVersion, each recording the version its name gives.
func TestMigrationFiles(t *testing.T) {
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != ExpectedSchemaVersion-1 {
		t.Errorf("%d migrations, want %d", len(ms), ExpectedSchemaVersion-1)
	}
	for i, m := range ms {
		if m.to != uint32(i)+2 || !strings.Contains(m.sql, "SELECT "+strconv.Itoa(i+2)+" WHERE") {
			t.Errorf("%s moves to version %d, or does not record it; want %d", m.name, m.to, i+2)
		}
	}
}

// TestApply: a database made at version 1 ends the shape a new one has, a
// second run changes nothing, and a writer that keeps running is refused
// from before the first migration to the end, so no block falls between two
// versions of ingest_mv.
func TestApply(t *testing.T) {
	c, fresh := chtest.Require(t)
	ctx := context.Background()
	var steps []string
	step := func(s string) { steps = append(steps, s) }
	if from, err := Apply(ctx, c, fresh, step); err != nil || from != 0 || strings.Join(steps, " ") != "schema.sql roles.sql" {
		t.Fatalf("new database: from %d, %v, steps %q", from, err, steps)
	}

	_, old := chtest.Require(t)
	v1, err := os.ReadFile("testdata/schema-v1.sql")
	if err != nil {
		t.Fatal(err)
	}
	apply(t, c, Statements(inDatabase(string(v1), old)))
	chtest.Exec(t, c, "GRANT INSERT, SELECT ON "+old+".ingest TO flow_writer")

	var b [6]byte
	_, _ = rand.Read(b[:])
	user, pass := "fw_"+hex.EncodeToString(b[:]), hex.EncodeToString(b[:])+"Aa1!"
	chtest.Exec(t, c, "CREATE USER "+user+" IDENTIFIED WITH sha256_password BY '"+pass+"' DEFAULT ROLE flow_writer")
	t.Cleanup(func() {
		if c, err := ch.Dial(ctx, chtest.Options()); err == nil {
			_ = c.Do(ctx, ch.Query{Body: "DROP USER IF EXISTS " + user})
			c.Close()
		}
	})
	o := chtest.Options()
	o.User, o.Password = user, pass
	w, err := ch.Dial(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	insert := func() error { return w.Do(ctx, ch.Query{Body: strings.Replace(insertRow, "%s", old, 1)}) }
	if err := insert(); err != nil {
		t.Fatalf("the writer before the migrations: %v", err)
	}

	steps = nil
	from, err := Apply(ctx, c, old, func(s string) {
		step(s)
		if err := insert(); !ch.IsErr(err, proto.ErrAccessDenied) {
			t.Errorf("the writer before %s: %v, want ACCESS_DENIED", s, err)
		}
	})
	if err != nil || from != 1 || len(steps) != ExpectedSchemaVersion {
		t.Fatalf("version 1: from %d, %v, steps %q", from, err, steps)
	}
	if got, want := strings.Join(shape(t, c, old), "\n"), strings.Join(shape(t, c, fresh), "\n"); got != want {
		t.Errorf("migrated:\n%s\nnew:\n%s", got, want)
	}
	reload(t, c, old)
	if err := insert(); err != nil {
		t.Errorf("the writer after the migrations: %v", err)
	}
	if n := chtest.Strings(t, c, "SELECT toString(count()) FROM "+old+".raw"); n[0] != "2" {
		t.Errorf("raw has %s rows, want the 2 inserted", n[0])
	}

	// What an interrupted first run left out is made by the next.
	chtest.Exec(t, c, "DROP TABLE "+fresh+".saved_queries")
	if from, err := Apply(ctx, c, fresh, step); err != nil || from != ExpectedSchemaVersion {
		t.Errorf("again: from %d, %v", from, err)
	}
	if n := chtest.Strings(t, c, "SELECT toString(count()) FROM system.tables WHERE database = '"+fresh+"' AND name = 'saved_queries'"); n[0] != "1" {
		t.Error("the second run did not create the missing table")
	}

	chtest.Exec(t, c, "INSERT INTO "+fresh+".schema_version (version) VALUES (99)")
	if _, err := Apply(ctx, c, fresh, step); !errors.Is(err, ErrNewerSchema) {
		t.Errorf("a newer database: %v, want ErrNewerSchema", err)
	}
}
