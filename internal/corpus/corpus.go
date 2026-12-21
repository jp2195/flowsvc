// Package corpus replays the capture corpus in testdata/pcap through decode
// and mapping as the collector does, and makes captures fit to publish by
// moving their addresses into documentation ranges.
//
// testdata/pcap/README.md says how a capture joins the corpus.
package corpus

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/jp2195/flowsvc/decode"
	"github.com/jp2195/flowsvc/internal/pcap"
	"github.com/jp2195/flowsvc/mapping"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
)

// Flow is one mapped record and where it came from.
type Flow struct {
	Exporter netip.Addr
	Domain   uint32
	Record   *flowv1.FlowRecord
}

// Options is one options record as decoded.
type Options struct {
	Exporter netip.Addr
	Domain   uint32
	Record   decode.OptionsRecord
}

// Result is what a capture decodes and maps to.
type Result struct {
	// Endpoints are the datagrams' source and destination addresses, and
	// sFlow agent addresses, each once, in the order first seen.
	Endpoints        []netip.Addr
	Datagrams        int
	DecodeErrors     int
	TemplatesMissing int
	Options          []Options
	Flows            []Flow
}

// Replay reads a capture and runs every UDP datagram in it through one
// Decoder and one Mapper, learning sampling rates from options records on
// the way, as one collector pipeline would. Each record's receive time is
// its datagram's capture time.
func Replay(r io.Reader) (*Result, error) {
	pr, err := pcap.NewReader(r)
	if err != nil {
		return nil, err
	}
	ud := pcap.NewDecoder()
	dec := decode.NewDecoder(decode.NewTemplates())
	sampling := mapping.NewSampling(nil)
	m := mapping.New(sampling)
	res := &Result{}
	seen := map[netip.Addr]bool{}
	for {
		p, err := pr.Next()
		if errors.Is(err, io.EOF) {
			return res, nil
		}
		if err != nil {
			return nil, err
		}
		d, ok := ud.Decode(p)
		if !ok {
			continue
		}
		res.Datagrams++
		src := d.Src.Addr().Unmap()
		for _, a := range []netip.Addr{src, d.Dst.Addr().Unmap()} {
			if !seen[a] {
				seen[a] = true
				res.Endpoints = append(res.Endpoints, a)
			}
		}
		pkt, err := dec.Decode(src, d.Payload)
		if err != nil {
			res.DecodeErrors++
			continue
		}
		if a := pkt.Agent.Unmap(); a.IsValid() && !seen[a] {
			seen[a] = true
			res.Endpoints = append(res.Endpoints, a)
		}
		res.TemplatesMissing += pkt.TemplatesMissing
		for _, o := range pkt.Options {
			res.Options = append(res.Options, Options{src, pkt.ObservationDomain, cloneOptions(o)})
		}
		if len(pkt.Options) > 0 {
			sampling.Learn(src, pkt.ObservationDomain, pkt.Options)
		}
		for i := range pkt.Records {
			out := new(flowv1.FlowRecord)
			m.Map(out, pkt, &pkt.Records[i], src, uint64(d.Time.UnixNano()))
			res.Flows = append(res.Flows, Flow{src, pkt.ObservationDomain, out})
		}
	}
}

// cloneOptions copies o out of the decoder's buffers.
func cloneOptions(o decode.OptionsRecord) decode.OptionsRecord {
	c := decode.OptionsRecord{TemplateID: o.TemplateID}
	for _, f := range o.Scopes {
		f.Value = bytes.Clone(f.Value)
		c.Scopes = append(c.Scopes, f)
	}
	for _, f := range o.Options {
		f.Value = bytes.Clone(f.Value)
		c.Options = append(c.Options, f)
	}
	return c
}

// golden is the committed form of a Result.
type golden struct {
	Datagrams        int            `json:"datagrams"`
	DecodeErrors     int            `json:"decode_errors"`
	TemplatesMissing int            `json:"templates_missing"`
	OptionsRecords   int            `json:"options_records"`
	Flows            []goldenRecord `json:"flows"`
}

type goldenRecord struct {
	Exporter string `json:"exporter"`
	Domain   uint32 `json:"domain"`
	Record   any    `json:"record"`
}

// Golden renders a Result as indented JSON with sorted keys: stable from
// one run to the next, so it can be committed and diffed. Each record is
// its flow.v1 JSON form, with addresses written as text.
func Golden(res *Result) ([]byte, error) {
	g := golden{
		Datagrams: res.Datagrams, DecodeErrors: res.DecodeErrors,
		TemplatesMissing: res.TemplatesMissing, OptionsRecords: len(res.Options),
		Flows: []goldenRecord{},
	}
	for _, f := range res.Flows {
		// protojson's spacing varies by design; a round trip through
		// encoding/json fixes it.
		b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(f.Record)
		if err != nil {
			return nil, err
		}
		var v map[string]any
		if err := json.Unmarshal(b, &v); err != nil {
			return nil, err
		}
		// Addresses as text, not base64, so a diff reads.
		for _, k := range []string{"src_addr", "dst_addr", "next_hop", "bgp_next_hop"} {
			s, ok := v[k].(string)
			if !ok {
				continue
			}
			raw, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				return nil, fmt.Errorf("corpus: %s: %w", k, err)
			}
			if a, ok := netip.AddrFromSlice(raw); ok {
				v[k] = a.Unmap().String()
			}
		}
		g.Flows = append(g.Flows, goldenRecord{f.Exporter.String(), f.Domain, v})
	}
	b, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("corpus: %w", err)
	}
	return append(b, '\n'), nil
}
