package query

import (
	"context"
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	"github.com/jp2195/flowsvc/chtest"
)

// TestFlowsReportedTwiceAreCountedOnce: an exporter that meters a flow both
// entering and leaving reports it twice, and one that meters it on one side
// reports it once. Every total counts each flow once.
func TestFlowsReportedTwiceAreCountedOnce(t *testing.T) {
	l := setupLive(t)
	at := l.base.Add(time.Minute).Format("2006-01-02 15:04:05")
	chtest.Exec(t, l.c, "INSERT INTO "+l.db+".ingest (ts, exporter_ip, flow_type, bytes, packets, src_addr, dst_addr, in_if, out_if, flow_direction) "+
		"SELECT toDateTime64('"+at+"', 9, 'UTC'), toIPv6(e), 'ipfix', b, 1, toIPv6('198.51.100.1'), toIPv6('203.0.113.1'), i, o, d "+
		"FROM values('e String, b UInt64, i UInt32, o UInt32, d UInt8', "+
		// 192.0.2.1 meters interfaces 10 and 20 both ways: 1000 bytes in by
		// 10 and out by 20, and 200 back, each reported twice.
		"('192.0.2.1', 1000, 10, 20, 0), ('192.0.2.1', 1000, 10, 20, 1), "+
		"('192.0.2.1', 200, 20, 10, 0), ('192.0.2.1', 200, 20, 10, 1), "+
		// Interface 30 is not metered on ingress, so what came in by it is
		// reported only as it leaves; so is what the router sent itself.
		"('192.0.2.1', 40, 30, 20, 1), ('192.0.2.1', 5, 0, 20, 1), "+
		// 192.0.2.2 meters its interface 10 on egress alone.
		"('192.0.2.2', 7000, 11, 10, 1))")

	tr := TimeRange{From: l.base, To: l.base.Add(time.Hour)}
	for _, gran := range []string{"10s", "1m", "1h"} {
		ts := l.run(t, TimeseriesRequest{TimeRange: tr, Granularity: gran, Dimensions: []string{"exporter_ip"}})
		if got, want := totals(ts), "[192.0.2.2]=7000 [192.0.2.1]=1245"; got != want {
			t.Errorf("by exporter at %s, from %s: %s, want %s", gran, ts.Source, got, want)
		}
	}
	// What left by interface 20: once each, whichever way it was reported.
	f := Filter{And: []Filter{cond("exporter_ip", OpIn, "192.0.2.1"), cond("out_if", OpIn, 20)}}
	if got := totals(l.run(t, TimeseriesRequest{TimeRange: tr, Granularity: "1m", Filter: &f})); got != "[]=1045" {
		t.Errorf("out of interface 20: %s, want []=1045", got)
	}
	top, err := l.q.TopN(context.Background(), TopNRequest{TimeRange: tr, Metric: MetricFlows, Dimensions: []string{"exporter_ip"}})
	if err != nil {
		t.Fatal(err)
	}
	if top.Total != 5 {
		t.Errorf("top-N counts %g flows, want 5", top.Total)
	}

	// Asked about directions, a query shows every record.
	if got, want := totals(l.run(t, TimeseriesRequest{TimeRange: tr, Granularity: "1m", Dimensions: []string{"flow_direction"}})),
		"[1]=8245 [0]=1200"; got != want {
		t.Errorf("by direction: %s, want %s", got, want)
	}
	f = Filter{Or: []Filter{{And: []Filter{cond("flow_direction", OpIn, 1)}}}}
	if got := totals(l.run(t, TimeseriesRequest{TimeRange: tr, Granularity: "10s", Filter: &f})); got != "[]=8245" {
		t.Errorf("egress records: %s, want []=8245", got)
	}

	// An exporter's rates: every record it sent, and its traffic once.
	ex, err := l.q.Exporter(context.Background(), ExporterRequest{Exporter: netip.MustParseAddr("192.0.2.1"), Window: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	secs := ex.Now.Sub(ex.From).Seconds()
	flows, step := 0.0, ex.Timestamps[1].Sub(ex.Timestamps[0]).Seconds()
	for _, v := range ex.FlowsPerSecond {
		flows += v * step
	}
	near := func(a, b float64) bool { return a-b < 1e-6 && b-a < 1e-6 }
	if !near(ex.Exporter.FlowsPerSecond*secs, 6) || !near(ex.Exporter.BytesPerSecond*secs, 1245) || !near(flows, 6) {
		t.Errorf("exporter: %g flows, %g bytes, series of %g flows; want 6, 1245, 6",
			ex.Exporter.FlowsPerSecond*secs, ex.Exporter.BytesPerSecond*secs, flows)
	}
	cov, err := l.q.Coverage(context.Background(), CoverageRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if cov.Bytes != 8245 {
		t.Errorf("coverage of %d bytes, want 8245", cov.Bytes)
	}
}

func TestFilterUses(t *testing.T) {
	var none *Filter
	nested := Filter{And: []Filter{{Or: []Filter{{Dimension: "proto", Op: OpIn, Values: []json.RawMessage{json.RawMessage("6")}}}}}}
	if none.uses("proto") || !nested.uses("proto") || nested.uses("src_as") {
		t.Error("uses does not find a condition's dimension")
	}
}
