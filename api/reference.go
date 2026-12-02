package api

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"github.com/jp2195/flowsvc/query"
	"github.com/jp2195/flowsvc/refdata"
)

// Reference reads and writes reference data; StoreReference is the real
// one.
type Reference interface {
	List(ctx context.Context, k refdata.Kind) ([]refdata.Row, error)
	Imports(ctx context.Context, limit int) ([]refdata.Import, error)
	// Write returns a writer whose changes are recorded as made by by.
	Write(by string) ReferenceWriter
}

// Reference-listing limits.
const (
	defaultRefLimit     = 100
	maxRefLimit         = 1000
	defaultImportsLimit = 50
	maxImportsLimit     = 500
)

// refParams are the parameters the reference listings take, and
// importsParams GET /v1/reference/imports'.
var (
	refParams     = []string{"q", "source", "limit", "offset"}
	importsParams = []string{"limit"}
)

// milliFormat writes a change's time to the millisecond, as stored.
const milliFormat = "2006-01-02T15:04:05.000Z"

func (s *Server) handlePrefixes(w http.ResponseWriter, r *http.Request) {
	s.listReference(w, r, refdata.KindPrefixes)
}

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	s.listReference(w, r, refdata.KindDevices)
}

func (s *Server) handleInterfaces(w http.ResponseWriter, r *http.Request) {
	s.listReference(w, r, refdata.KindInterfaces)
}

