package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"time"

	"github.com/ClickHouse/ch-go"
	"gopkg.in/yaml.v3"

	"github.com/jp2195/flowsvc/api"
	"github.com/jp2195/flowsvc/internal/chdsn"
	"github.com/jp2195/flowsvc/query"
	"github.com/jp2195/netkit/logging"
	"github.com/jp2195/netkit/secret"
)

// Config is flow-api's YAML configuration. Unknown keys are an error, so a
// misspelt setting fails at startup instead of being ignored.
type Config struct {
	// Listen is the API's address; MetricsListen serves /metrics,
	// /healthz and /readyz.
	Listen        string `yaml:"listen"`
	MetricsListen string `yaml:"metrics_listen"`

	// ClickHouseDSN is clickhouse://user:password@host:port/database, for
	// a user holding the flow_read role.
	ClickHouseDSN secret.ClickHouseDSN `yaml:"clickhouse_dsn"`
	// ClickHousePasswordFile, if set, holds the password instead of the
	// DSN. Trailing newlines are dropped.
	ClickHousePasswordFile string `yaml:"clickhouse_password_file"`
	// ClickHouseMaxConns bounds the connections, and so the queries, open
	// at once.
	ClickHouseMaxConns int `yaml:"clickhouse_max_conns"`

	LogLevel  string `yaml:"log_level"`
	LogFormat string `yaml:"log_format"`

	// RequestsPerSecond and Burst limit the default tenant's query
	// requests: unset is 10 a second with a burst of 20, and 0 a second is
	// no limit. Each tenant sets its own.
	RequestsPerSecond *float64 `yaml:"requests_per_second"`
	Burst             int      `yaml:"burst"`

	// QueryCacheTTL is how long a query answer is reused for the same
	// tenant and request: unset is 30s, and 0 caches nothing.
	QueryCacheTTL *time.Duration `yaml:"query_cache_ttl"`

	// ReferenceClickHouseDSN is the connection reference data is read and
	// written through, as a user holding the flow_ref role. Unset is
	// clickhouse://flowsvc_ref@127.0.0.1:9000/flows.
	ReferenceClickHouseDSN          secret.ClickHouseDSN `yaml:"reference_clickhouse_dsn"`
	ReferenceClickHousePasswordFile string               `yaml:"reference_clickhouse_password_file"`

	// CollectorStatusURLs are the flow-collectors' /status URLs
	// ("http://collector:9480/status"), asked for their view of each
	// exporter by the exporter endpoints. An exporter whose collector is
	// not listed, or does not answer within CollectorStatusTimeout
	// (default 2s, for all of them together), shows those fields as null.
	CollectorStatusURLs    []string       `yaml:"collector_status_urls"`
	CollectorStatusTimeout *time.Duration `yaml:"collector_status_timeout"`

	// Tenants are the tenants besides "default", which is the connection
	// above. See docs/tenants.md.
	Tenants []TenantConfig `yaml:"tenants"`

	// ExportNamedCollection is the ClickHouse named collection holding the
	// object storage exports are written to (docs/exports.md). flow-api
	// names it and never holds its credentials. Unset, no export starts.
	ExportNamedCollection string `yaml:"export_named_collection"`
	// ExportTimeout bounds one export, waiting for a slot included: unset
	// is 10m.
	ExportTimeout time.Duration `yaml:"export_timeout"`
	// ExportsRunning is how many exports this process runs at once, unset
	// 2; ExportsWaiting how many more may wait for a slot, unset 8. Each
	// tenant may use an equal share of both.
	ExportsRunning int `yaml:"exports_running"`
	ExportsWaiting int `yaml:"exports_waiting"`

	// LinkedModules are the other modules the flow UI links to through
	// the cross-module URL contract, such as Vantage's routing module for
	// /routing/as/<asn> and /routing/prefix/<prefix>. Each is linked to
	// only while its own GET /v1/module answers with its id.
	LinkedModules []api.LinkedModule `yaml:"linked_modules"`

	// Tokens are the callers the API admits, each a name and a bearer
	// token. flow-api refuses to start without one.
	Tokens []api.Token `yaml:"tokens"`
}

// minTokenBytes is the shortest bearer token LoadConfig accepts. Nothing
// here slows down a guess, so a token short enough to enumerate is no gate.
const minTokenBytes = 16

// TenantConfig is one tenant: the ClickHouse user its queries run as.
type TenantConfig struct {
	Name                   string               `yaml:"name"`
	ClickHouseDSN          secret.ClickHouseDSN `yaml:"clickhouse_dsn"`
	ClickHousePasswordFile string               `yaml:"clickhouse_password_file"`
	ClickHouseMaxConns     int                  `yaml:"clickhouse_max_conns"`
	RequestsPerSecond      *float64             `yaml:"requests_per_second"`
	Burst                  int                  `yaml:"burst"`
	// Reference, unless false, lets the tenant's tokens read the reference
	// data, which describes the whole network.
	Reference *bool `yaml:"reference"`
}

