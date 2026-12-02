package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/ClickHouse/ch-go"

	"github.com/jp2195/netkit/secret"

	"github.com/jp2195/flowsvc/internal/chdsn"
	"github.com/jp2195/flowsvc/refdata"
)

var refUsageText = `usage:
  flowctl ref list KIND
  flowctl ref set prefix PREFIX [-site S] [-role R]
  flowctl ref set device ADDRESS [-name N] [-site S] [-role R]
  flowctl ref set interface ADDRESS IFINDEX [-name N] [-description D] [-speed-bps N]
  flowctl ref delete prefix PREFIX | device ADDRESS | interface ADDRESS IFINDEX
  flowctl ref import KIND FILE -source NAME [-allow-empty]
  flowctl ref sync netbox ` + netboxFlags + `
KIND is prefixes, devices or interfaces. Every form also takes
  -clickhouse DSN (clickhouse://user:password@host:port/database)
  -clickhouse-password-file FILE
  -by NAME, who is making the change (default flowctl), recorded with it`

var errRefUsage = errors.New(refUsageText)

// cmdRef implements `flowctl ref`: flowsvc's reference data, the sites and
// roles of prefixes and the names of exporters and their interfaces that
// flows are enriched with. set and delete edit an operator's rows; import
// replaces one source's whole snapshot from a CSV or JSON Lines file.
// Positional arguments come first, flags after.
func cmdRef(args []string, stdout io.Writer) error {
	if len(args) >= 2 && args[0] == "sync" && args[1] == "netbox" {
		return cmdRefSyncNetbox(args[2:], stdout)
	}
	if len(args) < 2 {
		return errRefUsage
	}
	verb := args[0]
	kind, err := refdata.ParseKind(args[1])
	if err != nil {
		return err
	}
	nkeys := map[refdata.Kind]int{refdata.KindPrefixes: 1, refdata.KindDevices: 1, refdata.KindInterfaces: 2}[kind]
	var pos []string
	switch verb {
	case "list":
		pos = nil
	case "set", "delete":
		pos = args[2:min(len(args), 2+nkeys)]
		if len(pos) < nkeys {
			return errRefUsage
		}
	case "import":
		if len(args) < 3 {
			return errRefUsage
		}
		pos = args[2:3]
	default:
		return errRefUsage
	}

	fs := flag.NewFlagSet("ref "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dsn := fs.String("clickhouse", "clickhouse://flowsvc_ref@127.0.0.1:9000/flows", "ClickHouse DSN, the database in the path")
	pwFile := fs.String("clickhouse-password-file", "", "file holding the ClickHouse password, instead of the DSN's")
	site := fs.String("site", "", "site")
	role := fs.String("role", "", "role")
	name := fs.String("name", "", "name")
	desc := fs.String("description", "", "interface description")
	speed := fs.Uint64("speed-bps", 0, "interface speed, bits per second")
	source := fs.String("source", "", "the importer's name, for import")
	allowEmpty := fs.Bool("allow-empty", false, "import an empty file, removing everything the source sent before")
	by := fs.String("by", "flowctl", "who is making the change, recorded with it")
	if err := fs.Parse(args[2+len(pos):]); err != nil || fs.NArg() != 0 {
		return errRefUsage
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })

	o, db, err := chdsn.Options("-clickhouse", secret.NewClickHouseDSN(*dsn), *pwFile)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, err := ch.Dial(ctx, o)
	if err != nil {
		return fmt.Errorf("ref: connect %s: %w", o.Address, err)
	}
	defer c.Close()
	st := refdata.NewStore(c, db).As(*by)

	switch verb {
	case "list":
		rows, err := st.List(ctx, kind)
		if err != nil {
			return err
		}
		writeRefRows(stdout, kind, rows)
		return nil
	case "import":
		if *source == "" {
			return errors.New("ref import: name the source with -source")
		}
		f, err := os.Open(pos[0])
		if err != nil {
			return fmt.Errorf("ref import: %w", err)
		}
		defer f.Close()
		set, err := refdata.ParseFile(kind, f)
		if err != nil {
			return fmt.Errorf("ref import %s: %w", pos[0], err)
		}
		if set.Len() == 0 && !*allowEmpty {
			return fmt.Errorf("ref import %s: no rows; -allow-empty imports it, removing every %s %s sent before", pos[0], kind, *source)
		}
		res, err := st.Import(ctx, *source, set)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "imported %d %s from %s as source %s (generation %d)\n", res.Rows, kind, pos[0], *source, res.Generation)
		if res.CleanupErr != nil {
			fmt.Fprintf(stdout, "warning: %v\n", res.CleanupErr)
		}
		return nil
	}

	key, err := refKey(kind, pos)
	if err != nil {
		return err
	}
	if verb == "delete" {
		if err := st.Delete(ctx, key); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "deleted the operator's %s %s\n", kind, joinArgs(pos))
		return nil
	}
	// set: start from the operator's row for the key, if any, so a flag
	// left out keeps its value rather than clearing it.
	rows, err := st.List(ctx, kind)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Source == refdata.Manual && sameKey(kind, r, key) {
			key.Prefixes, key.Devices, key.Interfaces = nil, nil, nil
			switch kind {
			case refdata.KindPrefixes:
				key.Prefixes = []refdata.Prefix{r.Prefix}
			case refdata.KindDevices:
				key.Devices = []refdata.Device{r.Device}
			case refdata.KindInterfaces:
				key.Interfaces = []refdata.Interface{r.Interface}
			}
		}
	}
	switch kind {
	case refdata.KindPrefixes:
		p := &key.Prefixes[0]
		setIf(given["site"], &p.Site, *site)
		setIf(given["role"], &p.Role, *role)
	case refdata.KindDevices:
		d := &key.Devices[0]
		setIf(given["name"], &d.Name, *name)
		setIf(given["site"], &d.Site, *site)
		setIf(given["role"], &d.Role, *role)
	case refdata.KindInterfaces:
		i := &key.Interfaces[0]
		setIf(given["name"], &i.Name, *name)
		setIf(given["description"], &i.Description, *desc)
		if given["speed-bps"] {
			i.SpeedBps = *speed
		}
	}
	if err := st.Set(ctx, key); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "set %s %s\n", kind, joinArgs(pos))
	return nil
}

