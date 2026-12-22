package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"runtime"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/jp2195/netkit/logging"
	"github.com/jp2195/netkit/natstls"
	"github.com/jp2195/netkit/secret"

	"github.com/jp2195/flowsvc/sink"
)

// Listener is one UDP port the collector receives on.
type Listener struct {
	// Addr is host:port, e.g. ":2055" or "[::]:4739".
	Addr string `yaml:"addr"`
	// Sockets bound to Addr with SO_REUSEPORT. 0 means one per vCPU.
	Sockets int `yaml:"sockets"`
}

// Config is flow-collector's YAML configuration. Unknown keys are an
// error, so a misspelt setting fails at startup instead of being ignored.
type Config struct {
	// CollectorID names this collector in subjects and batches. Default:
	// $COLLECTOR_ID (a pod's name, say), or else the host name if it is a
	// valid ID.
	CollectorID string `yaml:"collector_id"`

	NatsURL secret.NatsURL `yaml:"nats_url"`
	NatsTLS natstls.Config `yaml:"nats_tls"`

	// Listeners default to 2055 (NetFlow v5/v9 and IPFIX), 4739 (IPFIX)
	// and 6343 (sFlow) on every address. Every port accepts every protocol.
	Listeners []Listener `yaml:"listeners"`
	// RecvBuffer is the SO_RCVBUF each socket asks for. Default 32 MiB;
	// Linux caps it at net.core.rmem_max.
	RecvBuffer int `yaml:"recv_buffer"`

	// Exporters, if set, is the only source prefixes accepted. Datagrams
	// from anywhere else are dropped before they are decoded.
	Exporters []netip.Prefix `yaml:"exporters"`
	// SamplingRates sets an exporter's 1-in-N rate, overriding whatever it
	// exports, for devices that export none or a wrong one.
	SamplingRates map[netip.Addr]uint32 `yaml:"sampling_rates"`

	// BatchRecords and BatchMaxAge bound one FlowBatch.
	BatchRecords int           `yaml:"batch_records"`
	BatchMaxAge  time.Duration `yaml:"batch_max_age"`
	// MaxPending batches may await their JetStream ack; past it, batches
	// are dropped and counted rather than slow the sockets down. Default
	// 16,384.
	MaxPending int `yaml:"max_pending"`
	// MaxPendingBytes bounds the same batches by their encoded size, which
	// is what bounds memory while JetStream is slow. Default 64 MiB.
	MaxPendingBytes int64 `yaml:"max_pending_bytes"`

	// TemplateExpiry forgets a template the exporter has not resent in this
	// long; SamplingExpiry does the same for a learned sampling rate.
	// Many exporters resend both only every 30 minutes, and a datagram or
	// two of those may be lost. Default 6h each.
	TemplateExpiry time.Duration `yaml:"template_expiry"`
	SamplingExpiry time.Duration `yaml:"sampling_expiry"`
	// StateFile keeps the templates and sampling rates across a restart.
	// Without it, a restarted collector cannot decode an exporter's NetFlow
	// v9 or IPFIX until the exporter resends its templates. Written every
	// minute and at shutdown; its directory must exist and be writable.
	StateFile string `yaml:"state_file"`
	// MaxExporters bounds the exporter registry (and its metric series).
	MaxExporters int `yaml:"max_exporters"`

	LogLevel      string `yaml:"log_level"`
	LogFormat     string `yaml:"log_format"`
	MetricsListen string `yaml:"metrics_listen"`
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
	if cfg.CollectorID == "" {
		cfg.CollectorID = os.Getenv("COLLECTOR_ID")
	}
	if cfg.CollectorID == "" {
		if h, err := os.Hostname(); err == nil && sink.ValidCollectorID(h) == nil {
			cfg.CollectorID = h
		}
	}
	if cfg.NatsURL.Empty() {
		cfg.NatsURL = secret.NewNatsURL("nats://127.0.0.1:4222")
	}
	if len(cfg.Listeners) == 0 {
		cfg.Listeners = []Listener{{Addr: ":2055"}, {Addr: ":4739"}, {Addr: ":6343"}}
	}
	for i := range cfg.Listeners {
		if cfg.Listeners[i].Sockets == 0 {
			cfg.Listeners[i].Sockets = runtime.NumCPU()
		}
	}
	if cfg.RecvBuffer == 0 {
		cfg.RecvBuffer = 32 << 20
	}
	if cfg.BatchRecords == 0 {
		cfg.BatchRecords = 1000
	}
	if cfg.BatchMaxAge == 0 {
		cfg.BatchMaxAge = 200 * time.Millisecond
	}
	if cfg.MaxPending == 0 {
		cfg.MaxPending = 16_384
	}
	if cfg.MaxPendingBytes == 0 {
		cfg.MaxPendingBytes = 64 << 20
	}
	if cfg.TemplateExpiry == 0 {
		cfg.TemplateExpiry = 6 * time.Hour
	}
	if cfg.SamplingExpiry == 0 {
		cfg.SamplingExpiry = 6 * time.Hour
	}
	if cfg.LogLevel == "" {
		cfg.LogLevel = logging.LevelInfo
	}
	if cfg.LogFormat == "" {
		cfg.LogFormat = logging.FormatText
	}
	if cfg.MetricsListen == "" {
		cfg.MetricsListen = "0.0.0.0:9480"
	}

	var errs []error
	if err := sink.ValidCollectorID(cfg.CollectorID); err != nil {
		errs = append(errs, fmt.Errorf("collector_id %q: %w (the host name is not a valid one: set it)", cfg.CollectorID, err))
	}
	if err := logging.Validate(cfg.LogLevel, cfg.LogFormat); err != nil {
		errs = append(errs, err)
	}
	if err := cfg.NatsTLS.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("nats_tls: %w", err))
	}
	for _, l := range cfg.Listeners {
		if l.Addr == "" || l.Sockets < 0 {
			errs = append(errs, fmt.Errorf("listener %+v: needs an addr and a non-negative socket count", l))
		}
	}
	for a, r := range cfg.SamplingRates {
		if r == 0 {
			errs = append(errs, fmt.Errorf("sampling_rates: %s: a rate must be at least 1", a))
		}
	}
	if cfg.RecvBuffer < 0 || cfg.BatchRecords < 0 || cfg.BatchMaxAge < 0 || cfg.MaxPending < 0 || cfg.MaxPendingBytes < 0 ||
		cfg.TemplateExpiry < 0 || cfg.SamplingExpiry < 0 || cfg.MaxExporters < 0 {
		errs = append(errs, errors.New("sizes and durations must not be negative"))
	}
	return cfg, errors.Join(errs...)
}
