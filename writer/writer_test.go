package writer

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/jp2195/netkit/natsutil/natstest"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/jp2195/flowsvc/chtest"
	"github.com/jp2195/flowsvc/deploy/clickhouse"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
	"github.com/jp2195/flowsvc/sink"
)

// Addresses and AS numbers come from the documentation ranges (RFC 5737,
// RFC 3849, RFC 5398).

func a16(s string) []byte {
	a := netip.MustParseAddr(s).As16()
	return a[:]
}

// t0 is the receive time the test flows carry: the start of the hour
// before this one, inside flows.raw's 14-day TTL. A fixed date aged past
// it, and ClickHouse dropped every row on insert.
var t0 = uint64(time.Now().UTC().Truncate(time.Hour).Add(-time.Hour).UnixNano())

// at formats t0 plus offset as the table's toString(ts) reads it.
func at(offset time.Duration) string {
	return time.Unix(0, int64(t0)).Add(offset).UTC().Format("2006-01-02 15:04:05.000000000")
}

func batch(exporter string, n int, first uint32) *flowv1.FlowBatch {
	b := &flowv1.FlowBatch{ExporterIp: a16(exporter), ObservationDomainId: 5}
	for i := range n {
		b.Records = append(b.Records, &flowv1.FlowRecord{
			FlowType: flowv1.FlowType_FLOW_TYPE_IPFIX, TimeReceivedNs: t0 + uint64(i),
			TimeFlowStartNs: t0 - 10e9, TimeFlowEndNs: t0 - 1e9,
			Bytes: 1500, Packets: 1, SamplingRate: 1000,
			SrcAddr: a16("::ffff:198.51.100.7"), DstAddr: a16("2001:db8::9"),
			SrcPort: first + uint32(i), DstPort: 443, Proto: 6, TcpFlags: 0x1b, IpTos: 0x28,
			InIf: 10, OutIf: 20, SrcAs: 64496, DstAs: 64511,
			NextHop: a16("::ffff:192.0.2.254"), SrcVlan: 100, DstVlan: 200, Etype: 0x86dd,
			FlowDirection: 1, ForwardingStatus: 0x40, ParseFlags: []string{"sampling_unknown"},
		})
	}
	return b
}

type env struct {
	nc   *nats.Conn
	js   jetstream.JetStream
	cons jetstream.Consumer
	pub  *sink.Publisher
	ch   *ch.Client
	db   string
}

// dial is the Writer's own connection, apart from e.ch, which the test asks
// its questions on.
func (e *env) dial(ctx context.Context) (*ch.Client, error) { return ch.Dial(ctx, chtest.Options()) }

func setup(t *testing.T) *env {
	t.Helper()
	return setupConsumer(t, sink.ConsumerOpts{AckWait: 30 * time.Second})
}

func setupConsumer(t *testing.T, co sink.ConsumerOpts) *env {
	t.Helper()
	c, db := chtest.Require(t)
	for _, s := range append(clickhouse.Schema(db), clickhouse.Roles(db)...) {
		chtest.Exec(t, c, s)
	}
	nc, js := natstest.RunJSConn(t)
	ctx := context.Background()
	if err := sink.Ensure(ctx, js, sink.StreamOpts{}, co); err != nil {
		t.Fatal(err)
	}
	cons, err := js.Consumer(ctx, sink.StreamName, sink.WriterConsumer)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := sink.NewPublisher(nc, sink.Config{CollectorID: "edge-1"})
	if err != nil {
		t.Fatal(err)
	}
	return &env{nc: nc, js: js, cons: cons, pub: pub, ch: c, db: db}
}

func (e *env) publish(t *testing.T, bs ...*flowv1.FlowBatch) {
	t.Helper()
	for _, b := range bs {
		if err := e.pub.Publish(b); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.pub.Flush(ctx); err != nil {
		t.Fatal(err)
	}
}

// start runs w until the test ends, and returns a func that stops it and
// waits for Run to return.
func start(t *testing.T, w *Writer) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	var once atomic.Bool
	stop = func() {
		if once.Swap(true) {
			return
		}
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("Run did not return after cancel")
		}
	}
	t.Cleanup(stop)
	return stop
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func count(t *testing.T, e *env, where string) int {
	t.Helper()
	n, _ := strconv.Atoi(chtest.Strings(t, e.ch, "SELECT toString(count()) FROM "+e.db+".raw "+where)[0])
	return n
}

