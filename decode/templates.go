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

// Templates holds every NetFlow v9 and IPFIX template the process has seen,
// shared by all Decoders. A template is keyed by the exporter that sent it,
// so two exporters reusing a template ID never collide, and a datagram
// decodes the same whichever socket received it.
type Templates struct {
	now func() time.Time

	mu sync.RWMutex
	m  map[templateKey]templateEntry
}

// NewTemplates returns an empty store.
func NewTemplates() *Templates {
	return &Templates{now: time.Now, m: make(map[templateKey]templateEntry)}
}

// Len reports how many templates are stored.
func (t *Templates) Len() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.m)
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
			delete(t.m, k)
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
}

var _ netflow.NetFlowTemplateSystem = (*exporterTemplates)(nil)

func (v *exporterTemplates) key(version uint16, domain uint32, id uint16) templateKey {
	return templateKey{exporter: v.exporter, version: version, domain: domain, templateID: id}
}

func (v *exporterTemplates) AddTemplate(version uint16, domain uint32, id uint16, template any) error {
	v.store.mu.Lock()
	v.store.m[v.key(version, domain, id)] = templateEntry{template: template, refreshed: v.store.now()}
	v.store.mu.Unlock()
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
	delete(v.store.m, k)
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
