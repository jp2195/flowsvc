package decode

import (
	"net/netip"
	"time"

	"github.com/netsampler/goflow2/v2/decoders/netflow"
)

// SavedTemplate is one stored template in a form that can be written out and
// read back, so that a restarted collector decodes at once instead of
// waiting for every exporter to resend, which some do every 30 minutes.
type SavedTemplate struct {
	Exporter  netip.Addr `json:"exporter"`
	Version   uint16     `json:"version"`
	Domain    uint32     `json:"domain"`
	ID        uint16     `json:"id"`
	Refreshed time.Time  `json:"refreshed"`
	// Options marks an options template, the only kind with Scopes.
	Options bool         `json:"options,omitempty"`
	Scopes  []SavedField `json:"scopes,omitempty"`
	Fields  []SavedField `json:"fields"`
}

// SavedField is one field of a SavedTemplate.
type SavedField struct {
	ID         uint16 `json:"id"`
	Length     uint16 `json:"length"`
	Enterprise uint32 `json:"enterprise,omitempty"`
	// HasEnterprise tells enterprise number 0 from none.
	HasEnterprise bool `json:"has_enterprise,omitempty"`
}

func saveFields(fs []netflow.Field) []SavedField {
	out := make([]SavedField, len(fs))
	for i, f := range fs {
		out[i] = SavedField{ID: f.Type, Length: f.Length, Enterprise: f.Pen, HasEnterprise: f.PenProvided}
	}
	return out
}

func loadFields(fs []SavedField) []netflow.Field {
	out := make([]netflow.Field, len(fs))
	for i, f := range fs {
		out[i] = netflow.Field{Type: f.ID, Length: f.Length, Pen: f.Enterprise, PenProvided: f.HasEnterprise}
	}
	return out
}

// Save returns every stored template.
func (t *Templates) Save() []SavedTemplate {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]SavedTemplate, 0, len(t.m))
	for k, e := range t.m {
		s := SavedTemplate{Exporter: k.exporter, Version: k.version, Domain: k.domain, ID: k.templateID, Refreshed: e.refreshed}
		switch r := e.template.(type) {
		case netflow.TemplateRecord:
			s.Fields = saveFields(r.Fields)
		case netflow.NFv9OptionsTemplateRecord:
			s.Options, s.Scopes, s.Fields = true, saveFields(r.Scopes), saveFields(r.Options)
		case netflow.IPFIXOptionsTemplateRecord:
			s.Options, s.Scopes, s.Fields = true, saveFields(r.Scopes), saveFields(r.Options)
		default:
			continue
		}
		out = append(out, s)
	}
	return out
}

// Restore stores the templates in saved that were refreshed since cutoff,
// within the store's limits, and returns how many it took. A template the
// store already has came from the exporter since, and stays.
func (t *Templates) Restore(saved []SavedTemplate, cutoff time.Time) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, s := range saved {
		e := templateEntry{refreshed: s.Refreshed}
		scopes, fields := loadFields(s.Scopes), loadFields(s.Fields)
		// The decoder reads the fields and not the counts beside them, which
		// are set as the exporter sent them all the same.
		switch {
		case !s.Options:
			e.template = netflow.TemplateRecord{TemplateId: s.ID, FieldCount: uint16(len(fields)), Fields: fields}
		case s.Version == 9:
			e.template = netflow.NFv9OptionsTemplateRecord{TemplateId: s.ID,
				ScopeLength: uint16(4 * len(scopes)), OptionLength: uint16(4 * len(fields)), Scopes: scopes, Options: fields}
		default:
			e.template = netflow.IPFIXOptionsTemplateRecord{TemplateId: s.ID,
				FieldCount: uint16(len(scopes) + len(fields)), ScopeFieldCount: uint16(len(scopes)), Scopes: scopes, Options: fields}
		}
		k := templateKey{exporter: s.Exporter, version: s.Version, domain: s.Domain, templateID: s.ID}
		if _, have := t.m[k]; have || s.Refreshed.Before(cutoff) {
			continue
		}
		if t.put(k, e) {
			n++
		}
	}
	return n
}
