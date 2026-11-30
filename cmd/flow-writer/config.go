package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/ClickHouse/ch-go"
	"gopkg.in/yaml.v3"

	"github.com/jp2195/netkit/logging"
	"github.com/jp2195/netkit/natstls"
	"github.com/jp2195/netkit/redact"
	"github.com/jp2195/netkit/secret"
)

// Config is flow-writer's YAML configuration. Unknown keys are an error, so
// a misspelt setting fails at startup instead of being ignored.
type Config struct {
	NatsURL secret.NatsURL `yaml:"nats_url"`
	NatsTLS natstls.Config `yaml:"nats_tls"`

	// ClickHouseDSN is clickhouse://user:password@host:port/database. The
	// database must be named: it is where schema.sql was applied.
	ClickHouseDSN secret.ClickHouseDSN `yaml:"clickhouse_dsn"`
	// ClickHousePasswordFile, if set, holds the password instead of the
	// DSN (a mounted Kubernetes Secret, say). Trailing newlines are dropped.
	ClickHousePasswordFile string `yaml:"clickhouse_password_file"`

	LogLevel      string `yaml:"log_level"`
	LogFormat     string `yaml:"log_format"`
	MetricsListen string `yaml:"metrics_listen"`

	// BatchRows and BatchWait bound one insert; FetchSize bounds one pull.
	BatchRows int           `yaml:"batch_rows"`
	BatchWait time.Duration `yaml:"batch_wait"`
	FetchSize int           `yaml:"fetch_size"`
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
	if cfg.NatsURL.Empty() {
		cfg.NatsURL = secret.NewNatsURL("nats://127.0.0.1:4222")
	}
	if cfg.ClickHouseDSN.Empty() {
		cfg.ClickHouseDSN = secret.NewClickHouseDSN("clickhouse://flowsvc_writer@127.0.0.1:9000/flows")
	}
	if cfg.LogLevel == "" {
		cfg.LogLevel = logging.LevelInfo
	}
	if cfg.LogFormat == "" {
		cfg.LogFormat = logging.FormatText
	}
	if cfg.MetricsListen == "" {
		cfg.MetricsListen = "0.0.0.0:9481"
	}
	if cfg.BatchRows == 0 {
		cfg.BatchRows = 50_000
	}
	if cfg.BatchWait == 0 {
		cfg.BatchWait = time.Second
	}
	if cfg.FetchSize == 0 {
		cfg.FetchSize = 100
	}
	var errs []error
	if err := logging.Validate(cfg.LogLevel, cfg.LogFormat); err != nil {
		errs = append(errs, err)
	}
	if err := cfg.NatsTLS.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("nats_tls: %w", err))
	}
	if cfg.BatchRows < 0 || cfg.BatchWait < 0 || cfg.FetchSize < 0 {
		errs = append(errs, errors.New("batch_rows, batch_wait and fetch_size must not be negative"))
	}
	return cfg, errors.Join(errs...)
}

var dbName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// clickHouse turns the DSN into ch-go options and the database name. Every
// error has been through redact, so the password never reaches a log.
func (c Config) clickHouse() (ch.Options, string, error) {
	u, err := url.Parse(c.ClickHouseDSN.RevealSecret())
	if err != nil {
		return ch.Options{}, "", fmt.Errorf("clickhouse_dsn: %w", redact.Err(err))
	}
	if u.Scheme != "clickhouse" || u.Host == "" {
		return ch.Options{}, "", fmt.Errorf("clickhouse_dsn %s: want clickhouse://user:password@host:port/database", c.ClickHouseDSN)
	}
	db := strings.TrimPrefix(u.Path, "/")
	if !dbName.MatchString(db) {
		return ch.Options{}, "", fmt.Errorf("clickhouse_dsn %s: name the database in the path, e.g. /flows", c.ClickHouseDSN)
	}
	host := u.Host
	if u.Port() == "" {
		host += ":9000"
	}
	o := ch.Options{
		Address:  host,
		Database: db,
		User:     u.User.Username(),
		// A 50,000-row insert on a loaded server can take longer than
		// ch-go's 3s default per packet; a timeout there is a needless
		// retry.
		ReadTimeout: 60 * time.Second,
		DialTimeout: 5 * time.Second,
		Compression: ch.CompressionLZ4,
	}
	if o.User == "" {
		o.User = "default"
	}
	if p, ok := u.User.Password(); ok {
		o.Password = p
	}
	if c.ClickHousePasswordFile != "" {
		b, err := os.ReadFile(c.ClickHousePasswordFile)
		if err != nil {
			return ch.Options{}, "", fmt.Errorf("clickhouse_password_file: %w", err)
		}
		o.Password = strings.TrimRight(string(b), "\r\n")
	}
	return o, db, nil
}
