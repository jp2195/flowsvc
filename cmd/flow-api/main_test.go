package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	for name, body := range map[string]string{
		"no tokens":      "",
		"empty list":     "tokens: []\n",
		"misspelt key":   oneToken + "listn: :1\n",
		"bad log level":  oneToken + "log_level: loud\n",
		"no connections": oneToken + "clickhouse_max_conns: -1\n",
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
	o := chtest.Options()
	return Config{
		Listen:        "127.0.0.1:0",
		MetricsListen: "127.0.0.1:0",
		ClickHouseDSN: secret.NewClickHouseDSN("clickhouse://" + user + ":" + pass + "@" + o.Address + "/" + db),
		Tokens:        []api.Token{{Name: "ops", Token: secret.NewAPIToken("ops-token")}},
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
	cfg, _, _ := liveConfig(t)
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
