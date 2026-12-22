// Package chdsn turns a clickhouse:// DSN, and optionally a password file,
// into ch-go options and a database name, for every flowsvc command that
// talks to ClickHouse.
package chdsn

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/ClickHouse/ch-go"

	"github.com/jp2195/netkit/redact"
	"github.com/jp2195/netkit/secret"
)

var dbName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Options parses dsn, clickhouse://user:password@host:port/database. The
// database must be named. Two parameters may follow: secure=true connects
// over TLS (port 9440 unless one is named), verifying the server against
// the system's roots, and ca_file=/path against the certificates in that
// file instead. Any other parameter is refused: one ignored could be the
// TLS its writer thought was on. A non-empty passwordFile overrides the DSN's
// password (a mounted Kubernetes Secret, say); trailing newlines are
// dropped. Every error has been through redact, so a password never
// reaches a log. name is the setting's name, for error messages.
func Options(name string, dsn secret.ClickHouseDSN, passwordFile string) (ch.Options, string, error) {
	u, err := url.Parse(dsn.RevealSecret())
	if err != nil {
		return ch.Options{}, "", fmt.Errorf("%s: %w", name, redact.Err(err))
	}
	if u.Scheme != "clickhouse" || u.Host == "" {
		return ch.Options{}, "", fmt.Errorf("%s %s: want clickhouse://user:password@host:port/database", name, dsn)
	}
	db := strings.TrimPrefix(u.Path, "/")
	if !dbName.MatchString(db) {
		return ch.Options{}, "", fmt.Errorf("%s %s: name the database in the path, e.g. /flows", name, dsn)
	}
	tlsConfig, err := tlsOf(u)
	if err != nil {
		return ch.Options{}, "", fmt.Errorf("%s %s: %w", name, dsn, err)
	}
	host := u.Host
	if u.Port() == "" {
		port := ":9000"
		if tlsConfig != nil {
			port = ":9440"
		}
		host = strings.TrimSuffix(host, ":") + port
	}
	o := ch.Options{
		Address:  host,
		Database: db,
		User:     u.User.Username(),
		// A 50,000-row insert on a loaded server can take longer than
		// ch-go's 3s default per packet; a timeout there is a needless
		// retry.
		ReadTimeout: 60 * time.Second,
		DialTimeout: 5 * time.Second,
		Compression: ch.CompressionLZ4,
		TLS:         tlsConfig,
	}
	if o.User == "" {
		o.User = "default"
	}
	if p, ok := u.User.Password(); ok {
		o.Password = p
	}
	if passwordFile != "" {
		b, err := os.ReadFile(passwordFile)
		if err != nil {
			return ch.Options{}, "", fmt.Errorf("%s password file: %w", name, err)
		}
		o.Password = strings.TrimRight(string(b), "\r\n")
	}
	return o, db, nil
}

// tlsOf reads the DSN's parameters; nil is a connection without TLS.
func tlsOf(u *url.URL) (*tls.Config, error) {
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, fmt.Errorf("the parameters after ? do not parse")
	}
	for k, v := range q {
		if k != "secure" && k != "ca_file" {
			return nil, fmt.Errorf("unknown parameter %q: want secure or ca_file", k)
		}
		if len(v) != 1 {
			return nil, fmt.Errorf("parameter %s: given %d times", k, len(v))
		}
	}
	secure := false
	switch q.Get("secure") {
	case "true":
		secure = true
	case "false":
	default:
		if q.Has("secure") {
			return nil, fmt.Errorf("parameter secure: want true or false")
		}
	}
	file := q.Get("ca_file")
	if !secure {
		if q.Has("ca_file") {
			return nil, fmt.Errorf("parameter ca_file: needs secure=true")
		}
		return nil, nil
	}
	c := &tls.Config{MinVersion: tls.VersionTLS12}
	if q.Has("ca_file") {
		pem, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("parameter ca_file: %w", err)
		}
		c.RootCAs = x509.NewCertPool()
		if !c.RootCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("parameter ca_file: no certificate in %s", file)
		}
	}
	return c, nil
}
