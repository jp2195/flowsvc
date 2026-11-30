// Package chdsn turns a clickhouse:// DSN, and optionally a password file,
// into ch-go options and a database name, for every flowsvc command that
// talks to ClickHouse.
package chdsn

import (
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
// database must be named. A non-empty passwordFile overrides the DSN's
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
	host := u.Host
	if u.Port() == "" {
		host += ":9000"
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
