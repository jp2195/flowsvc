package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"os/signal"
	"syscall"
	"time"

	"github.com/jp2195/flowsvc/internal/flowgen"
)

const genFlags = "-target HOST:PORT [-protocol ipfix|nfv9|nfv5] [-rate FLOWS/S] [-duration D] " +
	"[-domains N] [-per-datagram N] [-sampling N] [-templates-every D] [-pool N] [-ipv6 FRACTION] [-seed N]"

var errGenUsage = errors.New("usage: flowctl gen " + genFlags)

// genConfig is one run of flowctl gen.
type genConfig struct {
	target         string
	protocol       flowgen.Protocol
	rate           int
	duration       time.Duration
	domains        int
	perDatagram    int
	sampling       uint32
	templatesEvery time.Duration
	pool           int
	ipv6           float64
	seed           uint64
}

// cmdGen implements `flowctl gen`: synthetic flows at a set rate, for load
// tests and for checking a deployment end to end. Each observation domain
// is a separate simulated exporter stream from this host; every one sends
// its templates first and again every -templates-every, as devices do.
func cmdGen(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("gen", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var c genConfig
	var proto string
	var seed int64
	fs.StringVar(&c.target, "target", "", "collector address, host:port")
	fs.StringVar(&proto, "protocol", "ipfix", "ipfix, nfv9 or nfv5")
	fs.IntVar(&c.rate, "rate", 1000, "flows per second, across every domain")
	fs.DurationVar(&c.duration, "duration", 10*time.Second, "how long to send; 0 sends until interrupted")
	fs.IntVar(&c.domains, "domains", 1, "observation domains (NetFlow v9 source IDs), each an exporter stream")
	fs.IntVar(&c.perDatagram, "per-datagram", 25, "flows per datagram")
	var sampling uint
	fs.UintVar(&sampling, "sampling", 1000, "1-in-N sampling rate to announce; 0 announces none")
	fs.DurationVar(&c.templatesEvery, "templates-every", 30*time.Second, "resend templates this often")
	fs.IntVar(&c.pool, "pool", 10000, "distinct flows to draw from")
	fs.Float64Var(&c.ipv6, "ipv6", 0.2, "fraction of flows that are IPv6 (not for nfv5)")
	fs.Int64Var(&seed, "seed", 1, "random seed, for repeatable traffic")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || c.target == "" {
		return errGenUsage
	}
	switch proto {
	case "ipfix":
		c.protocol = flowgen.IPFIX
	case "nfv9":
		c.protocol = flowgen.NetFlowV9
	case "nfv5":
		c.protocol, c.ipv6 = flowgen.NetFlowV5, 0
	default:
		return errGenUsage
	}
	c.sampling, c.seed = uint32(sampling), uint64(seed)
	if c.rate < 1 || c.domains < 1 || c.perDatagram < 1 || c.pool < 1 || c.duration < 0 || c.ipv6 < 0 || c.ipv6 > 1 {
		return errors.New("gen: -rate, -domains, -per-datagram and -pool must be at least 1, -ipv6 between 0 and 1")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if c.duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.duration)
		defer cancel()
	}
	st, err := generate(ctx, c)
	fmt.Fprintf(stdout, "sent %d flows in %d datagrams (%d bytes) in %s: %.0f flows/s\n",
		st.flows, st.datagrams, st.bytes, st.elapsed.Round(time.Millisecond), float64(st.flows)/st.elapsed.Seconds())
	return err
}

type genStats struct {
	flows, datagrams, bytes uint64
	elapsed                 time.Duration
}

