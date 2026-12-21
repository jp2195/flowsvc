package corpus

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/jp2195/flowsvc/decode"
	"github.com/jp2195/flowsvc/internal/pcap"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
)

// Rewrite moves addresses in From to the same host bits in To. Both
// prefixes are the same family and length.
type Rewrite struct {
	From, To netip.Prefix
}

// ParseRewrite reads "FROM=TO", as in "10.1.2.0/24=192.0.2.0/24".
func ParseRewrite(s string) (Rewrite, error) {
	from, to, ok := strings.Cut(s, "=")
	if !ok {
		return Rewrite{}, fmt.Errorf("rewrite %q: want FROM=TO", s)
	}
	f, err := netip.ParsePrefix(from)
	if err != nil {
		return Rewrite{}, err
	}
	t, err := netip.ParsePrefix(to)
	if err != nil {
		return Rewrite{}, err
	}
	if f.Addr().Is4() != t.Addr().Is4() || f.Bits() != t.Bits() {
		return Rewrite{}, fmt.Errorf("rewrite %q: prefixes differ in family or length", s)
	}
	return Rewrite{f.Masked(), t.Masked()}, nil
}

// apply returns a moved into r.To.
func (r Rewrite) apply(a netip.Addr) netip.Addr {
	to := r.To.Addr().AsSlice()
	b := a.AsSlice()
	for i := range b {
		hostBits := 8 - min(max(r.From.Bits()-8*i, 0), 8)
		mask := byte(1<<hostBits - 1)
		b[i] = to[i]&^mask | b[i]&mask
	}
	out, _ := netip.AddrFromSlice(b)
	return out
}

// Rewrites is an ordered set of rewrites; the first that matches applies.
type Rewrites []Rewrite

// Addr returns a moved by the first rewrite whose From holds it, or a
// unchanged. An IPv4-mapped address is moved as IPv4 and stays mapped.
func (rs Rewrites) Addr(a netip.Addr) netip.Addr {
	mapped := a.Is4In6()
	u := a.Unmap()
	for _, r := range rs {
		if r.From.Contains(u) {
			out := r.apply(u)
			if mapped {
				return netip.AddrFrom16(out.As16())
			}
			return out
		}
	}
	return a
}

// payload rewrites, in place, every 4-byte or 16-byte window of b that
// holds one of the known addresses and that a rule matches. It does not
// know where addresses sit, so other bytes that happen to spell a known
// address move too; Anonymize's check catches that. Limiting it to
// addresses the capture really holds, rather than every address a rule
// covers, keeps such accidents rare: a NetFlow v9 header whose sequence
// number ends in 0x0a, followed by source ID 256, spells 10.0.0.1.
func (rs Rewrites) payload(b []byte, known map[netip.Addr]bool) {
	for _, width := range []int{4, 16} {
		for i := 0; i+width <= len(b); {
			a, _ := netip.AddrFromSlice(b[i : i+width])
			if to := rs.Addr(a); to != a && known[a.Unmap()] {
				copy(b[i:], to.AsSlice())
				i += width
				continue
			}
			i++
		}
	}
}

// Filter picks the datagrams of a capture to keep.
type Filter struct {
	// Sources keeps datagrams from these addresses (before rewriting);
	// none keeps every source.
	Sources []netip.Addr
	// From and To keep datagrams captured in [From, To); zero is unbounded.
	From, To time.Time
}

func (f Filter) keep(d pcap.Datagram) bool {
	if len(f.Sources) > 0 && !slices.Contains(f.Sources, d.Src.Addr().Unmap()) {
		return false
	}
	if !f.From.IsZero() && d.Time.Before(f.From) {
		return false
	}
	return f.To.IsZero() || d.Time.Before(f.To)
}

