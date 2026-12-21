package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jp2195/netkit/natsutil/natstest"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/jp2195/flowsvc/events"
	"github.com/jp2195/flowsvc/sink"
)

func eventsStream(t *testing.T, url string) jetstream.StreamConfig {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, _ := jetstream.New(nc)
	s, err := js.Stream(context.Background(), events.StreamName)
	if err != nil {
		t.Fatal(err)
	}
	return s.CachedInfo().Config
}

// flowctl runs the CLI and returns its exit code and output.
func flowctl(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func streamConfig(t *testing.T, url string) (jetstream.StreamConfig, jetstream.ConsumerConfig) {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, _ := jetstream.New(nc)
	ctx := context.Background()
	s, err := js.Stream(ctx, sink.StreamName)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Consumer(ctx, sink.WriterConsumer)
	if err != nil {
		t.Fatal(err)
	}
	return s.CachedInfo().Config, c.CachedInfo().Config
}

func TestStreamsApply(t *testing.T) {
	url := natstest.RunServer(t).ClientURL()
	for i := range 2 { // the second run must change nothing and still succeed
		code, out, errOut := flowctl(t, "streams", "apply", "-nats", url,
			"-max-bytes", "1048576", "-max-age", "2h", "-max-ack-pending", "50", "-ack-wait", "90s", "-events-max-age", "48h")
		if code != 0 || !strings.Contains(out, "ready: stream FLOWS (1 replicas), consumer flow-writer; stream FLOW_EVENTS (1 replicas)") {
			t.Fatalf("run %d: exit %d, stdout %q, stderr %q", i+1, code, out, errOut)
		}
	}
	sc, cc := streamConfig(t, url)
	if sc.MaxBytes != 1<<20 || sc.MaxAge != 2*time.Hour || sc.Replicas != 1 {
		t.Errorf("stream: max bytes %d, max age %v, replicas %d", sc.MaxBytes, sc.MaxAge, sc.Replicas)
	}
	if cc.MaxAckPending != 50 || cc.AckWait != 90*time.Second {
		t.Errorf("consumer: max ack pending %d, ack wait %v", cc.MaxAckPending, cc.AckWait)
	}
	if ec := eventsStream(t, url); ec.MaxAge != 48*time.Hour || ec.Replicas != 1 || ec.Subjects[0] != "events.flow.v1.*" {
		t.Errorf("events stream: max age %v, replicas %d, subjects %v", ec.MaxAge, ec.Replicas, ec.Subjects)
	}
}

// TestStreamsApplyKeepsReplicas: against a three-node cluster, re-running
// apply with its defaults keeps three copies, and lowering them takes an
// explicit -allow-lower-replicas.
func TestStreamsApplyKeepsReplicas(t *testing.T) {
	c := natstest.RunCluster(t)
	url := c.Servers[0].ClientURL()
	apply := func(extra ...string) (int, string) {
		args := append([]string{"streams", "apply", "-nats", url, "-max-bytes", "1048576"}, extra...)
		code, _, errOut := flowctl(t, args...)
		return code, errOut
	}
	replicas := func() int {
		sc, _ := streamConfig(t, url)
		return sc.Replicas
	}

	if code, errOut := apply("-replicas", "3"); code != 0 {
		t.Fatalf("apply -replicas 3: exit %d: %s", code, errOut)
	}
	if code, errOut := apply(); code != 0 || replicas() != 3 || eventsStream(t, url).Replicas != 3 {
		t.Fatalf("re-run with defaults: exit %d (%s), replicas %d and %d; want 3 kept", code, errOut, replicas(), eventsStream(t, url).Replicas)
	}
	code, errOut := apply("-replicas", "1")
	if code != 1 || !strings.Contains(errOut, "refusing to lower FLOWS from 3 replicas to 1") || replicas() != 3 {
		t.Fatalf("explicit lower without the flag: exit %d (%s), replicas %d", code, errOut, replicas())
	}
	if code, errOut := apply("-replicas", "1", "-allow-lower-replicas"); code != 0 || replicas() != 1 || eventsStream(t, url).Replicas != 1 {
		t.Fatalf("explicit lower with the flag: exit %d (%s), replicas %d", code, errOut, replicas())
	}
}

func TestStreamsUsage(t *testing.T) {
	for _, args := range [][]string{
		{"streams"},
		{"streams", "create"},
		{"streams", "apply", "extra"},
		{"streams", "apply", "-no-such-flag"},
	} {
		if code, _, errOut := flowctl(t, args...); code != 1 || !strings.Contains(errOut, "usage: flowctl streams apply") {
			t.Errorf("%v: exit %d, stderr %q; want 1 and usage", args, code, errOut)
		}
	}
	for _, args := range [][]string{
		{"streams", "apply", "-replicas", "0"},
		{"streams", "apply", "-max-bytes", "-1"},
		{"streams", "apply", "-ack-wait", "0s"},
	} {
		if code, _, errOut := flowctl(t, args...); code != 1 || !strings.Contains(errOut, "must be positive") {
			t.Errorf("%v: exit %d, stderr %q; want a value error", args, code, errOut)
		}
	}
	if code, _, errOut := flowctl(t, "nonsense"); code != 2 || !strings.Contains(errOut, "flowctl streams apply") {
		t.Errorf("unknown command: exit %d, stderr %q", code, errOut)
	}
}

// TestStreamsApplyRedactsCredentials: a NATS URL with a password that
// cannot be reached must not print the password.
func TestStreamsApplyRedactsCredentials(t *testing.T) {
	code, _, errOut := flowctl(t, "streams", "apply", "-nats", "nats://flow:hunter2@127.0.0.1:1")
	if code != 1 || strings.Contains(errOut, "hunter2") {
		t.Errorf("exit %d, stderr %q; want an error without the password", code, errOut)
	}
}
