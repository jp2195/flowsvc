package api

import (
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jp2195/flowsvc/webui"
)

// TestUIFallbackDoesNotBypassTheGate: the UI is served outside the auth
// gate, so the fallback's path check is all that keeps /v1 authenticated.
// The bare "/v1" and the doubled slash are the shapes a plain
// HasPrefix(path, "/v1/") misses.
func TestUIFallbackDoesNotBypassTheGate(t *testing.T) {
	s := newTestServer(t)
	for _, path := range []string{"/v1/flows", "/v1/exporters", "/v1/does-not-exist", "/v1", "//v1/flows", "///v1/flows"} {
		if rec := serve(s, "GET", path); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without a token: %d, want 401", path, rec.Code)
		}
	}
}

// TestUIServesWithoutAToken: the app has to load before anyone can sign in,
// so every path outside /v1 is the UI's, with or without a build.
func TestUIServesWithoutAToken(t *testing.T) {
	withBuild(t)
	s := newTestServer(t)
	for _, path := range []string{"/", "/flows/explore", "/assets/app.js", "/v1x"} {
		rec := serve(s, "GET", path)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s: %d, want 200", path, rec.Code)
		}
	}
	if body := serve(s, "GET", "/flows/explore").Body.String(); !strings.Contains(body, "app shell") {
		t.Errorf("a deep link answered %q, want the app shell", body)
	}
}

// TestModuleReportsTheUI: ui_entry names where the screens are when the
// binary embeds them, and is null when it does not.
func TestModuleReportsTheUI(t *testing.T) {
	if webui.Present() {
		t.Skip("webui/dist holds a build; the without-a-build half needs it empty")
	}
	if e := uiEntry(); e != nil {
		t.Errorf("no build: ui_entry %q, want null", *e)
	}
	withBuild(t)
	if e := uiEntry(); e == nil || *e != UIEntry {
		t.Errorf("with a build: ui_entry %v, want %q", e, UIEntry)
	}
}

// TestContentSecurityPolicy pins the policy by value: a constant edited to
// "" would still equal itself.
func TestContentSecurityPolicy(t *testing.T) {
	for _, d := range []string{"default-src 'self'", "object-src 'none'", "base-uri 'none'", "frame-ancestors 'none'"} {
		if !strings.Contains(contentSecurityPolicy, d) {
			t.Errorf("policy %q lacks %q", contentSecurityPolicy, d)
		}
	}
	if strings.Contains(contentSecurityPolicy, "unsafe") {
		t.Errorf("policy %q allows an unsafe-* source", contentSecurityPolicy)
	}
	rec := serve(newTestServer(t), "GET", "/")
	if got := rec.Header().Get("Content-Security-Policy"); got != contentSecurityPolicy {
		t.Errorf("the UI answered with policy %q", got)
	}
}

// withBuild swaps a minimal build into webui.FS for the test.
func withBuild(t *testing.T) {
	t.Helper()
	orig := webui.FS
	t.Cleanup(func() { webui.FS = orig })
	webui.FS = fstest.MapFS{
		"index.html":    &fstest.MapFile{Data: []byte("<html>app shell</html>")},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log('app')")},
	}
}
