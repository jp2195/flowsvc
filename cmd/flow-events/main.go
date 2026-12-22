// Command flow-events derives events from the flows ClickHouse holds and
// publishes them as CloudEvents on JetStream, for other systems to act on.
//
//	flow-events -config events.yaml
//
// It needs the FLOW_EVENTS stream (flowctl streams apply) and a database
// that schema.sql built at the version this binary expects; it refuses to
// start without either. docs/events.md is the events' contract. One
// replica is enough; a second publishes nothing twice, as every event's id
// is its message ID.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/chpool"
	"github.com/ClickHouse/ch-go/proto"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/jp2195/flowsvc/deploy/clickhouse"
	"github.com/jp2195/flowsvc/events"
	"github.com/jp2195/flowsvc/query"
	"github.com/jp2195/flowsvc/sink"
	"github.com/jp2195/netkit/buildinfo"
	"github.com/jp2195/netkit/health"
	"github.com/jp2195/netkit/logging"
	"github.com/jp2195/netkit/natsutil"
	"github.com/jp2195/netkit/redact"
)

func main() {
	cfgPath := flag.String("config", "", "path to YAML config")
	version := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *version {
		fmt.Println(buildinfo.Line("flow-events"))
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cfg, err := LoadConfig(*cfgPath)
	if err == nil {
		slog.SetDefault(logging.New(cfg.LogLevel, cfg.LogFormat, os.Stderr))
		err = run(ctx, cfg, nil)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

// run is flow-events until ctx is done. onListen, if set, is told the
// metrics listener's address once it is bound (tests listen on port 0).
func run(ctx context.Context, cfg Config, onListen func(addr string)) error {
	slog.Info("flow-events starting", "version", buildinfo.Version,
		"revision", buildinfo.Rev(), "goversion", runtime.Version())
	if err := cfg.NatsURL.Validate(); err != nil {
		return fmt.Errorf("nats_url: %w", err)
	}
	chOpts, db, err := cfg.clickHouse()
	if err != nil {
		return err
	}

	nc, err := natsutil.Connect(cfg.NatsURL, cfg.NatsTLS, nats.MaxReconnects(-1), nats.Name("flow-events"))
	if err != nil {
		return fmt.Errorf("connect nats %s: %w", cfg.NatsURL, err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		return fmt.Errorf("jetstream: %w", err)
	}
	if _, err := js.Stream(ctx, events.StreamName); err != nil {
		return fmt.Errorf("stream %s: %w (provision it with flowctl streams apply)", events.StreamName, err)
	}

	// Its place on FLOWS says how far flows are stored.
	if _, err := js.Consumer(ctx, sink.StreamName, sink.WriterConsumer); err != nil {
		return fmt.Errorf("consumer %s on %s: %w (provision it with flowctl streams apply)", sink.WriterConsumer, sink.StreamName, err)
	}

	// Four connections: the detectors run one query at a time, and
	// readiness pings on its own.
	pool, err := chpool.New(ctx, chpool.Options{ClientOptions: chOpts, MaxConns: 4})
	if err != nil {
		return fmt.Errorf("connect clickhouse %s: %w", cfg.ClickHouseDSN, redact.Err(err))
	}
	defer pool.Close()
	if err := checkSchema(ctx, pool, db); err != nil {
		return err
	}

	m := newMetrics()
	runner := events.NewRunner(cfg.Events, query.New(pool, db), events.StoredFromConsumer(js),
		events.NewPublisher(js), slog.Default(), m.hooks())
	if err := runner.Recover(ctx, js); err != nil {
		return err
	}

	mux, err := health.MetricsMux("flowsvc", "events", health.All(
		health.NATS(nc),
		health.Cached(func(ctx context.Context) error { return redact.Err(pool.Ping(ctx)) }),
	), m.collectors()...)
	if err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	ln, err := net.Listen("tcp", cfg.MetricsListen)
	if err != nil {
		return fmt.Errorf("metrics listen: %w", err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("metrics server", "err", err)
		}
	}()
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	slog.Info("metrics listening", "addr", ln.Addr().String())
	if onListen != nil {
		onListen(ln.Addr().String())
	}

	slog.Info("watching", "database", db, "stream", events.StreamName, "source", cfg.Events.Source)
	return runner.Run(ctx)
}

// errSchemaVersion is returned when the database's schema is not the one
// this build expects.
var errSchemaVersion = errors.New("schema version mismatch")

func checkSchema(ctx context.Context, pool *chpool.Pool, db string) error {
	var v proto.ColUInt32
	err := pool.Do(ctx, ch.Query{
		Body:   "SELECT max(version) FROM " + db + ".schema_version",
		Result: proto.Results{{Name: "max(version)", Data: &v}},
	})
	if err != nil {
		return fmt.Errorf("read %s.schema_version: %w", db, redact.Err(err))
	}
	if v.Rows() != 1 || v.Row(0) != clickhouse.ExpectedSchemaVersion {
		got := "none"
		if v.Rows() == 1 {
			got = strconv.FormatUint(uint64(v.Row(0)), 10)
		}
		return fmt.Errorf("%w: %s.schema_version is %s, this build needs %d",
			errSchemaVersion, db, got, clickhouse.ExpectedSchemaVersion)
	}
	return nil
}
