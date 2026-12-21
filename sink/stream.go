// Package sink publishes flow.v1 batches to NATS JetStream and defines the
// stream and consumer they travel through.
//
// One stream, FLOWS, holds every batch on subjects
// flows.v1.<collector_id>.<exporter>, so a consumer can replay or follow one
// collector or one exporter. The writer reads it through one durable pull
// consumer that every writer replica shares.
package sink

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	// StreamName is the stream every flow batch is published to.
	StreamName = "FLOWS"
	// SubjectPrefix starts every flow batch subject.
	SubjectPrefix = "flows.v1"
	// WriterConsumer is the durable pull consumer flow-writer reads with.
	WriterConsumer = "flow-writer"
)

// ErrCollectorID rejects a collector ID that cannot be a subject token.
var ErrCollectorID = errors.New("sink: collector ID must be 1 to 64 letters, digits, '-' or '_'")

// ValidCollectorID reports whether id can name a collector: it becomes one
// token of every subject the collector publishes on and part of every
// message ID, so it may hold no NATS separators or wildcards.
func ValidCollectorID(id string) error {
	if len(id) == 0 || len(id) > 64 {
		return ErrCollectorID
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return ErrCollectorID
		}
	}
	return nil
}

// ExporterToken is an exporter address as one subject token: the address
// with '.' and ':' replaced by '_', since '.' separates tokens. An
// IPv4-mapped IPv6 address is written as IPv4, and a zone is dropped.
func ExporterToken(a netip.Addr) string {
	s := a.Unmap().WithZone("").String()
	return strings.NewReplacer(".", "_", ":", "_").Replace(s)
}

// Subject is the subject a collector publishes an exporter's batches on.
func Subject(collectorID string, exporter netip.Addr) string {
	return SubjectPrefix + "." + collectorID + "." + ExporterToken(exporter)
}

// StreamOpts sizes FLOWS. Zero values take the defaults in StreamConfig.
type StreamOpts struct {
	// MaxAge is how long a batch is kept: a replay window, not an archive.
	// Default 24h.
	MaxAge time.Duration
	// MaxBytes caps the stream's storage; size it to the disk. 0 means no
	// cap beyond MaxAge.
	MaxBytes int64
	// Replicas: 1 for development, 3 in production. Default 1.
	Replicas int
}

// DuplicateWindow is how long JetStream remembers a message ID and answers
// a re-publish of it as a duplicate. A publish retried within it is stored
// once.
const DuplicateWindow = 2 * time.Minute

// StreamConfig is the FLOWS stream. Discarding old batches when full means
// ingest never stalls on a full stream: the oldest replay window is what
// gives.
func StreamConfig(o StreamOpts) jetstream.StreamConfig {
	if o.MaxAge == 0 {
		o.MaxAge = 24 * time.Hour
	}
	if o.Replicas == 0 {
		o.Replicas = 1
	}
	maxBytes := o.MaxBytes
	if maxBytes == 0 {
		maxBytes = -1
	}
	return jetstream.StreamConfig{
		Name:       StreamName,
		Subjects:   []string{SubjectPrefix + ".*.*"},
		Storage:    jetstream.FileStorage,
		Retention:  jetstream.LimitsPolicy,
		Discard:    jetstream.DiscardOld,
		MaxAge:     o.MaxAge,
		MaxBytes:   maxBytes,
		Replicas:   o.Replicas,
		Duplicates: DuplicateWindow,
	}
}

// DefaultMaxAckPending is ConsumerOpts.MaxAckPending's default. A thousand
// exporters, two datagrams a second each, make about 2,000 batches a second.
const DefaultMaxAckPending = 20_000

// ConsumerOpts tunes the writer's consumer. Zero values take the defaults
// in WriterConsumerConfig.
type ConsumerOpts struct {
	// MaxAckPending bounds the batches handed out and not yet acked across
	// all writer replicas; with that many out, JetStream delivers no more
	// until some are acked. A writer inserts about once a second, so this
	// is close to the most batches a second the fleet can write. A batch
	// holds one exporter's flows of 200 ms, so their number follows the
	// number of exporters, not the flow rate. Default
	// DefaultMaxAckPending.
	MaxAckPending int
	// AckWait is how long a batch may go unacked before redelivery. It
	// must cover a ClickHouse insert. Default 60s.
	AckWait time.Duration
}

// WriterConsumerConfig is the durable pull consumer every flow-writer
// replica shares. Acks are explicit: the writer acks a batch only after
// the insert holding it has committed.
func WriterConsumerConfig(o ConsumerOpts) jetstream.ConsumerConfig {
	if o.MaxAckPending == 0 {
		o.MaxAckPending = DefaultMaxAckPending
	}
	if o.AckWait == 0 {
		o.AckWait = 60 * time.Second
	}
	return jetstream.ConsumerConfig{
		Durable:       WriterConsumer,
		Description:   "flow-writer: FLOWS to ClickHouse",
		AckPolicy:     jetstream.AckExplicitPolicy,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckWait:       o.AckWait,
		MaxAckPending: o.MaxAckPending,
	}
}

// Ensure creates FLOWS and the writer's consumer, or updates them to this
// configuration. It is idempotent: running it again changes nothing.
func Ensure(ctx context.Context, js jetstream.JetStream, so StreamOpts, co ConsumerOpts) error {
	if _, err := js.CreateOrUpdateStream(ctx, StreamConfig(so)); err != nil {
		return fmt.Errorf("sink: stream %s: %w", StreamName, err)
	}
	if _, err := js.CreateOrUpdateConsumer(ctx, StreamName, WriterConsumerConfig(co)); err != nil {
		return fmt.Errorf("sink: consumer %s: %w", WriterConsumer, err)
	}
	return nil
}
