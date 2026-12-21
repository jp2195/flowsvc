package events

import _ "embed"

// SchemaJSON is the JSON Schema (2020-12) of every event, and part of the
// contract docs/events.md describes: a consumer can validate a message
// against it, and this package's tests hold every event to it.
//
//go:embed schema/events.v1.json
var SchemaJSON []byte
