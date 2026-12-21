// Command import makes a raw capture fit for the corpus: it keeps the
// datagrams asked for, moves every address into documentation ranges, and
// proves the result decodes and maps as the original did.
//
//	go run ./internal/corpus/import -in raw.pcap -out testdata/pcap/VENDOR/MODEL-OS.pcap \
//	  -source 10.1.2.31 -from 2026-12-21T17:00:30Z -to 2026-12-21T17:05:30Z \
//	  -rewrite 10.1.2.0/24=192.0.2.0/24,10.9.9.0/24=198.51.100.0/24
//
// It refuses a capture that still holds an address outside documentation
// and special-purpose ranges once rewritten. testdata/pcap/README.md has the
// whole procedure.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/jp2195/flowsvc/internal/corpus"
)

func main() {
	in := flag.String("in", "", "raw capture to read")
	out := flag.String("out", "", "corpus capture to write")
	sources := flag.String("source", "", "comma-separated exporter addresses to keep (default all)")
	from := flag.String("from", "", "keep datagrams captured at or after this RFC 3339 time")
	to := flag.String("to", "", "keep datagrams captured before this RFC 3339 time")
	rewrites := flag.String("rewrite", "", "comma-separated FROM=TO prefix rewrites")
	flag.Parse()
	if err := run(*in, *out, *sources, *from, *to, *rewrites); err != nil {
		fmt.Fprintln(os.Stderr, "import:", err)
		os.Exit(1)
	}
}

func run(in, out, sources, from, to, rewrites string) error {
	if in == "" || out == "" {
		return fmt.Errorf("-in and -out are required")
	}
	var f corpus.Filter
	for _, s := range splitList(sources) {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return err
		}
		f.Sources = append(f.Sources, a)
	}
	var err error
	if from != "" {
		if f.From, err = time.Parse(time.RFC3339, from); err != nil {
			return err
		}
	}
	if to != "" {
		if f.To, err = time.Parse(time.RFC3339, to); err != nil {
			return err
		}
	}
	var rs corpus.Rewrites
	for _, s := range splitList(rewrites) {
		r, err := corpus.ParseRewrite(s)
		if err != nil {
			return err
		}
		rs = append(rs, r)
	}
	raw, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	kept, err := corpus.Anonymize(raw, &buf, rs, f)
	if err != nil {
		return err
	}
	res, err := corpus.Replay(bytes.NewReader(buf.Bytes()))
	if err != nil {
		return err
	}
	if bad := corpus.Undocumented(res); len(bad) > 0 {
		return fmt.Errorf("still holds addresses outside documentation ranges, add rewrites for them: %v", bad)
	}
	if err := os.WriteFile(out, buf.Bytes(), 0o644); err != nil {
		return err
	}
	fmt.Printf("%s: %d datagrams, %d options records, %d flows, %d decode errors; replays as the original did\n",
		out, kept, len(res.Options), len(res.Flows), res.DecodeErrors)
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