func setIf(given bool, dst *string, v string) {
	if given {
		*dst = v
	}
}

func joinArgs(a []string) string {
	if len(a) == 2 {
		return a[0] + " ifIndex " + a[1]
	}
	return a[0]
}

// refKey parses the positional key of kind into a one-row Set.
func refKey(kind refdata.Kind, pos []string) (refdata.Set, error) {
	s := refdata.Set{Kind: kind}
	switch kind {
	case refdata.KindPrefixes:
		p, err := netip.ParsePrefix(pos[0])
		if err != nil {
			return s, fmt.Errorf("ref: %w", err)
		}
		s.Prefixes = []refdata.Prefix{{Prefix: p}}
	case refdata.KindDevices:
		a, err := netip.ParseAddr(pos[0])
		if err != nil {
			return s, fmt.Errorf("ref: %w", err)
		}
		s.Devices = []refdata.Device{{Exporter: a}}
	case refdata.KindInterfaces:
		a, err := netip.ParseAddr(pos[0])
		if err != nil {
			return s, fmt.Errorf("ref: %w", err)
		}
		idx, err := strconv.ParseUint(pos[1], 10, 32)
		if err != nil {
			return s, fmt.Errorf("ref: ifIndex %q: %w", pos[1], err)
		}
		s.Interfaces = []refdata.Interface{{Exporter: a, IfIndex: uint32(idx)}}
	}
	return s, s.Normalize()
}

func sameKey(kind refdata.Kind, r refdata.Row, k refdata.Set) bool {
	switch kind {
	case refdata.KindPrefixes:
		return r.Prefix.Prefix == k.Prefixes[0].Prefix
	case refdata.KindDevices:
		return r.Device.Exporter == k.Devices[0].Exporter
	case refdata.KindInterfaces:
		return r.Interface.Exporter == k.Interfaces[0].Exporter && r.Interface.IfIndex == k.Interfaces[0].IfIndex
	}
	return false
}

// writeRefRows prints rows as a table. Within a key the first row is the
// one flows are enriched with; any after it are marked overridden.
func writeRefRows(w io.Writer, kind refdata.Kind, rows []refdata.Row) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	var last string
	switch kind {
	case refdata.KindPrefixes:
		fmt.Fprintln(tw, "PREFIX\tSITE\tROLE\tSOURCE\tCHANGED_BY\t")
	case refdata.KindDevices:
		fmt.Fprintln(tw, "EXPORTER\tNAME\tSITE\tROLE\tSOURCE\tCHANGED_BY\t")
	case refdata.KindInterfaces:
		fmt.Fprintln(tw, "EXPORTER\tIFINDEX\tNAME\tDESCRIPTION\tSPEED_BPS\tSOURCE\tCHANGED_BY\t")
	}
	for _, r := range rows {
		var key, line string
		switch kind {
		case refdata.KindPrefixes:
			key = r.Prefix.Prefix.String()
			line = fmt.Sprintf("%s\t%s\t%s\t%s", key, r.Prefix.Site, r.Prefix.Role, r.Source)
		case refdata.KindDevices:
			key = r.Device.Exporter.String()
			line = fmt.Sprintf("%s\t%s\t%s\t%s\t%s", key, r.Device.Name, r.Device.Site, r.Device.Role, r.Source)
		case refdata.KindInterfaces:
			key = fmt.Sprintf("%s#%d", r.Interface.Exporter, r.Interface.IfIndex)
			line = fmt.Sprintf("%s\t%d\t%s\t%s\t%d\t%s", r.Interface.Exporter, r.Interface.IfIndex, r.Interface.Name,
				r.Interface.Description, r.Interface.SpeedBps, r.Source)
		}
		by := r.ChangedBy
		if by == "" {
			by = "-"
		}
		line += "\t" + by
		note := ""
		if key == last {
			note = "overridden"
		}
		last = key
		fmt.Fprintf(tw, "%s\t%s\n", line, note)
	}
	_ = tw.Flush()
}
