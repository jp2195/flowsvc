package main

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/jp2195/flowsvc/collector"
	"github.com/jp2195/flowsvc/decode"
	"github.com/jp2195/flowsvc/mapping"
	"github.com/jp2195/flowsvc/sink"
)

// metrics is every flowsvc_collector_ series. Counters are read from the
// collector's own atomics at scrape time, so the hot path pays nothing for
// them; the two histograms are observed as batches go out and come back.
type metrics struct {
	batchRecords   prometheus.Histogram
	publishSeconds prometheus.Histogram
	src            *sources
}

// sources is what a scrape reads from.
type sources struct {
	collector *collector.Collector
	registry  *collector.Registry
	templates *decode.Templates
	sampling  *mapping.Sampling
	publisher *sink.Publisher
	sockets   []*collector.Socket
}

func newMetrics() *metrics {
	return &metrics{
		batchRecords: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: "flowsvc", Subsystem: "collector", Name: "batch_records",
			Help:    "Records per FlowBatch published.",
			Buckets: prometheus.ExponentialBuckets(1, 2, 11), // 1 to 1024
		}),
		publishSeconds: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: "flowsvc", Subsystem: "collector", Name: "publish_ack_seconds",
			Help:    "Time from publishing a batch to JetStream's ack.",
			Buckets: prometheus.ExponentialBuckets(0.0005, 2, 14), // 0.5ms to ~4s
		}),
	}
}

func desc(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc("flowsvc_collector_"+name, help, labels, nil)
}

var (
	dDatagrams    = desc("datagrams_total", "Datagrams accepted for decoding.")
	dFlows        = desc("flows_total", "Flow records decoded and batched.")
	dBatches      = desc("batches_total", "FlowBatches published.")
	dDropped      = desc("dropped_datagrams_total", "Datagrams dropped, by reason.", "reason")
	dDroppedFlows = desc("dropped_flows_total", "Flow records dropped with their batch, by reason. ack_failed: JetStream did not confirm the batch, and may or may not have it.", "reason")
	dDecodeErrs   = desc("decode_errors_total", "Datagrams that did not decode, by the protocol that rejected them.", "protocol")
	dFlags        = desc("parse_flags_total", "Flow records stored with each parse flag.", "flag")
	dTplRejected  = desc("templates_rejected_total", "Templates not kept because a limit on the template store was reached. Their exporters' flows do not decode.")
	dRateRejected = desc("sampling_rates_rejected_total", "Sampling rates not kept because a limit on them was reached. Flows that need one are stored unscaled.")
	dOpenLimit    = desc("open_batch_limit_flushes_total", "Times a pipeline reached its open-batch bound and flushed early.")
	dUntracked    = desc("untracked_datagrams_total", "Datagrams from sources the exporter registry had no room for.")
	dTemplates    = desc("templates", "NetFlow v9 and IPFIX templates held.")
	dRates        = desc("sampling_rates_learned", "Sampling rates learned from options records.")
	dPending      = desc("publish_pending", "Batches awaiting their JetStream ack.")
	dPubFailed    = desc("publish_failed_total", "Batches that got an error or no ack in time.")
	dPubDup       = desc("publish_duplicates_total", "Batches JetStream had already stored.")

	dSockPackets = desc("socket_packets_total", "Datagrams read, per listener.", "listener")
	dSockTrunc   = desc("socket_truncated_total", "Datagrams larger than the read buffer, dropped, per listener.", "listener")
	dSockDrops   = desc("kernel_drops_total", "Datagrams the kernel dropped on a full receive queue, per listener (Linux).", "listener")
	dRecvBuf     = desc("socket_recv_buffer_bytes", "SO_RCVBUF the kernel granted, as it reports it, per listener.", "listener")

	dExpPackets  = desc("exporter_packets_total", "Datagrams per exporter.", "exporter")
	dExpFlows    = desc("exporter_flows_total", "Flow records per exporter.", "exporter")
	dExpErrors   = desc("exporter_decode_errors_total", "Decode errors per exporter.", "exporter")
	dExpMissing  = desc("template_missing_total", "Data sets skipped for want of their template, per exporter.", "exporter")
	dExpLastSeen = desc("exporter_last_seen_timestamp_seconds", "When each exporter was last heard from.", "exporter")
	dExpRate     = desc("exporter_sampling_rate", "Sampling rate of each exporter's latest record (0: unknown).", "exporter")
)

