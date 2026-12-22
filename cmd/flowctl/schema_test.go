package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jp2195/flowsvc/chtest"
)

// TestSchemaApply: the command creates a database that does not exist, and
// running it again changes nothing.
func TestSchemaApply(t *testing.T) {
	_, db := chtest.Require(t)
	o := chtest.Options()
	dsn := "clickhouse://" + o.User + ":" + o.Password + "@" + o.Address + "/" + db
	for _, want := range []string{"(new)", "(was 8)"} {
		var out bytes.Buffer
		if code := run([]string{"schema", "apply", "-clickhouse", dsn}, &out, &out); code != 0 || !strings.Contains(out.String(), want) {
			t.Fatalf("exit %d: %s; want %s", code, out.String(), want)
		}
	}
	for _, args := range [][]string{{"schema"}, {"schema", "drop"}, {"schema", "apply", "x"}, {"schema", "apply", "-timeout", "0s"}} {
		var out bytes.Buffer
		if code := run(args, &out, &out); code != 1 || !strings.Contains(out.String(), "usage") {
			t.Errorf("%v: exit %d: %s", args, code, out.String())
		}
	}
}
