package netbox

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/jp2195/flowsvc/refdata"
)

// fakeNetBox serves listings shaped as NetBox 4.x serves them, with a few
// objects in the older shapes, and records every request's path and
// Authorization header.
type fakeNetBox struct {
	mu    sync.Mutex
	seen  []string
	pages map[string][]string // path?query to body
}

func (f *fakeNetBox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.seen = append(f.seen, r.Header.Get("Authorization")+" "+r.URL.RequestURI())
	f.mu.Unlock()
	if r.Header.Get("Authorization") != "Token s3cret" {
		http.Error(w, `{"detail": "Invalid token"}`, http.StatusForbidden)
		return
	}
	body, ok := f.pages[r.URL.RequestURI()]
	if !ok {
		http.NotFound(w, r)
		return
	}
	fmt.Fprint(w, body[0])
}

func page(next string, results ...string) []string {
	n := "null"
	if next != "" {
		n = `"` + next + `"`
	}
	return []string{`{"count": 99, "next": ` + n + `, "previous": null, "results": [` + strings.Join(results, ",") + `]}`}
}

func newFake() *fakeNetBox {
	return &fakeNetBox{pages: map[string][]string{
		// Page 1's next link names the host NetBox thinks it has, behind a
		// proxy: it must be followed on the configured host instead.
		"/api/ipam/prefixes/?limit=1000": page("http://netbox.internal:8000/api/ipam/prefixes/?limit=1000&offset=1000",
			`{"prefix": "192.0.2.0/24", "scope_type": "dcim.site", "scope": {"id": 1, "slug": "dc1", "name": "DC 1"}, "role": {"slug": "servers"}}`,
			`{"prefix": "198.51.100.0/24", "site": {"slug": "branch"}, "role": null}`,
			`{"prefix": "10.0.0.0/8", "scope_type": "dcim.region", "scope": {"id": 3, "slug": "emea"}, "role": null}`,
		),
		"/api/ipam/prefixes/?limit=1000&offset=1000": page("",
			`{"prefix": "203.0.113.0/24", "role": {"slug": "users"}}`,
			`{"prefix": "203.0.113.0/24", "role": {"slug": "guests"}}`,
			`{"prefix": "nope"}`,
		),
		"/api/dcim/devices/?limit=1000": page("",
			`{"id": 1, "name": "edge-1", "site": {"slug": "dc1"}, "role": {"slug": "router"},
			  "primary_ip4": {"address": "192.0.2.1/24"}, "primary_ip6": {"address": "2001:db8::1/64"}}`,
			`{"id": 2, "name": "sw-1", "site": {"slug": "branch"}, "device_role": {"slug": "switch"},
			  "primary_ip4": {"address": "198.51.100.2/24"}, "primary_ip6": null}`,
			`{"id": 3, "name": "no-ip", "site": {"slug": "dc1"}, "primary_ip4": null, "primary_ip6": null}`,
			`{"id": 4, "name": "vip-a", "primary_ip4": {"address": "192.0.2.9/24"}}`,
			`{"id": 5, "name": "vip-b", "primary_ip4": {"address": "192.0.2.9/24"}}`,
		),
		"/api/dcim/interfaces/?limit=1000": page("",
			`{"device": {"id": 1}, "name": "xe-0/0/1", "description": "uplink", "speed": 10000000, "custom_fields": {"ifindex": 7}}`,
			`{"device": {"id": 1}, "name": "lo0", "speed": null, "custom_fields": {"ifindex": null}}`,
			`{"device": {"id": 2}, "name": "ge-0", "custom_fields": {"ifindex": "seven"}}`,
			`{"device": {"id": 2}, "name": "ge-1", "custom_fields": {"ifindex": 1}}`,
			`{"device": {"id": 2}, "name": "ge-2", "custom_fields": {"ifindex": 1}}`,
			`{"device": {"id": 3}, "name": "eth0", "custom_fields": {"ifindex": 2}}`,
			`{"device": {"id": 2}, "name": "ge-3", "custom_fields": {}}`,
		),
	}}
}

