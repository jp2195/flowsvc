package events

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/jp2195/flowsvc/sink"
)

// StoredFromConsumer reads how far flows are stored from flow-writer's place
// on the FLOWS stream: it acknowledges a batch once ClickHouse has it, so
// every batch before the oldest one unacknowledged is stored. With none
// waiting, that is every flow so far.
func StoredFromConsumer(js jetstream.JetStream) StoredUntil {
	return func(ctx context.Context) (time.Time, error) {
		fail := func(err error) (time.Time, error) {
			return time.Time{}, fmt.Errorf("events: how far %s is stored: %w", sink.StreamName, err)
		}
		// Before asking: what arrives meanwhile is not counted as stored.
		now := time.Now()
		c, err := js.Consumer(ctx, sink.StreamName, sink.WriterConsumer)
		if err != nil {
			return fail(err)
		}
		info := c.CachedInfo()
		if info.NumPending == 0 && info.NumAckPending == 0 {
			return now, nil
		}
		s, err := js.Stream(ctx, sink.StreamName)
		if err != nil {
			return fail(err)
		}
		// The next message there is: the stream's limits may have dropped
		// the very next one.
		m, err := s.GetMsg(ctx, info.AckFloor.Stream+1, jetstream.WithGetMsgSubject(">"))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return now, nil
		}
		if err != nil {
			return fail(err)
		}
		if m.Time.Before(now) {
			return m.Time, nil
		}
		return now, nil
	}
}