// tenantConn is a tenant's connection settings, ready to dial, and its
// request limit.
type tenantConn struct {
	name     string
	opts     ch.Options
	db       string
	maxConns int
	rps      float64
	burst    int
	noRef    bool
}

func (t TenantConfig) noReference() bool { return t.Reference != nil && !*t.Reference }

// tenants returns every tenant's connection, the default first.
func (c Config) tenants() ([]tenantConn, error) {
	o, db, err := c.clickHouse()
	if err != nil {
		return nil, err
	}
	rps, burst := c.RequestsPerSecond, c.Burst
	defaultLimit(&rps, &burst)
	out := []tenantConn{{api.DefaultTenant, o, db, c.ClickHouseMaxConns, *rps, burst, false}}
	for _, t := range c.Tenants {
		o, db, err := chdsn.Options("tenants["+t.Name+"].clickhouse_dsn", t.ClickHouseDSN, t.ClickHousePasswordFile)
		if err != nil {
			return nil, err
		}
		rps, burst := t.RequestsPerSecond, t.Burst
		defaultLimit(&rps, &burst)
		out = append(out, tenantConn{t.Name, o, db, t.ClickHouseMaxConns, *rps, burst, t.noReference()})
	}
	return out, nil
}

// LoadConfig reads path (or nothing, for every default) and applies
// defaults.
func LoadConfig(path string) (Config, error) {
	var cfg Config
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return cfg, err
		}
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
			return cfg, err
		}
	}
	if cfg.Listen == "" {
		cfg.Listen = "0.0.0.0:9482"
	}
	if cfg.MetricsListen == "" {
		cfg.MetricsListen = "0.0.0.0:9483"
	}
	if cfg.ClickHouseDSN.Empty() {
		cfg.ClickHouseDSN = secret.NewClickHouseDSN("clickhouse://flowsvc_api@127.0.0.1:9000/flows")
	}
	if cfg.ClickHouseMaxConns == 0 {
		cfg.ClickHouseMaxConns = 8
	}
	defaultLimit(&cfg.RequestsPerSecond, &cfg.Burst)
	if cfg.LogLevel == "" {
		cfg.LogLevel = logging.LevelInfo
	}
	if cfg.LogFormat == "" {
		cfg.LogFormat = logging.FormatText
	}
	var errs []error
	if err := logging.Validate(cfg.LogLevel, cfg.LogFormat); err != nil {
		errs = append(errs, err)
	}
	if cfg.ClickHouseMaxConns < 1 || cfg.ClickHouseMaxConns > 256 {
		errs = append(errs, errors.New("clickhouse_max_conns: 1 to 256"))
	}
	if err := checkLimit(*cfg.RequestsPerSecond, cfg.Burst); err != nil {
		errs = append(errs, err)
	}
	if cfg.cacheTTL() < 0 {
		errs = append(errs, errors.New("query_cache_ttl: must not be negative"))
	}
	if cfg.collectorTimeout() <= 0 {
		errs = append(errs, errors.New("collector_status_timeout: must be positive"))
	}
	seen := map[string]bool{}
	for i, u := range cfg.CollectorStatusURLs {
		p, err := url.Parse(u)
		switch {
		case err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "":
			errs = append(errs, fmt.Errorf("collector_status_urls[%d]: want an http or https URL, such as http://collector:9480/status", i))
		case p.User != nil:
			errs = append(errs, fmt.Errorf("collector_status_urls[%d]: /status takes no credentials; remove them from the URL", i))
		case seen[u]:
			errs = append(errs, fmt.Errorf("collector_status_urls[%d]: listed twice", i))
		}
		seen[u] = true
	}
	if err := api.CheckLinkedModules(cfg.LinkedModules); err != nil {
		errs = append(errs, err)
	}
	if cfg.ExportNamedCollection != "" && !query.ValidCollection(cfg.ExportNamedCollection) {
		errs = append(errs, errors.New("export_named_collection: a named collection's name: letters, digits and _, not starting with a digit"))
	}
	if cfg.ExportTimeout == 0 {
		cfg.ExportTimeout = api.DefaultExportTimeout
	}
	if cfg.ExportsRunning == 0 {
		cfg.ExportsRunning = api.DefaultExportsRunning
	}
	if cfg.ExportsWaiting == 0 {
		cfg.ExportsWaiting = api.DefaultExportsWaiting
	}
	if cfg.ExportTimeout < time.Second || cfg.ExportTimeout > 24*time.Hour {
		errs = append(errs, errors.New("export_timeout: 1s to 24h"))
	}
	if cfg.ExportsRunning < 1 || cfg.ExportsRunning > 64 {
		errs = append(errs, errors.New("exports_running: 1 to 64"))
	}
	if cfg.ExportsWaiting < 1 || cfg.ExportsWaiting > 1024 {
		errs = append(errs, errors.New("exports_waiting: 1 to 1024"))
	}
	names := map[string]bool{api.DefaultTenant: true}
	noRef := map[string]bool{}
	for i := range cfg.Tenants {
		t := &cfg.Tenants[i]
		switch {
		case t.Name == "":
			errs = append(errs, fmt.Errorf("tenants[%d]: name is empty", i))
		case t.Name == api.DefaultTenant:
			errs = append(errs, fmt.Errorf("tenants[%d]: %q is the top-level clickhouse_dsn's tenant", i, t.Name))
		case names[t.Name]:
			errs = append(errs, fmt.Errorf("tenants[%d]: %q twice", i, t.Name))
		}
		names[t.Name] = true
		noRef[t.Name] = t.noReference()
		if t.ClickHouseDSN.Empty() {
			errs = append(errs, fmt.Errorf("tenants[%d] (%q): clickhouse_dsn is required", i, t.Name))
		}
		if t.ClickHouseMaxConns == 0 {
			t.ClickHouseMaxConns = 8
		}
		defaultLimit(&t.RequestsPerSecond, &t.Burst)
		if err := checkLimit(*t.RequestsPerSecond, t.Burst); err != nil {
			errs = append(errs, fmt.Errorf("tenants[%d] (%q): %w", i, t.Name, err))
		}
		if t.ClickHouseMaxConns < 1 || t.ClickHouseMaxConns > 256 {
			errs = append(errs, fmt.Errorf("tenants[%d] (%q): clickhouse_max_conns: 1 to 256", i, t.Name))
		}
	}
	for i, tok := range cfg.Tokens {
		if n := len(tok.Token.RevealSecret()); n > 0 && n < minTokenBytes {
			errs = append(errs, fmt.Errorf("tokens[%d] (%q): token is %d bytes, shorter than the %d-byte minimum; generate one with `openssl rand -hex 32`",
				i, tok.Name, n, minTokenBytes))
		}
		if tok.Tenant != "" && !names[tok.Tenant] {
			errs = append(errs, fmt.Errorf("tokens[%d] (%q): no tenant %q", i, tok.Name, tok.Tenant))
		}
		if tok.Role == api.RoleEditor && noRef[tok.Tenant] {
			errs = append(errs, fmt.Errorf("tokens[%d] (%q): an editor changes reference data, which tenant %q may not read", i, tok.Name, tok.Tenant))
		}
	}
	if len(cfg.Tokens) == 0 {
		errs = append(errs, errors.New("tokens: none configured; flow-api serves only authenticated callers"))
	}
	return cfg, errors.Join(errs...)
}

