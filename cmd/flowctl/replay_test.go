package main

import (
	"bytes"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jp2195/flowsvc/decode"
	"github.com/jp2195/flowsvc/internal/flowgen"
	"github.com/jp2195/flowsvc/internal/pcap"
)

var (
	exporterA = netip.MustParseAddr("192.0.2.10")
	exporterB = netip.MustParseAddr("192.0.2.20")
	collector = netip.MustParseAddrPort("198.51.100.1:2055")
)

// capture writes a pcap of two IPFIX exporters sending to collector:
// each sends its templates, then datagrams of 10 flows every gap. A
// third stream, from A to port 9999, is noise -port must filter out.
// It returns the file and how many flows A sent to 2055.
func capture(t *testing.T, datagrams int, gap time.Duration) (string, int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "capture.pcap")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w, err := pcap.NewWriter(f)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)
	flows := make([]flowgen.Flow, 10)
	for i := range flows {
		flows[i] = flowgen.Flow{
			Src: netip.MustParseAddr("203.0.113.1"), Dst: netip.MustParseAddr("203.0.113.2"),
			SrcPort: uint16(1000 + i), DstPort: 443, Proto: 6, Packets: 1, Bytes: 100,
			Start: t0, End: t0,
		}
	}
	src := map[netip.Addr]*flowgen.Exporter{
		exporterA: {Protocol: flowgen.IPFIX, Domain: 1},
		exporterB: {Protocol: flowgen.IPFIX, Domain: 2},
	}
	write := func(at time.Time, from netip.Addr, to netip.AddrPort, b []byte) {
		if err := w.WriteUDP(at, netip.AddrPortFrom(from, 50000), to, b); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []netip.Addr{exporterA, exporterB} {
		write(t0, a, collector, src[a].Templates(t0))
	}
	sent := 0
	for i := range datagrams {
		at := t0.Add(time.Duration(i+1) * gap)
		for _, a := range []netip.Addr{exporterA, exporterB} {
			for _, dg := range src[a].Data(at, flows, len(flows)) {
				write(at, a, collector, dg)
				if a == exporterA {
					sent += len(flows)
				}
			}
		}
		write(at, exporterA, netip.AddrPortFrom(collector.Addr(), 9999), []byte("not flow export"))
	}
	return path, sent
}

// listener decodes whatever reaches it, as the collector would, with
// every datagram attributed to one exporter.
type listener struct {
	pc        *net.UDPConn
	mu        sync.Mutex
	datagrams int
	flows     int
	missing   int
	errs      int
	done      chan struct{}
}

func listen(t *testing.T) *listener {
	t.Helper()
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	_ = pc.SetReadBuffer(8 << 20)
	l := &listener{pc: pc, done: make(chan struct{})}
	go func() {
		defer close(l.done)
		d := decode.NewDecoder(decode.NewTemplates())
		buf := make([]byte, 65535)
		for {
			n, _, err := pc.ReadFromUDP(buf)
			if err != nil {
				return
			}
			p, err := d.Decode(netip.MustParseAddr("127.0.0.1"), buf[:n])
			l.mu.Lock()
			l.datagrams++
			if err != nil {
				l.errs++
			} else {
				l.flows += len(p.Records)
				l.missing += p.TemplatesMissing
			}
			l.mu.Unlock()
		}
	}()
	t.Cleanup(func() { pc.Close() })
	return l
}

// stop waits for the socket to drain, then closes it.
func (l *listener) stop() {
	time.Sleep(150 * time.Millisecond)
	l.pc.Close()
	<-l.done
}

func TestReplayList(t *testing.T) {
	path, _ := capture(t, 5, 10*time.Millisecond)
	var out bytes.Buffer
	if code := run([]string{"replay", "-pcap", path, "-list"}, &out, &out); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	got := out.String()
	for _, want := range []string{
		"192.0.2.10  2055,9999  11", // the templates, five data datagrams, five of noise
		"192.0.2.20  2055       6",
		"unknown:5,ipfix:6",
		"2026-10-01T08:00:00Z",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("-list output lacks %q:\n%s", want, got)
		}
	}
	out.Reset()
	run([]string{"replay", "-pcap", path, "-list", "-port", "2055"}, &out, &out)
	if strings.Contains(out.String(), "9999") {
		t.Errorf("-port 2055 still lists port 9999:\n%s", out.String())
	}
}

