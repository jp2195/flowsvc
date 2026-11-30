package mapping

import (
	"net/netip"
	"sync"

	"github.com/jp2195/flowsvc/decode"
)

// samplerKey scopes a learned sampling rate. sampler is the sampler or
// selector ID the exporter named, or 0 for a rate that applies to the whole
// exporter and observation domain.
type samplerKey struct {
	exporter netip.Addr
	domain   uint32
	sampler  uint64
}

// MaxLearnedRates bounds the rates Sampling learns from options records.
// Options records arrive over UDP like everything else, so a forged stream
// of exporters and sampler IDs must not grow the store without limit. A
// rate beyond the bound is not learned; refreshing a known one always is.
const MaxLearnedRates = 65536

// Sampling holds the sampling rates exporters announce in NetFlow v9 and
// IPFIX options records, and per-exporter rates set in configuration. It is
// shared by every Mapper and safe for concurrent use.
//
// A record's rate is resolved in this order, first match wins:
//
//  1. the exporter's configured rate (for devices that export none, or
//     export a wrong one)
//  2. a rate in the record itself (sFlow always carries one)
//  3. a rate learned for the sampler or selector ID the record names
//  4. a rate learned for the exporter and observation domain as a whole
type Sampling struct {
	overrides map[netip.Addr]uint32 // read-only after NewSampling

	mu      sync.RWMutex
	learned map[samplerKey]uint32
}

// NewSampling returns a store with these configured per-exporter rates. A
// rate of 0 in overrides is ignored.
func NewSampling(overrides map[netip.Addr]uint32) *Sampling {
	o := make(map[netip.Addr]uint32, len(overrides))
	for a, r := range overrides {
		if r > 0 {
			o[a.Unmap()] = r
		}
	}
	return &Sampling{overrides: o, learned: make(map[samplerKey]uint32)}
}

// Learn records the rates in a datagram's options records. It returns how
// many rates it could not store because of MaxLearnedRates.
func (s *Sampling) Learn(exporter netip.Addr, domain uint32, opts []decode.OptionsRecord) (dropped int) {
	exporter = exporter.Unmap()
	for i := range opts {
		o := &opts[i]
		rate, ok := rateIn(o.Options)
		if !ok {
			continue
		}
		k := samplerKey{exporter: exporter, domain: domain}
		if id, ok := samplerIn(o.Scopes); ok {
			k.sampler = id
		} else if id, ok := samplerIn(o.Options); ok {
			k.sampler = id
		}
		s.mu.Lock()
		if _, known := s.learned[k]; known || len(s.learned) < MaxLearnedRates {
			s.learned[k] = rate
		} else {
			dropped++
		}
		s.mu.Unlock()
	}
	return dropped
}

// Len reports how many learned rates are stored.
func (s *Sampling) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.learned)
}

// rate resolves a record's rate (see the type doc); 0 means unknown.
func (s *Sampling) rate(exporter netip.Addr, domain uint32, rec *decode.Record) uint32 {
	if r, ok := s.overrides[exporter]; ok {
		return r
	}
	if r, ok := rateIn(rec.Fields); ok {
		return r
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if id, ok := samplerIn(rec.Fields); ok {
		if r, ok := s.learned[samplerKey{exporter, domain, id}]; ok {
			return r
		}
	}
	return s.learned[samplerKey{exporter: exporter, domain: domain}]
}

// rateIn finds a 1-in-N rate among fields: samplingInterval (34),
// samplerRandomInterval (50), or samplingPacketInterval (305) with
// samplingPacketSpace (306), which select interval packets then skip space.
func rateIn(fs []decode.Field) (uint32, bool) {
	var interval, space uint64
	var haveInterval bool
	for _, f := range fs {
		if f.Enterprise != 0 {
			continue
		}
		v, ok := unsigned(f.Value)
		if !ok {
			continue
		}
		switch f.ID {
		case ieSamplingInterval, ieSamplerRandomInterval:
			if v > 0 && v <= 1<<32-1 {
				return uint32(v), true
			}
		case ieSamplingPacketInterval:
			interval, haveInterval = v, true
		case ieSamplingPacketSpace:
			space = v
		}
	}
	if haveInterval && interval > 0 {
		if r := (interval + space) / interval; r > 0 && r <= 1<<32-1 {
			return uint32(r), true
		}
	}
	return 0, false
}

// samplerIn finds a sampler ID: flowSamplerId (48, NetFlow v9) or
// selectorId (302, IPFIX).
func samplerIn(fs []decode.Field) (uint64, bool) {
	for _, f := range fs {
		if f.Enterprise == 0 && (f.ID == ieFlowSamplerID || f.ID == ieSelectorID) {
			return unsigned(f.Value)
		}
	}
	return 0, false
}
