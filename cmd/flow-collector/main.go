// Command flow-collector receives NetFlow v5/v9, IPFIX and sFlow v5 over UDP and publishes flow.v1 batches to JetStream.
//
//	flow-collector -config collector.yaml
//
// Each listener gets one socket per vCPU, bound with SO_REUSEPORT; each
// socket is read by one goroutine that decodes, maps and batches what it
// reads with no channel hop, and publishes batches without waiting for
// their acks. It needs the FLOWS stream (flowctl streams apply).
//
// An exporter must always reach the same collector: its templates live in
// this process. Run collectors with host networking, or behind a load
// balancer that keeps the source address, never one that spreads one
// exporter's datagrams across pods.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/jp2195/netkit/buildinfo"
	"github.com/jp2195/netkit/health"
	"github.com/jp2195/netkit/logging"
	"github.com/jp2195/netkit/natsutil"

	"github.com/jp2195/flowsvc/collector"
	"github.com/jp2195/flowsvc/decode"
	"github.com/jp2195/flowsvc/mapping"
	"github.com/jp2195/flowsvc/sink"
)

func main() {
	cfgPath := flag.String("config", "", "path to YAML config")
	version := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *version {
		fmt.Println(buildinfo.Line("flow-collector"))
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

// ready tells a caller (a test) where everything ended up listening.
type ready struct {
	Metrics   string
	Listeners []netip.AddrPort
}

// tick is how often each socket checks its batches' ages.
const tick = 50 * time.Millisecond

// run is flow-collector until ctx is done.
func run(ctx context.Context, cfg Config, onReady func(ready)) error {
	start := time.Now()
	slog.Info("flow-collector starting", "collector_id", cfg.CollectorID, "version", buildinfo.Version,
		"revision", buildinfo.Rev(), "goversion", runtime.Version())
	if err := cfg.NatsURL.Validate(); err != nil {
		return fmt.Errorf("nats_url: %w", err)
	}
	nc, err := natsutil.Connect(cfg.NatsURL, cfg.NatsTLS, nats.MaxReconnects(-1), nats.Name("flow-collector/"+cfg.CollectorID))
	if err != nil {
		return fmt.Errorf("connect nats %s: %w", cfg.NatsURL, err)
	}
	defer nc.Close()

	m := newMetrics()
	pub, err := sink.NewPublisher(nc, sink.Config{
		CollectorID: cfg.CollectorID, MaxPending: cfg.MaxPending, MaxPendingBytes: cfg.MaxPendingBytes,
		ObserveAck: func(d time.Duration) { m.publishSeconds.Observe(d.Seconds()) },
	})
	if err != nil {
		return err
	}
	templates := decode.NewTemplates()
	sampling := mapping.NewSampling(cfg.SamplingRates)
	loadState(cfg, templates, sampling, start)
	registry := collector.NewRegistry(cfg.MaxExporters)
	coll := collector.New(collector.Config{
		Templates: templates, Sampling: sampling, Registry: registry, Publisher: pub,
		Allow: cfg.Exporters, MaxRecords: cfg.BatchRecords, MaxAge: cfg.BatchMaxAge,
		ObserveBatch: func(n int) { m.batchRecords.Observe(float64(n)) },
	})
	if len(cfg.Exporters) == 0 {
		slog.Warn("no exporters allowlist: every source is accepted, including forged ones")
	}

	var socks []*collector.Socket
	var addrs []netip.AddrPort
	for _, l := range cfg.Listeners {
		ss, err := collector.Listen(ctx, collector.ListenConfig{Addr: l.Addr, Sockets: l.Sockets, RecvBuffer: cfg.RecvBuffer})
		if err != nil {
			for _, s := range socks {
				s.Close()
			}
			return err
		}
		got := ss[0].RecvBuffer()
		if runtime.GOOS == "linux" {
			got /= 2 // Linux reports twice the usable size
		}
		if got < cfg.RecvBuffer {
			slog.Warn("receive buffer smaller than asked: raise net.core.rmem_max",
				"listener", ss[0].LocalAddr(), "asked", cfg.RecvBuffer, "granted", got)
		}
		slog.Info("listening", "addr", ss[0].LocalAddr(), "sockets", len(ss), "recv_buffer", got)
		socks = append(socks, ss...)
		addrs = append(addrs, ss[0].LocalAddr())
	}

	src := &sources{collector: coll, registry: registry, templates: templates, sampling: sampling, publisher: pub, sockets: socks}
	mux, err := health.MetricsMux("flowsvc", "collector", health.NATS(nc), m.collectors(src)...)
	if err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(status(cfg, start, src))
	})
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

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		maintain(ctx, cfg, templates, sampling)
	}()
	for _, s := range socks {
		p := coll.NewPipeline()
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Run(ctx, collector.ReadConfig{Tick: tick, OnTick: p.Tick}, p.Handle); err != nil {
				slog.Error("socket", "addr", s.LocalAddr(), "err", err)
			}
			p.Flush(time.Now()) // what this socket still holds goes out
		}()
	}
	slog.Info("collecting", "metrics", ln.Addr().String())
	if onReady != nil {
		onReady(ready{Metrics: ln.Addr().String(), Listeners: addrs})
	}

	<-ctx.Done()
	wg.Wait()
	if err := saveState(cfg, templates, sampling); err != nil {
		slog.Error("state not saved: the next start waits for exporters to resend their templates", "err", err)
	}
	fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := pub.Flush(fctx); err != nil {
		slog.Warn("shutdown: batches still awaiting their ack", "pending", pub.Pending())
	}
	slog.Info("flow-collector stopped", "stats", coll.Stats())
	return ctx.Err()
}

