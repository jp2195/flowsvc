package decode

import (
	"errors"
	"testing"
	"time"
)

// expandedSampleClaiming builds an expanded flow sample whose header claims
// count flow records but carries only the records given.
func expandedSampleClaiming(count uint32, records ...[]byte) []byte {
	b := wbuf{}.u32(1).u32(0).u32(3).u32(1).u32(10).u32(0).
		u32(0).u32(1).u32(0).u32(2).u32(count)
	for _, r := range records {
		b = b.raw(r)
	}
	return wbuf{}.u32(3).u32(uint32(len(b))).raw(b)
}

// TestSFlowExpandedRecordCountIsBounded: GoFlow2 sizes an expanded flow
// sample's records from the count the datagram claims, with no bound, so
// Decode rejects an implausible count before GoFlow2 sees it.
func TestSFlowExpandedRecordCountIsBounded(t *testing.T) {
	rec := sflowExtSwitch(1, 2)
	for _, tc := range []struct {
		name   string
		sample []byte
	}{
		{"over the 1000-record limit", expandedSampleClaiming(1001)},
		// One 24-byte record leaves room for at most three 8-byte record headers.
		{"more records than its length holds", expandedSampleClaiming(4, rec)},
		{"a million records in a few bytes", expandedSampleClaiming(1 << 20)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := NewDecoder(NewTemplates())
			p, err := d.Decode(exporterA, sflowDatagram(ip4("192.0.2.9"), 0, tc.sample))
			var de *Error
			if !errors.As(err, &de) || de.Protocol != ProtocolSFlowV5 || p != nil {
				t.Fatalf("Decode = %v, %v; want an sFlow *Error", p, err)
			}
		})
	}
	// The same sample with an honest count still decodes.
	d := NewDecoder(NewTemplates())
	p := mustDecode(t, d, exporterA, sflowDatagram(ip4("192.0.2.9"), 0, expandedSampleClaiming(1, rec)))
	if len(p.Records) != 1 {
		t.Fatalf("honest count: %d records, want 1", len(p.Records))
	}
}

func tmplWithFields(id uint16, n int) []byte {
	fs := make([]tfield, n)
	for i := range fs {
		fs[i] = tfield{id: uint16(i + 1), length: 1}
	}
	return templateRecord(id, fs...)
}

func TestTemplateLimits(t *testing.T) {
	store := NewTemplatesWithLimits(TemplateLimits{Total: 3, PerExporter: 2, Fields: 4})
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	d := NewDecoder(store)
	three := func(a, b, c uint16) []byte {
		return set(0, append(append(tmplWithFields(a, 2), tmplWithFields(b, 2)...), tmplWithFields(c, 2)...))
	}

	// Exporter A offers three templates; its limit is two.
	p := mustDecode(t, d, exporterA, netflowV9(1, three(256, 257, 258)))
	if p.TemplatesRejected != 1 || store.Len() != 2 || store.Exporter(exporterA) != 2 || store.Exporter(exporterB) != 0 {
		t.Fatalf("per-exporter limit: rejected = %d, stored = %d (A %d, B %d); want 1, 2 (2, 0)",
			p.TemplatesRejected, store.Len(), store.Exporter(exporterA), store.Exporter(exporterB))
	}
	// The refused template's data counts as missing, not as an error.
	if p := mustDecode(t, d, exporterA, netflowV9(1, set(258, []byte{1, 2}))); p.TemplatesMissing != 1 {
		t.Errorf("data for a refused template: missing = %d, want 1", p.TemplatesMissing)
	}
	// Refreshing a stored template at the limit is not a new one.
	if p := mustDecode(t, d, exporterA, netflowV9(1, set(0, tmplWithFields(256, 2)))); p.TemplatesRejected != 0 {
		t.Errorf("refresh at the limit: rejected = %d, want 0", p.TemplatesRejected)
	}

	// Exporter B takes the last slot of the total, then hits it.
	p = mustDecode(t, d, exporterB, netflowV9(1, set(0, append(tmplWithFields(256, 2), tmplWithFields(257, 2)...))))
	if p.TemplatesRejected != 1 || store.Len() != 3 {
		t.Fatalf("total limit: rejected = %d, stored = %d; want 1, 3", p.TemplatesRejected, store.Len())
	}

	// Expiry frees slots for the exporter that held them.
	now = now.Add(time.Hour)
	mustDecode(t, d, exporterB, netflowV9(1, set(0, tmplWithFields(256, 2)))) // B refreshes its one
	if gone := store.Expire(now.Add(-time.Minute)); len(gone) != 2 {
		t.Fatalf("Expire removed %d, want exporter A's 2", len(gone))
	}
	if p := mustDecode(t, d, exporterA, netflowV9(1, three(300, 301, 302))); p.TemplatesRejected != 1 {
		t.Errorf("after expiry: rejected = %d, want 1 (two fit again)", p.TemplatesRejected)
	}
}

func TestTemplateFieldLimit(t *testing.T) {
	store := NewTemplatesWithLimits(TemplateLimits{Total: 10, PerExporter: 10, Fields: 4})
	d := NewDecoder(store)
	if p := mustDecode(t, d, exporterA, netflowV9(1, set(0, tmplWithFields(256, 5)))); p.TemplatesRejected != 1 || store.Len() != 0 {
		t.Fatalf("5 fields over a limit of 4: rejected = %d, stored = %d", p.TemplatesRejected, store.Len())
	}
	// A stored template refreshed past the limit is dropped, not kept: the
	// exporter now encodes its data differently.
	mustDecode(t, d, exporterA, netflowV9(1, set(0, tmplWithFields(257, 4))))
	if p := mustDecode(t, d, exporterA, netflowV9(1, set(0, tmplWithFields(257, 5)))); p.TemplatesRejected != 1 || store.Len() != 0 {
		t.Fatalf("refresh past the limit: rejected = %d, stored = %d; want 1, 0", p.TemplatesRejected, store.Len())
	}
	// Options templates count scope and option fields together.
	opts := ipfixOptionsTemplate(400, []tfield{{id: 302, length: 4}, {id: 10, length: 4}},
		[]tfield{{id: 305, length: 4}, {id: 34, length: 4}, {id: 50, length: 4}})
	if p := mustDecode(t, d, exporterA, ipfix(1, set(3, opts))); p.TemplatesRejected != 1 {
		t.Errorf("options template of 2+3 fields: rejected = %d, want 1", p.TemplatesRejected)
	}
}
