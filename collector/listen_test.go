package collector

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"runtime"
	"sync"
	"testing"
	"time"
)

// runAll reads every socket until the returned stop is called, handing each
// datagram (copied) to got under mu, the mutex the test reads its results
// with.
func runAll(t *testing.T, socks []*Socket, rc ReadConfig, mu *sync.Mutex, got func(Datagram)) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, s := range socks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.Run(ctx, rc, func(d Datagram) {
				d.Data = bytes.Clone(d.Data) // the buffer is reused after the call
				mu.Lock()
				got(d)
				mu.Unlock()
			})
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		}()
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			done := make(chan struct{})
			go func() { wg.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("Run did not return after cancel")
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func send(t *testing.T, network, to string, payloads ...[]byte) *net.UDPConn {
	t.Helper()
	raddr, err := net.ResolveUDPAddr(network, to)
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.DialUDP(network, nil, raddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	for _, p := range payloads {
		if _, err := c.Write(p); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func payload(i int) []byte {
	b := make([]byte, 64+i%200) // varied lengths
	binary.BigEndian.PutUint32(b, uint32(i))
	for j := 4; j < len(b); j++ {
		b[j] = byte(i + j)
	}
	return b
}

func waitN(t *testing.T, n func() int, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for n() < want {
		if time.Now().After(deadline) {
			t.Fatalf("received %d datagrams, want %d", n(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestReusePortReceivesEverything: three sockets share one port; datagrams
// from many senders all arrive, intact, with their source, on some socket,
// and no read buffer is handed out twice.
func TestReusePortReceivesEverything(t *testing.T) {
	socks, err := Listen(context.Background(), ListenConfig{Addr: "127.0.0.1:0", Sockets: 3, RecvBuffer: 4 << 20})
	if err != nil {
		t.Fatal(err)
	}
	port := socks[0].LocalAddr().Port()
	for _, s := range socks {
		if s.LocalAddr().Port() != port {
			t.Fatalf("sockets on ports %d and %d, want one port", port, s.LocalAddr().Port())
		}
	}
	got := map[uint32]Datagram{}
	var mu sync.Mutex
	runAll(t, socks, ReadConfig{Batch: 8}, &mu, func(d Datagram) { got[binary.BigEndian.Uint32(d.Data)] = d })

	const senders, each = 20, 25
	srcPorts := map[uint32]uint16{}
	for s := range senders {
		var ps [][]byte
		for i := range each {
			ps = append(ps, payload(s*each+i))
		}
		c := send(t, "udp4", socks[0].LocalAddr().String(), ps...)
		for i := range each {
			srcPorts[uint32(s*each+i)] = uint16(c.LocalAddr().(*net.UDPAddr).Port)
		}
	}
	waitN(t, func() int { mu.Lock(); defer mu.Unlock(); return len(got) }, senders*each)

	used := 0
	var packets uint64
	for _, s := range socks {
		st := s.Stats()
		packets += st.Packets
		if st.Packets > 0 {
			used++
		}
	}
	if packets != senders*each {
		t.Errorf("sockets counted %d packets, want %d", packets, senders*each)
	}
	// Linux hashes senders across SO_REUSEPORT sockets; macOS lets them
	// share the port but delivers to one.
	if runtime.GOOS == "linux" && used < 2 {
		t.Errorf("only %d of 3 sockets received anything; SO_REUSEPORT should spread %d senders", used, senders)
	}
	for i := range uint32(senders * each) {
		d := got[i]
		if !bytes.Equal(d.Data, payload(int(i))) {
			t.Fatalf("datagram %d corrupted", i)
		}
		if d.Src.Addr().String() != "127.0.0.1" || d.Src.Port() != srcPorts[i] || d.Received.IsZero() {
			t.Fatalf("datagram %d from %v at %v", i, d.Src, d.Received)
		}
	}
}

func TestIPv6(t *testing.T) {
	socks, err := Listen(context.Background(), ListenConfig{Addr: "[::1]:0"})
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	var mu sync.Mutex
	var got []Datagram
	runAll(t, socks, ReadConfig{}, &mu, func(d Datagram) { got = append(got, d) })
	send(t, "udp6", socks[0].LocalAddr().String(), payload(7))
	waitN(t, func() int { mu.Lock(); defer mu.Unlock(); return len(got) }, 1)
	mu.Lock()
	defer mu.Unlock()
	if got[0].Src.Addr().String() != "::1" || !bytes.Equal(got[0].Data, payload(7)) {
		t.Errorf("got %+v", got[0])
	}
}

// TestTruncatedIsDroppedAndCounted: a datagram bigger than the buffer is
// not handed on cut short.
func TestTruncatedIsDroppedAndCounted(t *testing.T) {
	socks, err := Listen(context.Background(), ListenConfig{Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []Datagram
	runAll(t, socks, ReadConfig{BufSize: 100}, &mu, func(d Datagram) { got = append(got, d) })
	send(t, "udp4", socks[0].LocalAddr().String(), make([]byte, 500), payload(1))
	waitN(t, func() int { mu.Lock(); defer mu.Unlock(); return len(got) }, 1)
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || len(got[0].Data) != len(payload(1)) || socks[0].Stats().Truncated != 1 {
		t.Errorf("got %d datagrams, truncated %d; want the small one only and 1 truncated", len(got), socks[0].Stats().Truncated)
	}
}

// TestTickFiresQuietAndBusy: OnTick runs on a socket that receives nothing,
// and keeps running on one that is never idle.
func TestTickFiresQuietAndBusy(t *testing.T) {
	socks, err := Listen(context.Background(), ListenConfig{Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var ticks int
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		socks[0].Run(ctx, ReadConfig{Tick: 20 * time.Millisecond, OnTick: func(time.Time) {
			mu.Lock()
			ticks++
			mu.Unlock()
		}}, func(Datagram) {})
	}()
	count := func() int { mu.Lock(); defer mu.Unlock(); return ticks }
	time.Sleep(150 * time.Millisecond)
	if n := count(); n < 3 {
		t.Errorf("quiet socket ticked %d times in 150ms at 20ms, want several", n)
	}
	// Keep the socket busy, with a datagram every 5ms, for 150ms.
	before := count()
	c := send(t, "udp4", socks[0].LocalAddr().String())
	for range 30 {
		_, _ = c.Write([]byte("x"))
		time.Sleep(5 * time.Millisecond)
	}
	if n := count() - before; n < 3 {
		t.Errorf("busy socket ticked %d times in 150ms at 20ms, want several", n)
	}
	cancel()
	<-done
}

func TestRecvBufferIsReported(t *testing.T) {
	socks, err := Listen(context.Background(), ListenConfig{Addr: "127.0.0.1:0", RecvBuffer: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer socks[0].Close()
	if socks[0].RecvBuffer() <= 0 {
		t.Errorf("RecvBuffer = %d", socks[0].RecvBuffer())
	}
}

func TestListenFailureClosesSockets(t *testing.T) {
	// A port in use by a socket without SO_REUSEPORT refuses the second bind.
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := Listen(context.Background(), ListenConfig{Addr: c.LocalAddr().String(), Sockets: 2}); err == nil {
		t.Fatal("Listen on a port held without SO_REUSEPORT succeeded")
	}
}

// BenchmarkRead measures the read loop per datagram: syscalls plus what
// x/net's ReadBatch allocates (a source address per datagram).
func BenchmarkRead(b *testing.B) {
	socks, err := Listen(context.Background(), ListenConfig{Addr: "127.0.0.1:0", RecvBuffer: 8 << 20})
	if err != nil {
		b.Fatal(err)
	}
	c, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(socks[0].LocalAddr()))
	if err != nil {
		b.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan struct{}, 1<<16)
	go socks[0].Run(ctx, ReadConfig{}, func(Datagram) { got <- struct{}{} })
	p := make([]byte, 1400)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := c.Write(p); err != nil {
			b.Fatal(err)
		}
		<-got
	}
}
