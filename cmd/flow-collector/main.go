// Command flow-collector receives NetFlow v5/v9, IPFIX and sFlow v5 over UDP and publishes flow.v1 batches to JetStream.
//
// Only the -version flag exists so far, so the build, image and release
// plumbing can be proven before the component is written.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/jp2195/netkit/buildinfo"
)

func main() {
	version := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *version {
		fmt.Println(buildinfo.Line("flow-collector"))
		return
	}
	fmt.Fprintln(os.Stderr, "flow-collector: not implemented yet")
	os.Exit(2)
}
