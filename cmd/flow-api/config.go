package main

import (
	"bytes"
	"errors"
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

	// Tokens are the callers the API admits, each a name and a bearer
	// token. flow-api refuses to start without one.
	Tokens []api.Token `yaml:"tokens"`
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
	if len(cfg.Tokens) == 0 {
		errs = append(errs, errors.New("tokens: none configured; flow-api serves only authenticated callers"))
	}
	return cfg, errors.Join(errs...)
}

// clickHouse turns the DSN into ch-go options and the database name.
func (c Config) clickHouse() (ch.Options, string, error) {
	return chdsn.Options("clickhouse_dsn", c.ClickHouseDSN, c.ClickHousePasswordFile)
}
