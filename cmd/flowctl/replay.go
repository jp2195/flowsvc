package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/jp2195/flowsvc/decode"
	"github.com/jp2195/flowsvc/internal/pcap"
)

const replayFlags = "-pcap FILE (-list | -target HOST:PORT) [-exporter ADDR] [-port N] [-speed X] [-loop N]"

var errReplayUsage = errors.New("usage: flowctl replay " + replayFlags)

type replayConfig struct {
	file     string
	target   string
	list     bool
	exporter netip.Addr
	port     uint16
	speed    float64
	loops    int
}

// cmdReplay implements `flowctl replay`: send one exporter's flow
// datagrams from a packet capture (tcpdump -w, or Wireshark's pcapng) to
// a collector, at the capture's own pace or faster.
//
// One exporter per run, because the collector keeps templates by source
// address and every datagram replayed comes from this host: two exporters
// replayed together would overwrite each other's templates. -list shows
// what a capture holds.
func cmdReplay(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var c replayConfig
	var exporter string
	var port uint
	fs.StringVar(&c.file, "pcap", "", "capture file, libpcap or pcapng")
	fs.StringVar(&c.target, "target", "", "collector address, host:port")
	fs.BoolVar(&c.list, "list", false, "list the capture's exporters and exit")
	fs.StringVar(&exporter, "exporter", "", "the exporter to replay, by source address; needed when the capture holds several")
	fs.UintVar(&port, "port", 0, "replay only datagrams sent to this UDP port; 0 for any")
	fs.Float64Var(&c.speed, "speed", 1, "pace relative to the capture: 2 is twice as fast; 0 sends as fast as possible")
	fs.IntVar(&c.loops, "loop", 1, "times to replay the capture; 0 repeats until interrupted")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || c.file == "" || c.list == (c.target != "") {
		return errReplayUsage
	}
	if exporter != "" {
		a, err := netip.ParseAddr(exporter)
		if err != nil {
			return fmt.Errorf("replay: -exporter: %w", err)
		}
		c.exporter = a.Unmap()
	}
	if port > 0xffff || c.speed < 0 || c.loops < 0 {
		return errors.New("replay: -port must be a UDP port, -speed and -loop not negative")
	}
	c.port = uint16(port)

	sum, err := summarize(c.file, c.port)
	if err != nil {
		return err
	}
	if c.list {
		sum.write(stdout)
		return nil
	}
	if !c.exporter.IsValid() {
		switch len(sum.exporters) {
		case 0:
			return fmt.Errorf("replay: %s holds no UDP datagrams%s", c.file, sum.portNote(c.port))
		case 1:
			for a := range sum.exporters {
				c.exporter = a
			}
		default:
			return fmt.Errorf("replay: %s holds %d exporters (%s); the collector keeps templates per source address, "+
				"so replay one at a time with -exporter (flowctl replay -pcap %s -list shows them)",
				c.file, len(sum.exporters), strings.Join(sum.addrs(), ", "), c.file)
		}
	} else if sum.exporters[c.exporter] == nil {
		return fmt.Errorf("replay: %s holds no datagrams from %s%s", c.file, c.exporter, sum.portNote(c.port))
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	st, err := replay(ctx, c)
	fmt.Fprintf(stdout, "replayed %d datagrams (%d bytes) from %s to %s in %s, %d pass(es)\n",
		st.datagrams, st.bytes, c.exporter, c.target, st.elapsed.Round(time.Millisecond), st.passes)
	if note := sum.skipped(); note != "" {
		fmt.Fprintln(stdout, note)
	}
	return err
}

// exporterSummary is what a capture holds from one source address.
type exporterSummary struct {
	ports       map[uint16]bool
	protocols   map[decode.Protocol]int
	datagrams   int
	bytes       int
	first, last time.Time
}

type captureSummary struct {
	exporters map[netip.Addr]*exporterSummary
	stats     pcap.Stats
	pending   int
}

// summarize reads the whole capture once, so a run fails on a bad file or
// a wrong -exporter before it sends anything.
func summarize(file string, port uint16) (*captureSummary, error) {
	s := &captureSummary{exporters: map[netip.Addr]*exporterSummary{}}
	d, err := eachDatagram(file, func(dg pcap.Datagram) error {
		if port != 0 && dg.Dst.Port() != port {
			return nil
		}
		a := dg.Src.Addr().Unmap()
		e := s.exporters[a]
		if e == nil {
			e = &exporterSummary{ports: map[uint16]bool{}, protocols: map[decode.Protocol]int{}, first: dg.Time}
			s.exporters[a] = e
		}
		e.ports[dg.Dst.Port()] = true
		e.protocols[decode.Detect(dg.Payload)]++
		e.datagrams++
		e.bytes += len(dg.Payload)
		e.last = dg.Time
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.stats, s.pending = d.Stats(), d.Pending()
	return s, nil
}

// eachDatagram calls f with every UDP datagram in file, in capture order.
func eachDatagram(file string, f func(pcap.Datagram) error) (*pcap.Decoder, error) {
	fh, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("replay: %w", err)
	}
	defer fh.Close()
	r, err := pcap.NewReader(fh)
	if err != nil {
		return nil, fmt.Errorf("replay: %s: %w", file, err)
	}
	d := pcap.NewDecoder()
	for {
		p, err := r.Next()
		if errors.Is(err, io.EOF) {
			return d, nil
		}
		if err != nil {
			return d, fmt.Errorf("replay: %s: %w", file, err)
		}
		if dg, ok := d.Decode(p); ok {
			if err := f(dg); err != nil {
				return d, err
			}
		}
	}
}

func (s *captureSummary) addrs() []string {
	var out []string
	for _, a := range slices.SortedFunc(maps.Keys(s.exporters), netip.Addr.Compare) {
		out = append(out, a.String())
	}
	return out
}

func (s *captureSummary) portNote(port uint16) string {
	if port == 0 {
		return ""
	}
	return fmt.Sprintf(" to port %d", port)
}

func (s *captureSummary) write(w io.Writer) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "EXPORTER\tPORTS\tDATAGRAMS\tBYTES\tPROTOCOLS\tFIRST\tLAST")
	for _, a := range slices.SortedFunc(maps.Keys(s.exporters), netip.Addr.Compare) {
		e := s.exporters[a]
		var ports, protos []string
		for _, p := range slices.Sorted(maps.Keys(e.ports)) {
			ports = append(ports, fmt.Sprint(p))
		}
		for _, p := range slices.Sorted(maps.Keys(e.protocols)) {
			protos = append(protos, fmt.Sprintf("%s:%d", p, e.protocols[p]))
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\t%s\n", a, strings.Join(ports, ","), e.datagrams, e.bytes,
			strings.Join(protos, ","), stamp(e.first), stamp(e.last))
	}
	_ = tw.Flush()
	if note := s.skipped(); note != "" {
		fmt.Fprintln(w, note)
	}
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// skipped says what the capture held that is not replayed, if anything.
func (s *captureSummary) skipped() string {
	st := s.stats
	var parts []string
	for _, p := range []struct {
		n    uint64
		what string
	}{
		{st.NotUDP, "not UDP"}, {st.Truncated, "truncated by the snap length"}, {st.Malformed, "malformed"},
		{st.UnknownLink, "on an unknown link type"}, {st.FragmentsLost, "fragmented datagrams lost"},
		{uint64(s.pending), "fragmented datagrams incomplete"},
	} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.what))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("skipped from %d packets: %s", st.Packets, strings.Join(parts, ", "))
}

