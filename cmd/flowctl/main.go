// Command flowctl is the operator CLI: stream provisioning, synthetic traffic, pcap replay and debugging.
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
		fmt.Println(buildinfo.Line("flowctl"))
		return
	}
	fmt.Fprintln(os.Stderr, "flowctl: not implemented yet")
	os.Exit(2)
}
