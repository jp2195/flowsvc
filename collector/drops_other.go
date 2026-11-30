//go:build !linux

package collector

// oobSize is 0: only Linux reports receive queue drops per socket.
const oobSize = 0

// dropCounter is a no-op off Linux; SocketStats.KernelDropsSupported says so.
type dropCounter struct{ supported bool }

func (d *dropCounter) enable(int)    {}
func (d *dropCounter) load() uint64  { return 0 }
func (d *dropCounter) update([]byte) {}
