package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jp2195/flowsvc/chtest"
	"github.com/jp2195/flowsvc/deploy/clickhouse"
)

// TestRef drives flowctl ref against a live database: an operator's edits,
// an import, the precedence list shows, and the refusals.
func TestRef(t *testing.T) {
	c, db := chtest.Require(t)
	for _, s := range append(clickhouse.Schema(db), clickhouse.Roles(db)...) {
		chtest.Exec(t, c, s)
	}
	o := chtest.Options()
	dsn := "clickhouse://" + o.User + ":" + o.Password + "@" + o.Address + "/" + db
	ref := func(args ...string) (string, int) {
		var out bytes.Buffer
		code := run(append(append([]string{"ref"}, args...), "-clickhouse", dsn), &out, &out)
		return out.String(), code
	}
	must := func(args ...string) string {
		t.Helper()
		out, code := ref(args...)
		if code != 0 {
			t.Fatalf("flowctl ref %v: exit %d: %s", args, code, out)
		}
		return out
	}
	space := regexp.MustCompile(` +`)
	trail := regexp.MustCompile(`(?m) +$`)
	list := func(kind string) string {
		t.Helper()
		return strings.TrimSpace(trail.ReplaceAllString(space.ReplaceAllString(must("list", kind), " "), ""))
	}

	must("set", "prefix", "192.0.2.9/24", "-site", "dc1", "-role", "servers")
	must("set", "prefix", "192.0.2.0/24", "-role", "web", "-by", "alice") // the site is kept
	if got, want := list("prefixes"), "PREFIX SITE ROLE SOURCE CHANGED_BY\n192.0.2.0/24 dc1 web manual alice"; got != want {
		t.Errorf("after set:\n%s\nwant\n%s", got, want)
	}

	dir := t.TempDir()
	file := filepath.Join(dir, "prefixes.csv")
	if err := os.WriteFile(file, []byte("prefix,site,role\n192.0.2.0/24,imported,x\n198.51.100.0/24,branch,users\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := must("import", "prefixes", file, "-source", "ipam"); !strings.Contains(out, "imported 2 prefixes") {
		t.Errorf("import: %s", out)
	}
	want := "PREFIX SITE ROLE SOURCE CHANGED_BY\n192.0.2.0/24 dc1 web manual alice\n192.0.2.0/24 imported x ipam flowctl overridden\n198.51.100.0/24 branch users ipam flowctl"
	if got := list("prefix"); got != want {
		t.Errorf("after import:\n%s\nwant\n%s", got, want)
	}
	must("delete", "prefix", "192.0.2.0/24")
	want = "PREFIX SITE ROLE SOURCE CHANGED_BY\n192.0.2.0/24 imported x ipam flowctl\n198.51.100.0/24 branch users ipam flowctl"
	if got := list("prefixes"); got != want {
		t.Errorf("after delete:\n%s\nwant\n%s", got, want)
	}

	must("set", "device", "192.0.2.1", "-name", "edge-1", "-site", "dc1")
	must("set", "interface", "192.0.2.1", "7", "-name", "xe-0/0/1", "-speed-bps", "10000000000")
	if got, want := list("devices"), "EXPORTER NAME SITE ROLE SOURCE CHANGED_BY\n192.0.2.1 edge-1 dc1 manual flowctl"; got != want {
		t.Errorf("devices:\n%s\nwant\n%s", got, want)
	}
	if got, want := list("interfaces"), "EXPORTER IFINDEX NAME DESCRIPTION SPEED_BPS SOURCE CHANGED_BY\n192.0.2.1 7 xe-0/0/1 10000000000 manual flowctl"; got != want {
		t.Errorf("interfaces:\n%s\nwant\n%s", got, want)
	}

	// An empty import removes the source's rows, so it must be asked for.
	empty := filepath.Join(dir, "empty.csv")
	_ = os.WriteFile(empty, []byte("prefix,site\n"), 0o600)
	if out, code := ref("import", "prefixes", empty, "-source", "ipam"); code == 0 || !strings.Contains(out, "-allow-empty") {
		t.Errorf("empty import without -allow-empty: exit %d: %s", code, out)
	}
	must("import", "prefixes", empty, "-source", "ipam", "-allow-empty")
	if got := list("prefixes"); got != "PREFIX SITE ROLE SOURCE CHANGED_BY" {
		t.Errorf("after an empty import: %q", got)
	}

	for _, args := range [][]string{
		{"list"},
		{"list", "routers"},
		{"set", "prefix"},
		{"set", "prefix", "192.0.2.0"},
		{"set", "interface", "192.0.2.1"},
		{"set", "interface", "192.0.2.1", "x"},
		{"set", "prefix", "192.0.2.0/24", "-site", "a\tb"},
		{"set", "prefix", "192.0.2.0/24", "-by", "a\nb"},  // an author with a control character
		{"import", "prefixes", file},                      // no -source
		{"import", "prefixes", file, "-source", "manual"}, // reserved
		{"import", "prefixes", filepath.Join(dir, "none"), "-source", "x"},
		{"frob", "prefixes"},
	} {
		if out, code := ref(args...); code == 0 {
			t.Errorf("flowctl ref %v: accepted: %s", args, out)
		}
	}
}
