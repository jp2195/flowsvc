// Command flow-writer consumes flow.v1 batches from JetStream and inserts them into ClickHouse.
//
//	flow-writer -config writer.yaml
//
// It needs the FLOWS stream and its flow-writer consumer (flowctl streams
// apply) and a database that schema.sql built at the version this binary
// expects; it refuses to start without either. Run as many replicas as the
// load needs: they share the consumer.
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
	"syscall"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/jp2195/netkit/buildinfo"
	"github.com/jp2195/netkit/health"
	"github.com/jp2195/netkit/logging"
	"github.com/jp2195/netkit/natsutil"
	"github.com/jp2195/netkit/redact"

	"github.com/jp2195/flowsvc/sink"
	"github.com/jp2195/flowsvc/writer"
)

func main() {
	cfgPath := flag.String("config", "", "path to YAML config")
	version := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *version {
		fmt.Println(buildinfo.Line("flow-writer"))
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

// run is flow-writer until ctx is done. onListen, if set, is told the
// metrics listener's address once it is bound (tests listen on port 0).
func run(ctx context.Context, cfg Config, onListen func(addr string)) error {
	slog.Info("flow-writer starting", "version", buildinfo.Version,
		"revision", buildinfo.Rev(), "goversion", runtime.Version())
	if err := cfg.NatsURL.Validate(); err != nil {
		return fmt.Errorf("nats_url: %w", err)
	}
	chOpts, db, err := cfg.clickHouse()
	if err != nil {
		return err
	}

	nc, err := natsutil.Connect(cfg.NatsURL, cfg.NatsTLS, nats.MaxReconnects(-1), nats.Name("flow-writer"))
	if err != nil {
		return fmt.Errorf("connect nats %s: %w", cfg.NatsURL, err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		return fmt.Errorf("jetstream: %w", err)
	}
	cons, err := js.Consumer(ctx, sink.StreamName, sink.WriterConsumer)
	if err != nil {
		return fmt.Errorf("consumer %s on stream %s: %w (provision it with flowctl streams apply)",
			sink.WriterConsumer, sink.StreamName, err)
	}

	// The writer dials again after a failed insert, and the schema is checked
	// each time: a database migrated while it was away is refused, not
	// written to.
	dial := func(ctx context.Context) (*ch.Client, error) {
		c, err := ch.Dial(ctx, chOpts)
		if err != nil {
			return nil, fmt.Errorf("connect clickhouse %s: %w", cfg.ClickHouseDSN, redact.Err(err))
		}
		if err := writer.CheckSchema(ctx, c, db); err != nil {
			c.Close()
			return nil, err
		}
		return c, nil
	}
	c, err := dial(ctx) // a wrong address or schema fails here, at startup
	if err != nil {
		return err
	}
	c.Close()

	m := newMetrics()
	w := writer.New(cons, dial, writer.Config{
		Database: db, MaxRows: cfg.BatchRows, MaxWait: cfg.BatchWait, FetchSize: cfg.FetchSize,
		ObserveInsert: m.observeInsert,
	})
	// Ready means inserts are getting through. The writer's own connection
	// is busy with them and is not safe for concurrent use, so ClickHouse is
	// also pinged on another, at most once per cache period, which covers a
	// writer with nothing to insert.
	mux, err := health.MetricsMux("flowsvc", "writer", health.All(
		health.NATS(nc),
		w.Ready,
		health.Cached(func(ctx context.Context) error { return pingClickHouse(ctx, chOpts) }),
	), m.collectors(w)...)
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

	pctx, cancelPoll := context.WithCancel(ctx)
	defer cancelPoll()
	go m.pollConsumer(pctx, cons, 5*time.Second)

	slog.Info("writing", "stream", sink.StreamName, "consumer", sink.WriterConsumer, "database", db)
	return w.Run(ctx)
}

func pingClickHouse(ctx context.Context, o ch.Options) error {
	c, err := ch.Dial(ctx, o)
	if err != nil {
		return redact.Err(err)
	}
	defer c.Close()
	return redact.Err(c.Ping(ctx))
}
