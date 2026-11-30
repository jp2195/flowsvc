package decode

import (
	"net/netip"
	"sync"
	"time"

	"github.com/netsampler/goflow2/v2/decoders/netflow"
)

// templateKey identifies one template process-wide. GoFlow2's own key has
// no exporter in it, so a store shared by every exporter keys on this
// instead.
type templateKey struct {
	exporter   netip.Addr
	version    uint16
	domain     uint32
	templateID uint16
}

type templateEntry struct {
	template  any // a GoFlow2 template record; never leaves this package
	refreshed time.Time
}

// TemplateLimits bounds what the store accepts. Templates arrive in UDP
// datagrams, whose source address anyone can forge, so without bounds a
// stream of invented exporters, domains and template IDs grows the store
// until the process runs out of memory.
//
// A template over a limit is not stored, and the datagram that carried it
// counts it in Packet.TemplatesRejected; its data sets then count as
// TemplatesMissing. Refreshing a template already stored always succeeds.
type TemplateLimits struct {
	// Total is the most templates stored across all exporters.
	Total int
	// PerExporter is the most templates one exporter address may hold,
	// across all its observation domains.
	PerExporter int
	// Fields is the most fields (scope and option fields together, for an
	// options template) one template may describe.
	Fields int
}

// DefaultTemplateLimits are generous for real exporters, which send tens of
// templates of tens of fields each, while capping the store at a few tens
// of megabytes.
var DefaultTemplateLimits = TemplateLimits{Total: 65536, PerExporter: 1024, Fields: 512}

// Templates holds every NetFlow v9 and IPFIX template the process has seen,
// shared by all Decoders. A template is keyed by the exporter that sent it,
// so two exporters reusing a template ID never collide, and a datagram
// decodes the same whichever socket received it.
type Templates struct {
	now    func() time.Time
	limits TemplateLimits

	mu          sync.RWMutex
	m           map[templateKey]templateEntry
	perExporter map[netip.Addr]int
}

// NewTemplates returns an empty store with DefaultTemplateLimits.
func NewTemplates() *Templates { return NewTemplatesWithLimits(DefaultTemplateLimits) }

// NewTemplatesWithLimits returns an empty store with the given limits.
func NewTemplatesWithLimits(l TemplateLimits) *Templates {
	return &Templates{
		now: time.Now, limits: l,
		m:           make(map[templateKey]templateEntry),
		perExporter: make(map[netip.Addr]int),
	}
}

// remove deletes k, which must be present. The caller holds mu.
func (t *Templates) remove(k templateKey) {
	delete(t.m, k)
	if t.perExporter[k.exporter]--; t.perExporter[k.exporter] <= 0 {
		delete(t.perExporter, k.exporter)
	}
}

// templateFields is how many fields a GoFlow2 template record describes.
func templateFields(template any) int {
	switch r := template.(type) {
	case netflow.TemplateRecord:
		return len(r.Fields)
	case netflow.IPFIXOptionsTemplateRecord:
		return len(r.Scopes) + len(r.Options)
	case netflow.NFv9OptionsTemplateRecord:
		return len(r.Scopes) + len(r.Options)
	}
	return 0
}

// Len reports how many templates are stored.
func (t *Templates) Len() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.m)
}

// Exporter reports how many templates one exporter holds, across its
// observation domains.
func (t *Templates) Exporter(a netip.Addr) int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.perExporter[a]
}

// ExpiredTemplate names a template Expire removed.
type ExpiredTemplate struct {
	Exporter   netip.Addr
	Protocol   Protocol
	Domain     uint32
	TemplateID uint16
	Refreshed  time.Time
}

// Expire removes every template not refreshed since cutoff and returns what
// it removed. Exporters resend templates on their own schedule, so the
// caller picks cutoff from that schedule.
func (t *Templates) Expire(cutoff time.Time) []ExpiredTemplate {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []ExpiredTemplate
	for k, e := range t.m {
		if e.refreshed.Before(cutoff) {
			t.remove(k)
			p := ProtocolNetFlowV9
			if k.version == 10 {
				p = ProtocolIPFIX
			}
			out = append(out, ExpiredTemplate{
				Exporter: k.exporter, Protocol: p, Domain: k.domain,
				TemplateID: k.templateID, Refreshed: e.refreshed,
			})
		}
	}
	return out
}

// exporterTemplates is the view of Templates for one exporter, in the shape
// GoFlow2's decoder asks for. A Decoder keeps one and sets exporter before
// each datagram, so handing it to GoFlow2 allocates nothing.
type exporterTemplates struct {
	store    *Templates
	exporter netip.Addr
	rejected int // templates refused in the current datagram
}

var _ netflow.NetFlowTemplateSystem = (*exporterTemplates)(nil)

func (v *exporterTemplates) key(version uint16, domain uint32, id uint16) templateKey {
	return templateKey{exporter: v.exporter, version: version, domain: domain, templateID: id}
}

// AddTemplate stores a template unless it breaks a TemplateLimits bound.
// A refused template is counted, not returned as an error: an error here
// would make GoFlow2 abandon the rest of the datagram.
func (v *exporterTemplates) AddTemplate(version uint16, domain uint32, id uint16, template any) error {
	s := v.store
	k := v.key(version, domain, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.m[k]; !exists {
		if templateFields(template) > s.limits.Fields ||
			len(s.m) >= s.limits.Total ||
			s.perExporter[k.exporter] >= s.limits.PerExporter {
			v.rejected++
			return nil
		}
		s.perExporter[k.exporter]++
	} else if templateFields(template) > s.limits.Fields {
		// A refresh that grew past the field limit replaces nothing: the
		// old template is dropped rather than kept answering for data the
		// exporter now encodes differently.
		s.remove(k)
		v.rejected++
		return nil
	}
	s.m[k] = templateEntry{template: template, refreshed: s.now()}
	return nil
}

func (v *exporterTemplates) GetTemplate(version uint16, domain uint32, id uint16) (any, error) {
	v.store.mu.RLock()
	e, ok := v.store.m[v.key(version, domain, id)]
	v.store.mu.RUnlock()
	if !ok {
		return nil, netflow.ErrorTemplateNotFound
	}
	return e.template, nil
}

func (v *exporterTemplates) RemoveTemplate(version uint16, domain uint32, id uint16) (any, error) {
	v.store.mu.Lock()
	defer v.store.mu.Unlock()
	k := v.key(version, domain, id)
	e, ok := v.store.m[k]
	if !ok {
		return nil, netflow.ErrorTemplateNotFound
	}
	v.store.remove(k)
	return e.template, nil
}

// GetTemplates is part of GoFlow2's interface; its decoder never calls it.
// It returns this exporter's templates in GoFlow2's own key format.
func (v *exporterTemplates) GetTemplates() netflow.FlowBaseTemplateSet {
	v.store.mu.RLock()
	defer v.store.mu.RUnlock()
	out := make(netflow.FlowBaseTemplateSet)
	for k, e := range v.store.m {
		if k.exporter == v.exporter {
			out[uint64(k.version)<<48|uint64(k.domain)<<16|uint64(k.templateID)] = e.template
		}
	}
	return out
}
