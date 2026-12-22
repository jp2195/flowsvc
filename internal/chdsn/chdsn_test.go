package chdsn

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"

	"github.com/jp2195/netkit/secret"
)

func TestOptions(t *testing.T) {
	for dsn, want := range map[string]struct {
		addr string
		tls  bool
	}{
		"clickhouse://u:p@h/flows":                         {"h:9000", false},
		"clickhouse://u:p@h:/flows":                        {"h:9000", false},
		"clickhouse://u:p@h:9001/flows?secure=false":       {"h:9001", false},
		"clickhouse://u:p@h/flows?secure=true":             {"h:9440", true},
		"clickhouse://u:p@h:9001/flows?secure=true":        {"h:9001", true},
		"clickhouse://u:p@[2001:db8::1]/flows?secure=true": {"[2001:db8::1]:9440", true},
	} {
		o, db, err := Options("dsn", secret.NewClickHouseDSN(dsn), "")
		if err != nil || o.Address != want.addr || (o.TLS != nil) != want.tls || db != "flows" || o.User != "u" || o.Password != "p" {
			t.Errorf("%s: %q, TLS %v, %v", dsn, o.Address, o.TLS != nil, err)
		}
	}
}

// TestRefused: a parameter that is not understood is never ignored, and no
// refusal repeats the password.
func TestRefused(t *testing.T) {
	notPEM := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(notPEM, []byte("no certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		"?tls=true":                     `unknown parameter "tls"`,
		"?secure=true&skip_verify=true": `unknown parameter "skip_verify"`,
		"?secure=1":                     "want true or false",
		"?secure":                       "want true or false",
		"?secure=true&secure=false":     "given 2 times",
		"?ca_file=/ca.crt":              "needs secure=true",
		"?secure=true&ca_file=":         "ca_file",
		"?secure=true&ca_file=/does/not/exist.crt": "no such file",
		"?secure=true&ca_file=" + notPEM:           "no certificate in",
		"?secure=%zz":                              "do not parse",
	} {
		_, _, err := Options("dsn", secret.NewClickHouseDSN("clickhouse://u:hunter2@h/flows"+query), "")
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v, want %q", query, err, want)
		}
	}
}

// TestServerIsVerified: secure=true refuses a server whose certificate does
// not check out, and ca_file is what makes a private one do.
func TestServerIsVerified(t *testing.T) {
	srv := httptest.NewUnstartedServer(nil)
	// Hang up on whoever completes the handshake, so a client past the
	// certificate gets an answer at once.
	srv.Config.ConnState = func(c net.Conn, st http.ConnState) {
		if tc, ok := c.(*tls.Conn); ok && st == http.StateNew {
			_ = tc.SetReadDeadline(time.Now().Add(2 * time.Second))
			_ = tc.Handshake()
			_ = tc.Close()
		}
	}
	srv.StartTLS()
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	dial := func(query string) error {
		t.Helper()
		o, _, err := Options("dsn", secret.NewClickHouseDSN("clickhouse://u:p@"+srv.Listener.Addr().String()+"/flows?"+query), "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = ch.Dial(context.Background(), o)
		return err
	}
	var unknown x509.UnknownAuthorityError
	if err := dial("secure=true"); !errors.As(err, &unknown) {
		t.Errorf("against the system's roots: %v, want an unknown authority", err)
	}
	// Past the certificate, the server only hangs up.
	if err := dial("secure=true&ca_file=" + ca); err == nil || errors.As(err, &unknown) || strings.Contains(err.Error(), "x509") {
		t.Errorf("against its own certificate: %v", err)
	}
}
