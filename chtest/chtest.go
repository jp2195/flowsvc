// Package chtest connects tests to a live ClickHouse.
//
// Tests that need one call Require. Without a reachable server they skip,
// so `go test ./...` works on a laptop with no dev stack; with
// FLOWSVC_REQUIRE_CLICKHOUSE=1 (CI sets it) they fail instead, because a
// suite that passes by skipping its database tests asserts nothing about
// the SQL.
//
//	FLOWSVC_TEST_CLICKHOUSE_ADDR      host:port of the native protocol, default 127.0.0.1:9000
//	FLOWSVC_TEST_CLICKHOUSE_USER      default flowsvc
//	FLOWSVC_TEST_CLICKHOUSE_PASSWORD  default flowsvc
package chtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// Options are the connection options Require uses, with Database empty.
func Options() ch.Options {
	return ch.Options{
		Address:     env("FLOWSVC_TEST_CLICKHOUSE_ADDR", "127.0.0.1:9000"),
		User:        env("FLOWSVC_TEST_CLICKHOUSE_USER", "flowsvc"),
		Password:    env("FLOWSVC_TEST_CLICKHOUSE_PASSWORD", "flowsvc"),
		DialTimeout: 2 * time.Second,
		// A query under the race detector on a busy machine can take longer
		// than ch-go's default read timeout; a test should fail on its
		// assertions, not on that.
		ReadTimeout: 30 * time.Second,
	}
}

// Require returns a client and the name of a fresh database for this test,
// dropped when it ends. It skips, or fails under FLOWSVC_REQUIRE_CLICKHOUSE,
// when no server answers.
func Require(t testing.TB) (*ch.Client, string) {
	t.Helper()
	ctx := context.Background()
	c, err := ch.Dial(ctx, Options())
	if err != nil {
		if os.Getenv("FLOWSVC_REQUIRE_CLICKHOUSE") != "" {
			t.Fatalf("chtest: ClickHouse at %s is required and unreachable: %v", Options().Address, err)
		}
		t.Skipf("chtest: no ClickHouse at %s (%v); start one or set FLOWSVC_TEST_CLICKHOUSE_ADDR", Options().Address, err)
	}
	t.Cleanup(func() { c.Close() })
	var b [6]byte
	_, _ = rand.Read(b[:])
	db := "flows_test_" + hex.EncodeToString(b[:])
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if c, err := ch.Dial(ctx, Options()); err == nil {
			_ = c.Do(ctx, ch.Query{Body: "DROP DATABASE IF EXISTS " + db + " SYNC"})
			c.Close()
		}
	})
	return c, db
}

// Exec runs one statement.
func Exec(t testing.TB, c *ch.Client, sql string) {
	t.Helper()
	if err := c.Do(context.Background(), ch.Query{Body: sql}); err != nil {
		t.Fatalf("chtest: %v\n%s", err, sql)
	}
}

// Strings runs a query whose single column is a String and returns its rows.
// Wrap a non-string column in toString().
func Strings(t testing.TB, c *ch.Client, sql string) []string {
	t.Helper()
	var col proto.ColStr
	var out []string
	err := c.Do(context.Background(), ch.Query{
		Body:   sql,
		Result: proto.Results{{Name: "", Data: &col}},
		OnResult: func(context.Context, proto.Block) error {
			for i := range col.Rows() {
				out = append(out, col.Row(i))
			}
			col.Reset()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("chtest: %v\n%s", err, sql)
	}
	return out
}