type replayStats struct {
	datagrams, bytes uint64
	passes           int
	elapsed          time.Duration
}

// errStop ends a pass early when ctx is done.
var errStop = errors.New("stop")

// replay sends c.exporter's datagrams, c.loops times, pacing each pass by
// the capture's timestamps divided by c.speed.
func replay(ctx context.Context, c replayConfig) (st replayStats, err error) {
	conn, err := net.Dial("udp", c.target)
	if err != nil {
		return st, fmt.Errorf("replay: %w", err)
	}
	defer conn.Close()
	start := time.Now()
	defer func() { st.elapsed = time.Since(start) }() // st is the named result, so this reaches the caller
	timer := time.NewTimer(0)
	defer timer.Stop()
	for c.loops == 0 || st.passes < c.loops {
		var t0, passStart time.Time
		_, err = eachDatagram(c.file, func(dg pcap.Datagram) error {
			if dg.Src.Addr().Unmap() != c.exporter || (c.port != 0 && dg.Dst.Port() != c.port) {
				return nil
			}
			if c.speed > 0 && !dg.Time.IsZero() {
				if t0.IsZero() {
					t0, passStart = dg.Time, time.Now()
				}
				due := passStart.Add(time.Duration(float64(dg.Time.Sub(t0)) / c.speed))
				if wait := time.Until(due); wait > 0 {
					timer.Reset(wait)
					select {
					case <-ctx.Done():
						return errStop
					case <-timer.C:
					}
				}
			}
			if ctx.Err() != nil {
				return errStop
			}
			if _, err := conn.Write(dg.Payload); err != nil {
				return fmt.Errorf("replay: %w", err)
			}
			st.datagrams++
			st.bytes += uint64(len(dg.Payload))
			return nil
		})
		if errors.Is(err, errStop) {
			return st, nil
		}
		if err != nil {
			return st, err
		}
		st.passes++
	}
	return st, nil
}
