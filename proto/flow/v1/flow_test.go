package flowv1_test

import (
	"bytes"
	"encoding/hex"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
)

var update = flag.Bool("update", false, "rewrite testdata/flowbatch.hex from the current encoding")

// addr16 is the 16-byte form every address field carries: IPv4 as
// IPv4-mapped IPv6.
func addr16(s string) []byte {
	a := netip.MustParseAddr(s).As16()
	return a[:]
}

// fullBatch sets every field of FlowBatch and FlowRecord to a value other
// than its default. TestFixtureSetsEveryField keeps it that way, so a field
// added to the proto is not covered by the golden encoding until it is
// added here as well.
func fullBatch() *flowv1.FlowBatch {
	return &flowv1.FlowBatch{
		CollectorId:         "collector-a",
		ExporterIp:          addr16("192.0.2.1"),
		ObservationDomainId: 256,
		ReceivedAtNs:        1_764_513_600_000_000_000,
		BatchSeq:            42,
		Records: []*flowv1.FlowRecord{{
			FlowType:         flowv1.FlowType_FLOW_TYPE_IPFIX,
			TimeFlowStartNs:  1_764_513_590_000_000_000,
			TimeFlowEndNs:    1_764_513_599_000_000_000,
			TimeReceivedNs:   1_764_513_600_000_000_001,
			Bytes:            1_500_000,
			Packets:          1_000,
			SamplingRate:     1000,
			SrcAddr:          addr16("198.51.100.7"),
			DstAddr:          addr16("2001:db8::7"),
			SrcPort:          51515,
			DstPort:          443,
			Proto:            6,
			TcpFlags:         0x1b,
			IpTos:            0x28,
			IcmpType:         3,
			IcmpCode:         4,
			InIf:             10,
			OutIf:            20,
			SrcAs:            64496,
			DstAs:            64511,
			NextHop:          addr16("203.0.113.1"),
			BgpNextHop:       addr16("203.0.113.254"),
			SrcVlan:          100,
			DstVlan:          200,
			Etype:            0x86dd,
			FlowDirection:    1,
			ForwardingStatus: 0x40,
			ParseFlags:       []string{"sampling_unknown"},
		}},
	}
}

func TestFixtureSetsEveryField(t *testing.T) {
	b := fullBatch()
	for _, m := range []protoreflect.Message{b.ProtoReflect(), b.Records[0].ProtoReflect()} {
		fields := m.Descriptor().Fields()
		for i := range fields.Len() {
			if fd := fields.Get(i); !m.Has(fd) {
				t.Errorf("fullBatch leaves %s unset; give it a non-default value", fd.FullName())
			}
		}
	}
}

// TestWireEncodingIsStable pins the deterministic encoding of fullBatch. buf
// breaking catches a renumbered or retyped field against the base branch;
// this catches it against the last encoding anyone recorded, which is what
// a consumer holding an old message on the stream depends on. A deliberate
// addition changes the bytes: re-run with -update and commit the new file.
func TestWireEncodingIsStable(t *testing.T) {
	got, err := proto.MarshalOptions{Deterministic: true}.Marshal(fullBatch())
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "flowbatch.hex")
	if *update {
		if err := os.WriteFile(golden, []byte(hex.EncodeToString(got)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	want, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("encoding changed:\n got %x\nwant %x", got, want)
	}

	// The recorded bytes still decode to the same message.
	var back flowv1.FlowBatch
	if err := proto.Unmarshal(want, &back); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(&back, fullBatch()) {
		t.Errorf("golden bytes decode to %v", &back)
	}
}
