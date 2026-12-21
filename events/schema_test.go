package events

import (
	"bytes"
	"context"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/jp2195/flowsvc/query"
)

func compileSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(SchemaJSON))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	if err := c.AddResource("events.v1.json", doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("events.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func validate(t *testing.T, s *jsonschema.Schema, body []byte) error {
	t.Helper()
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return s.Validate(v)
}

// everyEvent is one of each type, as the detectors make them.
func everyEvent(t *testing.T) []Event {
	t.Helper()
	pub := &fakePub{}
	now := time.Date(2026, 12, 21, 12, 17, 10, 0, time.UTC)
	cur := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	ip := netip.MustParseAddr("2001:db8::7")
	src := &fakeSource{
		exporters: []query.ExporterTraffic{{IP: ip, Name: "edge2", Site: "fra1", LastSeen: now.Add(-time.Hour)}},
		ranks: map[string][]query.Row{
			rankKey([]string{"src_as"}, cur):                                    rows(uint32(64496), 9e9, uint32(64500), 5e9),
			rankKey([]string{"src_as"}, cur.Add(-15*time.Minute)):               rows(uint32(64496), 8e9, uint32(64502), 2e9),
			rankKey([]string{"src_site", "dst_site"}, cur):                      pairs("ams1", "fra1", 30e6, "lon1", "nyc1", 50e6),
			rankKey([]string{"src_site", "dst_site"}, cur.Add(-7*24*time.Hour)): pairs("ams1", "fra1", 10e6),
		},
	}
	r := newTestRunner(t, defaults(t), src, pub, &now)
	r.Tick(context.Background())
	src.exporters[0] = query.ExporterTraffic{IP: ip, Name: "edge2", Site: "fra1", LastSeen: now.Add(time.Minute), Recent: true}
	now = now.Add(2 * time.Minute)
	r.Tick(context.Background())
	seen := map[string]bool{}
	for _, e := range pub.events {
		seen[e.Type] = true
	}
	for _, ty := range Types {
		if !seen[ty.CEType()] {
			t.Fatalf("no %s among %v", ty, pub.types())
		}
	}
	return pub.events
}

// TestEventsMatchTheSchema: every event the detectors publish is valid
// against the schema the contract publishes.
func TestEventsMatchTheSchema(t *testing.T) {
	s := compileSchema(t)
	for _, e := range everyEvent(t) {
		b, err := e.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := validate(t, s, b); err != nil {
			t.Errorf("%s %s does not match the schema: %v\n%s", e.Type, e.Subject, err, b)
		}
	}
}

// TestSchemaRefuses: the schema is not so loose that anything passes.
func TestSchemaRefuses(t *testing.T) {
	s := compileSchema(t)
	e := everyEvent(t)[0]
	b, _ := e.Marshal()
	for name, edit := range map[string]func(map[string]any){
		"no data":             func(m map[string]any) { delete(m, "data") },
		"another version":     func(m map[string]any) { m["specversion"] = "0.3" },
		"unknown type":        func(m map[string]any) { m["type"] = "flow.v1.something_else" },
		"short id":            func(m map[string]any) { m["id"] = "abc" },
		"local time":          func(m map[string]any) { m["time"] = "2026-12-21T12:00:00+01:00" },
		"data of the type":    func(m map[string]any) { delete(m["data"].(map[string]any), "last_seen") },
		"another type's data": func(m map[string]any) { m["type"] = "flow.v1.top_talker_shift" },
		"silence under 60 s":  func(m map[string]any) { m["data"].(map[string]any)["silent_after_seconds"] = 5 },
	} {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		edit(m)
		bad, _ := json.Marshal(m)
		if err := validate(t, s, bad); err == nil {
			t.Errorf("%s: accepted %s", name, bad)
		}
	}
	// The contract's own $id is where the file is published.
	if !strings.Contains(string(SchemaJSON), `"$id": "https://github.com/jp2195/flowsvc/blob/main/events/schema/events.v1.json"`) {
		t.Error("$id moved")
	}
}
