package query

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jp2195/flowsvc/chtest"
)

// TestCoverageLive: with one prefix, one device and one interface named,
// coverage counts the bytes with a site on each side, the exporters and
// interfaces that are named, and the busiest blocks with no site.
func TestCoverageLive(t *testing.T) {
	l := setupLive(t)
	for _, s := range []string{
		"INSERT INTO " + l.db + ".ref_prefixes (prefix, site, role, source, generation) VALUES ('198.51.100.0/25', 'ams1', '', 'manual', 0)",
		"INSERT INTO " + l.db + ".ref_devices (exporter_ip, name, site, role, source, generation) VALUES (toIPv6('192.0.2.1'), 'edge1', 'ams1', '', 'manual', 0)",
		"INSERT INTO " + l.db + ".ref_interfaces (exporter_ip, if_index, name, description, speed_bps, source, generation) VALUES (toIPv6('192.0.2.1'), 10, 'xe-0/0/0', '', 0, 'manual', 0)",
	} {
		chtest.Exec(t, l.c, s)
	}
	for _, d := range []string{"prefixes_dict", "devices_dict", "interfaces_dict"} {
		chtest.Exec(t, l.c, "SYSTEM RELOAD DICTIONARY "+l.db+"."+d)
	}
	at := time.Now().UTC().Add(-10 * time.Minute).Format("2006-01-02 15:04:05")
	flow := func(exporter, src, dst string, in, out, bytes int) string {
		return fmt.Sprintf("(toDateTime64('%s', 9, 'UTC'), toIPv6('%s'), 'ipfix', %d, 1, toIPv6('%s'), toIPv6('%s'), %d, %d)",
			at, exporter, bytes, src, dst, in, out)
	}
	chtest.Exec(t, l.c, "INSERT INTO "+l.db+".ingest (ts, exporter_ip, flow_type, bytes, packets, src_addr, dst_addr, in_if, out_if) VALUES "+
		strings.Join([]string{
			flow("192.0.2.1", "198.51.100.1", "203.0.113.5", 10, 20, 1000),  // site → none
			flow("192.0.2.1", "198.51.100.9", "203.0.113.200", 10, 20, 400), // site → none, same /24
			flow("192.0.2.2", "2001:db8:77::1", "198.51.100.2", 10, 0, 300), // none → site
		}, ", "))

	c, err := l.q.Coverage(context.Background(), CoverageRequest{})
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("bytes %d src %d dst %d; exporters %d/%d; interfaces %d/%d",
		c.Bytes, c.SrcSiteKnown, c.DstSiteKnown, c.ExportersNamed, c.ExportersSeen, c.InterfacesNamed, c.InterfacesSeen)
	if want := "bytes 1700 src 1400 dst 300; exporters 1/2; interfaces 1/3"; got != want {
		t.Errorf("coverage: %s, want %s", got, want)
	}
	var blocks []string
	for _, b := range c.Blocks {
		blocks = append(blocks, fmt.Sprintf("%s=%d", b.Prefix, b.Bytes))
	}
	if got, want := strings.Join(blocks, " "), "203.0.113.0/24=1400 2001:db8:77::/48=300"; got != want {
		t.Errorf("unmatched: %s, want %s", got, want)
	}
	if !c.To.After(time.Now()) || c.To.Sub(c.From) != 24*time.Hour || c.UnmatchedTo.Sub(c.UnmatchedFrom) != time.Hour {
		t.Errorf("windows %s..%s, unmatched %s..%s", c.From, c.To, c.UnmatchedFrom, c.UnmatchedTo)
	}
	if one, _ := l.q.Coverage(context.Background(), CoverageRequest{Unmatched: 1}); len(one.Blocks) != 1 {
		t.Errorf("unmatched 1 returned %d", len(one.Blocks))
	}
	// An hour of nothing: zeros, not an error.
	empty := setupLive(t)
	if c, err := empty.q.Coverage(context.Background(), CoverageRequest{Hours: 1}); err != nil || c.Bytes != 0 || c.Blocks == nil || len(c.Blocks) != 0 {
		t.Errorf("no traffic: %+v, %v", c, err)
	}
	for _, r := range []CoverageRequest{{Hours: -1}, {Hours: MaxCoverageHours + 1}, {Unmatched: MaxUnmatched + 1}} {
		if _, err := l.q.Coverage(context.Background(), r); !IsInvalid(err) {
			t.Errorf("%+v: %v, want an InvalidError", r, err)
		}
	}
}
