// Package collector receives flow export datagrams and turns them into
// flow.v1 batches.
//
// This file is the socket layer: several UDP sockets bound to one port with
// SO_REUSEPORT, so the kernel spreads exporters across them, each read by
// one goroutine in batches (recvmmsg on Linux).
package collector

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
	"golang.org/x/sys/unix"
)

// ListenConfig describes one listening port.
type ListenConfig struct {
	// Addr is host:port, for example ":2055" or "[::]:4739".
	Addr string
	// Sockets bound to Addr with SO_REUSEPORT. Default 1. The collector
	// uses one per vCPU.
	Sockets int
	// RecvBuffer is the SO_RCVBUF to ask for, in bytes. Default 32 MiB. The
	// kernel caps it at net.core.rmem_max on Linux; RecvBuffer on the
	// Socket reports what was granted.
	RecvBuffer int
}

// Socket is one bound UDP socket.
type Socket struct {
	conn       *net.UDPConn
	recvBuffer int
	drops      dropCounter

	packets, bytes, truncated, readErrors atomic.Uint64
}

// Listen binds lc.Sockets sockets to lc.Addr. With port 0 the first socket
// picks the port and the rest join it.
func Listen(ctx context.Context, lc ListenConfig) ([]*Socket, error) {
	if lc.Sockets <= 0 {
		lc.Sockets = 1
	}
	if lc.RecvBuffer <= 0 {
		lc.RecvBuffer = 32 << 20
	}
	cfg := net.ListenConfig{Control: func(_, _ string, rc syscall.RawConn) error {
		var serr error
		err := rc.Control(func(fd uintptr) {
			serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
		})
		return errors.Join(err, serr)
	}}
	addr := lc.Addr
	var out []*Socket
	fail := func(err error) ([]*Socket, error) {
		for _, s := range out {
			s.conn.Close()
		}
		return nil, err
	}
	for i := range lc.Sockets {
		pc, err := cfg.ListenPacket(ctx, "udp", addr)
		if err != nil {
			return fail(fmt.Errorf("collector: listen %s (socket %d of %d): %w", addr, i+1, lc.Sockets, err))
		}
		conn := pc.(*net.UDPConn)
		if i == 0 {
			addr = conn.LocalAddr().String() // later sockets join the port the first got
		}
		s := &Socket{conn: conn}
		out = append(out, s)
		if err := conn.SetReadBuffer(lc.RecvBuffer); err != nil {
			return fail(fmt.Errorf("collector: SO_RCVBUF on %s: %w", addr, err))
		}
		rc, err := conn.SyscallConn()
		if err != nil {
			return fail(err)
		}
		_ = rc.Control(func(fd uintptr) {
			s.recvBuffer, _ = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF)
			s.drops.enable(int(fd))
		})
	}
	return out, nil
}

// LocalAddr is the address the socket is bound to.
func (s *Socket) LocalAddr() netip.AddrPort { return s.conn.LocalAddr().(*net.UDPAddr).AddrPort() }

// RecvBuffer is the receive buffer the kernel granted, as it reports it.
// Linux reports twice the usable size, and caps the request at
// net.core.rmem_max: compare it with what was asked for to see a cap.
func (s *Socket) RecvBuffer() int { return s.recvBuffer }

// Close closes the socket; a Run reading it returns.
func (s *Socket) Close() error { return s.conn.Close() }

// SocketStats are a socket's counters since it was bound.
type SocketStats struct {
	Packets, Bytes uint64
	// Truncated datagrams were larger than the read buffer and were
	// dropped rather than handed on cut short.
	Truncated  uint64
	ReadErrors uint64
	// KernelDrops counts datagrams the kernel dropped because the socket's
	// receive queue was full. KernelDropsSupported is false where the
	// platform does not report them (SO_RXQ_OVFL is Linux only).
	KernelDrops          uint64
	KernelDropsSupported bool
}

