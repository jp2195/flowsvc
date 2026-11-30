package main

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/jp2195/flowsvc/writer"
)

// metrics are flow-writer's own series, all under flowsvc_writer_. They are
// registered on the metrics mux's private registry, so a test can build the
// writer more than once in one process.
type metrics struct {
	insertSeconds prometheus.Histogram
	blockRows     prometheus.Histogram
	pending       atomic.Int64 // consumer messages not yet delivered
	ackPending    atomic.Int64 // delivered and not yet acked
}

func newMetrics() *metrics {
	return &metrics{
		insertSeconds: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: "flowsvc", Subsystem: "writer", Name: "insert_duration_seconds",
			Help:    "Time to insert one block into ClickHouse, committed inserts only.",
			Buckets: prometheus.ExponentialBuckets(0.005, 2, 14), // 5ms to ~40s
		}),
		blockRows: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: "flowsvc", Subsystem: "writer", Name: "block_rows",
			Help:    "Rows per committed insert.",
			Buckets: prometheus.ExponentialBuckets(100, 2, 11), // 100 to ~100k
		}),
	}
}

func (m *metrics) observeInsert(rows int, d time.Duration) {
	m.insertSeconds.Observe(d.Seconds())
	m.blockRows.Observe(float64(rows))
}

// collectors are the series for the mux: the histograms, the writer's
// counters read at scrape time, and the consumer backlog last polled.
func (m *metrics) collectors(w *writer.Writer) []prometheus.Collector {
	counter := func(name, help string, f func(writer.Stats) uint64) prometheus.Collector {
		return prometheus.NewCounterFunc(prometheus.CounterOpts{
			Namespace: "flowsvc", Subsystem: "writer", Name: name, Help: help,
		}, func() float64 { return float64(f(w.Stats())) })
	}
	gauge := func(name, help string, v *atomic.Int64) prometheus.Collector {
		return prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: "flowsvc", Subsystem: "writer", Name: name, Help: help,
		}, func() float64 { return float64(v.Load()) })
	}
	return []prometheus.Collector{
		m.insertSeconds, m.blockRows,
		counter("rows_total", "Rows committed to ClickHouse.", func(s writer.Stats) uint64 { return s.Rows }),
		counter("batches_total", "FlowBatch messages committed and acked.", func(s writer.Stats) uint64 { return s.Batches }),
		counter("inserts_total", "Blocks committed.", func(s writer.Stats) uint64 { return s.Inserts }),
		counter("insert_errors_total", "Insert attempts that failed; each block is retried.", func(s writer.Stats) uint64 { return s.InsertErrors }),
		counter("malformed_total", "Messages that were not a FlowBatch, terminated.", func(s writer.Stats) uint64 { return s.Malformed }),
		gauge("consumer_pending", "Messages on FLOWS not yet delivered to any writer: the lag.", &m.pending),
		gauge("consumer_ack_pending", "Messages delivered to writers and not yet acked.", &m.ackPending),
	}
}

// pollConsumer refreshes the backlog gauges every interval until ctx is
// done. Polling, rather than asking JetStream at scrape time, keeps a slow
// NATS from stalling /metrics.
func (m *metrics) pollConsumer(ctx context.Context, c jetstream.Consumer, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		qctx, cancel := context.WithTimeout(ctx, interval)
		if info, err := c.Info(qctx); err == nil {
			m.pending.Store(int64(info.NumPending))
			m.ackPending.Store(int64(info.NumAckPending))
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