func TestFetch(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer(f)
	defer srv.Close()
	d, err := Fetch(context.Background(), Config{URL: srv.URL + "/", Token: "s3cret", AllowHTTP: true},
		refdata.KindPrefixes, refdata.KindDevices, refdata.KindInterfaces)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range d.Prefixes.Prefixes {
		got = append(got, fmt.Sprintf("%s %s/%s", p.Prefix, p.Site, p.Role))
	}
	if want := "192.0.2.0/24 dc1/servers|198.51.100.0/24 branch/|10.0.0.0/8 /"; strings.Join(got, "|") != want {
		t.Errorf("prefixes: %s\nwant      %s", strings.Join(got, "|"), want)
	}
	got = nil
	for _, v := range d.Devices.Devices {
		got = append(got, fmt.Sprintf("%s %s@%s/%s", v.Exporter, v.Name, v.Site, v.Role))
	}
	if want := "192.0.2.1 edge-1@dc1/router|2001:db8::1 edge-1@dc1/router|198.51.100.2 sw-1@branch/switch"; strings.Join(got, "|") != want {
		t.Errorf("devices: %s\nwant     %s", strings.Join(got, "|"), want)
	}
	got = nil
	for _, i := range d.Interfaces.Interfaces {
		got = append(got, fmt.Sprintf("%s#%d %s %q %d", i.Exporter, i.IfIndex, i.Name, i.Description, i.SpeedBps))
	}
	if want := `192.0.2.1#7 xe-0/0/1 "uplink" 10000000000|2001:db8::1#7 xe-0/0/1 "uplink" 10000000000`; strings.Join(got, "|") != want {
		t.Errorf("interfaces: %s\nwant        %s", strings.Join(got, "|"), want)
	}
	var skipped []string
	for why, n := range d.Skipped {
		skipped = append(skipped, fmt.Sprintf("%d %s", n, why))
	}
	sort.Strings(skipped)
	want := "1 device without a primary address|1 interface of a device without a primary address|" +
		"1 interface whose ifindex is not a 32-bit number|1 prefix that does not parse|" +
		"2 address primary on more than one device|2 ifIndex on more than one interface of a device|" +
		"2 interface without ifindex|2 prefix NetBox holds more than once"
	if s := strings.Join(skipped, "|"); s != want {
		t.Errorf("skipped:\n%s\nwant\n%s", s, want)
	}
	// What remains is a valid snapshot for every kind.
	for _, s := range []refdata.Set{d.Prefixes, d.Devices, d.Interfaces} {
		if err := s.Normalize(); err != nil {
			t.Errorf("%s: %v", s.Kind, err)
		}
	}
	// Every request carried the token, and went to the test server: the
	// second page included, though its link named another host.
	for _, s := range f.seen {
		if !strings.HasPrefix(s, "Token s3cret /api/") {
			t.Errorf("request %q", s)
		}
	}
	if len(f.seen) != 4 {
		t.Errorf("%d requests, want 4: %q", len(f.seen), f.seen)
	}
}

func TestFetchRefuses(t *testing.T) {
	f := newFake()
	// A next link out of the API is not followed, token and all.
	f.pages["/api/ipam/prefixes/?limit=1000"] = page("https://elsewhere.example/steal?limit=1000")
	srv := httptest.NewServer(f)
	defer srv.Close()
	if _, err := Fetch(context.Background(), Config{URL: srv.URL, Token: "s3cret", AllowHTTP: true}, refdata.KindPrefixes); err == nil ||
		!strings.Contains(err.Error(), "leaves NetBox's API") {
		t.Errorf("next link out of the API: %v", err)
	}
	if _, err := Fetch(context.Background(), Config{URL: srv.URL, Token: "wrong", AllowHTTP: true}, refdata.KindDevices); err == nil ||
		!strings.Contains(err.Error(), "403") {
		t.Errorf("bad token: %v", err)
	}
	// Plain http only when asked for: it sends the token in the clear.
	if _, err := Fetch(context.Background(), Config{URL: srv.URL, Token: "s3cret"}, refdata.KindDevices); err == nil ||
		!strings.Contains(err.Error(), "unencrypted") {
		t.Errorf("http without AllowHTTP: %v", err)
	}
	// A redirect is not followed, so the token goes nowhere it was not sent.
	var hits int
	away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer away.Close()
	redir := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, away.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer redir.Close()
	if _, err := Fetch(context.Background(), Config{URL: redir.URL, Token: "s3cret", Client: redir.Client()}, refdata.KindDevices); err == nil ||
		!strings.Contains(err.Error(), "not followed") || hits != 0 {
		t.Errorf("redirect: %v, %d requests reached its target", err, hits)
	}
	for _, cfg := range []Config{{URL: srv.URL, AllowHTTP: true}, {URL: "ftp://x", Token: "t"}, {URL: "netbox", Token: "t"}} {
		if _, err := Fetch(context.Background(), cfg, refdata.KindDevices); err == nil {
			t.Errorf("%+v accepted", cfg)
		}
	}
	// A v2 token goes as a bearer token.
	var auth string
	v2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		fmt.Fprint(w, page("")[0])
	}))
	defer v2.Close()
	if _, err := Fetch(context.Background(), Config{URL: v2.URL, Token: "nbt_abc.def", AllowHTTP: true}, refdata.KindDevices); err != nil || auth != "Bearer nbt_abc.def" {
		t.Errorf("v2 token: %q, %v", auth, err)
	}
}