func consumerIdle(t *testing.T, e *env) bool {
	info, err := e.cons.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return info.NumPending == 0 && info.NumAckPending == 0
}

// TestEndToEnd: batches from two exporters go from the stream to flows.raw,
// every column intact, and every message is acked.
func TestEndToEnd(t *testing.T) {
	e := setup(t)
	w := New(e.cons, e.dial, Config{Database: e.db, MaxWait: 100 * time.Millisecond})
	e.publish(t, batch("192.0.2.1", 3, 1000), batch("2001:db8::1", 2, 2000), batch("192.0.2.1", 4, 3000))
	start(t, w)
	waitFor(t, "9 rows committed", func() bool { return w.Stats().Rows == 9 })
	waitFor(t, "the consumer to have nothing pending", func() bool { return consumerIdle(t, e) })

	if n := count(t, e, ""); n != 9 {
		t.Errorf("raw has %d rows, want 9", n)
	}
	if n := count(t, e, "WHERE exporter_ip = toIPv6('2001:db8::1')"); n != 2 {
		t.Errorf("raw has %d rows from the IPv6 exporter, want 2", n)
	}
	got := chtest.Strings(t, e.ch, `SELECT concat_ws('|',
		toString(ts), toString(flow_start), toString(flow_end), collector_id, toString(exporter_ip),
		toString(observation_domain_id), toString(flow_type), toString(bytes), toString(packets),
		toString(sampling_rate), toString(src_addr), toString(dst_addr), toString(src_port),
		toString(dst_port), toString(proto), toString(tcp_flags), toString(ip_tos), toString(in_if),
		toString(out_if), toString(src_as), toString(dst_as), toString(next_hop), toString(bgp_next_hop),
		toString(src_vlan), toString(dst_vlan), toString(etype), toString(flow_direction),
		toString(forwarding_status), arrayStringConcat(parse_flags, ','))
		FROM `+e.db+".raw WHERE src_port = 2001")
	want := at(1) + "|" + at(-10*time.Second) + "|" + at(-time.Second) + "|" +
		"edge-1|2001:db8::1|5|ipfix|1500|1|1000|::ffff:198.51.100.7|2001:db8::9|2001|443|6|27|40|10|20|" +
		"64496|64511|::ffff:192.0.2.254|::|100|200|34525|1|64|sampling_unknown"
	if len(got) != 1 || got[0] != want {
		t.Errorf("row:\n got %q\nwant %q", got, want)
	}
	if s := w.Stats(); s.Batches != 3 || s.InsertErrors != 0 || s.Malformed != 0 {
		t.Errorf("stats = %+v", s)
	}
}

