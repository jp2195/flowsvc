package clickhouse

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// ErrNewerSchema is returned by Apply for a database at a version this build
// does not know.
var ErrNewerSchema = errors.New("the database's schema is newer than this build's")

// migration is one file of migrations/, moving the schema to version to.
type migration struct {
	name string
	to   uint32
	sql  string
}

// migrations returns the files in order.
func migrations() ([]migration, error) {
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		num, _, _ := strings.Cut(e.Name(), "-")
		n, err := strconv.ParseUint(num, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("migrations/%s: want a name such as 008-what.sql", e.Name())
		}
		b, err := migrationFiles.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, migration{e.Name(), uint32(n) + 1, string(b)})
	}
	return out, nil
}

// Apply brings database db to ExpectedSchemaVersion: schema.sql on a new
// database, the missing migrations on an older one, then roles.sql. It is
// safe to run again, after a failure too. from is the version it found, 0 for
// none; step is told what is being applied.
//
// flow-writer may keep running. A migration may drop the view that turns
// ingest's rows into raw's, and a block inserted while it is gone would be
// lost, so the flow_writer role may not insert from before the first
// migration until roles.sql grants it again: its inserts fail, and their
// batches stay on JetStream. If a migration fails, it stays that way until
// Apply succeeds.
func Apply(ctx context.Context, c *ch.Client, db string, step func(string)) (from uint32, err error) {
	from, err = version(ctx, c, db)
	switch {
	case err != nil:
		return 0, err
	case from > ExpectedSchemaVersion:
		return from, fmt.Errorf("%w: %s is at version %d, this build at %d", ErrNewerSchema, db, from, ExpectedSchemaVersion)
	case from == 0 || from == ExpectedSchemaVersion:
		// At this version too: schema.sql records it before it has created
		// everything, so an interrupted first run is finished here.
		step("schema.sql")
		if err := execAll(ctx, c, Schema(db)); err != nil {
			return from, fmt.Errorf("schema.sql: %w", err)
		}
	default:
		if err := pauseWriter(ctx, c, db); err != nil {
			return from, fmt.Errorf("pause flow-writer: %w", err)
		}
		ms, err := migrations()
		if err != nil {
			return from, err
		}
		for _, m := range ms {
			if m.to <= from {
				continue
			}
			step("migrations/" + m.name)
			if err := execAll(ctx, c, Statements(inDatabase(m.sql, db))); err != nil {
				return from, fmt.Errorf("migrations/%s: %w (flow-writer stays paused until this succeeds)", m.name, err)
			}
		}
	}
	step("roles.sql")
	if err := execAll(ctx, c, Roles(db)); err != nil {
		return from, fmt.Errorf("roles.sql: %w", err)
	}
	got, err := version(ctx, c, db)
	if err == nil && got != ExpectedSchemaVersion {
		err = fmt.Errorf("%s is at schema version %d after applying everything, want %d", db, got, ExpectedSchemaVersion)
	}
	return from, err
}

// version is db's schema version, 0 if it has none.
func version(ctx context.Context, c *ch.Client, db string) (uint32, error) {
	n, err := number(ctx, c, "SELECT toUInt32(count()) AS n FROM system.tables WHERE database = '"+db+"' AND name = 'schema_version'")
	if err != nil || n == 0 {
		return 0, err
	}
	return number(ctx, c, "SELECT toUInt32(max(version)) AS n FROM "+db+".schema_version")
}

// pauseWriter takes the flow_writer role's right to insert into ingest, and
// waits for the inserts already running.
func pauseWriter(ctx context.Context, c *ch.Client, db string) error {
	n, err := number(ctx, c, "SELECT toUInt32(count()) AS n FROM system.roles WHERE name = 'flow_writer'")
	if err != nil {
		return err
	}
	if n > 0 {
		if err := execAll(ctx, c, []string{"REVOKE INSERT ON " + db + ".ingest FROM flow_writer"}); err != nil {
			return err
		}
	}
	for {
		n, err := number(ctx, c, "SELECT toUInt32(count()) AS n FROM system.processes WHERE query_kind = 'Insert' AND query LIKE '%"+db+".ingest%'")
		if err != nil || n == 0 {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d inserts still running: %w", n, ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func number(ctx context.Context, c *ch.Client, sql string) (uint32, error) {
	var n proto.ColUInt32
	if err := c.Do(ctx, ch.Query{Body: sql, Result: proto.Results{{Name: "n", Data: &n}}}); err != nil {
		return 0, err
	}
	if n.Rows() != 1 {
		return 0, fmt.Errorf("%d rows from %q, want 1", n.Rows(), sql)
	}
	return n.Row(0), nil
}

func execAll(ctx context.Context, c *ch.Client, statements []string) error {
	for _, s := range statements {
		if err := c.Do(ctx, ch.Query{Body: s}); err != nil {
			first, _, _ := strings.Cut(s, "\n")
			return fmt.Errorf("%s ...: %w", first, err)
		}
	}
	return nil
}
