// Package refdata reads and writes flowsvc's reference data: the sites and
// roles of prefixes, the names and sites of exporters, and the names of
// their interfaces. Flows are enriched from it at insert time (see
// deploy/clickhouse/schema.sql).
//
// Rows come from two places. An operator's are edited one at a time
// (Set, Delete) under the source Manual. An importer's (a file, NetBox,
// SNMP) arrive as a whole snapshot under the importer's name (Import):
// each snapshot replaces that source's previous one, and what it no longer
// holds drops out. An operator's row wins over any import of the same key.
package refdata

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Manual is the source of what an operator enters in flowsvc itself.
const Manual = "manual"

// Kind names one of the three kinds of reference data.
type Kind string

const (
	KindPrefixes   Kind = "prefixes"
	KindDevices    Kind = "devices"
	KindInterfaces Kind = "interfaces"
)

// Kinds lists every kind.
var Kinds = []Kind{KindPrefixes, KindDevices, KindInterfaces}

// ParseKind accepts a kind's name, singular or plural.
func ParseKind(s string) (Kind, error) {
	switch strings.TrimSuffix(strings.ToLower(s), "s") {
	case "prefixe", "prefix":
		return KindPrefixes, nil
	case "device":
		return KindDevices, nil
	case "interface":
		return KindInterfaces, nil
	}
	return "", fmt.Errorf("refdata: unknown kind %q: want prefixes, devices or interfaces", s)
}

// Prefix gives addresses within a prefix their site and role.
type Prefix struct {
	Prefix netip.Prefix
	Site   string
	Role   string
}

// Device names an exporter and places it at a site.
type Device struct {
	Exporter netip.Addr
	Name     string
	Site     string
	Role     string
}

// Interface names one of an exporter's interfaces, by the ifIndex its flows
// carry.
type Interface struct {
	Exporter    netip.Addr
	IfIndex     uint32
	Name        string
	Description string
	SpeedBps    uint64
}

// Set is one snapshot or one batch of edits: rows of a single kind.
type Set struct {
	Kind       Kind
	Prefixes   []Prefix
	Devices    []Device
	Interfaces []Interface
}

// Len is the number of rows in the set.
func (s Set) Len() int { return len(s.Prefixes) + len(s.Devices) + len(s.Interfaces) }

// MaxText bounds a name, site, role or description.
const MaxText = 255

var sourceName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

// ValidSource checks an importer's name: lower case letters, digits, '-'
// and '_', starting with a letter, and not Manual.
func ValidSource(s string) error {
	if s == Manual {
		return fmt.Errorf("refdata: %q is reserved for what operators enter", Manual)
	}
	if !sourceName.MatchString(s) {
		return fmt.Errorf("refdata: source %q: use lower case letters, digits, - and _, starting with a letter", s)
	}
	return nil
}

// CanonicalPrefix masks a prefix's host bits and writes an IPv4 prefix
// given in IPv4-mapped IPv6 form as IPv4, so one network has one key.
func CanonicalPrefix(p netip.Prefix) (netip.Prefix, error) {
	if !p.IsValid() {
		return netip.Prefix{}, errors.New("refdata: invalid prefix")
	}
	if a := p.Addr(); a.Is4In6() {
		if p.Bits() < 96 {
			return netip.Prefix{}, fmt.Errorf("refdata: %s mixes IPv4-mapped addresses with others", p)
		}
		p = netip.PrefixFrom(a.Unmap(), p.Bits()-96)
	}
	if p.Addr().Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("refdata: %s has a zone", p)
	}
	return p.Masked(), nil
}

// CanonicalAddr writes an IPv4-mapped address as IPv4.
func CanonicalAddr(a netip.Addr) (netip.Addr, error) {
	if !a.IsValid() || a.Zone() != "" {
		return netip.Addr{}, fmt.Errorf("refdata: %q is not an address flowsvc keys exporters by", a)
	}
	return a.Unmap(), nil
}

func validText(field, s string) error {
	if len(s) > MaxText {
		return fmt.Errorf("refdata: %s is %d bytes, more than %d", field, len(s), MaxText)
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("refdata: %s is not UTF-8", field)
	}
	if strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return fmt.Errorf("refdata: %s holds a control character", field)
	}
	return nil
}

// Normalize validates every row of s, makes its keys canonical, and
// refuses a key that appears twice: in a snapshot or a batch of edits,
// which of two rows was meant is not knowable.
func (s *Set) Normalize() error {
	var errs []error
	switch s.Kind {
	case KindPrefixes:
		seen := map[netip.Prefix]bool{}
		for i := range s.Prefixes {
			r := &s.Prefixes[i]
			p, err := CanonicalPrefix(r.Prefix)
			if err == nil && seen[p] {
				err = fmt.Errorf("refdata: prefix %s appears twice", p)
			}
			errs = append(errs, row(i, err, validText("site", r.Site), validText("role", r.Role)))
			r.Prefix, seen[p] = p, true
		}
	case KindDevices:
		seen := map[netip.Addr]bool{}
		for i := range s.Devices {
			r := &s.Devices[i]
			a, err := CanonicalAddr(r.Exporter)
			if err == nil && seen[a] {
				err = fmt.Errorf("refdata: exporter %s appears twice", a)
			}
			errs = append(errs, row(i, err, validText("name", r.Name), validText("site", r.Site), validText("role", r.Role)))
			r.Exporter, seen[a] = a, true
		}
	case KindInterfaces:
		type key struct {
			a netip.Addr
			i uint32
		}
		seen := map[key]bool{}
		for i := range s.Interfaces {
			r := &s.Interfaces[i]
			a, err := CanonicalAddr(r.Exporter)
			if err == nil && seen[key{a, r.IfIndex}] {
				err = fmt.Errorf("refdata: interface %s ifIndex %d appears twice", a, r.IfIndex)
			}
			errs = append(errs, row(i, err, validText("name", r.Name), validText("description", r.Description)))
			r.Exporter, seen[key{a, r.IfIndex}] = a, true
		}
	default:
		return fmt.Errorf("refdata: unknown kind %q", s.Kind)
	}
	return errors.Join(errs...)
}

// row joins one row's errors under its number, counting from 1.
func row(i int, errs ...error) error {
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("row %d: %w", i+1, err)
	}
	return nil
}
