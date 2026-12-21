package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	// StreamName is the stream every derived event is published to.
	StreamName = "FLOW_EVENTS"
	// SubjectPrefix starts every event's subject; one more token, the
	// event's Type, ends it.
	SubjectPrefix = "events.flow.v1"
)

// DuplicateWindow is how long FLOW_EVENTS remembers an event id. It covers
// the most two replicas' detections of one window can lie apart (a
// detector's interval plus its settle time), and a publish retried after
// an outage of a few minutes.
const DuplicateWindow = 30 * time.Minute

// StreamOpts sizes FLOW_EVENTS. Zero values take the defaults in
// StreamConfig.
type StreamOpts struct {
	// MaxAge is how long an event is kept. Default 7 days: events are few,
	// and flow-events rebuilds which exporters are silent from them.
	MaxAge time.Duration
	// Replicas: 1 for development, 3 in production. Default 1.
	Replicas int
}

// StreamConfig is the FLOW_EVENTS stream.
func StreamConfig(o StreamOpts) jetstream.StreamConfig {
	if o.MaxAge == 0 {
		o.MaxAge = 7 * 24 * time.Hour
	}
	if o.Replicas == 0 {
		o.Replicas = 1
	}
	return jetstream.StreamConfig{
		Name:        StreamName,
		Description: "flowsvc derived events, CloudEvents 1.0 in structured JSON (docs/events.md)",
		Subjects:    []string{SubjectPrefix + ".*"},
		Storage:     jetstream.FileStorage,
		Retention:   jetstream.LimitsPolicy,
		Discard:     jetstream.DiscardOld,
		MaxAge:      o.MaxAge,
		Replicas:    o.Replicas,
		Duplicates:  DuplicateWindow,
	}
}

// Ensure creates FLOW_EVENTS, or updates it to this configuration. It is
// idempotent.
func Ensure(ctx context.Context, js jetstream.JetStream, o StreamOpts) error {
	if _, err := js.CreateOrUpdateStream(ctx, StreamConfig(o)); err != nil {
		return fmt.Errorf("events: stream %s: %w", StreamName, err)
	}
	return nil
}

// Publisher publishes events to FLOW_EVENTS.
type Publisher struct{ js jetstream.JetStream }

// NewPublisher publishes through js.
func NewPublisher(js jetstream.JetStream) *Publisher { return &Publisher{js: js} }

// Publish stores e, once: its id is the message's Nats-Msg-Id, so a second
// publish of it within DuplicateWindow is acknowledged and not stored.
// It reports whether e was new.
func (p *Publisher) Publish(ctx context.Context, e Event) (bool, error) {
	t, ok := typeOf(e.Type)
	if !ok {
		return false, fmt.Errorf("events: publish: unknown type %q", e.Type)
	}
	body, err := e.Marshal()
	if err != nil {
		return false, fmt.Errorf("events: publish %s: %w", e.Type, err)
	}
	msg := &nats.Msg{Subject: t.Subject(), Data: body, Header: nats.Header{}}
	msg.Header.Set("Content-Type", ContentType)
	ack, err := p.js.PublishMsg(ctx, msg, jetstream.WithMsgID(e.ID), jetstream.WithExpectStream(StreamName))
	if err != nil {
		return false, fmt.Errorf("events: publish %s %s: %w", e.Type, e.Subject, err)
	}
	return !ack.Duplicate, nil
}

// read calls fn with every event on FLOW_EVENTS of the given types, oldest
// first, and returns once it has seen every one stored when it started.
func read(ctx context.Context, js jetstream.JetStream, types []Type, fn func(Event, json.RawMessage) error) error {
	subjects := make([]string, len(types))
	for i, t := range types {
		subjects[i] = t.Subject()
	}
	c, err := js.OrderedConsumer(ctx, StreamName, jetstream.OrderedConsumerConfig{FilterSubjects: subjects})
	if err != nil {
		return fmt.Errorf("events: read %s: %w", StreamName, err)
	}
	info, err := c.Info(ctx)
	if err != nil {
		return fmt.Errorf("events: read %s: %w", StreamName, err)
	}
	for left := info.NumPending; left > 0; {
		batch, err := c.Fetch(int(min(left, 500)), jetstream.FetchMaxWait(5*time.Second))
		if err != nil {
			return fmt.Errorf("events: read %s: %w", StreamName, err)
		}
		n := uint64(0)
		for m := range batch.Messages() {
			n++
			var e struct {
				Event
				Data json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(m.Data(), &e); err != nil {
				// Not one of ours, or damaged: it cannot be state.
				continue
			}
			if err := fn(e.Event, e.Data); err != nil {
				return err
			}
		}
		if err := batch.Error(); err != nil && !errors.Is(err, nats.ErrTimeout) {
			return fmt.Errorf("events: read %s: %w", StreamName, err)
		}
		if n == 0 {
			return fmt.Errorf("events: read %s: %d events still to read, and none came", StreamName, left)
		}
		left -= min(n, left)
	}
	return nil
}
