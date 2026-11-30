package collector

import (
	"context"
	"encoding/binary"
	"net"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// TestKernelDropsAreCounted fills a small receive buffer while nothing
// reads it, then reads: the kernel's drop total arrives on the next
// datagram delivered.
func TestKernelDropsAreCounted(t *testing.T) {
	socks, err := Listen(context.Background(), ListenConfig{Addr: "127.0.0.1:0", RecvBuffer: 4096})
	if err != nil {
		t.Fatal(err)
	}
	s := socks[0]
	if !s.Stats().KernelDropsSupported {
		t.Fatal("SO_RXQ_OVFL not enabled on Linux")
	}
	c, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(s.LocalAddr()))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	p := make([]byte, 1000)
	for range 500 {
		_, _ = c.Write(p)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var n atomic.Int64
	go s.Run(ctx, ReadConfig{}, func(Datagram) { n.Add(1) })
	deadline := time.Now().Add(5 * time.Second)
	for n.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	_, _ = c.Write(p) // carries the latest total
	deadline = time.Now().Add(5 * time.Second)
	for s.Stats().KernelDrops == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	st := s.Stats()
	if st.KernelDrops == 0 || st.KernelDrops+st.Packets < 400 {
		t.Errorf("stats %+v: 501 sent into a 4 KiB buffer, want the drops counted", st)
	}
}

// TestDropCounterParsesOnlyItsMessage: control data the parser does not
// expect, including an SO_RXQ_OVFL header claiming more bytes than arrived,
// is ignored without reading past the buffer.
func TestDropCounterParsesOnlyItsMessage(t *testing.T) {
	var d dropCounter
	d.update(nil)
	d.update([]byte{1, 2, 3}) // shorter than a header

	header := func(length uint64) []byte {
		b := make([]byte, cmsgHdrLen)
		h := (*unix.Cmsghdr)(unsafe.Pointer(&b[0]))
		h.Level, h.Type = unix.SOL_SOCKET, unix.SO_RXQ_OVFL
		h.SetLen(int(length))
		return b
	}
	d.update(header(uint64(cmsgHdrLen + 4))) // claims 4 data bytes that are not there
	d.update(header(1000))                   // claims far more than arrived
	if d.load() != 0 {
		t.Errorf("malformed control data produced a count of %d", d.load())
	}

	good := append(header(uint64(cmsgHdrLen+4)), 0, 0, 0, 0)
	binary.NativeEndian.PutUint32(good[cmsgHdrLen:], 42)
	d.update(good)
	if d.load() != 42 {
		t.Errorf("a well-formed message: count %d, want 42", d.load())
	}
}
