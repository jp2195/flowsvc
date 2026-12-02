package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"

	"github.com/jp2195/netkit/secret"

	"github.com/jp2195/flowsvc/api"
	"github.com/jp2195/flowsvc/chtest"
	"github.com/jp2195/flowsvc/deploy/clickhouse"
	"github.com/jp2195/flowsvc/refdata"
)

func writeFile(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const oneToken = "tokens:\n  - name: ops\n    token: ops-token\n"

func TestLoadConfig(t *testing.T) {
	cfg, err := LoadConfig(writeFile(t, "a.yaml", oneToken))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "0.0.0.0:9482" || cfg.MetricsListen != "0.0.0.0:9483" ||
		cfg.ClickHouseDSN.RevealSecret() != "clickhouse://flowsvc_api@127.0.0.1:9000/flows" ||
		len(cfg.Tokens) != 1 || cfg.Tokens[0].Name != "ops" || cfg.Tokens[0].Token.RevealSecret() != "ops-token" {
		t.Errorf("defaults = %+v", cfg)
	}
	limits, err := LoadConfig(writeFile(t, "a.yaml", oneToken+"requests_per_second: 0\nquery_cache_ttl: 0s\n"+
		"tenants:\n  - {name: noc, clickhouse_dsn: clickhouse://u@h/flows, requests_per_second: 2.5}\n"))
	if err != nil {
		t.Fatal(err)
	}
	conns, err := limits.tenants()
	if err != nil || len(conns) != 2 || conns[0].rps != 0 || conns[1].rps != 2.5 || conns[1].burst != 5 || limits.cacheTTL() != 0 {
		t.Errorf("limits: %+v %v, ttl %s", conns, err, limits.cacheTTL())
	}
	if conns, _ := cfg.tenants(); conns[0].rps != 10 || conns[0].burst != 20 || cfg.cacheTTL() != 30*time.Second {
		t.Errorf("default limits: %+v, ttl %s", conns[0], cfg.cacheTTL())
	}
	if len(cfg.CollectorStatusURLs) != 0 || cfg.collectorTimeout() != 2*time.Second {
		t.Errorf("collectors: %v, timeout %s", cfg.CollectorStatusURLs, cfg.collectorTimeout())
	}
	colls, err := LoadConfig(writeFile(t, "a.yaml", oneToken+"collector_status_timeout: 500ms\n"+
		"collector_status_urls: [http://collector-0:9480/status, 'https://[2001:db8::7]:9480/status']\n"))
	if err != nil || len(colls.CollectorStatusURLs) != 2 || colls.collectorTimeout() != 500*time.Millisecond {
		t.Errorf("collectors: %+v, %v", colls.CollectorStatusURLs, err)
	}
	for name, body := range map[string]string{
		"no tokens":      "",
		"empty list":     "tokens: []\n",
		"misspelt key":   oneToken + "listn: :1\n",
		"bad log level":  oneToken + "log_level: loud\n",
		"no connections": oneToken + "clickhouse_max_conns: -1\n",
		"unknown tenant": "tokens:\n  - {name: a, token: b, tenant: noc}\n",
		"negative rate":  oneToken + "requests_per_second: -1\n",
		"no burst":       oneToken + "requests_per_second: 5\nburst: -1\n",
		"negative ttl":   oneToken + "query_cache_ttl: -1s\n",
		"tenant rate":    oneToken + "tenants:\n  - {name: noc, clickhouse_dsn: clickhouse://u@h/flows, requests_per_second: -2}\n",
		"default tenant": oneToken + "tenants:\n  - {name: default, clickhouse_dsn: clickhouse://u@h/flows}\n",
		"tenant twice":   oneToken + "tenants:\n  - {name: noc, clickhouse_dsn: clickhouse://u@h/flows}\n  - {name: noc, clickhouse_dsn: clickhouse://u@h/flows}\n",
		"tenant no dsn":  oneToken + "tenants:\n  - {name: noc}\n",
		"tenant unnamed": oneToken + "tenants:\n  - {clickhouse_dsn: clickhouse://u@h/flows}\n",
		"collector path": oneToken + "collector_status_urls: [collector:9480/status]\n",
		"collector ftp":  oneToken + "collector_status_urls: ['ftp://collector/status']\n",
		"collector user": oneToken + "collector_status_urls: ['http://u:p@collector:9480/status']\n",
		"collector dup":  oneToken + "collector_status_urls: [http://c:9480/status, http://c:9480/status]\n",
		"zero timeout":   oneToken + "collector_status_timeout: 0s\n",
	} {
		if _, err := LoadConfig(writeFile(t, "a.yaml", body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// liveConfig applies the schema and roles to a fresh database and returns a
// config that reaches it as a user holding only flow_read, which is what a
// deployment gives flow-api.
func liveConfig(t *testing.T) (Config, *ch.Client, string) {
	t.Helper()
	c, db := chtest.Require(t)
	for _, s := range append(clickhouse.Schema(db), clickhouse.Roles(db)...) {
		chtest.Exec(t, c, s)
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	user, pass := "fa_"+hex.EncodeToString(b[:]), hex.EncodeToString(b[:])+"Aa1!"
	chtest.Exec(t, c, "CREATE USER "+user+" IDENTIFIED WITH sha256_password BY '"+pass+"' SETTINGS readonly = 1")
	t.Cleanup(func() {
		if c2, err := ch.Dial(context.Background(), chtest.Options()); err == nil {
			_ = c2.Do(context.Background(), ch.Query{Body: "DROP USER IF EXISTS " + user})
			c2.Close()
		}
	})
	chtest.Exec(t, c, "GRANT flow_read TO "+user)
	chtest.Exec(t, c, "SET DEFAULT ROLE flow_read TO "+user)
	// And a flow_ref user, for reference data.
	refUser := "fr_" + hex.EncodeToString(b[:])
	chtest.Exec(t, c, "CREATE USER "+refUser+" IDENTIFIED WITH sha256_password BY '"+pass+"'")
	t.Cleanup(func() {
		if c2, err := ch.Dial(context.Background(), chtest.Options()); err == nil {
			_ = c2.Do(context.Background(), ch.Query{Body: "DROP USER IF EXISTS " + refUser})
			c2.Close()
		}
	})
	chtest.Exec(t, c, "GRANT flow_ref TO "+refUser)
	chtest.Exec(t, c, "SET DEFAULT ROLE flow_ref TO "+refUser)
	o := chtest.Options()
	return Config{
		Listen:                 "127.0.0.1:0",
		MetricsListen:          "127.0.0.1:0",
		ClickHouseDSN:          secret.NewClickHouseDSN("clickhouse://" + user + ":" + pass + "@" + o.Address + "/" + db),
		ReferenceClickHouseDSN: secret.NewClickHouseDSN("clickhouse://" + refUser + ":" + pass + "@" + o.Address + "/" + db),
		Tokens:                 []api.Token{{Name: "ops", Token: secret.NewAPIToken("ops-token")}},
	}, c, db
}

func get(t *testing.T, url, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func post(t *testing.T, url, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestRun runs flow-api against a live ClickHouse as a flow_read user: the
// API answers behind its gate, /readyz is ready, /metrics counts requests,
// and cancel stops it cleanly.
func TestRun(t *testing.T) {
	cfg, c, db := liveConfig(t)
	// A collector that reports 192.0.2.1 missing a template just now, and
	// one that does not answer.
	miss := time.Now().UTC().Format(time.RFC3339Nano)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"collector_id": "edge-1", "exporters": [{"addr": "192.0.2.1", "last_seen": "`+miss+
			`", "decode_errors": 5, "templates_missing": 2, "templates": 3, "last_template_miss": "`+miss+`"}]}`)
	}))
	defer collector.Close()
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	cfg.CollectorStatusURLs = []string{collector.URL + "/status", down.URL + "/status"}
	cfg.Tokens = append(cfg.Tokens, api.Token{Name: "editor", Token: secret.NewAPIToken("edit-token"), Role: api.RoleEditor})
	ctx, cancel := context.WithCancel(context.Background())
	type addrs struct{ api, metrics string }
	ready := make(chan addrs, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, func(a, m string) { ready <- addrs{a, m} }) }()
	var a addrs
	select {
	case a = <-ready:
	case err := <-done:
		t.Fatalf("run returned before listening: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("run did not start listening")
	}
	base, metrics := "http://"+a.api, "http://"+a.metrics

	if code, body := get(t, base+"/v1/module", "ops-token"); code != 200 || !strings.Contains(body, `"id":"flows"`) {
		t.Errorf("/v1/module = %d %s", code, body)
	}
	if code, _ := get(t, base+"/v1/module", ""); code != 401 {
		t.Errorf("/v1/module without a token = %d, want 401", code)
	}
	from := time.Now().UTC().Truncate(time.Hour)
	q := fmt.Sprintf(`{"time_range": {"from": %q, "to": %q}, "granularity": "1m", "metric": "bps", "dimensions": ["src_as"]}`,
		from.Format(time.RFC3339), from.Add(time.Hour).Format(time.RFC3339))
	if code, body := post(t, base+"/v1/query/timeseries", "ops-token", q); code != 200 || !strings.Contains(body, `"source":"rollup_1m"`) {
		t.Errorf("/v1/query/timeseries = %d %s", code, body)
	}
	if code, body := post(t, base+"/v1/query/timeseries", "ops-token", q[:len(q)-1]+`, "dimensions": ["src_port"]}`); code != 400 {
		t.Errorf("a duplicate key: %d %s", code, body)
	}
	whole := fmt.Sprintf(`{"time_range": {"from": %q, "to": %q}, "metric": "bytes", "dimensions": ["src_as", "dst_addr"]}`,
		from.Format(time.RFC3339), from.Add(time.Hour).Format(time.RFC3339))
	if code, body := post(t, base+"/v1/query/topn", "ops-token", whole); code != 200 || !strings.Contains(body, `"source":"raw"`) {
		t.Errorf("/v1/query/topn = %d %s", code, body)
	}
	if code, body := post(t, base+"/v1/query/sankey", "ops-token", whole); code != 200 || !strings.Contains(body, `"nodes":[]`) {
		t.Errorf("/v1/query/sankey = %d %s", code, body)
	}
	flowsURL := base + "/v1/flows?from=" + from.Format(time.RFC3339) + "&to=" + from.Add(time.Hour).Format(time.RFC3339) +
		"&filter=" + url.QueryEscape(`{"dimension": "dst_port", "op": "in", "values": [443]}`)
	if code, body := get(t, flowsURL, "ops-token"); code != 200 || !strings.Contains(body, `"data":[]`) {
		t.Errorf("/v1/flows = %d %s", code, body)
	}
	// Reference data through the flow_ref connection: a row an operator set
	// with flowctl's store, and the empty import history.
	refOpts, refDB, err := cfg.reference()
	if err != nil {
		t.Fatal(err)
	}
	rc, err := ch.Dial(context.Background(), refOpts)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if err := refdata.NewStore(rc, refDB).As("someone").Set(context.Background(), refdata.Set{Kind: refdata.KindPrefixes,
		Prefixes: []refdata.Prefix{{Prefix: netip.MustParsePrefix("192.0.2.0/24"), Site: "ams1"}}}); err != nil {
		t.Fatal(err)
	}
	if code, body := get(t, base+"/v1/reference/prefixes?q=192.0.2.9", "ops-token"); code != 200 ||
		!strings.Contains(body, `"prefix":"192.0.2.0/24","site":"ams1"`) || !strings.Contains(body, `"changed_by":"someone"`) {
		t.Errorf("/v1/reference/prefixes = %d %s", code, body)
	}
	if code, body := get(t, base+"/v1/reference/imports", "ops-token"); code != 200 || body != "{\"data\":[]}\n" {
		t.Errorf("/v1/reference/imports = %d %q", code, body)
	}
	// Writes: a reader is refused; an editor's change is recorded as its.
	send := func(method, path, token, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := send("PUT", "/v1/reference/prefixes", "ops-token", `{"rows": [{"prefix": "198.51.100.0/24", "site": "fra1"}]}`); code != 403 {
		t.Errorf("a reader's write = %d %s", code, body)
	}
	if code, body := send("PUT", "/v1/reference/prefixes", "edit-token", `{"rows": [{"prefix": "198.51.100.0/24", "site": "fra1"}]}`); code != 200 {
		t.Errorf("an editor's write = %d %s", code, body)
	}
	if code, body := get(t, base+"/v1/reference/prefixes?q=198.51.100.1", "ops-token"); !strings.Contains(body, `"site":"fra1","role":"","source":"manual","changed_by":"editor"`) {
		t.Errorf("after the write = %d %s", code, body)
	}
	if code, body := send("POST", "/v1/reference/devices/import?source=ipam", "edit-token", "exporter_ip,name\n192.0.2.1,edge1\n"); code != 200 {
		t.Errorf("import = %d %s", code, body)
	}
	if code, body := get(t, base+"/v1/reference/imports", "ops-token"); !strings.Contains(body, `"kind":"devices","source":"ipam"`) || !strings.Contains(body, `"changed_by":"editor","current":true`) {
		t.Errorf("imports after one = %d %s", code, body)
	}
	if code, body := send("POST", "/v1/reference/prefixes/delete", "edit-token", `{"keys": [{"prefix": "198.51.100.0/24"}]}`); code != 200 {
		t.Errorf("delete = %d %s", code, body)
	}
	if _, body := get(t, base+"/v1/reference/prefixes?q=198.51.100.1", "ops-token"); strings.Contains(body, "198.51.100.0/24") {
		t.Errorf("after the delete: %s", body)
	}
	// Coverage reads rollups, raw and two dictionaries as the tenant's
	// flow_read user: an empty database answers zeros.
	if code, body := get(t, base+"/v1/reference/coverage?hours=1", "ops-token"); code != 200 ||
		!strings.Contains(body, `"bytes":0,"src_site_known":null`) || !strings.Contains(body, `"blocks":[]`) {
		t.Errorf("/v1/reference/coverage = %d %s", code, body)
	}
	// Autocomplete reads the rollup with the devices dictionary, and raw,
	// as the tenant's flow_read user.
	for _, dim := range []string{"exporter_ip", "src_port"} {
		if code, body := get(t, base+"/v1/dimensions/"+dim+"/values?q=1", "ops-token"); code != 200 || !strings.Contains(body, `"data":[]`) {
			t.Errorf("/v1/dimensions/%s/values = %d %s", dim, code, body)
		}
	}
	// Exporters: traffic from ClickHouse as the tenant's flow_read user,
	// joined to what the configured collector says of each exporter; an
	// exporter the collector does not report has null collector fields.
	recent := time.Now().UTC().Add(-time.Minute).Format("2006-01-02 15:04:05")
	older := time.Now().UTC().Add(-30 * time.Minute).Format("2006-01-02 15:04:05")
	chtest.Exec(t, c, "INSERT INTO "+db+".ingest (ts, exporter_ip, flow_type, sampling_rate, bytes, packets, in_if, out_if) VALUES "+
		"(toDateTime64('"+recent+"', 9, 'UTC'), toIPv6('192.0.2.1'), 'ipfix', 1000, 6000, 4, 512, 7), "+
		"(toDateTime64('"+older+"', 9, 'UTC'), toIPv6('2001:db8::1'), 'netflow_v9', 0, 600, 1, 0, 0)")
	// The import above named 192.0.2.1; dictionaries reload within a minute.
	chtest.Exec(t, c, "SYSTEM RELOAD DICTIONARY "+db+".devices_dict")
	if code, body := get(t, base+"/v1/exporters", "ops-token"); code != 200 ||
		!strings.Contains(body, `"exporter_ip":"192.0.2.1","name":"edge1","site":"","state":"missing_templates","flow_types":["ipfix"],"sampling_rates":[1000]`) ||
		!strings.Contains(body, `"collector_id":"edge-1"`) || !strings.Contains(body, `"templates":3,"decode_errors":5,"template_misses":2}`) ||
		!strings.Contains(body, `"exporter_ip":"2001:db8::1","name":"","site":"","state":"silent","flow_types":[],"sampling_rates":[]`) ||
		!strings.Contains(body, `"collector_id":null,"last_datagram":null,"templates":null,"decode_errors":null,"template_misses":null}`) ||
		!strings.Contains(body, `"collectors":{"configured":2,"answered":1}`) {
		t.Errorf("/v1/exporters = %d %s", code, body)
	}
	if code, body := get(t, base+"/v1/exporters/192.0.2.1?window=2h", "ops-token"); code != 200 ||
		!strings.Contains(body, `"series":{"granularity":"1m","timestamps":["`) {
		t.Errorf("/v1/exporters/192.0.2.1 = %d %s", code, body)
	}
	if code, body := get(t, base+"/v1/exporters/192.0.2.1/interfaces", "ops-token"); code != 200 ||
		!strings.Contains(body, `"if_index":512,"name":"","description":"","speed_bps":null`) ||
		!strings.Contains(body, `"if_index":7,`) || !strings.Contains(body, `"meta":{"exporter_ip":"192.0.2.1"`) {
		t.Errorf("/v1/exporters/192.0.2.1/interfaces = %d %s", code, body)
	}
	if code, body := get(t, base+"/v1/exporters/198.51.100.77/interfaces", "ops-token"); code != 404 || !strings.Contains(body, `"code":"not_found"`) {
		t.Errorf("an exporter with no flows = %d %s", code, body)
	}
	if code, body := get(t, base+"/v1/dimensions", "ops-token"); code != 200 || !strings.Contains(body, `"name":"src_as"`) {
		t.Errorf("/v1/dimensions = %d %s", code, body)
	}
	if code, body := get(t, metrics+"/readyz", ""); code != 200 {
		t.Errorf("/readyz = %d %q", code, body)
	}
	_, m := get(t, metrics+"/metrics", "")
	for _, want := range []string{
		`flowsvc_api_requests_total{code="200",route="GET /v1/module"} 1`,
		`flowsvc_api_requests_total{code="401",route="GET /v1/module"} 1`,
		`flowsvc_build_info{component="api"`,
	} {
		if !strings.Contains(m, want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run after cancel: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("run did not return after cancel")
	}
}

func TestRunRefusesWrongSchema(t *testing.T) {
	cfg, c, db := liveConfig(t)
	chtest.Exec(t, c, "INSERT INTO "+db+".schema_version (version) VALUES (99)")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := run(ctx, cfg, nil); !errors.Is(err, errSchemaVersion) {
		t.Errorf("run = %v, want errSchemaVersion", err)
	}
}

// TestRunChecksTokensFirst: a bad token list fails on itself, before any
// attempt to reach ClickHouse (here, an address nothing listens on).
func TestRunChecksTokensFirst(t *testing.T) {
	cfg := Config{
		Listen: "127.0.0.1:0", MetricsListen: "127.0.0.1:0",
		ClickHouseDSN: secret.NewClickHouseDSN("clickhouse://u:s3cr3t@127.0.0.1:1/flows"),
		Tokens: []api.Token{
			{Name: "a", Token: secret.NewAPIToken("same")},
			{Name: "b", Token: secret.NewAPIToken("same")},
		},
	}
	err := run(context.Background(), cfg, nil)
	if err == nil || !strings.Contains(err.Error(), "tokens[1]") {
		t.Errorf("run = %v, want the duplicate token reported", err)
	}
}

// createTenant applies docs/tenants.md's SQL as an operator would, with the
// tenant's name, password and limits substituted, and returns its DSN.
func createTenant(t *testing.T, c *ch.Client, db, name string, limits map[string]string) secret.ClickHouseDSN {
	t.Helper()
	doc, err := os.ReadFile("../../docs/tenants.md")
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(doc), "```sql\n")
	block, _, ok2 := strings.Cut(block, "```")
	if !ok || !ok2 {
		t.Fatal("docs/tenants.md has no sql block")
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	pass := hex.EncodeToString(b[:]) + "Aa1!"
	block = strings.ReplaceAll(block, "CHANGE-ME", pass)
	block = strings.ReplaceAll(block, "_noc", "_"+name)
	for from, to := range limits {
		if !strings.Contains(block, from) {
			t.Fatalf("docs/tenants.md no longer sets %q", from)
		}
		block = strings.ReplaceAll(block, from, to)
	}
	t.Cleanup(func() {
		if c2, err := ch.Dial(context.Background(), chtest.Options()); err == nil {
			for _, q := range []string{"DROP QUOTA IF EXISTS flowsvc_tenant_" + name, "DROP USER IF EXISTS flowsvc_" + name,
				"DROP SETTINGS PROFILE IF EXISTS flowsvc_tenant_" + name} {
				_ = c2.Do(context.Background(), ch.Query{Body: q})
			}
			c2.Close()
		}
	})
	for _, stmt := range strings.Split(block, ";") {
		if strings.TrimSpace(stmt) != "" {
			chtest.Exec(t, c, stmt)
		}
	}
	o := chtest.Options()
	return secret.NewClickHouseDSN("clickhouse://flowsvc_" + name + ":" + pass + "@" + o.Address + "/" + db)
}

// TestTenants: each token's queries run as its tenant's ClickHouse user,
// so the tenant's profile and quota apply; a limit answers 422 and a used-up
// quota 429, while the default tenant is unaffected.
func TestTenants(t *testing.T) {
	cfg, c, db := liveConfig(t)
	// Ten raw flows, so a raw query reads more than a five-row limit.
	now := time.Now().UTC().Truncate(time.Hour)
	var rows []string
	for i := range 10 {
		rows = append(rows, fmt.Sprintf("(toDateTime64('%s', 9, 'UTC'), toIPv6('192.0.2.1'), 'ipfix', 100, 1, %d)",
			now.Add(time.Duration(i)*time.Minute).Format("2006-01-02 15:04:05"), 1000+i))
	}
	chtest.Exec(t, c, "INSERT INTO "+db+".ingest (ts, exporter_ip, flow_type, bytes, packets, src_port) VALUES "+strings.Join(rows, ", "))

	var b [4]byte
	_, _ = rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	cfg.Tenants = []TenantConfig{
		{Name: "small", ClickHouseMaxConns: 2, ClickHouseDSN: createTenant(t, c, db, "small"+id,
			map[string]string{"max_rows_to_read = 2000000000": "max_rows_to_read = 5"})},
		// Three queries an hour: the startup schema check is the first.
		{Name: "metered", ClickHouseMaxConns: 2, ClickHouseDSN: createTenant(t, c, db, "metered"+id,
			map[string]string{"MAX queries = 3600": "MAX queries = 3"})},
	}
	cfg.Tokens = append(cfg.Tokens,
		api.Token{Name: "small-token", Token: secret.NewAPIToken("small-token"), Tenant: "small"},
		api.Token{Name: "metered-token", Token: secret.NewAPIToken("metered-token"), Tenant: "metered"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, func(a, _ string) { ready <- a }) }()
	var base string
	select {
	case a := <-ready:
		base = "http://" + a
	case err := <-done:
		t.Fatalf("run returned before listening: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("run did not start listening")
	}

	// By source port, so the query reads raw: all ten rows.
	q := fmt.Sprintf(`{"time_range": {"from": %q, "to": %q}, "granularity": "1m", "metric": "flows", "dimensions": ["src_port"]}`,
		now.Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	if code, body := post(t, base+"/v1/query/timeseries", "ops-token", q); code != 200 {
		t.Errorf("default tenant: %d %s", code, body)
	}
	if code, body := post(t, base+"/v1/query/timeseries", "small-token", q); code != 422 || !strings.Contains(body, "rows read") {
		t.Errorf("over the rows limit: %d %s", code, body)
	}
	// Three different queries, so none is answered from the cache.
	for i, want := range []int{200, 200, 429} {
		qi := strings.Replace(q, `"metric": "flows"`, fmt.Sprintf(`"metric": "flows", "limit": %d`, i+1), 1)
		if code, body := post(t, base+"/v1/query/timeseries", "metered-token", qi); code != want {
			t.Errorf("metered query %d: %d %s, want %d", i+1, code, body, want)
		}
	}
	// The first of them again: answered from the cache, so the used-up
	// quota does not matter.
	q1 := strings.Replace(q, `"metric": "flows"`, `"metric": "flows", "limit": 1`, 1)
	if code, body := post(t, base+"/v1/query/timeseries", "metered-token", q1); code != 200 {
		t.Errorf("a cached answer after the quota ran out: %d %s", code, body)
	}
	if code, body := post(t, base+"/v1/query/timeseries", "ops-token", q); code != 200 {
		t.Errorf("default tenant after the others: %d %s", code, body)
	}
}

// TestRunRefusesABrokenTenant: a tenant whose user cannot connect stops
// flow-api at startup.
func TestRunRefusesABrokenTenant(t *testing.T) {
	cfg, _, db := liveConfig(t)
	o := chtest.Options()
	cfg.Tenants = []TenantConfig{{Name: "noc", ClickHouseMaxConns: 1,
		ClickHouseDSN: secret.NewClickHouseDSN("clickhouse://nobody:wrong@" + o.Address + "/" + db)}}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := run(ctx, cfg, nil); err == nil || !strings.Contains(err.Error(), "tenant noc") {
		t.Errorf("run = %v, want the noc tenant's failure", err)
	}
}

// TestRunRefusesABrokenReference: a reference connection that cannot read
// ClickHouse, here a user that does not exist,
// stops flow-api at startup, naming the connection.
func TestRunRefusesABrokenReference(t *testing.T) {
	cfg, _, _ := liveConfig(t)
	o := chtest.Options()
	_, db, _ := cfg.clickHouse()
	cfg.ReferenceClickHouseDSN = secret.NewClickHouseDSN("clickhouse://nobody:wrong@" + o.Address + "/" + db)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := run(ctx, cfg, nil); err == nil || !strings.Contains(err.Error(), "reference") {
		t.Errorf("run = %v, want the reference connection's failure", err)
	}
}
