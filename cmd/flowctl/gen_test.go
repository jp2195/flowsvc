package main

import (
	"bytes"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jp2195/flowsvc/decode"
	"github.com/jp2195/flowsvc/mapping"
)

// TestGen sends a second of traffic at 20,000 flows/s from three domains
// to a socket, decoding and mapping everything it reads: the rate is met,
// every datagram decodes, templates always came first, every domain is
// heard and the announced sampling rate is learned.
func TestGen(t *testing.T) {
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	_ = pc.SetReadBuffer(16 << 20)

	exporter := netip.MustParseAddr("127.0.0.1")
	templates, sampling := decode.NewTemplates(), mapping.NewSampling(nil)
	var mu sync.Mutex
	var flows, missing, errs int
	domains := map[uint32]bool{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d := decode.NewDecoder(templates)
		buf := make([]byte, 65535)
		for {
			n, _, err := pc.ReadFromUDP(buf)
			if err != nil {
				return
			}
			p, err := d.Decode(exporter, buf[:n])
			mu.Lock()
			if err != nil {
				errs++
			} else {
				sampling.Learn(exporter, p.ObservationDomain, p.Options)
				flows += len(p.Records)
				missing += p.TemplatesMissing
				domains[p.ObservationDomain] = true
			}
			mu.Unlock()
		}
	}()

	var out bytes.Buffer
	code := run([]string{"gen", "-target", pc.LocalAddr().String(), "-protocol", "nfv9",
		"-rate", "20000", "-duration", "1s", "-domains", "3", "-sampling", "512"}, &out, &out)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	time.Sleep(200 * time.Millisecond) // let the reader drain
	pc.Close()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if flows < 18_000 || flows > 21_000 {
		t.Errorf("decoded %d flows in a second at 20,000/s", flows)
	}
	if errs != 0 || missing != 0 {
		t.Errorf("%d decode errors, %d data sets ahead of their templates", errs, missing)
	}
	if len(domains) != 3 || templates.Exporter(exporter) != 9 || sampling.Len() != 3 {
		t.Errorf("domains %v, templates %d, rates learned %d; want 3 domains, 3 templates each, a rate each",
			domains, templates.Exporter(exporter), sampling.Len())
	}
	if !strings.Contains(out.String(), "flows/s") {
		t.Errorf("no summary: %q", out.String())
	}
}

func TestGenUsage(t *testing.T) {
	for _, args := range [][]string{
		{"gen"},
		{"gen", "-target", "127.0.0.1:1", "-protocol", "sflow"},
		{"gen", "-target", "127.0.0.1:1", "extra"},
	} {
		if code, _, errOut := flowctl(t, args...); code != 1 || !strings.Contains(errOut, "usage: flowctl gen") {
			t.Errorf("%v: exit %d, %q", args, code, errOut)
		}
	}
	if code, _, errOut := flowctl(t, "gen", "-target", "127.0.0.1:1", "-rate", "0"); code != 1 || !strings.Contains(errOut, "at least 1") {
		t.Errorf("-rate 0: exit %d, %q", code, errOut)
	}
}
