package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jp2195/flowsvc/chtest"
	"github.com/jp2195/flowsvc/deploy/clickhouse"
)

// TestRefSyncNetbox imports from a fake NetBox, then again after NetBox
// has lost every interface: without -allow-empty the interfaces stay.
func TestRefSyncNetbox(t *testing.T) {
	c, db := chtest.Require(t)
	for _, s := range append(clickhouse.Schema(db), clickhouse.Roles(db)...) {
		chtest.Exec(t, c, s)
	}
	o := chtest.Options()
	dsn := "clickhouse://" + o.User + ":" + o.Password + "@" + o.Address + "/" + db

	interfaces := `{"device": {"id": 1}, "name": "xe-0/0/1", "speed": 1000000, "custom_fields": {"ifindex": 7}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Token tok" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		res := map[string]string{
			"/api/ipam/prefixes/":   `{"prefix": "192.0.2.0/24", "scope_type": "dcim.site", "scope": {"slug": "dc1"}, "role": {"slug": "servers"}}`,
			"/api/dcim/devices/":    `{"id": 1, "name": "edge-1", "site": {"slug": "dc1"}, "role": {"slug": "router"}, "primary_ip4": {"address": "192.0.2.1/24"}}`,
			"/api/dcim/interfaces/": interfaces,
		}[r.URL.Path]
		fmt.Fprintf(w, `{"next": null, "results": [%s]}`, res)
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	_ = os.WriteFile(tokenFile, []byte("tok\n"), 0o600)

	sync := func(extra ...string) (string, int) {
		var out bytes.Buffer
		code := run(append([]string{"ref", "sync", "netbox", "-url", srv.URL, "-allow-http", "-token-file", tokenFile, "-clickhouse", dsn}, extra...), &out, &out)
		return out.String(), code
	}
	if out, code := sync(); code != 0 || !strings.Contains(out, "prefixes: imported 1") ||
		!strings.Contains(out, "devices: imported 1") || !strings.Contains(out, "interfaces: imported 1") {
		t.Fatalf("first sync: exit %d: %s", code, out)
	}
	count := func() string {
		return chtest.Strings(t, c, "SELECT toString(count()) FROM "+db+".interfaces_current")[0]
	}
	if n := count(); n != "1" {
		t.Errorf("%s interfaces after the first sync", n)
	}

	interfaces = ""
	if out, code := sync(); code != 0 || !strings.Contains(out, "interfaces: NetBox returned none; kept") {
		t.Errorf("sync with no interfaces: exit %d: %s", code, out)
	}
	if n := count(); n != "1" {
		t.Errorf("%s interfaces after a sync that returned none, want 1 kept", n)
	}
	if out, code := sync("-only", "interfaces", "-allow-empty"); code != 0 || !strings.Contains(out, "interfaces: imported 0") {
		t.Errorf("-allow-empty: exit %d: %s", code, out)
	}
	if n := count(); n != "0" {
		t.Errorf("%s interfaces after an allowed empty sync, want 0", n)
	}

	var out bytes.Buffer
	t.Setenv("NETBOX_TOKEN", "")
	if code := run([]string{"ref", "sync", "netbox", "-url", srv.URL, "-clickhouse", dsn}, &out, &out); code == 0 || !strings.Contains(out.String(), "no token") {
		t.Errorf("no token: exit %d: %s", code, out.String())
	}
	t.Setenv("NETBOX_TOKEN", "tok")
	out.Reset()
	if code := run([]string{"ref", "sync", "netbox", "-url", srv.URL, "-allow-http", "-only", "devices", "-clickhouse", dsn}, &out, &out); code != 0 {
		t.Errorf("token from the environment: exit %d: %s", code, out.String())
	}
	for _, args := range [][]string{
		{"-token-file", tokenFile},
		{"-url", srv.URL, "-token-file", tokenFile, "-source", "manual"},
		{"-url", srv.URL, "-token-file", tokenFile, "-only", "routers"},
		{"-url", srv.URL, "-token", "tok"},
	} {
		out.Reset()
		if code := run(append([]string{"ref", "sync", "netbox", "-clickhouse", dsn}, args...), &out, &out); code == 0 {
			t.Errorf("%v accepted", args)
		}
	}
}
