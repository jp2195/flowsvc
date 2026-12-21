// Package seeds reads the capture corpus as fuzz seeds, for the decode and
// mapping fuzz targets. It sits apart from package corpus, which imports
// both of those.
package seeds

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/jp2195/flowsvc/internal/pcap"
)

// Datagram is one UDP payload from the corpus and its exporter.
type Datagram struct {
	Src     [16]byte
	Payload []byte
}

// Datagrams returns every UDP datagram in testdata/pcap, in file and
// capture order.
func Datagrams() ([]Datagram, error) {
	_, here, _, _ := runtime.Caller(0)
	files, err := filepath.Glob(filepath.Join(filepath.Dir(here), "../../../testdata/pcap/*/*.pcap"))
	if err != nil {
		return nil, err
	}
	var out []Datagram
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		r, err := pcap.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		ud := pcap.NewDecoder()
		for {
			p, err := r.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, err
			}
			if d, ok := ud.Decode(p); ok {
				out = append(out, Datagram{d.Src.Addr().As16(), bytes.Clone(d.Payload)})
			}
		}
	}
	return out, nil
}