func (s *sources) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{
		dDatagrams, dFlows, dBatches, dDropped, dDroppedFlows, dDecodeErrs, dFlags, dTplRejected, dRateRejected, dOpenLimit, dUntracked,
		dTemplates, dRates, dPending, dPubFailed, dPubDup,
		dSockPackets, dSockTrunc, dSockDrops, dRecvBuf,
		dExpPackets, dExpFlows, dExpErrors, dExpMissing, dExpLastSeen, dExpRate,
	} {
		ch <- d
	}
}

func (s *sources) Collect(ch chan<- prometheus.Metric) {
	counter := func(d *prometheus.Desc, v uint64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.CounterValue, float64(v), labels...)
	}
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}

	st := s.collector.Stats()
	counter(dDatagrams, st.Datagrams)
	counter(dFlows, st.Flows)
	counter(dBatches, st.Batches)
	counter(dDropped, st.NotAllowed, collector.DropNotAllowed)
	counter(dDropped, st.DecodeErrors, collector.DropDecodeError)
	counter(dDroppedFlows, st.BackpressureFlows, collector.DropPublishBackpressure)
	counter(dDroppedFlows, st.PublishErrorFlows, collector.DropPublishError)
	for p, n := range st.DecodeErrorsBy {
		counter(dDecodeErrs, n, p.String())
	}
	for f, n := range st.ParseFlags {
		counter(dFlags, n, f)
	}
	counter(dTplRejected, st.TemplatesRejected)
	counter(dRateRejected, st.SamplingRatesRejected)
	counter(dOpenLimit, st.OpenLimitFlushes)
	counter(dUntracked, s.registry.Untracked())
	gauge(dTemplates, float64(s.templates.Len()))
	gauge(dRates, float64(s.sampling.Len()))
	ps := s.publisher.Stats()
	gauge(dPending, float64(s.publisher.Pending()))
	counter(dDroppedFlows, ps.FailedFlows, collector.DropAckFailed)
	counter(dPubFailed, ps.Failed)
	counter(dPubDup, ps.Duplicates)

	type sockTotals struct {
		packets, trunc, drops uint64
		recvBuf               int
		dropsOK               bool
	}
	per := map[string]*sockTotals{}
	for _, sk := range s.sockets {
		l := sk.LocalAddr().String()
		t := per[l]
		if t == nil {
			t = &sockTotals{}
			per[l] = t
		}
		ss := sk.Stats()
		t.packets += ss.Packets
		t.trunc += ss.Truncated
		t.drops += ss.KernelDrops
		t.dropsOK = ss.KernelDropsSupported
		t.recvBuf = sk.RecvBuffer()
	}
	for l, t := range per {
		counter(dSockPackets, t.packets, l)
		counter(dSockTrunc, t.trunc, l)
		if t.dropsOK {
			counter(dSockDrops, t.drops, l)
		}
		gauge(dRecvBuf, float64(t.recvBuf), l)
	}

	for _, e := range s.registry.Snapshot(nil) {
		a := e.Addr.String()
		counter(dExpPackets, e.Packets, a)
		counter(dExpFlows, e.Flows, a)
		counter(dExpErrors, e.DecodeErrors, a)
		counter(dExpMissing, e.TemplatesMissing, a)
		gauge(dExpLastSeen, float64(e.LastSeen.UnixNano())/1e9, a)
		gauge(dExpRate, float64(e.SamplingRate), a)
	}
}

func (m *metrics) collectors(s *sources) []prometheus.Collector {
	m.src = s
	return []prometheus.Collector{m.batchRecords, m.publishSeconds, s}
}
