// Command flowctl is the operator CLI: schema and stream provisioning, synthetic traffic, pcap replay, reference data and debugging.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/nats-io/nats.go"

	"github.com/jp2195/netkit/buildinfo"
	"github.com/jp2195/netkit/natstls"
	"github.com/jp2195/netkit/natsutil"
	"github.com/jp2195/netkit/secret"
)

const usageText = `usage:
  flowctl -version
  flowctl schema apply ` + schemaFlags + `
  flowctl streams apply ` + streamsFlags + `
  flowctl gen ` + genFlags + `
  flowctl replay ` + replayFlags + `
  flowctl ref list|set|delete|import ... (flowctl ref for details)`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is main without the exit, so tests can drive every subcommand.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, usageText)
		return 2
	}
	var err error
	switch args[0] {
	case "-version", "--version":
		fmt.Fprintln(stdout, buildinfo.Line("flowctl"))
		return 0
	case "schema":
		err = cmdSchema(args[1:], stdout)
	case "streams":
		err = cmdStreams(args[1:], stdout)
	case "gen":
		err = cmdGen(args[1:], stdout)
	case "replay":
		err = cmdReplay(args[1:], stdout)
	case "ref":
		err = cmdRef(args[1:], stdout)
	default:
		fmt.Fprintln(stderr, usageText)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "flowctl:", err)
		return 1
	}
	return 0
}

func natsURLFlag(fs *flag.FlagSet) *string {
	return fs.String("nats", "nats://127.0.0.1:4222", "NATS URL")
}

func natsTLSFlags(fs *flag.FlagSet) *natstls.Config {
	c := &natstls.Config{}
	fs.StringVar(&c.CAFile, "nats-ca", "", "PEM CA bundle that signs the NATS server certificate")
	fs.StringVar(&c.CertFile, "nats-cert", "", "PEM client certificate to present to NATS (requires -nats-key)")
	fs.StringVar(&c.KeyFile, "nats-key", "", "PEM private key for -nats-cert")
	return c
}

// natsDial connects with the URL as a secret.NatsURL, so a credential in it
// never reaches an error message or a log.
func natsDial(url string, tc natstls.Config) (*nats.Conn, error) {
	if err := tc.Validate(); err != nil {
		return nil, fmt.Errorf("nats tls: %w", err)
	}
	u := secret.NewNatsURL(url)
	nc, err := natsutil.Connect(u, tc)
	if err != nil {
		return nil, fmt.Errorf("connect nats %s: %w", u, err)
	}
	return nc, nil
}
