package collector

import (
	"encoding/binary"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/unix"
)

// oobSize holds one SO_RXQ_OVFL control message.
var oobSize = unix.CmsgSpace(4)

// dropCounter reads the kernel's count of datagrams dropped on a full
// receive queue. With SO_RXQ_OVFL set, Linux attaches the socket's running
// total to every datagram it delivers, so the latest one read is the total.
type dropCounter struct {
	supported bool
	total     atomic.Uint64
}

func (d *dropCounter) enable(fd int) {
	d.supported = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RXQ_OVFL, 1) == nil
}

func (d *dropCounter) load() uint64 { return d.total.Load() }

// cmsgHdrLen is the size of a control message header on this platform.
const cmsgHdrLen = int(unsafe.Sizeof(unix.Cmsghdr{}))

// update finds the SO_RXQ_OVFL message in oob without allocating (unlike
// unix.ParseSocketControlMessage) and records its total.
func (d *dropCounter) update(oob []byte) {
	for len(oob) >= cmsgHdrLen {
		h := (*unix.Cmsghdr)(unsafe.Pointer(&oob[0]))
		l := int(h.Len)
		if l < cmsgHdrLen || l > len(oob) {
			return
		}
		if h.Level == unix.SOL_SOCKET && h.Type == unix.SO_RXQ_OVFL && l >= cmsgHdrLen+4 {
			d.total.Store(uint64(binary.NativeEndian.Uint32(oob[cmsgHdrLen:])))
			return
		}
		oob = oob[min(unix.CmsgSpace(l-cmsgHdrLen), len(oob)):]
	}
}
