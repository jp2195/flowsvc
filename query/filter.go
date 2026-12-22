package query

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/ClickHouse/ch-go/proto"
)

// Filter is a node of a filter tree: exactly one of And, Or, or a condition
// (Dimension, Op, Values).
type Filter struct {
	And       []Filter `json:"and,omitempty"`
	Or        []Filter `json:"or,omitempty"`
	Dimension string   `json:"dimension,omitempty"`
	Op        Op       `json:"op,omitempty"`
	// Values are JSON numbers or strings, as the dimension's kind needs.
	Values []json.RawMessage `json:"values,omitempty"`
}

// Op is a condition's operator.
type Op string

const (
	OpIn        Op = "in"
	OpNotIn     Op = "not_in"
	OpInCIDR    Op = "in_cidr"
	OpNotInCIDR Op = "not_in_cidr"
)

// Ops lists the operators, and which kinds each applies to.
var Ops = map[Op][]Kind{
	OpIn:        {KindIP, KindInteger, KindString},
	OpNotIn:     {KindIP, KindInteger, KindString},
	OpInCIDR:    {KindIP},
	OpNotInCIDR: {KindIP},
}

// Filter limits, so one request cannot build an arbitrarily large query.
const (
	maxFilterDepth     = 6
	maxFilterNodes     = 64
	maxConditionValues = 1000
	maxStringValue     = 256
)

// params collects a query's parameters and names each placeholder.
type params struct{ list []proto.Parameter }

// add returns a placeholder for value, sent as typ. ClickHouse parses a
// native-protocol parameter twice, first as a quoted literal and then as
// the declared type's escaped text, so the value is escaped for both.
func (p *params) add(typ, value string) string {
	key := "p" + strconv.Itoa(len(p.list))
	p.list = append(p.list, proto.Parameter{Key: key, Value: quoteParam(value)})
	return "{" + key + ":" + typ + "}"
}

// StringParam is a native-protocol parameter named key holding v, escaped
// as quoteParam does, for a placeholder {key:String} in another package's
// SQL.
func StringParam(key, v string) proto.Parameter {
	return proto.Parameter{Key: key, Value: quoteParam(v)}
}

// quoteParam escapes v for a native-protocol parameter: once for the
// escaped text format the declared type is parsed from, then once more for
// the quoted literal that text travels in.
func quoteParam(v string) string {
	return "'" + escape(escape(v)) + "'"
}

