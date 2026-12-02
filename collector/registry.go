package collector

import (
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jp2195/flowsvc/decode"
)

// DefaultMaxExporters bounds the registry. Every source address that sends a
// datagram gets an entry and, through it, its own metric series; without an
// allowlist that includes forged ones, so past the bound new sources are
// counted together as untracked instead.
const DefaultMaxExporters = 4096

// Registry tracks every exporter the collector hears from. It is shared by
// every socket pipeline and safe for concurrent use; updates on the hot
// path are atomic adds to an entry found under a read lock.
type Registry struct {
	max int

	mu sync.RWMutex
	m  map[netip.Addr]*entry

	untracked atomic.Uint64
}

type entry struct {
	first                       time.Time // set once, under the write lock
	lastSeen                    atomic.Int64
	protocol                    atomic.Uint32 // decode.Protocol
	samplingRate                atomic.Uint32 // of the latest record mapped
	packets, flows, bytes       atomic.Uint64
	decodeErrors, templatesMiss atomic.Uint64
	lastTemplateMiss            atomic.Int64 // UnixNano; 0 means never
}

// NewRegistry returns a registry holding at most max exporters (0 means
// DefaultMaxExporters).
func NewRegistry(max int) *Registry {
	if max <= 0 {
		max = DefaultMaxExporters
	}
	return &Registry{max: max, m: make(map[netip.Addr]*entry)}
}

// get returns a's entry, creating it if there is room; nil means untracked.
func (r *Registry) get(a netip.Addr, now time.Time) *entry {
	r.mu.RLock()
	e := r.m[a]
	r.mu.RUnlock()
	if e != nil {
		return e
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if e = r.m[a]; e != nil {
		return e
	}
	if len(r.m) >= r.max {
		r.untracked.Add(1)
		return nil
	}
	e = &entry{first: now}
	r.m[a] = e
	return e
}

// Exporter is a snapshot of one exporter.
type Exporter struct {
	Addr             netip.Addr `json:"addr"`
	Protocol         string     `json:"protocol"`
	FirstSeen        time.Time  `json:"first_seen"`
	LastSeen         time.Time  `json:"last_seen"`
	Packets          uint64     `json:"packets"`
	Flows            uint64     `json:"flows"`
	Bytes            uint64     `json:"bytes"`
	DecodeErrors     uint64     `json:"decode_errors"`
	TemplatesMissing uint64     `json:"templates_missing"`
	Templates        int        `json:"templates"`
	SamplingRate     uint32     `json:"sampling_rate"`
	// LastTemplateMiss is when a datagram last held records whose template
	// had not arrived, nil if none has. It says whether TemplatesMissing is
	// still rising without comparing two snapshots.
	LastTemplateMiss *time.Time `json:"last_template_miss"`
}

// Snapshot returns every tracked exporter, sorted by address, with the
// templates each holds in t (which may be nil).
func (r *Registry) Snapshot(t *decode.Templates) []Exporter {
	r.mu.RLock()
	out := make([]Exporter, 0, len(r.m))
	for a, e := range r.m {
		var miss *time.Time
		if ns := e.lastTemplateMiss.Load(); ns != 0 {
			t := time.Unix(0, ns)
			miss = &t
		}
		out = append(out, Exporter{
			Addr: a, Protocol: decode.Protocol(e.protocol.Load()).String(),
			FirstSeen: e.first, LastSeen: time.Unix(0, e.lastSeen.Load()),
			Packets: e.packets.Load(), Flows: e.flows.Load(), Bytes: e.bytes.Load(),
			DecodeErrors: e.decodeErrors.Load(), TemplatesMissing: e.templatesMiss.Load(),
			SamplingRate: e.samplingRate.Load(), LastTemplateMiss: miss,
		})
	}
	r.mu.RUnlock()
	if t != nil {
		for i := range out {
			out[i].Templates = t.Exporter(out[i].Addr)
		}
	}
	slices.SortFunc(out, func(a, b Exporter) int { return a.Addr.Compare(b.Addr) })
	return out
}

// Untracked counts datagrams from sources the registry had no room for.
func (r *Registry) Untracked() uint64 { return r.untracked.Load() }
