package corpus

import (
	"bytes"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jp2195/flowsvc/decode"
	"github.com/jp2195/flowsvc/mapping"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
)

var update = flag.Bool("update", false, "rewrite each capture's .golden.json from the current decode and mapping")

// captures lists the corpus.
func captures(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("../../testdata/pcap/*/*.pcap")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no captures in testdata/pcap")
	}
	return files
}

func replayFile(t *testing.T, file string) *Result {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Replay(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// TestCorpus: every capture decodes without error, holds only addresses fit
// to publish, and decodes and maps to exactly its golden output. A change
// to decode or mapping that alters what a real exporter's flows become
// shows here as a diff; if it is intended, rerun with -update and commit
// the new golden files.
func TestCorpus(t *testing.T) {
	for _, file := range captures(t) {
		name := strings.TrimPrefix(file, "../../testdata/pcap/")
		t.Run(name, func(t *testing.T) {
			res := replayFile(t, file)
			if res.DecodeErrors != 0 {
				t.Errorf("%d datagrams did not decode", res.DecodeErrors)
			}
			if bad := Undocumented(res); len(bad) > 0 {
				t.Errorf("addresses outside documentation ranges: %v", bad)
			}
			got, err := Golden(res)
			if err != nil {
				t.Fatal(err)
			}
			golden := strings.TrimSuffix(file, ".pcap") + ".golden.json"
			if *update {
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run go test ./internal/corpus -update to write it)", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("output differs from %s; diff it with -update and git diff", golden)
			}
		})
	}
}

// TestCorpusFindings pins what the captures taught, so a golden rewrite
// cannot quietly lose it.
func TestCorpusFindings(t *testing.T) {
	dir := "../../testdata/pcap/cisco/"
	// IOS XE sends options in one observation domain and flows in another,
	// and a sampled flow still finds its sampler's rate.
	res := replayFile(t, dir+"c8000v-iosxe-17.18.2-ipfix-sampled.pcap")
	domains := map[uint32]bool{}
	for _, o := range res.Options {
		domains[o.Domain] = true
	}
	if len(res.Flows) == 0 {
		t.Fatal("no flows")
	}
	for _, f := range res.Flows {
		if domains[f.Domain] {
			t.Errorf("a flow in domain %d, which also carries options", f.Domain)
		}
		if f.Record.SamplingRate != 2 || slices.Contains(f.Record.ParseFlags, mapping.FlagSamplingUnknown) {
			t.Errorf("flow sampled 1 in %d, flags %v; the sampler table says 1 in 2", f.Record.SamplingRate, f.Record.ParseFlags)
			break
		}
	}

	// NetFlow v9 from the same platform, unsampled: options in their own
	// domain there too.
	res = replayFile(t, dir+"c8000v-iosxe-17.18.2-netflow-v9.pcap")
	if len(res.Flows) == 0 || len(res.Options) == 0 {
		t.Fatalf("%d flows, %d options records", len(res.Flows), len(res.Options))
	}
	if res.Options[0].Domain == res.Flows[0].Domain {
		t.Errorf("options and flows share domain %d", res.Flows[0].Domain)
	}

	// NX-OS 9000v never takes an sFlow flow sample: counter samples only.
	res = replayFile(t, dir+"n9000v-nxos-10.6.2-sflow.pcap")
	if res.Datagrams == 0 || len(res.Flows) != 0 {
		t.Errorf("%d datagrams, %d flows; want counter samples only", res.Datagrams, len(res.Flows))
	}

	// Classic IOS: NetFlow v5 says nothing of sampling, sampled or not, so
	// every v5 flow is flagged. NetFlow v9 names the sampler, and flows are
	// scaled once its sampler table has arrived. Options and flows share
	// domain 0, unlike IOS XE.
	res = replayFile(t, dir+"iosv-ios-15.9.3m12-netflow-v5-v9.pcap")
	counts := map[string]int{}
	for _, f := range res.Flows {
		unknown := slices.Contains(f.Record.ParseFlags, mapping.FlagSamplingUnknown)
		switch {
		case f.Record.FlowType == flowv1.FlowType_FLOW_TYPE_NETFLOW_V5 && unknown:
			counts["v5 unknown"]++
		case f.Record.FlowType == flowv1.FlowType_FLOW_TYPE_NETFLOW_V9 && f.Record.SamplingRate == 2 && !unknown:
			counts["v9 at 2"]++
		case f.Record.FlowType == flowv1.FlowType_FLOW_TYPE_NETFLOW_V9 && unknown:
			counts["v9 before the sampler table"]++
		default:
			t.Errorf("unexpected flow: %v rate %d flags %v", f.Record.FlowType, f.Record.SamplingRate, f.Record.ParseFlags)
		}
		if f.Domain != 0 {
			t.Errorf("flow in domain %d, want 0", f.Domain)
		}
	}
	if counts["v5 unknown"] == 0 || counts["v9 at 2"] == 0 {
		t.Errorf("flows: %v", counts)
	}
	for _, o := range res.Options {
		if o.Domain != 0 {
			t.Errorf("options record in domain %d, want 0", o.Domain)
		}
	}

	// IOS Flexible NetFlow with collect flow sampler: every NetFlow v9 and
	// IPFIX flow is scaled, IPv6 too.
	res = replayFile(t, dir+"iosv-ios-15.9.3m12-fnf-v9-ipfix-sampled.pcap")
	kinds := map[flowv1.FlowType]map[uint32]bool{}
	for _, f := range res.Flows {
		if f.Record.SamplingRate != 2 || len(f.Record.ParseFlags) != 0 {
			t.Errorf("flow sampled 1 in %d, flags %v; want 1 in 2", f.Record.SamplingRate, f.Record.ParseFlags)
			break
		}
		if kinds[f.Record.FlowType] == nil {
			kinds[f.Record.FlowType] = map[uint32]bool{}
		}
		kinds[f.Record.FlowType][f.Record.Etype] = true
	}
	for _, ft := range []flowv1.FlowType{flowv1.FlowType_FLOW_TYPE_NETFLOW_V9, flowv1.FlowType_FLOW_TYPE_IPFIX} {
		if !kinds[ft][0x0800] || !kinds[ft][0x86dd] {
			t.Errorf("%v: IPv4 and IPv6 flows %v, want both", ft, kinds[ft])
		}
	}
}

// TestAnonymize: rewriting a capture's addresses again passes the check
// that nothing else moved, and leaves only the new addresses.
func TestAnonymize(t *testing.T) {
	file := "../../testdata/pcap/cisco/c8000v-iosxe-17.18.2-netflow-v9.pcap"
	in, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	r, err := ParseRewrite("192.0.2.0/24=203.0.113.0/24")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	n, err := Anonymize(in, &out, Rewrites{r}, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := Replay(bytes.NewReader(out.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if n != res.Datagrams || len(res.Flows) == 0 {
		t.Fatalf("kept %d datagrams, replayed %d with %d flows", n, res.Datagrams, len(res.Flows))
	}
	for _, a := range res.Endpoints {
		if netip.MustParsePrefix("192.0.2.0/24").Contains(a) {
			t.Errorf("%v not rewritten", a)
		}
	}
	// A filter keeps only what it names.
	out.Reset()
	if n, err := Anonymize(in, &out, nil, Filter{Sources: []netip.Addr{netip.MustParseAddr("192.0.2.99")}}); err != nil || n != 0 {
		t.Errorf("filter on an absent source: kept %d, %v", n, err)
	}
}

// TestSameButAddressesCatchesOtherChanges: the check fails a capture that
// lost a datagram, as an over-eager rewrite would make it.
func TestSameButAddressesCatchesOtherChanges(t *testing.T) {
	in, err := os.ReadFile("../../testdata/pcap/cisco/c8000v-iosxe-17.18.2-netflow-v9.pcap")
	if err != nil {
		t.Fatal(err)
	}
	if err := sameButAddresses(in, in, nil, nil); err != nil {
		t.Fatalf("a capture against itself: %v", err)
	}
	// Cut mid-way through the last datagram: one fewer replays.
	if err := sameButAddresses(in, in[:len(in)-200], nil, nil); err == nil {
		t.Error("a truncated capture passed")
	}
}

// TestAddresses: addresses in options records and sFlow agents count, as
// well as flows' and datagrams', so neither the rewrite nor the check for
// undocumented addresses misses them.
func TestAddresses(t *testing.T) {
	exp := netip.MustParseAddr("192.0.2.31")
	res := &Result{
		Endpoints: []netip.Addr{exp, netip.MustParseAddr("10.9.9.9")},
		Options: []Options{{Exporter: exp, Record: decode.OptionsRecord{
			Scopes:  []decode.Field{{ID: 1, Value: []byte{10, 1, 2, 31}}},
			Options: []decode.Field{{ID: 130, Value: []byte{10, 1, 2, 32}}, {ID: 82, Value: []byte("Gi1")}, {ID: 41, Value: []byte{10, 1, 2, 33}}},
		}}},
	}
	got := Undocumented(res)
	want := []netip.Addr{netip.MustParseAddr("10.1.2.31"), netip.MustParseAddr("10.1.2.32"), netip.MustParseAddr("10.9.9.9")}
	if !slices.Equal(got, want) {
		t.Errorf("Undocumented = %v, want %v (a counter, element 41, is not an address)", got, want)
	}
}

func TestParseRewrite(t *testing.T) {
	for _, bad := range []string{"10.0.0.0/8", "10.0.0.0/8=192.0.2.0/24", "10.0.0.0/24=2001:db8::/120", "x=y"} {
		if _, err := ParseRewrite(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	r, err := ParseRewrite("10.1.2.0/24=192.0.2.0/24")
	if err != nil {
		t.Fatal(err)
	}
	rs := Rewrites{r}
	for in, want := range map[string]string{
		"10.1.2.31":        "192.0.2.31",
		"::ffff:10.1.2.31": "::ffff:192.0.2.31",
		"10.1.3.1":         "10.1.3.1",
		"2001:db8::1":      "2001:db8::1",
	} {
		if got := rs.Addr(netip.MustParseAddr(in)); got.String() != want {
			t.Errorf("%s -> %s, want %s", in, got, want)
		}
	}
	// Only known addresses move inside a payload.
	b := []byte{0x0a, 1, 2, 0x1f, 0x0a, 1, 2, 0x01}
	rs.payload(b, map[netip.Addr]bool{netip.MustParseAddr("10.1.2.31"): true})
	if want := []byte{192, 0, 2, 31, 0x0a, 1, 2, 0x01}; !bytes.Equal(b, want) {
		t.Errorf("payload = % x, want % x", b, want)
	}
}
