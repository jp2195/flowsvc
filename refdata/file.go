package refdata

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Columns lists each kind's file columns, key first. Files use the same
// names as the tables.
var Columns = map[Kind][]string{
	KindPrefixes:   {"prefix", "site", "role"},
	KindDevices:    {"exporter_ip", "name", "site", "role"},
	KindInterfaces: {"exporter_ip", "if_index", "name", "description", "speed_bps"},
}

// keyColumns are the columns a row cannot do without.
var keyColumns = map[Kind][]string{
	KindPrefixes:   {"prefix"},
	KindDevices:    {"exporter_ip"},
	KindInterfaces: {"exporter_ip", "if_index"},
}

// maxFile bounds what ParseFile reads: reference data for the largest
// networks is a few megabytes.
const maxFile = 64 << 20

// ParseFile reads a file of kind k's rows: CSV with a header row naming
// its columns, or JSON Lines, one object per line, with the same names. A
// column or key not in Columns is an error, so a misspelt one is not
// silently left empty. The rows are not yet validated: see Set.Normalize.
func ParseFile(k Kind, r io.Reader) (Set, error) {
	cols, ok := Columns[k]
	if !ok {
		return Set{}, fmt.Errorf("refdata: unknown kind %q", k)
	}
	b, err := io.ReadAll(io.LimitReader(r, maxFile+1))
	if err != nil {
		return Set{}, err
	}
	if len(b) > maxFile {
		return Set{}, fmt.Errorf("refdata: file larger than %d MiB", maxFile>>20)
	}
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")) // a spreadsheet's byte-order mark
	var recs []map[string]string
	if t := bytes.TrimLeft(b, " \t\r\n"); len(t) > 0 && t[0] == '{' {
		recs, err = jsonLines(b, cols)
	} else {
		recs, err = csvRecords(b, cols)
	}
	if err != nil {
		return Set{}, err
	}
	s := Set{Kind: k}
	var errs []error
	for i, m := range recs {
		for _, kc := range keyColumns[k] {
			if strings.TrimSpace(m[kc]) == "" {
				errs = append(errs, fmt.Errorf("row %d: no %s", i+1, kc))
			}
		}
		if len(errs) > 0 {
			continue
		}
		if err := s.add(m); err != nil {
			errs = append(errs, fmt.Errorf("row %d: %w", i+1, err))
		}
	}
	return s, errors.Join(errs...)
}

func (s *Set) add(m map[string]string) error {
	get := func(c string) string { return strings.TrimSpace(m[c]) }
	switch s.Kind {
	case KindPrefixes:
		p, err := netip.ParsePrefix(get("prefix"))
		if err != nil {
			return err
		}
		s.Prefixes = append(s.Prefixes, Prefix{Prefix: p, Site: get("site"), Role: get("role")})
	case KindDevices:
		a, err := netip.ParseAddr(get("exporter_ip"))
		if err != nil {
			return err
		}
		s.Devices = append(s.Devices, Device{Exporter: a, Name: get("name"), Site: get("site"), Role: get("role")})
	case KindInterfaces:
		a, err := netip.ParseAddr(get("exporter_ip"))
		if err != nil {
			return err
		}
		idx, err := strconv.ParseUint(get("if_index"), 10, 32)
		if err != nil {
			return fmt.Errorf("if_index: %w", err)
		}
		var speed uint64
		if v := get("speed_bps"); v != "" {
			if speed, err = strconv.ParseUint(v, 10, 64); err != nil {
				return fmt.Errorf("speed_bps: %w", err)
			}
		}
		s.Interfaces = append(s.Interfaces, Interface{Exporter: a, IfIndex: uint32(idx), Name: get("name"),
			Description: get("description"), SpeedBps: speed})
	}
	return nil
}

func csvRecords(b []byte, cols []string) ([]map[string]string, error) {
	r := csv.NewReader(bytes.NewReader(b))
	r.FieldsPerRecord = 0 // every row as wide as the header
	head, err := r.Read()
	if errors.Is(err, io.EOF) {
		return nil, errors.New("refdata: empty file: a CSV file starts with a header row")
	}
	if err != nil {
		return nil, fmt.Errorf("refdata: %w", err)
	}
	for i, h := range head {
		head[i] = strings.ToLower(strings.TrimSpace(h))
		if !slices.Contains(cols, head[i]) {
			return nil, fmt.Errorf("refdata: unknown column %q: want %s", h, strings.Join(cols, ", "))
		}
		if slices.Contains(head[:i], head[i]) {
			return nil, fmt.Errorf("refdata: column %q appears twice", h)
		}
	}
	var out []map[string]string
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("refdata: %w", err)
		}
		m := make(map[string]string, len(head))
		for i, v := range rec {
			m[head[i]] = v
		}
		out = append(out, m)
	}
}

func jsonLines(b []byte, cols []string) ([]map[string]string, error) {
	var out []map[string]string
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var obj map[string]any
		d := json.NewDecoder(bytes.NewReader(line))
		d.UseNumber()
		if err := d.Decode(&obj); err != nil {
			return nil, fmt.Errorf("refdata: line %d: %w", n, err)
		}
		m := make(map[string]string, len(obj))
		for k, v := range obj {
			if !slices.Contains(cols, k) {
				return nil, fmt.Errorf("refdata: line %d: unknown key %q: want %s", n, k, strings.Join(cols, ", "))
			}
			switch v := v.(type) {
			case string:
				m[k] = v
			case json.Number:
				m[k] = v.String()
			case nil:
			default:
				return nil, fmt.Errorf("refdata: line %d: %s is not a string or a number", n, k)
			}
		}
		out = append(out, m)
	}
	return out, sc.Err()
}