// Anonymize copies the datagrams of the capture in that f keeps to a new
// capture, with every address the rewrites match moved: in the IP header
// and anywhere in the payload. Each datagram is written as a fresh
// Ethernet, IP and UDP header around the payload, so the capture keeps
// nothing of the original link layer (MAC addresses) or IP header beyond
// the addresses, ports and capture time.
//
// It then replays both captures and returns an error unless they decode
// and map to the same records, with the rewrites applied to the original's
// addresses: the proof that only addresses moved.
func Anonymize(in []byte, out io.Writer, rs Rewrites, f Filter) (n int, err error) {
	pr, err := pcap.NewReader(bytes.NewReader(in))
	if err != nil {
		return 0, err
	}
	var orig bytes.Buffer
	ow, err := pcap.NewWriter(&orig)
	if err != nil {
		return 0, err
	}
	ud := pcap.NewDecoder()
	known := map[netip.Addr]bool{}
	type kept struct {
		t        time.Time
		src, dst netip.AddrPort
		payload  []byte
	}
	var keep []kept
	for {
		p, err := pr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, err
		}
		d, ok := ud.Decode(p)
		if !ok || !f.keep(d) {
			continue
		}
		if err := ow.WriteUDP(d.Time, d.Src, d.Dst, d.Payload); err != nil {
			return 0, err
		}
		known[d.Src.Addr().Unmap()], known[d.Dst.Addr().Unmap()] = true, true
		keep = append(keep, kept{d.Time, d.Src, d.Dst, bytes.Clone(d.Payload)})
	}
	// The addresses the capture holds, wherever Addresses finds them.
	res, err := Replay(bytes.NewReader(orig.Bytes()))
	if err != nil {
		return 0, err
	}
	for _, a := range Addresses(res) {
		known[a] = true
	}
	var anon bytes.Buffer
	aw, err := pcap.NewWriter(&anon)
	if err != nil {
		return 0, err
	}
	for _, k := range keep {
		rs.payload(k.payload, known)
		src := netip.AddrPortFrom(rs.Addr(k.src.Addr().Unmap()), k.src.Port())
		dst := netip.AddrPortFrom(rs.Addr(k.dst.Addr().Unmap()), k.dst.Port())
		if err := aw.WriteUDP(k.t, src, dst, k.payload); err != nil {
			return 0, err
		}
	}
	if err := sameButAddresses(orig.Bytes(), anon.Bytes(), rs, known); err != nil {
		return 0, err
	}
	_, err = out.Write(anon.Bytes())
	return len(keep), err
}

// sameButAddresses replays both captures and compares them, moving the
// original's addresses first.
func sameButAddresses(orig, anon []byte, rs Rewrites, known map[netip.Addr]bool) error {
	want, err := Replay(bytes.NewReader(orig))
	if err != nil {
		return err
	}
	got, err := Replay(bytes.NewReader(anon))
	if err != nil {
		return err
	}
	if want.Datagrams != got.Datagrams || want.DecodeErrors != got.DecodeErrors ||
		want.TemplatesMissing != got.TemplatesMissing || len(want.Options) != len(got.Options) ||
		len(want.Flows) != len(got.Flows) {
		return fmt.Errorf("corpus: anonymized capture replays differently: %d/%d/%d/%d/%d datagrams/errors/missing/options/flows, want %d/%d/%d/%d/%d",
			got.Datagrams, got.DecodeErrors, got.TemplatesMissing, len(got.Options), len(got.Flows),
			want.Datagrams, want.DecodeErrors, want.TemplatesMissing, len(want.Options), len(want.Flows))
	}
	for i, w := range want.Options {
		g := got.Options[i]
		if rs.Addr(w.Exporter) != g.Exporter || w.Domain != g.Domain || !sameOptions(w.Record, g.Record, rs, known) {
			return fmt.Errorf("corpus: options record %d changed beyond its addresses: %+v, was %+v", i, g, w)
		}
	}
	for i, w := range want.Flows {
		g := got.Flows[i]
		moved := movedRecord(w.Record, rs)
		if rs.Addr(w.Exporter) != g.Exporter || w.Domain != g.Domain || !proto.Equal(moved, g.Record) {
			return fmt.Errorf("corpus: flow %d changed beyond its addresses:\n got %v\nwant %v", i, g.Record, moved)
		}
	}
	return nil
}

