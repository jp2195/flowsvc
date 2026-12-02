package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/ClickHouse/ch-go"
	"gopkg.in/yaml.v3"

	"github.com/jp2195/flowsvc/api"
	"github.com/jp2195/flowsvc/internal/chdsn"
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

	// Tenants are the tenants besides "default", which is the connection
	// above. See docs/tenants.md.
	Tenants []TenantConfig `yaml:"tenants"`

	// Tokens are the callers the API admits, each a name and a bearer
	// token. flow-api refuses to start without one.
	Tokens []api.Token `yaml:"tokens"`
}

// TenantConfig is one tenant: the ClickHouse user its queries run as.
type TenantConfig struct {
	Name                   string               `yaml:"name"`
	ClickHouseDSN          secret.ClickHouseDSN `yaml:"clickhouse_dsn"`
	ClickHousePasswordFile string               `yaml:"clickhouse_password_file"`
	ClickHouseMaxConns     int                  `yaml:"clickhouse_max_conns"`
}

// tenantConn is a tenant's connection settings, ready to dial.
type tenantConn struct {
	name     string
	opts     ch.Options
	db       string
	maxConns int
}

// tenants returns every tenant's connection, the default first.
func (c Config) tenants() ([]tenantConn, error) {
	o, db, err := c.clickHouse()
	if err != nil {
		return nil, err
	}
	out := []tenantConn{{api.DefaultTenant, o, db, c.ClickHouseMaxConns}}
	for _, t := range c.Tenants {
		o, db, err := chdsn.Options("tenants["+t.Name+"].clickhouse_dsn", t.ClickHouseDSN, t.ClickHousePasswordFile)
		if err != nil {
			return nil, err
		}
		out = append(out, tenantConn{t.Name, o, db, t.ClickHouseMaxConns})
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
	names := map[string]bool{api.DefaultTenant: true}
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
		if t.ClickHouseDSN.Empty() {
			errs = append(errs, fmt.Errorf("tenants[%d] (%q): clickhouse_dsn is required", i, t.Name))
		}
		if t.ClickHouseMaxConns == 0 {
			t.ClickHouseMaxConns = 8
		}
		if t.ClickHouseMaxConns < 1 || t.ClickHouseMaxConns > 256 {
			errs = append(errs, fmt.Errorf("tenants[%d] (%q): clickhouse_max_conns: 1 to 256", i, t.Name))
		}
	}
	for i, tok := range cfg.Tokens {
		if tok.Tenant != "" && !names[tok.Tenant] {
			errs = append(errs, fmt.Errorf("tokens[%d] (%q): no tenant %q", i, tok.Name, tok.Tenant))
		}
	}
	if len(cfg.Tokens) == 0 {
		errs = append(errs, errors.New("tokens: none configured; flow-api serves only authenticated callers"))
	}
	return cfg, errors.Join(errs...)
}

// clickHouse turns the DSN into ch-go options and the database name.
func (c Config) clickHouse() (ch.Options, string, error) {
	return chdsn.Options("clickhouse_dsn", c.ClickHouseDSN, c.ClickHousePasswordFile)
}
