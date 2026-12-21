package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/jp2195/flowsvc/events"
	"github.com/jp2195/flowsvc/sink"
)

const streamsFlags = "[-nats URL] [-nats-ca FILE] [-nats-cert FILE] [-nats-key FILE] " +
	"[-max-age DURATION] [-max-bytes N] [-replicas N] [-allow-lower-replicas] [-max-ack-pending N] [-ack-wait DURATION] " +
	"[-events-max-age DURATION]"

var errStreamsUsage = errors.New("usage: flowctl streams apply " + streamsFlags)

// cmdStreams implements `flowctl streams apply`: create the FLOWS stream,
// the flow-writer consumer and the FLOW_EVENTS stream flow-events publishes
// to, or bring them to this configuration. It is safe to re-run. An
// existing stream keeps its replica count unless -replicas asks for
// another, and a lower one is refused without -allow-lower-replicas:
// re-running the command with its defaults must never take a three-copy
// stream down to one.
func cmdStreams(args []string, stdout io.Writer) error {
	// The verb comes first, so it is consumed before the flags are parsed:
	// flag parsing stops at the first non-flag argument.
	if len(args) < 1 || args[0] != "apply" {
		return errStreamsUsage
	}
	fs := flag.NewFlagSet("streams apply", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	natsURL := natsURLFlag(fs)
	natsTLS := natsTLSFlags(fs)
	maxAge := fs.Duration("max-age", 24*time.Hour, "how long FLOWS keeps a batch: a replay window, not an archive")
	// nats-server checks MaxBytes against the free space of its store
	// directory, so the default has to fit an ordinary disk. A typical IPv4
	// flow encodes to about 132 bytes, so at 100k flows/s 10 GiB holds about
	// 13 minutes and a full 24h window needs about 1.1 TB: size it to the
	// disk and to the replay window wanted.
	maxBytes := fs.Int64("max-bytes", 10<<30, "FLOWS byte limit; the oldest batches go first when it is reached")
	replicas := fs.Int("replicas", 1, "FLOWS replicas (1 dev, 3 production). "+
		"Applies to a new stream; an existing one keeps its count unless this is set")
	allowLower := fs.Bool("allow-lower-replicas", false, "apply a -replicas lower than the existing stream's count")
	maxAckPending := fs.Int("max-ack-pending", sink.DefaultMaxAckPending, "batches the writer replicas may hold unacked")
	ackWait := fs.Duration("ack-wait", 60*time.Second, "how long a batch may go unacked before redelivery")
	eventsMaxAge := fs.Duration("events-max-age", 7*24*time.Hour, "how long FLOW_EVENTS keeps a derived event")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return errStreamsUsage
	}
	if *replicas < 1 || *maxBytes < 0 || *maxAge <= 0 || *maxAckPending < 1 || *ackWait <= 0 || *eventsMaxAge <= 0 {
		return errors.New("streams apply: -replicas, -max-age, -max-ack-pending, -ack-wait and -events-max-age must be positive, -max-bytes not negative")
	}
	explicit := false
	fs.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "replicas" })

	nc, err := natsDial(*natsURL, *natsTLS)
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		return fmt.Errorf("jetstream: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	n, err := planReplicas(ctx, js, sink.StreamName, *replicas, explicit, *allowLower)
	if err != nil {
		return err
	}
	en, err := planReplicas(ctx, js, events.StreamName, *replicas, explicit, *allowLower)
	if err != nil {
		return err
	}
	if err := sink.Ensure(ctx, js,
		sink.StreamOpts{MaxAge: *maxAge, MaxBytes: *maxBytes, Replicas: n},
		sink.ConsumerOpts{MaxAckPending: *maxAckPending, AckWait: *ackWait},
	); err != nil {
		return err
	}
	if err := events.Ensure(ctx, js, events.StreamOpts{MaxAge: *eventsMaxAge, Replicas: en}); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "ready: stream %s (%d replicas), consumer %s; stream %s (%d replicas)\n",
		sink.StreamName, n, sink.WriterConsumer, events.StreamName, en)
	return nil
}

// planReplicas decides a stream's replica count before anything changes. A
// new stream gets want. An existing one keeps its count unless want was set
// explicitly, and an explicit lower count is refused unless allowLower.
func planReplicas(ctx context.Context, js jetstream.JetStream, name string, want int, explicit, allowLower bool) (int, error) {
	s, err := js.Stream(ctx, name)
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		return want, nil
	}
	if err != nil {
		return 0, fmt.Errorf("stream %s: %w", name, err)
	}
	cur := s.CachedInfo().Config.Replicas
	switch {
	case !explicit:
		return cur, nil
	case want < cur && !allowLower:
		return 0, fmt.Errorf("refusing to lower %s from %d replicas to %d: this removes copies of data "+
			"the deployment relies on; pass -allow-lower-replicas to apply it", name, cur, want)
	}
	return want, nil
}