// sameOptions compares options records field by field. A value may differ
// only by being an address the rewrites move.
func sameOptions(a, b decode.OptionsRecord, rs Rewrites, known map[netip.Addr]bool) bool {
	return a.TemplateID == b.TemplateID && sameFields(a.Scopes, b.Scopes, rs, known) && sameFields(a.Options, b.Options, rs, known)
}

func sameFields(a, b []decode.Field, rs Rewrites, known map[netip.Addr]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Enterprise != b[i].Enterprise {
			return false
		}
		if bytes.Equal(a[i].Value, b[i].Value) {
			continue
		}
		v := bytes.Clone(a[i].Value)
		rs.payload(v, known)
		if !bytes.Equal(v, b[i].Value) {
			return false
		}
	}
	return true
}

// movedRecord is r with its addresses moved by rs.
func movedRecord(r *flowv1.FlowRecord, rs Rewrites) *flowv1.FlowRecord {
	c := proto.Clone(r).(*flowv1.FlowRecord)
	for _, p := range []*[]byte{&c.SrcAddr, &c.DstAddr, &c.NextHop, &c.BgpNextHop} {
		if a, ok := netip.AddrFromSlice(*p); ok {
			*p = rs.Addr(a).AsSlice()
		}
	}
	return c
}

// published are the ranges an address in a published capture may be in:
// documentation (RFC 5737, RFC 3849), and addresses that identify no one.
var published = []netip.Prefix{
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("ff00::/8"),
	netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("0.0.0.0/32"),
	netip.MustParsePrefix("::/128"),
}

// Documented reports whether a may appear in a published capture.
func Documented(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range published {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// addressElements are the IANA information elements whose value is an
// address, as an options record may carry them: source, destination and
// next-hop addresses (8, 12, 15, 18, 27, 28, 62, 63), the exporter's own
// (130, 131), NAT-translated ones (225, 226, 281, 282), and the observation
// point's (403 to 405 are not addresses and are left out).
var addressElements = map[uint16]bool{
	8: true, 12: true, 15: true, 18: true, 27: true, 28: true, 62: true, 63: true,
	130: true, 131: true, 225: true, 226: true, 281: true, 282: true,
}

// Addresses returns every address res holds: its datagrams' ends and sFlow
// agents, its flows' addresses, and the address fields of its options
// records, including a NetFlow v9 System scope, which IOS XE fills with the
// exporter's address. Enterprise-specific fields are not inspected.
func Addresses(res *Result) []netip.Addr {
	seen := map[netip.Addr]bool{}
	var out []netip.Addr
	note := func(a netip.Addr) {
		a = a.Unmap()
		if a.IsValid() && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	for _, a := range res.Endpoints {
		note(a)
	}
	for _, o := range res.Options {
		note(o.Exporter)
		for _, f := range o.Record.Scopes {
			// NetFlow v9 scope type 1, System, holds the exporter's address
			// when it is 4 or 16 bytes long. IPFIX scopes are elements.
			if f.Enterprise == 0 && (f.ID == 1 || addressElements[f.ID]) {
				if a, ok := netip.AddrFromSlice(f.Value); ok {
					note(a)
				}
			}
		}
		for _, f := range o.Record.Options {
			if f.Enterprise == 0 && addressElements[f.ID] {
				if a, ok := netip.AddrFromSlice(f.Value); ok {
					note(a)
				}
			}
		}
	}
	for _, f := range res.Flows {
		note(f.Exporter)
		for _, b := range [][]byte{f.Record.SrcAddr, f.Record.DstAddr, f.Record.NextHop, f.Record.BgpNextHop} {
			if a, ok := netip.AddrFromSlice(b); ok {
				note(a)
			}
		}
	}
	return out
}

// Undocumented lists the addresses Addresses finds in res that may not
// appear in a published capture.
func Undocumented(res *Result) []netip.Addr {
	var bad []netip.Addr
	for _, a := range Addresses(res) {
		if !Documented(a) {
			bad = append(bad, a)
		}
	}
	slices.SortFunc(bad, func(x, y netip.Addr) int { return x.Compare(y) })
	return bad
}