// generate sends until ctx is done. It paces by the clock, so a slow
// moment is made up for in the next one rather than lowering the rate.
func generate(ctx context.Context, c genConfig) (genStats, error) {
	conn, err := net.Dial("udp", c.target)
	if err != nil {
		return genStats{}, fmt.Errorf("gen: %w", err)
	}
	defer conn.Close()
	rng := rand.New(rand.NewPCG(c.seed, c.seed^0x9e3779b97f4a7c15))
	pool := flowPool(rng, c.pool, c.ipv6)

	exps := make([]*flowgen.Exporter, c.domains)
	for i := range exps {
		exps[i] = &flowgen.Exporter{Protocol: c.protocol, Domain: uint32(i + 1), SamplingInterval: c.sampling}
	}
	var st genStats
	send := func(b []byte) error {
		if b == nil {
			return nil
		}
		if _, err := conn.Write(b); err != nil {
			return fmt.Errorf("gen: %w", err)
		}
		st.datagrams++
		st.bytes += uint64(len(b))
		return nil
	}

	start := time.Now()
	lastTemplates := time.Time{}
	tk := time.NewTicker(time.Millisecond)
	defer tk.Stop()
	batch := make([]flowgen.Flow, 0, c.perDatagram)
	next := 0 // the domain whose turn it is
	for {
		select {
		case <-ctx.Done():
			st.elapsed = time.Since(start)
			return st, nil
		case now := <-tk.C:
			if now.Sub(lastTemplates) >= c.templatesEvery {
				for _, e := range exps {
					if err := send(e.Templates(now)); err != nil {
						return st, err
					}
				}
				lastTemplates = now
			}
			due := uint64(float64(c.rate) * now.Sub(start).Seconds())
			for st.flows+uint64(c.perDatagram) <= due {
				batch = batch[:0]
				for range c.perDatagram {
					f := pool[rng.IntN(len(pool))]
					f.End = now
					f.Start = now.Add(-time.Duration(rng.IntN(60_000)) * time.Millisecond)
					batch = append(batch, f)
				}
				for _, dg := range exps[next].Data(now, batch, c.perDatagram) {
					if err := send(dg); err != nil {
						return st, err
					}
				}
				st.flows += uint64(len(batch))
				next = (next + 1) % len(exps)
			}
		}
	}
}

// flowPool draws n distinct-looking flows: addresses in the documentation
// ranges (RFC 5737, RFC 3849), AS numbers from the documentation range
// (RFC 5398), the usual protocol mix and long-tailed sizes.
func flowPool(rng *rand.Rand, n int, ipv6 float64) []flowgen.Flow {
	v4 := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24")}
	pick4 := func() netip.Addr {
		a := v4[rng.IntN(len(v4))].Addr().As4()
		a[3] = byte(1 + rng.IntN(254))
		return netip.AddrFrom4(a)
	}
	pick6 := func() netip.Addr {
		a := netip.MustParseAddr("2001:db8::").As16()
		a[6], a[7], a[15] = byte(rng.IntN(256)), byte(rng.IntN(256)), byte(1+rng.IntN(254))
		return netip.AddrFrom16(a)
	}
	out := make([]flowgen.Flow, n)
	for i := range out {
		f := flowgen.Flow{
			SrcPort: uint16(1024 + rng.IntN(64511)), InIf: uint32(1 + rng.IntN(48)), OutIf: uint32(1 + rng.IntN(48)),
			SrcAS: uint32(64496 + rng.IntN(16)), DstAS: uint32(64496 + rng.IntN(16)),
		}
		if rng.Float64() < ipv6 {
			f.Src, f.Dst, f.NextHop = pick6(), pick6(), pick6()
		} else {
			f.Src, f.Dst, f.NextHop = pick4(), pick4(), pick4()
		}
		switch r := rng.IntN(100); {
		case r < 70:
			f.Proto, f.TCPFlags = 6, 0x1b
			f.DstPort = []uint16{443, 80, 22, 25, 3306}[rng.IntN(5)]
		case r < 95:
			f.Proto = 17
			f.DstPort = []uint16{53, 123, 443, 4789}[rng.IntN(4)]
		default:
			f.Proto = 1
			if f.Src.Is6() {
				f.Proto = 58
			}
		}
		f.Packets = uint64(1 + rng.ExpFloat64()*20)
		f.Bytes = f.Packets * uint64(64+rng.IntN(1436))
		out[i] = f
	}
	return out
}
