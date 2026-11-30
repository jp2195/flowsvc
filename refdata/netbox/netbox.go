// Package netbox imports reference data from NetBox's REST API: the sites
// and roles of prefixes, devices' primary addresses, names, sites and
// roles, and the ifIndex, name, description and speed of their interfaces.
// NetBox is one importer among others; nothing in flowsvc needs it.
//
// It needs a read-only API token. Sites and roles are NetBox slugs, which
// stay put when an object is renamed. An interface needs its ifIndex in an
// integer custom field (Config.IfIndexField); NetBox has no field of its
// own for it, and interfaces without one are skipped.
package netbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/jp2195/flowsvc/refdata"
)

// Config says where NetBox is and what to read.
type Config struct {
	// URL is NetBox's base, e.g. https://netbox.example.com.
	URL string
	// Token is an API token with read access.
	Token string
	// IfIndexField names the interface custom field holding the ifIndex.
	// Default "ifindex".
	IfIndexField string
	// Client is the HTTP client; nil uses one with a 30 s timeout.
	Client *http.Client
	// PageSize is the page size asked for. Default 1000.
	PageSize int
	// AllowHTTP allows a plain http:// URL, which sends the token in the
	// clear. Off, only https:// is accepted.
	AllowHTTP bool
}

// Data is what one fetch read, a snapshot per kind.
type Data struct {
	Prefixes   refdata.Set
	Devices    refdata.Set
	Interfaces refdata.Set
	// Skipped counts objects that could not be mapped, by reason.
	Skipped map[string]int
}

// maxPages bounds one listing, against a NetBox (or something posing as
// one) whose next link never ends.
const maxPages = 10_000

// Fetch reads the given kinds from NetBox. Interfaces need devices: an
// interface's exporter address is its device's primary address, so asking
// for interfaces reads devices too.
func Fetch(ctx context.Context, cfg Config, kinds ...refdata.Kind) (Data, error) {
	base, err := url.Parse(strings.TrimSuffix(cfg.URL, "/"))
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" {
		return Data{}, fmt.Errorf("netbox: url %q: want https://host[/path]", cfg.URL)
	}
	if base.Scheme == "http" && !cfg.AllowHTTP {
		return Data{}, fmt.Errorf("netbox: url %q would send the token unencrypted; use https, or allow http explicitly", cfg.URL)
	}
	if cfg.Token == "" {
		return Data{}, errors.New("netbox: no API token")
	}
	if cfg.IfIndexField == "" {
		cfg.IfIndexField = "ifindex"
	}
	if cfg.PageSize <= 0 {
		cfg.PageSize = 1000
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 30 * time.Second}
	}
	// No redirect is followed: Go keeps the Authorization header across a
	// redirect to the same host, scheme downgrade included, and NetBox's API
	// answers a correct request without one.
	cl := *cfg.Client
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cfg.Client = &cl
	c := &client{cfg: cfg, base: base}
	want := map[refdata.Kind]bool{}
	for _, k := range kinds {
		want[k] = true
	}
	d := Data{
		Prefixes:   refdata.Set{Kind: refdata.KindPrefixes},
		Devices:    refdata.Set{Kind: refdata.KindDevices},
		Interfaces: refdata.Set{Kind: refdata.KindInterfaces},
		Skipped:    map[string]int{},
	}
	if want[refdata.KindPrefixes] {
		err := list(ctx, c, "/api/ipam/prefixes/", func(p prefix) {
			pf, err := netip.ParsePrefix(p.Prefix)
			if err != nil {
				d.Skipped["prefix that does not parse"]++
				return
			}
			d.Prefixes.Prefixes = append(d.Prefixes.Prefixes, refdata.Prefix{Prefix: pf, Site: p.site(), Role: p.Role.slug()})
		})
		if err != nil {
			return d, err
		}
	}
	addrs := map[int][]netip.Addr{} // device ID to its primary addresses
	if want[refdata.KindDevices] || want[refdata.KindInterfaces] {
		err := list(ctx, c, "/api/dcim/devices/", func(v device) {
			for _, ip := range []*ipAddress{v.PrimaryIP4, v.PrimaryIP6} {
				if ip == nil {
					continue
				}
				a, err := netip.ParsePrefix(ip.Address) // NetBox writes 192.0.2.1/24
				if err != nil {
					d.Skipped["device address that does not parse"]++
					continue
				}
				addrs[v.ID] = append(addrs[v.ID], a.Addr())
				d.Devices.Devices = append(d.Devices.Devices, refdata.Device{
					Exporter: a.Addr(), Name: v.Name, Site: v.Site.slug(), Role: v.role(),
				})
			}
			if v.PrimaryIP4 == nil && v.PrimaryIP6 == nil {
				d.Skipped["device without a primary address"]++
			}
		})
		if err != nil {
			return d, err
		}
	}
	if !want[refdata.KindDevices] {
		d.Devices.Devices = nil
	}
	if want[refdata.KindInterfaces] {
		err := list(ctx, c, "/api/dcim/interfaces/", func(i iface) {
			raw, ok := i.CustomFields[cfg.IfIndexField]
			if !ok || string(raw) == "null" {
				d.Skipped["interface without "+cfg.IfIndexField]++
				return
			}
			var idx uint32
			if err := json.Unmarshal(raw, &idx); err != nil {
				d.Skipped["interface whose "+cfg.IfIndexField+" is not a 32-bit number"]++
				return
			}
			as := addrs[i.Device.ID]
			if len(as) == 0 {
				d.Skipped["interface of a device without a primary address"]++
				return
			}
			var speed uint64
			if i.Speed != nil {
				speed = *i.Speed * 1000 // NetBox keeps kbps
			}
			for _, a := range as {
				d.Interfaces.Interfaces = append(d.Interfaces.Interfaces, refdata.Interface{
					Exporter: a, IfIndex: idx, Name: i.Name, Description: i.Description, SpeedBps: speed,
				})
			}
		})
		if err != nil {
			return d, err
		}
	}
	d.dropAmbiguous()
	return d, nil
}

