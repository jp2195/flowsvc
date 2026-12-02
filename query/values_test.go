package query

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jp2195/flowsvc/chtest"
)

func valuesOf(v *Values) string {
	var out []string
	for _, x := range v.Values {
		s := fmt.Sprint(x.Value)
		if x.Label != "" {
			s += " (" + x.Label + ")"
		}
		out = append(out, fmt.Sprintf("%s=%d", s, x.Bytes))
	}
	return strings.Join(out, " ")
}

func TestValuesLive(t *testing.T) {
	l := setupLive(t)
	chtest.Exec(t, l.c, "INSERT INTO "+l.db+".ref_prefixes (prefix, site, role, source, generation) VALUES ('198.51.100.0/25', 'Ams1', '', 'manual', 0)")
	chtest.Exec(t, l.c, "INSERT INTO "+l.db+".ref_devices (exporter_ip, name, site, role, source, generation) VALUES (toIPv6('192.0.2.1'), 'edge1-ams1', '', '', 'manual', 0)")
	for _, d := range []string{"prefixes_dict", "devices_dict"} {
		chtest.Exec(t, l.c, "SYSTEM RELOAD DICTIONARY "+l.db+"."+d)
	}
	// testFlows from ten minutes ago, all inside both windows: the one an
	// hour after the others moves to four minutes after.
	l.base = time.Now().UTC().Add(-10 * time.Minute)
	recent := append([]flow(nil), testFlows...)
	for i := range recent {
		if recent[i].at > 5*time.Minute {
			recent[i].at = 4 * time.Minute
		}
	}
	// And one whose bytes rank it second though its values sort last, so
	// ordering by value cannot pass for ordering by bytes.
	recent = append(recent, flow{at: time.Minute, src: "198.51.100.50", dst: "203.0.113.1", srcAS: 64499, dstAS: 64511,
		srcPort: 5000, bytes: 2500, packets: 1})
	l.insert(t, recent...)

	for _, c := range []struct {
		dim, q string
		limit  int
		source Source
		want   string
	}{
		{"src_as", "", 0, SourceRollup1h, "64496=3000 64499=2500 64497=500 64498=10"},
		{"src_as", "6449", 2, SourceRollup1h, "64496=3000 64499=2500"},
		{"src_as", "64497", 0, SourceRollup1h, "64497=500"},
		{"src_as", "4", 0, SourceRollup1h, ""}, // a prefix, not any part
		{"exporter_ip", "192.0", 0, SourceRollup1h, "192.0.2.1 (edge1-ams1)=6010"},
		{"exporter_ip", "EDGE1", 0, SourceRollup1h, "192.0.2.1 (edge1-ams1)=6010"},
		{"src_site", "ams", 0, SourceRollup1h, "Ams1=6000"}, // .1, .2, .9 and .50 are all in the /25
		{"src_addr", "198.51.100.", 0, SourceRaw, "198.51.100.50=2500 198.51.100.1=2000 198.51.100.2=1000 198.51.100.9=500"},
		{"src_addr", "2001:db8", 0, SourceRaw, "2001:db8::1=10"},
		{"src_port", "1", 0, SourceRaw, "1000=2000"},
		{"flow_type", "IPF", 0, SourceRaw, "ipfix=6010"},
		{"src_site", "x') OR 1=1 --", 0, SourceRollup1h, ""},
	} {
		v, err := l.q.Values(context.Background(), ValuesRequest{Dimension: c.dim, Q: c.q, Limit: c.limit})
		if err != nil {
			t.Errorf("%s %q: %v", c.dim, c.q, err)
			continue
		}
		if got := valuesOf(v); got != c.want || v.Source != c.source {
			t.Errorf("%s %q: %s from %s, want %s from %s", c.dim, c.q, got, v.Source, c.want, c.source)
		}
	}
	for _, r := range []ValuesRequest{{Dimension: "src_mac"}, {Dimension: "src_as", Limit: MaxValues + 1}, {Dimension: "src_as", Q: strings.Repeat("1", 101)}} {
		if _, err := l.q.Values(context.Background(), r); !IsInvalid(err) {
			t.Errorf("%+v: %v, want an InvalidError", r, err)
		}
	}
}
