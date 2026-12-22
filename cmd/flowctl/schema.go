package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/ClickHouse/ch-go"

	"github.com/jp2195/flowsvc/deploy/clickhouse"
	"github.com/jp2195/flowsvc/internal/chdsn"
	"github.com/jp2195/netkit/secret"
)

const schemaFlags = "[-clickhouse DSN] [-clickhouse-password-file FILE] [-timeout DURATION]"

var errSchemaUsage = errors.New("usage: flowctl schema apply " + schemaFlags)

// cmdSchema implements `flowctl schema apply`: create flowsvc's database, or
// bring it to this build's schema version, and apply the roles. It is safe
// to re-run.
func cmdSchema(args []string, stdout io.Writer) error {
	if len(args) < 1 || args[0] != "apply" {
		return errSchemaUsage
	}
	fs := flag.NewFlagSet("schema apply", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dsn := fs.String("clickhouse", "clickhouse://default@127.0.0.1:9000/flows", "ClickHouse DSN, the database in the path, for a user that may create databases, users and roles")
	pwFile := fs.String("clickhouse-password-file", "", "file holding the ClickHouse password, instead of the DSN's")
	timeout := fs.Duration("timeout", 30*time.Minute, "give up after this long")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 || *timeout <= 0 {
		return errSchemaUsage
	}
	o, db, err := chdsn.Options("-clickhouse", secret.NewClickHouseDSN(*dsn), *pwFile)
	if err != nil {
		return err
	}
	// The database may not exist yet, and a connection naming it would be
	// refused. Rewriting a large table can keep a statement silent for long.
	o.Database = "default"
	o.ReadTimeout = *timeout
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	c, err := ch.Dial(ctx, o)
	if err != nil {
		return fmt.Errorf("schema: connect %s: %w", o.Address, err)
	}
	defer c.Close()
	from, err := clickhouse.Apply(ctx, c, db, func(what string) { fmt.Fprintln(stdout, "applying", what) })
	if err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	was := fmt.Sprintf("was %d", from)
	if from == 0 {
		was = "new"
	}
	fmt.Fprintf(stdout, "ready: %s at schema version %d (%s)\n", db, clickhouse.ExpectedSchemaVersion, was)
	return nil
}
