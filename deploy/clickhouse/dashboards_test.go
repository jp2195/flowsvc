package clickhouse

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jp2195/flowsvc/chtest"
)

// TestDashboardsCountAFlowOnce: every Grafana panel that adds up flows runs
// against the schema, from each table it can read, and leaves out the
// second report of a flow metered both entering and leaving.
func TestDashboardsCountAFlowOnce(t *testing.T) {
	c, db := chtest.Require(t)
	deploy(t, c, db)
	files, err := filepath.Glob("../grafana/dashboards/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no dashboards: %v", err)
	}
	// Two hours ago, so the panels that leave out the current interval
	// still have it.
	at := time.Now().UTC().Add(-2 * time.Hour)
	stamp := func(t time.Time) string { return "toDateTime('" + t.UTC().Format("2006-01-02 15:04:05") + "', 'UTC')" }
	chtest.Exec(t, c, "INSERT INTO "+db+".ingest (ts, exporter_ip, flow_type, bytes, packets, src_addr, dst_addr, in_if, out_if, flow_direction) "+
		"SELECT toDateTime64("+stamp(at)+", 9), toIPv6('192.0.2.1'), 'ipfix', 7000, 1, toIPv6('198.51.100.1'), toIPv6('203.0.113.1'), 10, 20, number FROM numbers(2)")
	chtest.Exec(t, c, "INSERT INTO "+db+".ref_interfaces (exporter_ip, if_index, name, speed_bps, source, generation) VALUES "+
		"(toIPv6('192.0.2.1'), 10, 'a', 1000000000, 'manual', 0), (toIPv6('192.0.2.1'), 20, 'b', 1000000000, 'manual', 0)")
	reload(t, c, db)

	timeFilter := regexp.MustCompile(`\$__timeFilter\((\w+)\)`)
	panels := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var d struct {
			Panels []struct {
				Title   string
				Targets []struct{ RawSQL string }
			}
		}
		if err := json.Unmarshal(b, &d); err != nil {
			t.Fatal(err)
		}
		for _, p := range d.Panels {
			for _, target := range p.Targets {
				if target.RawSQL == "" {
					continue
				}
				panels++
				tables := []string{"raw"}
				if strings.Contains(target.RawSQL, "${res}") {
					tables = []string{"rollup_1m", "rollup_1h"}
				}
				for _, table := range tables {
					sql := timeFilter.ReplaceAllString(target.RawSQL, "$1 >= $$__fromTime AND $1 <= $$__toTime")
					sql = strings.NewReplacer("${__interval_ms}", "60000", "${res}", table,
						"${exporter:singlequote}", "'192.0.2.1'", "${exporter}", "192.0.2.1", "${interface}", "10, 20",
						"$__fromTime", stamp(at.Add(-24*time.Hour)), "$__toTime", stamp(time.Now())).Replace(sql)
					rows := chtest.Strings(t, c, "SELECT toString(tuple(*)) FROM ("+inDatabase(sql, db)+")")
					if len(rows) == 0 {
						t.Errorf("%s, %q from %s: no rows", filepath.Base(f), p.Title, table)
					}
					without := regexp.MustCompile(`flow_direction != 1`).ReplaceAllString(sql, "true")
					if twice := chtest.Strings(t, c, "SELECT toString(tuple(*)) FROM ("+inDatabase(without, db)+")"); strings.Join(rows, "\n") == strings.Join(twice, "\n") {
						t.Errorf("%s, %q from %s counts a flow reported twice as two", filepath.Base(f), p.Title, table)
					}
				}
			}
		}
	}
	if panels == 0 {
		t.Error("no panel reads flows")
	}
}
