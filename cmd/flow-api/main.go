// Command flow-api serves the versioned flow query API.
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
		fmt.Println(buildinfo.Line("flow-api"))
		return
	}
	fmt.Fprintln(os.Stderr, "flow-api: not implemented yet")
	os.Exit(2)
}
