package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ClickHouse/ch-go"

	"github.com/jp2195/netkit/secret"

	"github.com/jp2195/flowsvc/internal/chdsn"
	"github.com/jp2195/flowsvc/refdata"
	"github.com/jp2195/flowsvc/refdata/netbox"
)

const netboxFlags = "-url URL (-token-file FILE | $NETBOX_TOKEN) [-source NAME] [-only KINDS] [-ifindex-field NAME] [-allow-empty] [-allow-http] " +
	"[-clickhouse DSN] [-clickhouse-password-file FILE] [-by NAME]"

var errNetboxUsage = errors.New("usage: flowctl ref sync netbox " + netboxFlags)

// cmdRefSyncNetbox implements `flowctl ref sync netbox`: read prefixes,
// devices and interfaces from NetBox's API and import each as the whole of
// the source's data of that kind. Run it on a schedule; each run replaces
// the last.
func cmdRefSyncNetbox(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("ref sync netbox", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	nbURL := fs.String("url", "", "NetBox's base URL, e.g. https://netbox.example.com")
	tokenFile := fs.String("token-file", "", "file holding a read-only NetBox API token; else $NETBOX_TOKEN")
	source := fs.String("source", "netbox", "the source name the rows are imported under")
	only := fs.String("only", "prefixes,devices,interfaces", "kinds to import, comma-separated")
	ifField := fs.String("ifindex-field", "ifindex", "interface custom field holding the ifIndex")
	allowEmpty := fs.Bool("allow-empty", false, "import a kind NetBox returned none of, removing what the source sent before")
	allowHTTP := fs.Bool("allow-http", false, "accept an http:// URL, sending the token unencrypted")
	dsn := fs.String("clickhouse", "clickhouse://flowsvc_ref@127.0.0.1:9000/flows", "ClickHouse DSN, the database in the path")
	pwFile := fs.String("clickhouse-password-file", "", "file holding the ClickHouse password, instead of the DSN's")
	by := fs.String("by", "flowctl", "who is running the sync, recorded with each import")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *nbURL == "" {
		return errNetboxUsage
	}
	if err := refdata.ValidSource(*source); err != nil {
		return err
	}
	var kinds []refdata.Kind
	for _, k := range strings.Split(*only, ",") {
		kind, err := refdata.ParseKind(strings.TrimSpace(k))
		if err != nil {
			return err
		}
		kinds = append(kinds, kind)
	}
	// The token comes from a file or the environment, never a flag: a flag
	// is in every process listing.
	token := os.Getenv("NETBOX_TOKEN")
	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			return fmt.Errorf("ref sync netbox: %w", err)
		}
		token = strings.TrimSpace(string(b))
	}
	if token == "" {
		return errors.New("ref sync netbox: no token: use -token-file or $NETBOX_TOKEN")
	}

	o, db, err := chdsn.Options("-clickhouse", secret.NewClickHouseDSN(*dsn), *pwFile)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	data, err := netbox.Fetch(ctx, netbox.Config{URL: *nbURL, Token: token, IfIndexField: *ifField, AllowHTTP: *allowHTTP}, kinds...)
	if err != nil {
		return err
	}
	c, err := ch.Dial(ctx, o)
	if err != nil {
		return fmt.Errorf("ref sync netbox: connect %s: %w", o.Address, err)
	}
	defer c.Close()
	st := refdata.NewStore(c, db).As(*by)
	sets := map[refdata.Kind]refdata.Set{
		refdata.KindPrefixes: data.Prefixes, refdata.KindDevices: data.Devices, refdata.KindInterfaces: data.Interfaces,
	}
	var errs []error
	for _, k := range kinds {
		s := sets[k]
		if s.Len() == 0 && !*allowEmpty {
			fmt.Fprintf(stdout, "%s: NetBox returned none; kept what %s sent before (-allow-empty imports none)\n", k, *source)
			continue
		}
		res, err := st.Import(ctx, *source, s)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		fmt.Fprintf(stdout, "%s: imported %d as source %s (generation %d)\n", k, res.Rows, *source, res.Generation)
		if res.CleanupErr != nil {
			fmt.Fprintf(stdout, "warning: %v\n", res.CleanupErr)
		}
	}
	for _, why := range slices.Sorted(maps.Keys(data.Skipped)) {
		fmt.Fprintf(stdout, "skipped %d: %s\n", data.Skipped[why], why)
	}
	return errors.Join(errs...)
}