// TestMaxRowsFlushesAndShutdownNaks: a block that reaches MaxRows is
// inserted without waiting for MaxWait, and on shutdown the messages of a
// block not yet inserted are nak'd for immediate redelivery, not lost.
func TestMaxRowsFlushesAndShutdownNaks(t *testing.T) {
	e := setup(t)
	w := New(e.cons, e.dial, Config{Database: e.db, MaxRows: 10, MaxWait: time.Hour})
	e.publish(t, batch("192.0.2.1", 5, 0), batch("192.0.2.1", 5, 100), batch("192.0.2.1", 5, 200))
	stop := start(t, w)
	waitFor(t, "the first 10 rows", func() bool { return w.Stats().Rows == 10 })
	waitFor(t, "the third batch to be held", func() bool {
		info, _ := e.cons.Info(context.Background())
		return info.NumPending == 0 && info.NumAckPending == 1
	})
	stop()
	if n := count(t, e, ""); n != 10 {
		t.Errorf("raw has %d rows, want the 10 of the full block only", n)
	}
	// The held batch was nak'd, so a second writer gets it at once; left
	// unacked it would wait out the 30s AckWait.
	w2 := New(e.cons, e.dial, Config{Database: e.db, MaxWait: 100 * time.Millisecond})
	start(t, w2)
	deadline := time.Now().Add(3 * time.Second)
	for w2.Stats().Rows != 5 {
		if time.Now().After(deadline) {
			t.Fatalf("the held batch was not redelivered within 3s (AckWait is 30s): stats %+v", w2.Stats())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := count(t, e, ""); n != 15 {
		t.Errorf("raw has %d rows after redelivery, want 15", n)
	}
}

// TestLostInsertAnswerIsStoredOnce: an insert that commits but whose answer
// is lost is retried with the same token, and ClickHouse stores it once.
func TestLostInsertAnswerIsStoredOnce(t *testing.T) {
	e := setup(t)
	w := New(e.cons, e.dial, Config{Database: e.db, MaxWait: 100 * time.Millisecond, RetryMin: 10 * time.Millisecond})
	var lost atomic.Int32
	w.lostAck = func() bool { return lost.Add(1) <= 2 } // the first two answers are lost
	e.publish(t, batch("192.0.2.1", 7, 0))
	start(t, w)
	waitFor(t, "7 rows committed", func() bool { return w.Stats().Rows == 7 })
	if s := w.Stats(); s.InsertErrors != 2 || s.Inserts != 1 {
		t.Errorf("stats = %+v; want 2 failed attempts, then 1 insert", s)
	}
	if n := count(t, e, ""); n != 7 {
		t.Errorf("raw has %d rows after three attempts at one block, want 7", n)
	}
}

// netDialer keeps the last connection it opened, so a test can cut it.
type netDialer struct {
	mu   sync.Mutex
	conn net.Conn
}

func (d *netDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := new(net.Dialer).DialContext(ctx, network, addr)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.conn = c
	return c, err
}

func (d *netDialer) cut() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.conn.Close()
}

// TestReconnectsToClickHouse: a connection that breaks is replaced, however
// many dials that takes, and the block in hand is stored once. Until then
// the writer is not ready.
func TestReconnectsToClickHouse(t *testing.T) {
	e := setup(t)
	var nd netDialer
	var down atomic.Bool
	var refused atomic.Int32
	dial := func(ctx context.Context) (*ch.Client, error) {
		if down.Load() {
			refused.Add(1)
			return nil, errors.New("test: connection refused")
		}
		o := chtest.Options()
		o.Dialer = &nd
		return ch.Dial(ctx, o)
	}
	w := New(e.cons, dial, Config{Database: e.db, MaxWait: 50 * time.Millisecond,
		RetryMin: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond})
	e.publish(t, batch("192.0.2.1", 3, 0))
	start(t, w)
	waitFor(t, "3 rows committed", func() bool { return w.Stats().Rows == 3 })
	if err := w.Ready(context.Background()); err != nil {
		t.Errorf("Ready while inserts succeed: %v", err)
	}

	down.Store(true)
	nd.cut()
	e.publish(t, batch("192.0.2.1", 4, 100))
	waitFor(t, "3 refused dials", func() bool { return refused.Load() >= 3 })
	if err := w.Ready(context.Background()); err == nil {
		t.Error("Ready is nil while every insert fails")
	}

	down.Store(false)
	waitFor(t, "7 rows committed", func() bool { return w.Stats().Rows == 7 })
	waitFor(t, "ready again", func() bool { return w.Ready(context.Background()) == nil })
	if n := count(t, e, ""); n != 7 {
		t.Errorf("raw has %d rows, want 7", n)
	}
}

// TestLongRefusalStoresOnce: ClickHouse refusing inserts for several times
// AckWait gets nothing redelivered, neither the block being retried nor the
// messages fetched behind it, so every row is stored once.
func TestLongRefusalStoresOnce(t *testing.T) {
	const ackWait = time.Second
	e := setupConsumer(t, sink.ConsumerOpts{AckWait: ackWait})
	up := time.Now().Add(4 * ackWait)
	dial := func(ctx context.Context) (*ch.Client, error) {
		if time.Now().Before(up) {
			return nil, errors.New("test: connection refused")
		}
		return e.dial(ctx)
	}
	// Ten batches in one fetch, two to a block: eight wait behind the first.
	w := New(e.cons, dial, Config{Database: e.db, MaxRows: 10, MaxWait: 100 * time.Millisecond,
		RetryMin: 50 * time.Millisecond, RetryMax: 2 * ackWait})
	for i := range uint32(10) {
		e.publish(t, batch("192.0.2.1", 5, i*100))
	}
	start(t, w)
	waitFor(t, "a failed insert", func() bool { return w.Stats().InsertErrors > 0 })
	// What another replica would be given once AckWait has passed.
	time.Sleep(2 * ackWait)
	other, err := e.cons.Fetch(10, jetstream.FetchMaxWait(200*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	for m := range other.Messages() {
		meta, _ := m.Metadata()
		t.Errorf("message %d was redelivered to another replica while this one held it", meta.Sequence.Stream)
		_ = m.Nak()
	}
	waitFor(t, "nothing pending", func() bool { return w.Stats().Rows >= 50 && consumerIdle(t, e) })
	if n := count(t, e, ""); n != 50 {
		t.Errorf("raw has %d rows, want the 50 published", n)
	}
	if s := w.Stats(); s.InsertErrors == 0 || s.Rows != 50 {
		t.Errorf("stats = %+v; want failed attempts and 50 rows", s)
	}
}

// TestRedeliveryIntoTheOpenBlockIsHeldOnce: a message redelivered while its
// rows still wait in the open block does not add them again.
func TestRedeliveryIntoTheOpenBlockIsHeldOnce(t *testing.T) {
	e := setupConsumer(t, sink.ConsumerOpts{AckWait: 300 * time.Millisecond})
	w := New(e.cons, e.dial, Config{Database: e.db, MaxWait: 1500 * time.Millisecond})
	e.publish(t, batch("192.0.2.1", 6, 0))
	start(t, w)
	waitFor(t, "the block committed", func() bool { return w.Stats().Inserts > 0 && consumerIdle(t, e) })
	info, err := e.cons.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.Delivered.Consumer < 2 {
		t.Fatalf("the message was delivered %d times; the test needs a redelivery", info.Delivered.Consumer)
	}
	if n := count(t, e, ""); n != 6 {
		t.Errorf("raw has %d rows, want 6", n)
	}
}

// TestManySmallBatchesDoNotStall: JetStream hands out MaxAckPending messages
// and stops, so the block is inserted at a share of that, long before
// MaxRows or MaxWait.
func TestManySmallBatchesDoNotStall(t *testing.T) {
	e := setupConsumer(t, sink.ConsumerOpts{MaxAckPending: 8})
	w := New(e.cons, e.dial, Config{Database: e.db, MaxWait: time.Hour})
	for i := range uint32(40) {
		e.publish(t, batch("192.0.2.1", 1, i))
	}
	start(t, w)
	waitFor(t, "40 rows committed", func() bool { return w.Stats().Rows == 40 })
	if s := w.Stats(); s.Inserts != 20 {
		t.Errorf("%d inserts of 40 messages, want 20: two messages each, a quarter of MaxAckPending", s.Inserts)
	}
}

// TestInsertsAreSynchronous: ClickHouse 26.2 and later make inserts
// asynchronous by default. The writer's must not be (see flush), and the
// server's own query log is the record of how it actually ran them.
func TestInsertsAreSynchronous(t *testing.T) {
	e := setup(t)
	w := New(e.cons, e.dial, Config{Database: e.db, MaxWait: 100 * time.Millisecond})
	e.publish(t, batch("192.0.2.1", 3, 0))
	start(t, w)
	waitFor(t, "3 rows", func() bool { return w.Stats().Rows == 3 })
	chtest.Exec(t, e.ch, "SYSTEM FLUSH LOGS")
	got := chtest.Strings(t, e.ch, `SELECT concat(Settings['async_insert'], '|', Settings['insert_deduplication_token'] != '' ? 'token' : 'none')
		FROM system.query_log
		WHERE type = 'QueryFinish' AND query_kind = 'Insert' AND has(tables, '`+e.db+`.ingest')`)
	if len(got) != 1 || got[0] != "0|token" {
		t.Errorf("the writer's inserts as ClickHouse logged them: %q, want one with async_insert 0 and a token", got)
	}
}

// TestMalformedBatchIsTerminated: a message that is not a FlowBatch is
// terminated rather than redelivered forever, and the good ones around it
// are written.
func TestMalformedBatchIsTerminated(t *testing.T) {
	e := setup(t)
	w := New(e.cons, e.dial, Config{Database: e.db, MaxWait: 100 * time.Millisecond})
	e.publish(t, batch("192.0.2.1", 2, 0))
	if _, err := e.js.Publish(context.Background(), "flows.v1.edge-1.192_0_2_1", []byte{0xff, 0xff, 0xff}); err != nil {
		t.Fatal(err)
	}
	e.publish(t, batch("192.0.2.1", 3, 100))
	start(t, w)
	waitFor(t, "5 rows and 1 malformed", func() bool { s := w.Stats(); return s.Rows == 5 && s.Malformed == 1 })
	waitFor(t, "nothing pending", func() bool { return consumerIdle(t, e) })
}

func TestCheckSchema(t *testing.T) {
	c, db := chtest.Require(t)
	ctx := context.Background()
	chtest.Exec(t, c, "CREATE DATABASE "+db)
	if err := CheckSchema(ctx, c, db); err == nil {
		t.Error("no schema_version table: no error")
	}
	for _, s := range clickhouse.Schema(db) {
		chtest.Exec(t, c, s)
	}
	// The schema without roles.sql: the dictionaries cannot load.
	if err := CheckSchema(ctx, c, db); !errors.Is(err, ErrDictionaries) || !strings.Contains(err.Error(), "roles.sql") {
		t.Errorf("schema without roles: %v, want ErrDictionaries naming roles.sql", err)
	}
	for _, s := range clickhouse.Roles(db) {
		chtest.Exec(t, c, s)
	}
	// ClickHouse retries a dictionary that failed to load after a few
	// seconds (about 6, measured on 26.8), so the check passes soon after
	// roles.sql is applied, without a restart of anything.
	deadline := time.Now().Add(30 * time.Second)
	for err := CheckSchema(ctx, c, db); err != nil; err = CheckSchema(ctx, c, db) {
		if time.Now().After(deadline) {
			t.Fatalf("current schema, 30 s after roles.sql: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	chtest.Exec(t, c, "INSERT INTO "+db+".schema_version (version) VALUES ("+strconv.Itoa(clickhouse.ExpectedSchemaVersion+1)+")")
	err := CheckSchema(ctx, c, db)
	if !errors.Is(err, ErrSchemaVersion) || !strings.Contains(err.Error(), "is "+strconv.Itoa(clickhouse.ExpectedSchemaVersion+1)) {
		t.Errorf("newer schema: %v, want ErrSchemaVersion naming the version", err)
	}
}

func TestTokenNamesTheMessages(t *testing.T) {
	w := &Writer{}
	tok := func(seqs ...uint64) string { w.seqs = seqs; return w.token() }
	if tok(1, 3, 5) == tok(1, 5) {
		t.Error("blocks with the same first and last sequence but different messages share a token")
	}
	if tok(5, 1, 3) != tok(1, 3, 5) {
		t.Error("the same messages in another order get another token")
	}
}

// TestBlockAllocatesNothingWarm: adding rows to a block that has grown
// allocates nothing.
func TestBlockAllocatesNothingWarm(t *testing.T) {
	b := newBlock()
	fb := batch("192.0.2.1", 100, 0)
	b.add(fb)
	b.reset()
	if n := testing.AllocsPerRun(50, func() { b.add(fb); b.reset() }); n != 0 {
		t.Errorf("block.add allocates %v times per 100-row batch once warm, want 0", n)
	}
}