// maintain forgets templates and sampling rates their exporters stopped
// resending, logging each template by exporter, and saves the rest.
func maintain(ctx context.Context, cfg Config, t *decode.Templates, s *mapping.Sampling) {
	every := min(cfg.TemplateExpiry, cfg.SamplingExpiry) / 10
	every = max(min(every, time.Minute), time.Second)
	tk := time.NewTicker(every)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tk.C:
			for _, e := range t.Expire(now.Add(-cfg.TemplateExpiry)) {
				slog.Info("template expired", "exporter", e.Exporter, "protocol", e.Protocol.String(),
					"domain", e.Domain, "template_id", e.TemplateID, "last_refreshed", e.Refreshed)
			}
			if n := s.Expire(now.Add(-cfg.SamplingExpiry)); n > 0 {
				slog.Info("sampling rates expired", "count", n)
			}
			if err := saveState(cfg, t, s); err != nil {
				slog.Error("state not saved", "err", err)
			}
		}
	}
}

type statusListener struct {
	Addr       string `json:"addr"`
	Sockets    int    `json:"sockets"`
	RecvBuffer int    `json:"recv_buffer"`
}

type statusReport struct {
	CollectorID   string               `json:"collector_id"`
	Version       string               `json:"version"`
	Revision      string               `json:"revision"`
	StartedAt     time.Time            `json:"started_at"`
	Allowlist     []netip.Prefix       `json:"allowlist"`
	Listeners     []statusListener     `json:"listeners"`
	Stats         collector.Stats      `json:"stats"`
	Publisher     sink.Stats           `json:"publisher"`
	Templates     int                  `json:"templates"`
	SamplingRates int                  `json:"sampling_rates_learned"`
	Exporters     []collector.Exporter `json:"exporters"`
}

func status(cfg Config, start time.Time, s *sources) statusReport {
	r := statusReport{
		CollectorID: cfg.CollectorID, Version: buildinfo.Version, Revision: buildinfo.Rev(),
		StartedAt: start, Allowlist: cfg.Exporters,
		Stats: s.collector.Stats(), Publisher: s.publisher.Stats(),
		Templates: s.templates.Len(), SamplingRates: s.sampling.Len(),
		Exporters: s.registry.Snapshot(s.templates),
	}
	idx := map[string]int{}
	for _, sk := range s.sockets {
		a := sk.LocalAddr().String()
		if i, ok := idx[a]; ok {
			r.Listeners[i].Sockets++
			continue
		}
		idx[a] = len(r.Listeners)
		r.Listeners = append(r.Listeners, statusListener{Addr: a, Sockets: 1, RecvBuffer: sk.RecvBuffer()})
	}
	return r
}