func escape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		case 0:
			b.WriteString(`\0`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// filterInfo is what validating a tree learned about it.
type filterInfo struct {
	nodes int
	// rollup is false once any condition names a dimension the rollups lack.
	rollup bool
}

// validate checks the tree and reports whether the rollups can answer it.
func (f *Filter) validate() (bool, error) {
	info := filterInfo{rollup: true}
	if err := f.check(&info, "filter", 1); err != nil {
		return false, err
	}
	return info.rollup, nil
}

// uses reports whether any condition of the tree names dimension dim.
func (f *Filter) uses(dim string) bool {
	if f == nil {
		return false
	}
	has := func(n Filter) bool { return n.uses(dim) }
	return f.Dimension == dim || slices.ContainsFunc(f.And, has) || slices.ContainsFunc(f.Or, has)
}

func (f *Filter) check(info *filterInfo, path string, depth int) error {
	info.nodes++
	if info.nodes > maxFilterNodes {
		return invalid("filter: more than %d nodes", maxFilterNodes)
	}
	if depth > maxFilterDepth {
		return invalid("%s: nested more than %d deep", path, maxFilterDepth)
	}
	set := 0
	if f.And != nil {
		set++
	}
	if f.Or != nil {
		set++
	}
	if f.Dimension != "" || f.Op != "" || f.Values != nil {
		set++
	}
	if set != 1 {
		return invalid("%s: a node holds exactly one of and, or, or a condition (dimension, op, values)", path)
	}
	for name, list := range map[string][]Filter{"and": f.And, "or": f.Or} {
		if list == nil {
			continue
		}
		if len(list) == 0 {
			return invalid("%s.%s: empty", path, name)
		}
		for i := range list {
			if err := list[i].check(info, fmt.Sprintf("%s.%s[%d]", path, name, i), depth+1); err != nil {
				return err
			}
		}
	}
	if f.And != nil || f.Or != nil {
		return nil
	}
	d, ok := lookupDimension(f.Dimension)
	if !ok {
		return invalid("%s: unknown dimension %q", path, f.Dimension)
	}
	if !d.Rollup {
		info.rollup = false
	}
	kinds, ok := Ops[f.Op]
	if !ok {
		return invalid("%s: unknown op %q", path, f.Op)
	}
	if !contains(kinds, d.Kind) {
		return invalid("%s: op %s does not apply to %s", path, f.Op, d.Name)
	}
	if len(f.Values) == 0 || len(f.Values) > maxConditionValues {
		return invalid("%s: values must hold 1 to %d entries", path, maxConditionValues)
	}
	for i, raw := range f.Values {
		if _, err := conditionValue(d, f.Op, raw); err != nil {
			return invalid("%s.values[%d]: %v", path, i, err)
		}
	}
	return nil
}

func contains[T comparable](s []T, v T) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// condValue is one parsed condition value.
type condValue struct {
	text   string       // a scalar's parameter text
	lo, hi netip.Addr   // a CIDR's range, IPv6 (v4-mapped)
	prefix netip.Prefix // a CIDR, as given
}

// conditionValue parses one value as the dimension and operator need.
func conditionValue(d Dimension, op Op, raw json.RawMessage) (condValue, error) {
	if op == OpInCIDR || op == OpNotInCIDR {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return condValue{}, fmt.Errorf("want a prefix string such as \"192.0.2.0/24\"")
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return condValue{}, fmt.Errorf("%q is not a prefix", s)
		}
		p = p.Masked()
		lo, hi := prefixRange(p)
		return condValue{prefix: p, lo: lo, hi: hi}, nil
	}
	switch d.Kind {
	case KindInteger:
		// A JSON number, not a string holding one: json.Number would
		// accept "64496" too.
		var n json.Number
		if len(raw) == 0 || raw[0] == '"' || json.Unmarshal(raw, &n) != nil {
			return condValue{}, fmt.Errorf("want an integer")
		}
		u, err := strconv.ParseUint(n.String(), 10, 64)
		if err != nil {
			return condValue{}, fmt.Errorf("%s is not an unsigned integer", n)
		}
		return condValue{text: strconv.FormatUint(u, 10)}, nil
	case KindIP:
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return condValue{}, fmt.Errorf("want an address string")
		}
		a, err := netip.ParseAddr(s)
		if err != nil || a.Zone() != "" {
			return condValue{}, fmt.Errorf("%q is not an address", s)
		}
		return condValue{text: netip.AddrFrom16(a.As16()).String()}, nil
	default:
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return condValue{}, fmt.Errorf("want a string")
		}
		if len(s) > maxStringValue {
			return condValue{}, fmt.Errorf("longer than %d bytes", maxStringValue)
		}
		return condValue{text: s}, nil
	}
}

// prefixRange returns the first and last address of p, as IPv6 with IPv4
// v4-mapped, which is how addresses are stored.
func prefixRange(p netip.Prefix) (netip.Addr, netip.Addr) {
	bits := p.Bits()
	if p.Addr().Is4() {
		bits += 96
	}
	lo := p.Addr().As16() // an IPv4 address's As16 is v4-mapped
	hi := lo
	for i := bits; i < 128; i++ {
		hi[i/8] |= 1 << (7 - uint(i%8))
	}
	return netip.AddrFrom16(lo), netip.AddrFrom16(hi)
}

// sql renders a validated tree, adding its values to p.
func (f *Filter) sql(p *params) string {
	if f.And != nil || f.Or != nil {
		list, join := f.And, " AND "
		if f.Or != nil {
			list, join = f.Or, " OR "
		}
		parts := make([]string, len(list))
		for i := range list {
			parts[i] = list[i].sql(p)
		}
		return "(" + strings.Join(parts, join) + ")"
	}
	d, _ := lookupDimension(f.Dimension)
	col, typ := d.Name, "UInt64"
	switch d.Kind {
	case KindIP:
		typ = "IPv6"
	case KindString:
		col, typ = d.expr(), "String"
	}
	if f.Op == OpInCIDR || f.Op == OpNotInCIDR {
		ranges := make([]string, len(f.Values))
		for i, raw := range f.Values {
			v, _ := conditionValue(d, f.Op, raw)
			ranges[i] = "(" + col + " BETWEEN " + p.add("IPv6", v.lo.String()) + " AND " + p.add("IPv6", v.hi.String()) + ")"
		}
		cond := "(" + strings.Join(ranges, " OR ") + ")"
		if f.Op == OpNotInCIDR {
			cond = "NOT " + cond
		}
		return cond
	}
	holders := make([]string, len(f.Values))
	for i, raw := range f.Values {
		v, _ := conditionValue(d, f.Op, raw)
		holders[i] = p.add(typ, v.text)
	}
	not := ""
	if f.Op == OpNotIn {
		not = "NOT "
	}
	return col + " " + not + "IN (" + strings.Join(holders, ", ") + ")"
}