// TestReplayOneExporter replays exporter A to a socket: every one of its
// flows decodes, templates first, and nothing of B's or the noise arrives.
func TestReplayOneExporter(t *testing.T) {
	path, want := capture(t, 20, time.Millisecond)
	l := listen(t)
	var out bytes.Buffer
	code := run([]string{"replay", "-pcap", path, "-target", l.pc.LocalAddr().String(),
		"-exporter", exporterA.String(), "-port", "2055", "-speed", "0"}, &out, &out)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	l.stop()
	if l.datagrams != 21 || l.flows != want || l.missing != 0 || l.errs != 0 {
		t.Errorf("received %d datagrams, %d flows (want 21, %d), %d missing templates, %d errors",
			l.datagrams, l.flows, want, l.missing, l.errs)
	}
	if !strings.Contains(out.String(), "replayed 21 datagrams") {
		t.Errorf("summary: %q", out.String())
	}
}

// TestReplayPaceAndLoop: -speed 1 keeps the capture's spacing, a higher
// speed shortens it, and -loop repeats the whole pass.
func TestReplayPaceAndLoop(t *testing.T) {
	path, _ := capture(t, 4, 100*time.Millisecond) // A's last datagram is 400ms after its first
	for _, tc := range []struct {
		speed, loop string
		min, max    time.Duration
		datagrams   int
	}{
		{"1", "1", 380 * time.Millisecond, 2 * time.Second, 5},
		{"4", "2", 180 * time.Millisecond, time.Second, 10}, // 100ms a pass
		{"0", "3", 0, 300 * time.Millisecond, 15},
	} {
		l := listen(t)
		var out bytes.Buffer
		start := time.Now()
		code := run([]string{"replay", "-pcap", path, "-target", l.pc.LocalAddr().String(),
			"-exporter", exporterA.String(), "-port", "2055", "-speed", tc.speed, "-loop", tc.loop}, &out, &out)
		took := time.Since(start)
		l.stop()
		if code != 0 {
			t.Fatalf("exit %d: %s", code, out.String())
		}
		if tc.speed != "0" && strings.Contains(out.String(), " in 0s") {
			t.Errorf("-speed %s: summary reports no time taken: %q", tc.speed, out.String())
		}
		if took < tc.min || took > tc.max || l.datagrams != tc.datagrams {
			t.Errorf("-speed %s -loop %s: %d datagrams in %v, want %d in %v to %v",
				tc.speed, tc.loop, l.datagrams, took, tc.datagrams, tc.min, tc.max)
		}
	}
}

func TestReplayRefuses(t *testing.T) {
	path, _ := capture(t, 2, time.Millisecond)
	l := listen(t)
	target := l.pc.LocalAddr().String()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-pcap", path, "-target", target}, "holds 2 exporters (192.0.2.10, 192.0.2.20)"},
		{[]string{"-pcap", path, "-target", target, "-exporter", "192.0.2.99"}, "no datagrams from 192.0.2.99"},
		{[]string{"-pcap", path, "-target", target, "-exporter", "192.0.2.20", "-port", "9999"}, "no datagrams from 192.0.2.20 to port 9999"},
		{[]string{"-pcap", path}, "usage"},
		{[]string{"-pcap", path, "-list", "-target", target}, "usage"},
		{[]string{"-target", target}, "usage"},
		{[]string{"-pcap", path, "-target", target, "-speed", "-1"}, "not negative"},
		{[]string{"-pcap", path, "-target", target, "-exporter", "nope"}, "-exporter"},
		{[]string{"-pcap", filepath.Join(t.TempDir(), "missing.pcap"), "-list"}, "no such file"},
	} {
		var out bytes.Buffer
		if code := run(append([]string{"replay"}, tc.args...), &out, &out); code == 0 || !strings.Contains(out.String(), tc.want) {
			t.Errorf("%v: exit %d, %q; want an error containing %q", tc.args, code, out.String(), tc.want)
		}
	}
	l.stop()
	if l.datagrams != 0 {
		t.Errorf("a refused replay sent %d datagrams", l.datagrams)
	}
}
