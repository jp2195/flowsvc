// Command flow-api serves the versioned flow query API.
//
//	flow-api -config api.yaml
//
// It keeps no state of its own: reference data and export jobs live in
// ClickHouse, and ClickHouse writes exports' files. So it can run in several
// copies and be restarted at any time; an export running then fails, and is
// started again. It refuses to start without a token, or against a database
// whose schema version it was not built for.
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

	"github.com/jp2195/netkit/buildinfo"
	"github.com/jp2195/netkit/health"
	"github.com/jp2195/netkit/logging"
	"github.com/jp2195/netkit/redact"

	"github.com/jp2195/flowsvc/api"
	"github.com/jp2195/flowsvc/deploy/clickhouse"
	"github.com/jp2195/flowsvc/exports"
	"github.com/jp2195/flowsvc/query"
	"github.com/jp2195/flowsvc/refdata"
	"github.com/jp2195/flowsvc/savedqueries"
)

// Listener timeouts. WriteTimeout covers handler time as well as the write,
// so the API's is generous: a slow query cut off by it shows the caller a
// reset connection, not an error.
const (
	readHeaderTimeout   = 5 * time.Second
	readTimeout         = 10 * time.Second
	idleTimeout         = 120 * time.Second
	apiWriteTimeout     = 60 * time.Second
	metricsWriteTimeout = 30 * time.Second
	// shutdownGrace lets a request already running finish within its own
	// write timeout.
	shutdownGrace = 70 * time.Second
)

func main() {
	cfgPath := flag.String("config", "", "path to YAML config")
	version := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *version {
		fmt.Println(buildinfo.Line("flow-api"))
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

// run is flow-api until ctx is done. onListen, if set, is told both
// listeners' addresses once they are bound (tests listen on port 0).
//
// The order is: check the tokens, then reach ClickHouse, so a bad token
// list fails on itself and not on whatever the database was doing.
func run(ctx context.Context, cfg Config, onListen func(apiAddr, metricsAddr string)) error {
	slog.Info("flow-api starting", "version", buildinfo.Version,
		"revision", buildinfo.Rev(), "goversion", runtime.Version())
	if err := api.CheckTokens(cfg.Tokens); err != nil {
		return fmt.Errorf("api: %w", err)
	}
	conns, err := cfg.tenants()
	if err != nil {
		return err
	}
	// A pool per tenant, each checked before anything listens: a wrong
	// password or missing grant fails here, not on a tenant's first query.
	tenants := map[string]api.Tenant{}
	var pings []health.Check
	for _, tc := range conns {
		pool, err := chpool.New(ctx, chpool.Options{ClientOptions: tc.opts, MaxConns: int32(tc.maxConns)})
		if err != nil {
			return fmt.Errorf("tenant %s: connect clickhouse: %w", tc.name, redact.Err(err))
		}
		defer pool.Close()
		if err := checkSchema(ctx, pool, tc.db); err != nil {
			return fmt.Errorf("tenant %s: %w", tc.name, err)
		}
		tenants[tc.name] = api.Tenant{Query: query.New(pool, tc.db), RequestsPerSecond: tc.rps, Burst: tc.burst, NoReference: tc.noRef}
		pings = append(pings, func(ctx context.Context) error { return redact.Err(pool.Ping(ctx)) })
	}
	// Reference data has a connection of its own, as a flow_ref user:
	// tenants' users read flows and nothing else.
	refOpts, refDB, err := cfg.reference()
	if err != nil {
		return err
	}
	refPool, err := chpool.New(ctx, chpool.Options{ClientOptions: refOpts, MaxConns: 4})
	if err != nil {
		return fmt.Errorf("reference: connect clickhouse: %w", redact.Err(err))
	}
	defer refPool.Close()
	if err := checkSchema(ctx, refPool, refDB); err != nil {
		return fmt.Errorf("reference: %w", err)
	}
	pings = append(pings, func(ctx context.Context) error { return redact.Err(refPool.Ping(ctx)) })

	// Export jobs are recorded through the reference connection too; the
	// files are written by each tenant's own user.
	srv, err := api.NewServer(api.Options{
		Tokens: cfg.Tokens, Version: buildinfo.Version, Tenants: tenants, CacheTTL: cfg.cacheTTL(),
		Collectors: cfg.CollectorStatusURLs, CollectorTimeout: cfg.collectorTimeout(),
		Reference: api.StoreReference(refdata.NewStore(refPool, refDB)), Logger: slog.Default(),
		SavedQueries: savedqueries.NewStore(refPool, refDB), LinkedModules: cfg.LinkedModules,
		Exports: api.ExportOptions{Jobs: exports.NewStore(refPool, refDB), Collection: cfg.ExportNamedCollection,
			Timeout: cfg.ExportTimeout, Running: cfg.ExportsRunning, Waiting: cfg.ExportsWaiting},
	})
	if err != nil {
		return err
	}
	if cfg.ExportNamedCollection == "" {
		slog.Info("exports off: no export_named_collection")
	}
	// Which linked modules answer, checked now and every few minutes, so
	// a link to one that is off is never drawn.
	go srv.RunLinks(ctx)

	// /readyz reports whether ClickHouse answers every tenant, at most
	// once per cache period.
	metricsMux, err := health.MetricsMux("flowsvc", "api", health.Cached(health.All(pings...)), srv.Metrics())
	if err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	apiLn, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	metricsLn, err := net.Listen("tcp", cfg.MetricsListen)
	if err != nil {
		_ = apiLn.Close()
		return fmt.Errorf("metrics listen: %w", err)
	}
	apiSrv := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout: readTimeout, WriteTimeout: apiWriteTimeout, IdleTimeout: idleTimeout}
	metricsSrv := &http.Server{Handler: metricsMux, ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout: readTimeout, WriteTimeout: metricsWriteTimeout, IdleTimeout: idleTimeout}

	// The metrics listener is best-effort: its failure must not stop the
	// API answering. The API listener's failure ends run.
	go func() {
		if err := metricsSrv.Serve(metricsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("metrics server", "err", err)
		}
	}()
	apiErr := make(chan error, 1)
	go func() { apiErr <- apiSrv.Serve(apiLn) }()
	slog.Info("listening", "api", apiLn.Addr().String(), "metrics", metricsLn.Addr().String(), "tenants", len(tenants))
	if onListen != nil {
		onListen(apiLn.Addr().String(), metricsLn.Addr().String())
	}

	select {
	case <-ctx.Done():
	case err := <-apiErr:
		_ = metricsSrv.Close()
		return fmt.Errorf("api server: %w", err)
	}
	// Background, not ctx: ctx is already done, and a done context makes
	// Shutdown return without draining.
	sctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	slog.Info("shutting down", "grace", shutdownGrace)
	err = apiSrv.Shutdown(sctx)
	// Then the exports still running: each ends, recorded as failed.
	if err2 := srv.Close(sctx); err == nil {
		err = err2
	}
	if err2 := metricsSrv.Shutdown(sctx); err == nil {
		err = err2
	}
	return err
}

// errSchemaVersion is returned when the database's schema is not the one
// this build expects.
var errSchemaVersion = errors.New("flow-api: unexpected schema version")

// checkSchema refuses a database whose schema_version is not
// clickhouse.ExpectedSchemaVersion, so the API never answers from columns
// it does not know.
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