// dropAmbiguous removes every row whose key NetBox holds more than once: the
// same prefix in two VRFs, two devices sharing a primary address, two
// interfaces given one ifIndex. Flows carry no VRF, and which object was
// meant is not knowable, so neither is imported, and the count says so.
func (d *Data) dropAmbiguous() {
	d.Prefixes.Prefixes = unique(d.Prefixes.Prefixes, func(r refdata.Prefix) any { return r.Prefix.Masked() },
		d.Skipped, "prefix NetBox holds more than once")
	d.Devices.Devices = unique(d.Devices.Devices, func(r refdata.Device) any { return r.Exporter.Unmap() },
		d.Skipped, "address primary on more than one device")
	type ik struct {
		a netip.Addr
		i uint32
	}
	d.Interfaces.Interfaces = unique(d.Interfaces.Interfaces, func(r refdata.Interface) any { return ik{r.Exporter.Unmap(), r.IfIndex} },
		d.Skipped, "ifIndex on more than one interface of a device")
}

func unique[T any](rows []T, key func(T) any, skipped map[string]int, why string) []T {
	n := map[any]int{}
	for _, r := range rows {
		n[key(r)]++
	}
	out := rows[:0]
	for _, r := range rows {
		if n[key(r)] > 1 {
			skipped[why]++
			continue
		}
		out = append(out, r)
	}
	return out
}

type client struct {
	cfg  Config
	base *url.URL
}

// list GETs every page of a NetBox listing, calling f for each object.
func list[T any](ctx context.Context, c *client, path string, f func(T)) error {
	u := *c.base
	u.Path += path
	u.RawQuery = url.Values{"limit": {fmt.Sprint(c.cfg.PageSize)}}.Encode()
	next := u.String()
	for page := 0; next != ""; page++ {
		if page == maxPages {
			return fmt.Errorf("netbox: %s: more than %d pages", path, maxPages)
		}
		var body struct {
			Next    *string `json:"next"`
			Results []T     `json:"results"`
		}
		if err := c.get(ctx, next, &body); err != nil {
			return fmt.Errorf("netbox: %s: %w", path, err)
		}
		for _, r := range body.Results {
			f(r)
		}
		next = ""
		if body.Next != nil && *body.Next != "" {
			n, err := c.sameOrigin(*body.Next)
			if err != nil {
				return fmt.Errorf("netbox: %s: %w", path, err)
			}
			next = n
		}
	}
	return nil
}

// sameOrigin keeps a next link on NetBox's own scheme and host: behind a
// proxy NetBox may write its links with another, and a link to any other
// host would be sent the token.
func (c *client) sameOrigin(link string) (string, error) {
	n, err := url.Parse(link)
	if err != nil {
		return "", fmt.Errorf("next link %q: %w", link, err)
	}
	if !strings.HasPrefix(n.Path, c.base.Path+"/api/") {
		return "", fmt.Errorf("next link %q leaves NetBox's API", link)
	}
	n.Scheme, n.Host, n.User = c.base.Scheme, c.base.Host, nil
	return n.String(), nil
}

func (c *client) get(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	scheme := "Token"
	if strings.HasPrefix(c.cfg.Token, "nbt_") { // NetBox 4.5's v2 tokens
		scheme = "Bearer"
	}
	req.Header.Set("Authorization", scheme+" "+c.cfg.Token)
	req.Header.Set("Accept", "application/json")
	resp, err := c.cfg.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("%s to %q: not followed; point the URL at NetBox itself", resp.Status, resp.Header.Get("Location"))
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 256<<20)).Decode(v)
}

// The parts of NetBox's objects this reads. Fields NetBox renamed across
// versions are all here: a prefix's site became a scope in 4.2, and a
// device's device_role became role in 4.0.
type nested struct {
	Slug string `json:"slug"`
}

func (n *nested) slug() string {
	if n == nil {
		return ""
	}
	return n.Slug
}

type prefix struct {
	Prefix    string  `json:"prefix"`
	ScopeType *string `json:"scope_type"`
	Scope     *nested `json:"scope"`
	Site      *nested `json:"site"`
	Role      *nested `json:"role"`
}

func (p prefix) site() string {
	if p.ScopeType != nil && *p.ScopeType == "dcim.site" {
		return p.Scope.slug()
	}
	return p.Site.slug()
}

type ipAddress struct {
	Address string `json:"address"`
}

type device struct {
	ID         int        `json:"id"`
	Name       string     `json:"name"`
	Site       *nested    `json:"site"`
	Role       *nested    `json:"role"`
	DeviceRole *nested    `json:"device_role"`
	PrimaryIP4 *ipAddress `json:"primary_ip4"`
	PrimaryIP6 *ipAddress `json:"primary_ip6"`
}

func (d device) role() string {
	if d.Role != nil {
		return d.Role.Slug
	}
	return d.DeviceRole.slug()
}

type iface struct {
	Device struct {
		ID int `json:"id"`
	} `json:"device"`
	Name         string                     `json:"name"`
	Description  string                     `json:"description"`
	Speed        *uint64                    `json:"speed"`
	CustomFields map[string]json.RawMessage `json:"custom_fields"`
}
