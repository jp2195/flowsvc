package query

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/jp2195/flowsvc/chtest"
)

func TestParseWindow(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"": time.Hour, "10m": 10 * time.Minute, "90m": 90 * time.Minute, "1h": time.Hour, "24h": 24 * time.Hour,
		"7d": 7 * 24 * time.Hour, "168h": 7 * 24 * time.Hour,
	} {
		if got, err := ParseWindow(in); err != nil || got != want {
			t.Errorf("%q: %s, %v; want %s", in, got, err, want)
		}
	}
	for _, in := range []string{"9m", "8d", "169h", "0h", "01h", "1", "h", "1s", "1.5h", "-1h", "+1h", "1h30m", "1H", " 1h", "99999999h"} {
		if got, err := ParseWindow(in); !IsInvalid(err) {
			t.Errorf("%q: %s, %v; want an InvalidError", in, got, err)
		}
	}
	for _, w := range []time.Duration{time.Minute, 90 * time.Second, MaxWindow + time.Minute} {
		if _, err := checkWindow(w); !IsInvalid(err) {
			t.Errorf("window %s: %v, want an InvalidError", w, err)
		}
	}
}

func TestSeriesGranularity(t *testing.T) {
	for w, want := range map[time.Duration]string{
		10 * time.Minute: "1m", time.Hour: "1m", 200 * time.Minute: "1m", 201 * time.Minute: "5m",
		24 * time.Hour: "15m", 7 * 24 * time.Hour: "1h",
	} {
		if got, _ := seriesGranularity(w); got != want {
			t.Errorf("%s: %s, want %s", w, got, want)
		}
	}
}

// exporterFlow is a raw flow from an exporter, ago before now.
type exporterFlow struct {
	ago         time.Duration
	exporter    string
	flowType    string
	rate        int
	bytes       int
	inIf, outIf int
}

func insertExporterFlows(t *testing.T, l *live, now time.Time, flows ...exporterFlow) {
	t.Helper()
	rows := make([]string, len(flows))
	for i, f := range flows {
		rows[i] = fmt.Sprintf("(toDateTime64('%s', 9, 'UTC'), toIPv6('%s'), '%s', %d, %d, 1, %d, %d)",
			now.Add(-f.ago).Format("2006-01-02 15:04:05.000000000"), f.exporter, f.flowType, f.rate, f.bytes, f.inIf, f.outIf)
	}
	chtest.Exec(t, l.c, "INSERT INTO "+l.db+".ingest (ts, exporter_ip, flow_type, sampling_rate, bytes, packets, in_if, out_if) VALUES "+
		strings.Join(rows, ", "))
}

