package query

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"

	"github.com/jp2195/flowsvc/chtest"
)

// TestCompleteRange: an answer says which part of its range every flow is
// stored for: not what has expired or came before the first flow, and not
// the minute still filling.
func TestCompleteRange(t *testing.T) {
	l := setupLive(t)
	from := l.base
	check := func(name string, tr, got TimeRange, wantFrom, wantTo time.Time) {
		t.Helper()
		if !got.From.Equal(wantFrom) || !got.To.Equal(wantTo) {
			t.Errorf("%s: %s..%s of %s..%s, want %s..%s", name, got.From, got.To, tr.From, tr.To, wantFrom, wantTo)
		}
	}
	hour := TimeRange{From: from, To: from.Add(time.Hour)}
	ts := l.run(t, TimeseriesRequest{TimeRange: hour, Granularity: "1m"})
	check("nothing stored", hour, ts.Complete, from, from)

	// Flows from 10 minutes in, the newest 40 minutes in.
	l.q = New(l.q.pool, l.db)
	l.insert(t, flow{10*time.Minute + 5*time.Second, "198.51.100.1", "203.0.113.1", 64496, 64511, 1000, 1000, 10},
		flow{40*time.Minute + 5*time.Second, "198.51.100.1", "203.0.113.1", 64496, 64511, 1000, 1000, 10})
	at := func(m int) time.Time { return from.Add(time.Duration(m) * time.Minute) }
	for _, gran := range []string{"10s", "1m"} { // raw and rollup_1m
		ts = l.run(t, TimeseriesRequest{TimeRange: hour, Granularity: gran})
		check(gran, hour, ts.Complete, at(10), at(40))
	}
	ts = l.run(t, TimeseriesRequest{TimeRange: hour, Granularity: "1h"})
	check("1h", hour, ts.Complete, from, at(40))
	inside := TimeRange{From: at(20), To: at(30)}
	top, err := l.q.TopN(context.Background(), TopNRequest{TimeRange: inside, Metric: MetricBytes, Dimensions: []string{"src_as"}})
	if err != nil {
		t.Fatal(err)
	}
	check("inside", inside, top.Complete, at(20), at(30))
	before := TimeRange{From: at(-60), To: at(-30)}
	sk, err := l.q.Sankey(context.Background(), SankeyRequest{TimeRange: before, Metric: MetricBytes, Dimensions: []string{"src_as", "dst_as"}})
	if err != nil {
		t.Fatal(err)
	}
	check("before the first flow", before, sk.Complete, at(-30), at(-30))
}

// TestHeldReadsLittle: asking what a table holds reads a few granules, not
// the table.
func TestHeldReadsLittle(t *testing.T) {
	l := setupLive(t)
	chtest.Exec(t, l.c, "INSERT INTO "+l.db+".ingest (ts, exporter_ip, flow_type, bytes, packets) SELECT "+
		"now64(9) - toIntervalMillisecond(number * 40), toIPv6('192.0.2.1'), 'ipfix', 1, 1 FROM numbers(2000000)")
	var read uint64
	ctx := context.Background()
	for _, src := range []Source{SourceRaw, SourceRollup1m, SourceRollup1h} {
		if _, err := l.q.held(ctx, src); err != nil {
			t.Fatal(err)
		}
	}
	chtest.Exec(t, l.c, "SYSTEM FLUSH LOGS query_log")
	var rows proto.ColUInt64
	if err := l.c.Do(ctx, ch.Query{
		Body:   "SELECT max(read_rows) AS r FROM system.query_log WHERE type = 'QueryFinish' AND query LIKE '%AS oldest%" + l.db + "%'",
		Result: proto.Results{{Name: "r", Data: &rows}},
	}); err != nil {
		t.Fatal(err)
	}
	if read = rows.Row(0); read == 0 || read > 200_000 {
		t.Errorf("read %d rows of 2,000,000", read)
	}
}

// TestDeadlineIsALimit: a query cut off by its caller's deadline is over a
// limit, the same as one ClickHouse stops.
func TestDeadlineIsALimit(t *testing.T) {
	l := setupLive(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var n proto.ColUInt64
	err := l.q.do(ctx, ch.Query{Body: "SELECT count() AS n FROM system.numbers WHERE sipHash64(number) = 1", Result: proto.Results{{Name: "n", Data: &n}}})
	var limit *LimitError
	if !errors.As(err, &limit) || limit.Limit != "execution time" {
		t.Errorf("%v, want the execution time limit", err)
	}
}