// Stats returns the counters.
func (s *Socket) Stats() SocketStats {
	return SocketStats{
		Packets: s.packets.Load(), Bytes: s.bytes.Load(), Truncated: s.truncated.Load(),
		ReadErrors: s.readErrors.Load(), KernelDrops: s.drops.load(), KernelDropsSupported: s.drops.supported,
	}
}

// Datagram is one received datagram. Data aliases the reader's buffer and is
// valid only during the handler call that receives it.
type Datagram struct {
	Data     []byte
	Src      netip.AddrPort
	Received time.Time
}

// ReadConfig sizes a reader. Zero values take the defaults.
type ReadConfig struct {
	// Batch is the most datagrams one read returns. Default 32.
	Batch int
	// BufSize is each datagram's buffer. Default 65535, the largest a UDP
	// datagram can be, so nothing an exporter sends is cut short.
	BufSize int
	// Tick, if set with OnTick, makes Run call OnTick at least this often,
	// from its own goroutine, whether or not datagrams arrive: the reader
	// otherwise blocks until one does, and a quiet socket would never flush
	// what it holds.
	Tick   time.Duration
	OnTick func(now time.Time)
}

// batchReader is ipv4.PacketConn or ipv6.PacketConn; their Message types
// are one type.
type batchReader interface {
	ReadBatch(ms []ipv4.Message, flags int) (int, error)
}

// Run reads the socket until ctx is done, calling handle once per datagram,
// from this goroutine. It returns nil when ctx ends it, and closes the
// socket on the way out.
func (s *Socket) Run(ctx context.Context, rc ReadConfig, handle func(Datagram)) error {
	if rc.Batch <= 0 {
		rc.Batch = 32
	}
	if rc.BufSize <= 0 {
		rc.BufSize = 65535
	}
	var br batchReader
	if s.LocalAddr().Addr().Is4() {
		br = ipv4.NewPacketConn(s.conn)
	} else {
		br = ipv6.NewPacketConn(s.conn)
	}
	msgs := make([]ipv4.Message, rc.Batch)
	bufs := make([]byte, rc.Batch*rc.BufSize)
	for i := range msgs {
		msgs[i].Buffers = [][]byte{bufs[i*rc.BufSize : (i+1)*rc.BufSize : (i+1)*rc.BufSize]}
		msgs[i].OOB = make([]byte, oobSize)
	}

	stop := context.AfterFunc(ctx, func() { s.conn.Close() })
	defer stop()
	defer s.conn.Close()
	ticking := rc.Tick > 0 && rc.OnTick != nil
	lastTick := time.Now()
	tick := func(now time.Time) {
		if ticking && now.Sub(lastTick) >= rc.Tick {
			lastTick = now
			rc.OnTick(now)
		}
	}
	for {
		if ticking {
			// The deadline wakes the read when nothing arrives.
			_ = s.conn.SetReadDeadline(lastTick.Add(rc.Tick))
		}
		n, err := br.ReadBatch(msgs, 0)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			if errors.Is(err, os.ErrDeadlineExceeded) {
				tick(time.Now())
				continue
			}
			s.readErrors.Add(1)
			continue
		}
		now := time.Now()
		for i := range n {
			m := &msgs[i]
			if m.NN > 0 {
				s.drops.update(m.OOB[:m.NN])
			}
			if m.Flags&unix.MSG_TRUNC != 0 {
				s.truncated.Add(1)
				continue
			}
			ua, ok := m.Addr.(*net.UDPAddr)
			if !ok {
				continue
			}
			src := ua.AddrPort()
			src = netip.AddrPortFrom(src.Addr().Unmap(), src.Port())
			s.packets.Add(1)
			s.bytes.Add(uint64(m.N))
			handle(Datagram{Data: m.Buffers[0][:m.N], Src: src, Received: now})
		}
		// A busy socket never reaches its deadline; it ticks here.
		tick(now)
	}
}