// TestExportersLive: every exporter with flows in the window, with its name
// and site, its rates over the window, and from the recent raw flows its
// protocols, sampling rates and exact last flow; one silent for longer
// than the recent window keeps the last minute it sent in.
func TestExportersLive(t *testing.T) {
	l := setupLive(t)
	chtest.Exec(t, l.c, "INSERT INTO "+l.db+".ref_devices (exporter_ip, name, site, role, source, generation) VALUES (toIPv6('192.0.2.1'), 'edge1', 'ams1', '', 'manual', 0)")
	chtest.Exec(t, l.c, "SYSTEM RELOAD DICTIONARY "+l.db+".devices_dict")
	now := time.Now().UTC()
	insertExporterFlows(t, l, now,
		exporterFlow{2 * time.Minute, "192.0.2.1", "ipfix", 1000, 1500, 10, 20},
		exporterFlow{2*time.Minute + time.Second, "192.0.2.1", "ipfix", 1000, 1500, 10, 20},
		exporterFlow{3 * time.Minute, "192.0.2.1", "ipfix", 1000, 1000, 10, 20},
		exporterFlow{30 * time.Minute, "192.0.2.1", "ipfix", 512, 1000, 10, 20},
		exporterFlow{30 * time.Minute, "192.0.2.1", "ipfix", 512, 1000, 10, 20},
		// Two protocols, and records with no rate among rated ones.
		exporterFlow{4 * time.Minute, "2001:db8::1", "netflow_v9", 0, 64, 1, 2},
		exporterFlow{5 * time.Minute, "2001:db8::1", "sflow_v5", 4096, 640, 1, 2},
		exporterFlow{6 * time.Minute, "2001:db8::1", "sflow_v5", 2048, 640, 1, 2},
		// Silent: nothing in the recent window.
		exporterFlow{25 * time.Minute, "192.0.2.2", "netflow_v5", 100, 100, 0, 0},
		// Before the window.
		exporterFlow{2 * time.Hour, "192.0.2.3", "ipfix", 1, 100, 0, 0},
	)

	ex, err := l.q.Exporters(context.Background(), ExportersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if ex.To.Sub(ex.From) != time.Hour || ex.To.Before(now) || ex.Now.Sub(ex.RecentFrom) != RecentWindow {
		t.Errorf("window %s..%s, now %s, recent from %s", ex.From, ex.To, ex.Now, ex.RecentFrom)
	}
	secs := ex.Now.Sub(ex.From).Seconds()
	var got []string
	for _, e := range ex.Exporters {
		got = append(got, fmt.Sprintf("%s %q %q %v %v recent=%t flows=%.6g bytes=%.6g",
			e.IP, e.Name, e.Site, e.FlowTypes, e.SamplingRates, e.Recent, e.FlowsPerSecond*secs, e.BytesPerSecond*secs))
	}
	want := []string{
		`192.0.2.1 "edge1" "ams1" [ipfix] [1000] recent=true flows=5 bytes=6000`,
		`192.0.2.2 "" "" [] [] recent=false flows=1 bytes=100`,
		`2001:db8::1 "" "" [netflow_v9 sflow_v5] [0 2048 4096] recent=true flows=3 bytes=1344`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("exporters:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(ex.Exporters) == 3 {
		// The recent window gives the last flow to the nanosecond; the
		// rollup only its minute.
		if want := now.Add(-2 * time.Minute); !ex.Exporters[0].LastSeen.Equal(want) {
			t.Errorf("last seen %s, want %s", ex.Exporters[0].LastSeen, want)
		}
		if want := now.Add(-25 * time.Minute).Truncate(time.Minute); !ex.Exporters[1].LastSeen.Equal(want) {
			t.Errorf("silent exporter's last seen %s, want %s", ex.Exporters[1].LastSeen, want)
		}
	}

	// A longer window reaches the older exporter.
	if three, err := l.q.Exporters(context.Background(), ExportersRequest{Window: 3 * time.Hour}); err != nil || len(three.Exporters) != 4 {
		t.Errorf("3h window: %+v, %v", three, err)
	}
	empty := setupLive(t)
	if none, err := empty.q.Exporters(context.Background(), ExportersRequest{}); err != nil || none.Exporters == nil || len(none.Exporters) != 0 {
		t.Errorf("no traffic: %+v, %v", none, err)
	}
	if _, err := l.q.Exporters(context.Background(), ExportersRequest{Window: time.Minute}); !IsInvalid(err) {
		t.Errorf("a minute's window: %v, want an InvalidError", err)
	}

	// One exporter, IPv4-mapped or not: the same row and its series.
	for _, addr := range []string{"192.0.2.1", "::ffff:192.0.2.1"} {
		d, err := l.q.Exporter(context.Background(), ExporterRequest{Exporter: netip.MustParseAddr(addr)})
		if err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
		if d.Exporter.IP.String() != "192.0.2.1" || d.Exporter.Name != "edge1" || d.Granularity != "1m" ||
			len(d.Timestamps) != 59 || len(d.FlowsPerSecond) != 59 || !d.Timestamps[0].Equal(d.From) {
			t.Errorf("%s: %+v", addr, d)
			continue
		}
		if total := sum(d.FlowsPerSecond) * 60; math.Abs(total-5) > 1e-9 {
			t.Errorf("%s: the series adds up to %g flows, want 5", addr, total)
		}
	}
	// A day, in 15-minute buckets aligned outward to cover it, without the
	// one still filling.
	d, err := l.q.Exporter(context.Background(), ExporterRequest{Exporter: netip.MustParseAddr("2001:db8::1"), Window: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	counted := 0.0
	for _, ago := range []time.Duration{4 * time.Minute, 5 * time.Minute, 6 * time.Minute} {
		if now.Add(-ago).Before(d.Now.Truncate(15 * time.Minute)) {
			counted++
		}
	}
	if d.Granularity != "15m" || len(d.FlowsPerSecond) < 95 || len(d.FlowsPerSecond) > 96 || d.Timestamps[0].After(d.From) ||
		d.Timestamps[len(d.Timestamps)-1].Add(15*time.Minute).After(d.Now) || sum(d.FlowsPerSecond)*900 != counted {
		t.Errorf("a day's window: %v, want %g flows", d.FlowsPerSecond, counted)
	}
	if _, err := l.q.Exporter(context.Background(), ExporterRequest{Exporter: netip.MustParseAddr("192.0.2.3")}); !errors.Is(err, ErrNotFound) {
		t.Errorf("an exporter outside the window: %v, want ErrNotFound", err)
	}
	if _, err := l.q.Exporter(context.Background(), ExporterRequest{}); !IsInvalid(err) {
		t.Errorf("no address: %v, want an InvalidError", err)
	}
}

// TestExporterInterfacesLive: each interface seen in or out, with its
// average and 95th-percentile rates over the window's minutes (minutes
// with no flows counting as zero) and its reference data.
func TestExporterInterfacesLive(t *testing.T) {
	l := setupLive(t)
	chtest.Exec(t, l.c, "INSERT INTO "+l.db+".ref_interfaces (exporter_ip, if_index, name, description, speed_bps, source, generation) "+
		"VALUES (toIPv6('192.0.2.1'), 10, 'xe-0/0/0', 'transit AS64511', 10000000000, 'manual', 0)")
	chtest.Exec(t, l.c, "SYSTEM RELOAD DICTIONARY "+l.db+".interfaces_dict")
	now := time.Now().UTC()
	// Five minutes of 100..500 bytes in on 10 and out on 20; two on 30,
	// whose 95th percentile is therefore 0; an unknown interface (0).
	var flows []exporterFlow
	for i := range 5 {
		flows = append(flows, exporterFlow{time.Duration(5*i+2) * time.Minute, "192.0.2.1", "ipfix", 1, 100 * (i + 1), 10, 20})
	}
	flows = append(flows,
		exporterFlow{3 * time.Minute, "192.0.2.1", "ipfix", 1, 7000, 30, 0},
		exporterFlow{8 * time.Minute, "192.0.2.1", "ipfix", 1, 7000, 30, 0},
		exporterFlow{4 * time.Minute, "2001:db8::1", "ipfix", 1, 99, 10, 20}, // another exporter
	)
	insertExporterFlows(t, l, now, flows...)

	ifs, err := l.q.ExporterInterfaces(context.Background(), InterfacesRequest{Exporter: netip.MustParseAddr("192.0.2.1")})
	if err != nil {
		t.Fatal(err)
	}
	secs := ifs.Now.Sub(ifs.From).Seconds()
	var got []string
	for _, f := range ifs.Interfaces {
		got = append(got, fmt.Sprintf("%d %q %q %d in=%.6g out=%.6g p95=%.6g/%.6g", f.IfIndex, f.Name, f.Description, f.SpeedBps,
			f.InBps*secs/8, f.OutBps*secs/8, f.InP95*60/8, f.OutP95*60/8))
	}
	want := []string{
		`30 "" "" 0 in=14000 out=0 p95=0/0`,
		`10 "xe-0/0/0" "transit AS64511" 10000000000 in=1500 out=0 p95=200/0`,
		`20 "" "" 0 in=0 out=1500 p95=0/200`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("interfaces:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Over ten minutes the 95th percentile is the busiest minute.
	ten, err := l.q.ExporterInterfaces(context.Background(), InterfacesRequest{Exporter: netip.MustParseAddr("192.0.2.1"), Window: 10 * time.Minute})
	if err != nil || len(ten.Interfaces) != 3 || ten.Interfaces[0].IfIndex != 30 || ten.Interfaces[0].InP95*60/8 != 7000 ||
		ten.Interfaces[1].InP95*60/8 != 200 {
		t.Errorf("10m window: %+v, %v", ten, err)
	}
	if _, err := l.q.ExporterInterfaces(context.Background(), InterfacesRequest{Exporter: netip.MustParseAddr("198.51.100.77")}); !errors.Is(err, ErrNotFound) {
		t.Errorf("an exporter with no flows: %v, want ErrNotFound", err)
	}
	// Seen, but on no interface: found, and nothing to list.
	insertExporterFlows(t, l, now, exporterFlow{time.Minute, "192.0.2.9", "netflow_v5", 1, 1, 0, 0})
	if none, err := l.q.ExporterInterfaces(context.Background(), InterfacesRequest{Exporter: netip.MustParseAddr("192.0.2.9")}); err != nil ||
		none.Interfaces == nil || len(none.Interfaces) != 0 {
		t.Errorf("no interfaces: %+v, %v", none, err)
	}
	if _, err := l.q.ExporterInterfaces(context.Background(), InterfacesRequest{Exporter: netip.MustParseAddr("192.0.2.1"), Window: 8 * 24 * time.Hour}); !IsInvalid(err) {
		t.Errorf("an 8-day window: %v, want an InvalidError", err)
	}
}
