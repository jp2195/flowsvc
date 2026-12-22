// Package events defines the derived events flowsvc publishes for other
// systems, and detects them from the flows ClickHouse holds.
//
// Raw flows travel as protobuf FlowBatch on FLOWS; what is derived from them
// travels as CloudEvents 1.0 in structured JSON mode on the FLOW_EVENTS
// stream, one subject per type:
//
//	events.flow.v1.exporter_silent      an exporter stopped sending flows
//	events.flow.v1.exporter_resumed     a silent exporter sends again
//	events.flow.v1.top_talker_shift     an AS entered or left the top talkers
//	events.flow.v1.site_traffic_change  traffic between two sites moved
//
// Each event's id is derived from what it reports and the deployment it
// describes, never from when or by which process it was detected, and is published as the message's Nats-Msg-Id: a retry,
// or a second flow-events replica detecting the same thing, is stored once.
//
// docs/events.md is the contract, and schema/events.v1.json (SchemaJSON) the
// JSON Schema every event is valid against.
package events

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// SpecVersion is the CloudEvents version every event follows.
const SpecVersion = "1.0"

// ContentType is a structured-mode CloudEvent's media type, sent as the
// message's Content-Type header.
const ContentType = "application/cloudevents+json"

// Type is an event's kind: its CloudEvents type and the last token of its
// subject.
type Type string

// The event types. Each is versioned with its subject: a change to a type's
// data that a consumer could trip on is a new type, never an edit.
const (
	ExporterSilent    Type = "exporter_silent"
	ExporterResumed   Type = "exporter_resumed"
	TopTalkerShift    Type = "top_talker_shift"
	SiteTrafficChange Type = "site_traffic_change"
)

// Types lists every type, in the order the contract documents them.
var Types = []Type{ExporterSilent, ExporterResumed, TopTalkerShift, SiteTrafficChange}

// CEType is t's CloudEvents type attribute: the subject without its
// "events." root, so the type names its own version.
func (t Type) CEType() string { return "flow.v1." + string(t) }

// Subject is the NATS subject events of type t are published on.
func (t Type) Subject() string { return SubjectPrefix + "." + string(t) }

// Event is one CloudEvent, structured mode. Data is the type's payload:
// ExporterSilentData, ExporterResumedData, TopTalkerShiftData or
// SiteTrafficChangeData.
type Event struct {
	SpecVersion     string    `json:"specversion"`
	ID              string    `json:"id"`
	Source          string    `json:"source"`
	Type            string    `json:"type"`
	Subject         string    `json:"subject"`
	Time            time.Time `json:"time"`
	DataContentType string    `json:"datacontenttype"`
	Data            any       `json:"data"`
}

// newEvent is an event of type t about subject, at time at, with an id
// derived from source, t, subject and key: the same detection always has the
// same id, whichever process makes it and whenever, and no other
// deployment's has it.
func newEvent(source string, t Type, subject string, at time.Time, key string, data any) Event {
	return Event{
		SpecVersion:     SpecVersion,
		ID:              eventID(t, source, subject, key),
		Source:          source,
		Type:            t.CEType(),
		Subject:         subject,
		Time:            at.UTC(),
		DataContentType: "application/json",
		Data:            data,
	}
}

// eventID is 32 hex digits of SHA-256 over the parts, each ended by a NUL
// so no two different part lists hash the same input.
func eventID(t Type, parts ...string) string {
	h := sha256.New()
	h.Write([]byte(t))
	h.Write([]byte{0})
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// Marshal is e as its message body.
func (e Event) Marshal() ([]byte, error) { return json.Marshal(e) }

// typeOf is the Type of a CloudEvents type attribute, and whether it is one
// of this package's.
func typeOf(ceType string) (Type, bool) {
	s, ok := strings.CutPrefix(ceType, "flow.v1.")
	if !ok {
		return "", false
	}
	for _, t := range Types {
		if string(t) == s {
			return t, true
		}
	}
	return "", false
}

// Window is a half-open time range, [From, To).
type Window struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// ExporterSilentData is an exporter_silent event's data. The event's
// subject is the exporter's address.
type ExporterSilentData struct {
	Exporter string `json:"exporter"`
	// Name and Site are reference data's; "" when it has none.
	Name string `json:"name"`
	Site string `json:"site"`
	// LastSeen is when its last flow arrived, to the minute: the start of
	// the minute it was in.
	LastSeen time.Time `json:"last_seen"`
	// SilentAfterSeconds is the silence that makes an exporter silent.
	SilentAfterSeconds int64 `json:"silent_after_seconds"`
}

// ExporterResumedData is an exporter_resumed event's data, for an exporter
// an exporter_silent event reported. The event's subject is its address.
type ExporterResumedData struct {
	Exporter string `json:"exporter"`
	Name     string `json:"name"`
	Site     string `json:"site"`
	// SilentSince is the silent event's last_seen; LastSeen is the newest
	// flow now, to the nanosecond.
	SilentSince time.Time `json:"silent_since"`
	LastSeen    time.Time `json:"last_seen"`
	// SilentSeconds is LastSeen less SilentSince, in whole seconds: about
	// how long it sent nothing.
	SilentSeconds int64 `json:"silent_seconds"`
}

// Talker is one key of a ranking: an AS number, its rank from 1, and its
// rate in bits per second over the window.
type Talker struct {
	AS   uint32  `json:"as"`
	Rank int     `json:"rank"`
	BPS  float64 `json:"bps"`
}

// TopTalkerShiftData is a top_talker_shift event's data: the ranking of one
// dimension over a window against the window before it. The event's subject
// is the dimension, src_as or dst_as.
type TopTalkerShiftData struct {
	Dimension      string `json:"dimension"`
	Limit          int    `json:"limit"`
	Window         Window `json:"window"`
	PreviousWindow Window `json:"previous_window"`
	// Entered are in Top and were not in PreviousTop; Left the reverse,
	// with their previous rank and rate. Either may be empty, not both.
	Entered     []Talker `json:"entered"`
	Left        []Talker `json:"left"`
	Top         []Talker `json:"top"`
	PreviousTop []Talker `json:"previous_top"`
}

// SiteTrafficChangeData is a site_traffic_change event's data: traffic from
// one site to another over a window against the same window a baseline
// offset earlier. The event's subject is "<src_site>-><dst_site>".
type SiteTrafficChangeData struct {
	SrcSite        string `json:"src_site"`
	DstSite        string `json:"dst_site"`
	Window         Window `json:"window"`
	BaselineWindow Window `json:"baseline_window"`
	// BPS and BaselineBPS are bits per second over each window.
	BPS         float64 `json:"bps"`
	BaselineBPS float64 `json:"baseline_bps"`
	// Change is (BPS - BaselineBPS) / BaselineBPS: 0.5 is half again, -0.5
	// half. Null when the baseline is 0, as for a pair new since then.
	Change *float64 `json:"change"`
}
