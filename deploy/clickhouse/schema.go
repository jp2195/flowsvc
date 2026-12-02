// Package clickhouse holds flowsvc's ClickHouse schema, embedded so a
// binary can apply it or check a database against it without the files on
// disk.
package clickhouse

import (
	_ "embed"
	"strings"
)

// ExpectedSchemaVersion is the version schema.sql creates and flow-writer
// requires.
const ExpectedSchemaVersion = 6

//go:embed schema.sql
var schemaSQL string

//go:embed roles.sql
var rolesSQL string

// Database is the database the schema creates.
const Database = "flows"

// Schema returns schema.sql's statements, in order, for database db
// (normally Database; tests use a database of their own).
func Schema(db string) []string { return Statements(inDatabase(schemaSQL, db)) }

// Roles returns roles.sql's statements, in order, granting on database db.
func Roles(db string) []string { return Statements(inDatabase(rolesSQL, db)) }

// inDatabase points every flows.<table> reference, and the CREATE DATABASE,
// at db.
func inDatabase(sql, db string) string {
	if db == Database {
		return sql
	}
	sql = strings.ReplaceAll(sql, "CREATE DATABASE IF NOT EXISTS "+Database+";", "CREATE DATABASE IF NOT EXISTS "+db+";")
	return strings.ReplaceAll(sql, Database+".", db+".")
}

// Statements splits a SQL file into statements: it drops "--" comment lines
// and splits on a ";" that ends a line. The schema files are written to
// that shape; it is not a SQL parser.
func Statements(sql string) []string {
	var out []string
	var cur strings.Builder
	for line := range strings.Lines(sql) {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "--") {
			continue
		}
		cur.WriteString(line)
		if strings.HasSuffix(t, ";") {
			s := strings.TrimSpace(cur.String())
			out = append(out, strings.TrimSuffix(s, ";"))
			cur.Reset()
		}
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}