// listReference answers a listing of kind k: every row that counts, the
// one flows use first for each key and marked effective, filtered and
// paged.
func (s *Server) listReference(w http.ResponseWriter, r *http.Request, k refdata.Kind) {
	q, err := params(r, refParams)
	var limit, offset int
	if err == nil {
		limit, err = intParam(q.Get("limit"), "limit", defaultRefLimit, 1, maxRefLimit)
	}
	if err == nil {
		offset, err = intParam(q.Get("offset"), "offset", 0, 0, 1<<31)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	rows, err := s.opts.Reference.List(ctx, k)
	if err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	match := refMatcher(q.Get("q"))
	source := q.Get("source")
	out := make([]any, 0, limit)
	total, lastKey := 0, ""
	for _, row := range rows {
		key := refKey(k, row)
		effective := key != lastKey
		lastKey = key
		if (source != "" && row.Source != source) || !match(k, row) {
			continue
		}
		total++
		if total <= offset || len(out) == limit {
			continue
		}
		out = append(out, newWireRef(k, row, effective))
	}
	writeJSON(w, http.StatusOK, ReferenceList{Data: out, Meta: ListMeta{Total: total, Limit: limit, Offset: offset}})
}

// handleImports answers GET /v1/reference/imports.
func (s *Server) handleImports(w http.ResponseWriter, r *http.Request) {
	q, err := params(r, importsParams)
	var limit int
	if err == nil {
		limit, err = intParam(q.Get("limit"), "limit", defaultImportsLimit, 1, maxImportsLimit)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	imports, err := s.opts.Reference.Imports(ctx, limit)
	if err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	out := ImportsResponse{Data: make([]WireImport, len(imports))}
	for i, im := range imports {
		out.Data[i] = WireImport{Kind: string(im.Kind), Source: im.Source, Generation: strconv.FormatUint(im.Generation, 10),
			Rows: im.Rows, FinishedAt: im.FinishedAt.UTC().Format(milliFormat), ChangedBy: im.ChangedBy, Current: im.Current}
	}
	writeJSON(w, http.StatusOK, out)
}

func intParam(v, name string, def, lo, hi int) (int, error) {
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return 0, errors.New(name + ": want an integer from " + strconv.Itoa(lo) + " to " + strconv.Itoa(hi))
	}
	return n, nil
}

// refKey is a row's key, to tell where one key's rows end.
func refKey(k refdata.Kind, r refdata.Row) string {
	switch k {
	case refdata.KindPrefixes:
		return r.Prefix.Prefix.String()
	case refdata.KindDevices:
		return r.Device.Exporter.String()
	}
	return r.Interface.Exporter.String() + "#" + strconv.FormatUint(uint64(r.Interface.IfIndex), 10)
}

// refMatcher returns the q filter: an address matches the prefixes that
// contain it and the devices and interfaces of that exporter; a prefix
// matches the prefixes that overlap it; anything else matches a row with
// it in any of its text, ignoring case. "" matches everything.
func refMatcher(q string) func(refdata.Kind, refdata.Row) bool {
	q = strings.TrimSpace(q)
	if q == "" {
		return func(refdata.Kind, refdata.Row) bool { return true }
	}
	if a, err := netip.ParseAddr(q); err == nil {
		a = a.Unmap()
		return func(k refdata.Kind, r refdata.Row) bool {
			switch k {
			case refdata.KindPrefixes:
				return r.Prefix.Prefix.Contains(a)
			case refdata.KindDevices:
				return r.Device.Exporter == a
			}
			return r.Interface.Exporter == a
		}
	}
	if p, err := netip.ParsePrefix(q); err == nil {
		p = p.Masked()
		return func(k refdata.Kind, r refdata.Row) bool {
			switch k {
			case refdata.KindPrefixes:
				return r.Prefix.Prefix.Overlaps(p)
			case refdata.KindDevices:
				return p.Contains(r.Device.Exporter)
			}
			return p.Contains(r.Interface.Exporter)
		}
	}
	needle := strings.ToLower(q)
	return func(k refdata.Kind, r refdata.Row) bool {
		var fields []string
		switch k {
		case refdata.KindPrefixes:
			fields = []string{r.Prefix.Prefix.String(), r.Prefix.Site, r.Prefix.Role}
		case refdata.KindDevices:
			fields = []string{r.Device.Exporter.String(), r.Device.Name, r.Device.Site, r.Device.Role}
		default:
			fields = []string{r.Interface.Exporter.String(), r.Interface.Name, r.Interface.Description}
		}
		for _, f := range append(fields, r.Source, r.ChangedBy) {
			if strings.Contains(strings.ToLower(f), needle) {
				return true
			}
		}
		return false
	}
}

// ReferenceList is a reference listing's answer.
type ReferenceList struct {
	Data []any    `json:"data"`
	Meta ListMeta `json:"meta"`
}

// ListMeta says which part of a filtered listing this is.
type ListMeta struct {
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

// RefProvenance is what every reference row says about itself.
type RefProvenance struct {
	Source    string `json:"source"`
	ChangedBy string `json:"changed_by"`
	ChangedAt string `json:"changed_at"`
	Effective bool   `json:"effective"`
}

// WirePrefix is a prefix's site and role.
type WirePrefix struct {
	Prefix string `json:"prefix"`
	Site   string `json:"site"`
	Role   string `json:"role"`
	RefProvenance
}

// WireDevice is an exporter's name, site and role.
type WireDevice struct {
	ExporterIP string `json:"exporter_ip"`
	Name       string `json:"name"`
	Site       string `json:"site"`
	Role       string `json:"role"`
	RefProvenance
}

// WireInterface is an exporter interface's name, description and speed.
type WireInterface struct {
	ExporterIP  string `json:"exporter_ip"`
	IfIndex     uint32 `json:"if_index"`
	Name        string `json:"name"`
	Description string `json:"description"`
	SpeedBps    uint64 `json:"speed_bps"`
	RefProvenance
}

func newWireRef(k refdata.Kind, r refdata.Row, effective bool) any {
	p := RefProvenance{Source: r.Source, ChangedBy: r.ChangedBy, ChangedAt: r.ChangedAt.UTC().Format(milliFormat), Effective: effective}
	switch k {
	case refdata.KindPrefixes:
		return WirePrefix{Prefix: r.Prefix.Prefix.String(), Site: r.Prefix.Site, Role: r.Prefix.Role, RefProvenance: p}
	case refdata.KindDevices:
		return WireDevice{ExporterIP: r.Device.Exporter.String(), Name: r.Device.Name, Site: r.Device.Site, Role: r.Device.Role, RefProvenance: p}
	}
	return WireInterface{ExporterIP: r.Interface.Exporter.String(), IfIndex: r.Interface.IfIndex, Name: r.Interface.Name,
		Description: r.Interface.Description, SpeedBps: r.Interface.SpeedBps, RefProvenance: p}
}

// ImportsResponse is GET /v1/reference/imports' answer.
type ImportsResponse struct {
	Data []WireImport `json:"data"`
}

// WireImport is one recorded import. Generation is a string: it is a
// nanosecond timestamp, past what a JSON number holds exactly.
type WireImport struct {
	Kind       string `json:"kind"`
	Source     string `json:"source"`
	Generation string `json:"generation"`
	Rows       uint64 `json:"rows"`
	FinishedAt string `json:"finished_at"`
	ChangedBy  string `json:"changed_by"`
	Current    bool   `json:"current"`
}

// coverageParams are the parameters GET /v1/reference/coverage takes.
var coverageParams = []string{"hours", "unmatched"}

// handleCoverage answers GET /v1/reference/coverage: how much of the
// tenant's traffic reference data describes. It runs as the caller's
// tenant, like any query.
func (s *Server) handleCoverage(w http.ResponseWriter, r *http.Request) {
	q, err := params(r, coverageParams)
	var req query.CoverageRequest
	if err == nil {
		req.Hours, err = intParam(q.Get("hours"), "hours", 0, 1, query.MaxCoverageHours)
	}
	if err == nil {
		req.Unmatched, err = intParam(q.Get("unmatched"), "unmatched", 0, 1, query.MaxUnmatched)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	_, qr := s.tenant(r)
	c, err := qr.Coverage(ctx, req)
	if err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, newCoverageResponse(c))
}

// CoverageResponse is GET /v1/reference/coverage's answer.
type CoverageResponse struct {
	Data WireCoverage `json:"data"`
}

// WireCoverage is how much traffic reference data describes.
type WireCoverage struct {
	TimeRange    WireTimeRange `json:"time_range"`
	Bytes        float64       `json:"bytes"`
	SrcSiteKnown *float64      `json:"src_site_known"`
	DstSiteKnown *float64      `json:"dst_site_known"`
	Exporters    NamedCount    `json:"exporters"`
	Interfaces   NamedCount    `json:"interfaces"`
	Unmatched    WireUnmatched `json:"unmatched"`
}

// NamedCount is how many were seen in traffic and how many of them have a
// name.
type NamedCount struct {
	Seen  uint64 `json:"seen"`
	Named uint64 `json:"named"`
}

// WireUnmatched is the busiest address blocks with no site.
type WireUnmatched struct {
	TimeRange WireTimeRange `json:"time_range"`
	Blocks    []WireBlock   `json:"blocks"`
}

// WireBlock is an address block and its bytes.
type WireBlock struct {
	Prefix string  `json:"prefix"`
	Bytes  float64 `json:"bytes"`
}

func newCoverageResponse(c *query.Coverage) CoverageResponse {
	frac := func(n uint64) *float64 {
		if c.Bytes == 0 {
			return nil
		}
		f := float64(n) / float64(c.Bytes)
		return &f
	}
	out := WireCoverage{
		TimeRange: WireTimeRange{From: c.From.UTC().Format(timeFormat), To: c.To.UTC().Format(timeFormat)},
		Bytes:     float64(c.Bytes), SrcSiteKnown: frac(c.SrcSiteKnown), DstSiteKnown: frac(c.DstSiteKnown),
		Exporters:  NamedCount{Seen: c.ExportersSeen, Named: c.ExportersNamed},
		Interfaces: NamedCount{Seen: c.InterfacesSeen, Named: c.InterfacesNamed},
		Unmatched: WireUnmatched{
			TimeRange: WireTimeRange{From: c.UnmatchedFrom.UTC().Format(timeFormat), To: c.UnmatchedTo.UTC().Format(timeFormat)},
			Blocks:    make([]WireBlock, len(c.Blocks)),
		},
	}
	for i, b := range c.Blocks {
		out.Unmatched.Blocks[i] = WireBlock{Prefix: b.Prefix.String(), Bytes: float64(b.Bytes)}
	}
	return CoverageResponse{Data: out}
}