// cacheTTL is the query cache's TTL, 30s when unset.
func (c Config) cacheTTL() time.Duration {
	if c.QueryCacheTTL == nil {
		return 30 * time.Second
	}
	return *c.QueryCacheTTL
}

// collectorTimeout is the collector status timeout, 2s when unset.
func (c Config) collectorTimeout() time.Duration {
	if c.CollectorStatusTimeout == nil {
		return api.DefaultCollectorTimeout
	}
	return *c.CollectorStatusTimeout
}

// defaultLimit fills in an unset request limit: 10 a second, burst 20.
func defaultLimit(rps **float64, burst *int) {
	if *rps == nil {
		v := 10.0
		*rps = &v
	}
	if *burst == 0 && **rps > 0 {
		*burst = int(math.Max(1, math.Ceil(2***rps)))
	}
}

func checkLimit(rps float64, burst int) error {
	if rps < 0 || math.IsNaN(rps) || math.IsInf(rps, 0) {
		return errors.New("requests_per_second: must be 0 (no limit) or more")
	}
	if rps > 0 && burst < 1 {
		return errors.New("burst: must be at least 1")
	}
	return nil
}

// reference turns the reference DSN into ch-go options and the database.
func (c Config) reference() (ch.Options, string, error) {
	dsn := c.ReferenceClickHouseDSN
	if dsn.Empty() {
		dsn = secret.NewClickHouseDSN("clickhouse://flowsvc_ref@127.0.0.1:9000/flows")
	}
	return chdsn.Options("reference_clickhouse_dsn", dsn, c.ReferenceClickHousePasswordFile)
}

// clickHouse turns the DSN into ch-go options and the database name.
func (c Config) clickHouse() (ch.Options, string, error) {
	return chdsn.Options("clickhouse_dsn", c.ClickHouseDSN, c.ClickHousePasswordFile)
}
