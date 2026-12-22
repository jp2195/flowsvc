package main

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/jp2195/flowsvc/events"
)

// metrics are flow-events' own series, all under flowsvc_events_. They are
// registered on the metrics mux's private registry, so a test can run
// flow-events more than once in one process.
type metrics struct {
	checkSeconds  *prometheus.HistogramVec
	checkErrors   *prometheus.CounterVec
	lastSuccess   *prometheus.GaugeVec
	published     *prometheus.CounterVec
	duplicates    *prometheus.CounterVec
	publishErrors *prometheus.CounterVec
	storedUntil   prometheus.Gauge
}

func newMetrics() *metrics {
	opts := func(name, help string) prometheus.Opts {
		return prometheus.Opts{Namespace: "flowsvc", Subsystem: "events", Name: name, Help: help}
	}
	m := &metrics{
		checkSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "flowsvc", Subsystem: "events", Name: "check_duration_seconds",
			Help:    "Time one detector's check took, including its ClickHouse queries.",
			Buckets: prometheus.ExponentialBuckets(0.005, 2, 14),
		}, []string{"detector"}),
		checkErrors: prometheus.NewCounterVec(prometheus.CounterOpts(opts("check_errors_total",
			"Detector checks that failed; each is tried again 30s later.")), []string{"detector"}),
		lastSuccess: prometheus.NewGaugeVec(prometheus.GaugeOpts(opts("last_check_success_timestamp_seconds",
			"When each detector last checked without an error. Alert when it falls behind.")), []string{"detector"}),
		published: prometheus.NewCounterVec(prometheus.CounterOpts(opts("published_total",
			"Events stored on FLOW_EVENTS.")), []string{"type"}),
		duplicates: prometheus.NewCounterVec(prometheus.CounterOpts(opts("duplicates_total",
			"Events FLOW_EVENTS already held, from another replica or a retry.")), []string{"type"}),
		publishErrors: prometheus.NewCounterVec(prometheus.CounterOpts(opts("publish_errors_total",
			"Events that could not be published; each is detected and tried again.")), []string{"type"}),
	}
	m.storedUntil = prometheus.NewGauge(prometheus.GaugeOpts(opts("flows_stored_until_timestamp_seconds",
		"Every flow received before this time is in ClickHouse. Nothing after it is judged; alert when it falls behind.")))
	// Every series exists from the start, so a rate over them is never
	// missing for a type or detector that has not happened yet.
	for _, d := range []string{"exporter_silence", "top_talkers", "site_traffic"} {
		m.checkErrors.WithLabelValues(d)
	}
	for _, t := range events.Types {
		m.published.WithLabelValues(string(t))
		m.duplicates.WithLabelValues(string(t))
		m.publishErrors.WithLabelValues(string(t))
	}
	return m
}

func (m *metrics) hooks() events.Hooks {
	return events.Hooks{
		Checked: func(d string, took time.Duration, err error) {
			m.checkSeconds.WithLabelValues(d).Observe(took.Seconds())
			if err != nil {
				m.checkErrors.WithLabelValues(d).Inc()
				return
			}
			m.lastSuccess.WithLabelValues(d).SetToCurrentTime()
		},
		Published: func(t events.Type, dup bool) {
			if dup {
				m.duplicates.WithLabelValues(string(t)).Inc()
				return
			}
			m.published.WithLabelValues(string(t)).Inc()
		},
		Stored:        func(until time.Time) { m.storedUntil.Set(float64(until.UnixMilli()) / 1000) },
		PublishFailed: func(t events.Type) { m.publishErrors.WithLabelValues(string(t)).Inc() },
	}
}

func (m *metrics) collectors() []prometheus.Collector {
	return []prometheus.Collector{m.checkSeconds, m.checkErrors, m.lastSuccess, m.published, m.duplicates, m.publishErrors, m.storedUntil}
}
