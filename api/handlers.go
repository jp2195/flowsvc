package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jp2195/netkit/redact"

	"github.com/jp2195/flowsvc/query"
)

// Querier answers queries; *query.Q is the real one.
type Querier interface {
	Timeseries(ctx context.Context, r query.TimeseriesRequest) (*query.Timeseries, error)
	TopN(ctx context.Context, r query.TopNRequest) (*query.TopN, error)
	Sankey(ctx context.Context, r query.SankeyRequest) (*query.Sankey, error)
	Flows(ctx context.Context, r query.FlowsRequest) (*query.Flows, error)
	Coverage(ctx context.Context, r query.CoverageRequest) (*query.Coverage, error)
	Values(ctx context.Context, r query.ValuesRequest) (*query.Values, error)
	Exporters(ctx context.Context, r query.ExportersRequest) (*query.Exporters, error)
	Exporter(ctx context.Context, r query.ExporterRequest) (*query.ExporterDetail, error)
	ExporterInterfaces(ctx context.Context, r query.InterfacesRequest) (*query.Interfaces, error)
	Export(ctx context.Context, r query.ExportRequest) (*query.ExportResult, error)
}

// Request limits.
const (
	maxBodyBytes = 64 << 10
	queryTimeout = 30 * time.Second
)

// timeFormat is how every timestamp is written: UTC, RFC 3339, to the
// second, which is the finest any bucket is.
const timeFormat = "2006-01-02T15:04:05Z"

// handleTimeseries answers POST /v1/query/timeseries.
func (s *Server) handleTimeseries(w http.ResponseWriter, r *http.Request) {
	align := func(req *query.TimeseriesRequest) { req.TimeRange = query.Align(req.TimeRange, req.Granularity) }
	answer(s, w, r, align, func(ctx context.Context, q Querier, req query.TimeseriesRequest, link string) (any, error) {
		ts, err := q.Timeseries(ctx, req)
		if err != nil {
			return nil, err
		}
		resp := newTimeseriesResponse(ts)
		resp.Meta.Q = link
		return resp, nil
	})
}

// handleTopN answers POST /v1/query/topn.
func (s *Server) handleTopN(w http.ResponseWriter, r *http.Request) {
	align := func(req *query.TopNRequest) { req.TimeRange = query.Align(req.TimeRange, "") }
	answer(s, w, r, align, func(ctx context.Context, q Querier, req query.TopNRequest, link string) (any, error) {
		t, err := q.TopN(ctx, req)
		if err != nil {
			return nil, err
		}
		resp := newTopNResponse(t)
		resp.Meta.Q = link
		return resp, nil
	})
}

// handleSankey answers POST /v1/query/sankey.
func (s *Server) handleSankey(w http.ResponseWriter, r *http.Request) {
	align := func(req *query.SankeyRequest) { req.TimeRange = query.Align(req.TimeRange, "") }
	answer(s, w, r, align, func(ctx context.Context, q Querier, req query.SankeyRequest, link string) (any, error) {
		sk, err := q.Sankey(ctx, req)
		if err != nil {
			return nil, err
		}
		resp := newSankeyResponse(sk)
		resp.Meta.Q = link
		return resp, nil
	})
}

// answer serves a query, POSTed or linked with GET: decode it, answer
// from the cache if the tenant asked the same within its TTL, and
// otherwise ask the tenant's Querier and remember the answer. Only answers
// are cached, never errors. ask is given the query's canonical q, for its
// answer's meta.
//
// align widens a request's range to the whole buckets it is answered for.
// The cache goes by that: screens showing "the last hour" each ask up to
// their own second, and are answered alike.
func answer[Req any](s *Server, w http.ResponseWriter, r *http.Request, align func(*Req), ask func(context.Context, Querier, Req, string) (any, error)) {
	var req Req
	if !s.decode(w, r, &req) {
		return
	}
	tenant, q := s.tenant(r)
	link := Link(req)
	// By path, not pattern: a GET with q and the POST it encodes are the
	// same query.
	aligned := req
	align(&aligned)
	key := tenant + "\x00" + r.URL.Path + "\x00" + Link(aligned)
	if s.cache != nil {
		if body, ok := s.cache.get(key); ok {
			s.metrics.cache.WithLabelValues("hit").Inc()
			writeBody(w, http.StatusOK, body)
			return
		}
		s.metrics.cache.WithLabelValues("miss").Inc()
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	resp, err := ask(ctx, q, req, link)
	if err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	var buf bytes.Buffer
	_ = json.NewEncoder(&buf).Encode(resp)
	s.cache.put(key, buf.Bytes())
	writeBody(w, http.StatusOK, buf.Bytes())
}

// handleFlows answers GET /v1/flows.
func (s *Server) handleFlows(w http.ResponseWriter, r *http.Request) {
	req, err := parseFlowsRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	_, q := s.tenant(r)
	f, err := q.Flows(ctx, req)
	if err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, newFlowsResponse(f))
}

// params returns r's query parameters, refusing any not in allowed and
// any given more than once.
func params(r *http.Request, allowed []string) (url.Values, error) {
	q := r.URL.Query()
	for name, vals := range q {
		if !slices.Contains(allowed, name) {
			return nil, fmt.Errorf("unknown parameter %q", name)
		}
		if len(vals) != 1 {
			return nil, fmt.Errorf("%s: given %d times", name, len(vals))
		}
	}
	return q, nil
}

// flowsParams are the parameters GET /v1/flows takes.
var flowsParams = []string{"from", "to", "limit", "cursor", "filter"}

// parseFlowsRequest reads GET /v1/flows' parameters. Each may appear once;
// filter is a JSON filter tree, held to the same rules as a POST body.
func parseFlowsRequest(r *http.Request) (query.FlowsRequest, error) {
	var req query.FlowsRequest
	q, err := params(r, flowsParams)
	if err != nil {
		return req, err
	}
	for _, name := range []string{"from", "to"} {
		t, err := time.Parse(time.RFC3339Nano, q.Get(name))
		if err != nil {
			return req, fmt.Errorf("%s: want an RFC 3339 time, such as 2026-11-30T12:00:00Z", name)
		}
		if name == "from" {
			req.TimeRange.From = t
		} else {
			req.TimeRange.To = t
		}
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return req, errors.New("limit: want a positive integer")
		}
		req.Limit = n
	}
	req.Cursor = q.Get("cursor")
	if v := q.Get("filter"); v != "" {
		if err := checkDuplicateKeys([]byte(v)); err != nil {
			return req, fmt.Errorf("filter: %w", err)
		}
		dec := json.NewDecoder(strings.NewReader(v))
		dec.DisallowUnknownFields()
		var f query.Filter
		if err := dec.Decode(&f); err != nil {
			return req, fmt.Errorf("filter: %w", err)
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return req, errors.New("filter: unexpected data after the JSON object")
		}
		req.Filter = &f
	}
	return req, nil
}

// handleDimensions answers GET /v1/dimensions.
func (s *Server) handleDimensions(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, newCatalog())
}

// decode reads a query into v: a POST's JSON body, or a GET's q
// parameter, the same JSON as base64url. Either way unknown fields,
// duplicate keys, trailing data and more than maxBodyBytes of JSON are
// refused. On failure it has written the 400 and returns false.
func (s *Server) decode(w http.ResponseWriter, r *http.Request, v any) bool {
	return s.decodeLimited(w, r, v, maxBodyBytes)
}

// decodeLimited is decode with a body cap of its own.
func (s *Server) decodeLimited(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	var body []byte
	var err error
	where := "body"
	if r.Method == http.MethodGet {
		where = "q"
		body, err = queryParam(r)
	} else {
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			err = fmt.Errorf("larger than %d bytes", limit)
		}
	}
	if err == nil {
		err = decodeJSON(body, v)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, where+": "+err.Error())
		return false
	}
	return true
}

// queryParam returns a GET query's q parameter, decoded from base64url.
// q must be the only parameter, given once.
func queryParam(r *http.Request) ([]byte, error) {
	params := r.URL.Query()
	for name, vals := range params {
		if name != "q" {
			return nil, fmt.Errorf("unknown parameter %q; a query travels whole in q", name)
		}
		if len(vals) != 1 {
			return nil, fmt.Errorf("given %d times", len(vals))
		}
	}
	q := params.Get("q")
	if q == "" {
		return nil, errors.New("required: the query as base64url-encoded JSON")
	}
	if len(q) > base64.RawURLEncoding.EncodedLen(maxBodyBytes) {
		return nil, fmt.Errorf("longer than %d bytes of JSON", maxBodyBytes)
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(q, "="))
	if err != nil {
		return nil, errors.New("not base64url")
	}
	return b, nil
}

// decodeJSON decodes body into v, refusing unknown fields, duplicate keys
// and trailing data.
func decodeJSON(body []byte, v any) error {
	if err := checkDuplicateKeys(body); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the JSON object")
	}
	return nil
}

// Link returns a query's canonical q: its JSON, re-encoded from the
// decoded request so that spacing, key order and omitted defaults do not
// matter, as base64url.
func Link(req any) string {
	b, _ := json.Marshal(req)
	return base64.RawURLEncoding.EncodeToString(b)
}

// checkDuplicateKeys refuses an object that names a key twice. Go keeps the
// last value where other parsers keep the first, so a proxy that checked
// the request and this API could otherwise disagree about what it says.
// Malformed JSON passes here and fails in the decoder.
func checkDuplicateKeys(body []byte) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	type frame struct {
		object bool
		keys   map[string]bool
		key    bool // the next string token is a key
	}
	var stack []*frame
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		switch t := tok.(type) {
		case json.Delim:
			switch t {
			case '{':
				if top != nil && top.object {
					top.key = true
				}
				stack = append(stack, &frame{object: true, keys: map[string]bool{}, key: true})
				continue
			case '[':
				if top != nil && top.object {
					top.key = true
				}
				stack = append(stack, &frame{})
				continue
			default:
				stack = stack[:len(stack)-1]
				continue
			}
		case string:
			if top != nil && top.object && top.key {
				if top.keys[t] {
					return fmt.Errorf("key %q appears twice", t)
				}
				top.keys[t] = true
				top.key = false
				continue
			}
		}
		if top != nil && top.object {
			top.key = true
		}
	}
}

// writeQueryError answers a failed query: 400 with the reason when the
// request was at fault, otherwise 500 with a reference to the log line
// that holds the cause, so no driver or SQL text reaches the caller.
func (s *Server) writeQueryError(w http.ResponseWriter, r *http.Request, err error) {
	var limit *query.LimitError
	var quota *query.QuotaError
	switch {
	case query.IsInvalid(err):
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	case errors.As(err, &limit):
		writeError(w, http.StatusUnprocessableEntity, ErrLimitExceeded,
			"the query exceeded this tenant's "+limit.Limit+" limit; narrow its time range or filter, or use a coarser granularity")
		return
	case errors.As(err, &quota):
		writeError(w, http.StatusTooManyRequests, ErrRateLimited,
			"this tenant's query quota is used up, or it has too many queries running; try again later")
		return
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	ref := hex.EncodeToString(b[:])
	tenant, _ := s.tenant(r)
	s.logger.Error("query failed", "ref", ref, "route", r.Pattern, "caller", Caller(r.Context()), "tenant", tenant, "err", redact.Err(err))
	writeError(w, http.StatusInternalServerError, ErrInternal,
		"internal error; the server log records the cause under ref="+ref)
}

func writeError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, ErrorResponse{Error: ErrorBody{Code: errCode, Message: msg}})
}

// TimeseriesResponse is POST /v1/query/timeseries' answer.
type TimeseriesResponse struct {
	Data TimeseriesData `json:"data"`
	Meta QueryMeta      `json:"meta"`
}

// TimeseriesData holds dense series on shared timestamps.
type TimeseriesData struct {
	Timestamps []string     `json:"timestamps"`
	Series     []WireSeries `json:"series"`
}

// WireSeries is one key's values. Key maps each dimension to its value,
// and is null for the "other" series.
type WireSeries struct {
	Key    map[string]any `json:"key"`
	Other  bool           `json:"other"`
	Values []float64      `json:"values"`
}

// QueryMeta says how a query was answered.
type QueryMeta struct {
	// Q is the query's canonical q, for GET links to it.
	Q           string        `json:"q"`
	Source      string        `json:"source"`
	Granularity string        `json:"granularity"`
	Metric      string        `json:"metric"`
	Dimensions  []string      `json:"dimensions"`
	TimeRange   WireTimeRange `json:"time_range"`
	// CompleteRange is the part of TimeRange whose flows are all stored.
	CompleteRange WireTimeRange `json:"complete_range"`
}

// WireTimeRange is a half-open interval [from, to).
type WireTimeRange struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func wireRange(from, to time.Time) WireTimeRange {
	return WireTimeRange{From: from.UTC().Format(timeFormat), To: to.UTC().Format(timeFormat)}
}

func newTimeseriesResponse(ts *query.Timeseries) TimeseriesResponse {
	out := TimeseriesResponse{
		Data: TimeseriesData{Timestamps: make([]string, len(ts.Timestamps)), Series: make([]WireSeries, len(ts.Series))},
		Meta: QueryMeta{
			Source: string(ts.Source), Granularity: ts.Granularity, Metric: string(ts.Metric),
			Dimensions: ts.Dimensions,
			TimeRange:  wireRange(ts.From, ts.To), CompleteRange: wireRange(ts.Complete.From, ts.Complete.To),
		},
	}
	for i, t := range ts.Timestamps {
		out.Data.Timestamps[i] = t.UTC().Format(timeFormat)
	}
	for i, s := range ts.Series {
		ws := WireSeries{Other: s.Other, Values: s.Values}
		if !s.Other {
			ws.Key = keyObject(ts.Dimensions, s.Key)
		}
		out.Data.Series[i] = ws
	}
	return out
}

// RangeMeta says how a query over a whole time range was answered.
type RangeMeta struct {
	// Q is the query's canonical q, for GET links to it.
	Q          string        `json:"q"`
	Source     string        `json:"source"`
	Metric     string        `json:"metric"`
	Dimensions []string      `json:"dimensions"`
	TimeRange  WireTimeRange `json:"time_range"`
	// CompleteRange is the part of TimeRange whose flows are all stored.
	CompleteRange WireTimeRange `json:"complete_range"`
}

func newRangeMeta(src query.Source, m query.Metric, dims []string, from, to time.Time, complete query.TimeRange) RangeMeta {
	return RangeMeta{Source: string(src), Metric: string(m), Dimensions: dims,
		TimeRange: wireRange(from, to), CompleteRange: wireRange(complete.From, complete.To)}
}

// keyObject maps each dimension to its value in key.
func keyObject(dims []string, key []any) map[string]any {
	out := make(map[string]any, len(key))
	for i, v := range key {
		out[dims[i]] = v
	}
	return out
}

// TopNResponse is POST /v1/query/topn's answer.
type TopNResponse struct {
	Data TopNData  `json:"data"`
	Meta RangeMeta `json:"meta"`
}

// TopNData is the top keys, what the rest add up to, and the total.
type TopNData struct {
	Rows  []WireRow `json:"rows"`
	Other *float64  `json:"other"`
	Total float64   `json:"total"`
}

// WireRow is one key and its value.
type WireRow struct {
	Key   map[string]any `json:"key"`
	Value float64        `json:"value"`
}

func newTopNResponse(t *query.TopN) TopNResponse {
	out := TopNResponse{
		Data: TopNData{Rows: make([]WireRow, len(t.Rows)), Other: t.Other, Total: t.Total},
		Meta: newRangeMeta(t.Source, t.Metric, t.Dimensions, t.From, t.To, t.Complete),
	}
	for i, r := range t.Rows {
		out.Data.Rows[i] = WireRow{Key: keyObject(t.Dimensions, r.Key), Value: r.Value}
	}
	return out
}

// SankeyResponse is POST /v1/query/sankey's answer.
type SankeyResponse struct {
	Data SankeyData `json:"data"`
	Meta RangeMeta  `json:"meta"`
}

// SankeyData is the top paths as nodes and links.
type SankeyData struct {
	Nodes []WireNode `json:"nodes"`
	Links []WireLink `json:"links"`
	Other *float64   `json:"other"`
	Total float64    `json:"total"`
}

// WireNode is one value of one dimension.
type WireNode struct {
	Dimension string `json:"dimension"`
	Value     any    `json:"value"`
}

// WireLink joins two nodes, by their indexes in nodes.
type WireLink struct {
	Source int     `json:"source"`
	Target int     `json:"target"`
	Value  float64 `json:"value"`
}

func newSankeyResponse(s *query.Sankey) SankeyResponse {
	out := SankeyResponse{
		Data: SankeyData{Nodes: make([]WireNode, len(s.Nodes)), Links: make([]WireLink, len(s.Links)), Other: s.Other, Total: s.Total},
		Meta: newRangeMeta(s.Source, s.Metric, s.Dimensions, s.From, s.To, s.Complete),
	}
	for i, n := range s.Nodes {
		out.Data.Nodes[i] = WireNode{Dimension: n.Dimension, Value: n.Value}
	}
	for i, l := range s.Links {
		out.Data.Links[i] = WireLink{Source: l.Source, Target: l.Target, Value: l.Value}
	}
	return out
}

// FlowsResponse is GET /v1/flows' answer: one page, newest first.
type FlowsResponse struct {
	Data []WireFlow `json:"data"`
	Meta FlowsMeta  `json:"meta"`
}

// FlowsMeta carries the cursor for the next page.
type FlowsMeta struct {
	NextCursor *string       `json:"next_cursor"`
	TimeRange  WireTimeRange `json:"time_range"`
}

// WireFlow is one raw flow record.
type WireFlow struct {
	TS           string `json:"ts"`
	FlowStart    string `json:"flow_start"`
	FlowEnd      string `json:"flow_end"`
	ExporterIP   string `json:"exporter_ip"`
	ExporterName string `json:"exporter_name"`
	ExporterSite string `json:"exporter_site"`
	FlowType     string `json:"flow_type"`
	SrcAddr      string `json:"src_addr"`
	DstAddr      string `json:"dst_addr"`
	SrcPort      uint64 `json:"src_port"`
	DstPort      uint64 `json:"dst_port"`
	Proto        uint64 `json:"proto"`
	TCPFlags     uint64 `json:"tcp_flags"`
	Bytes        uint64 `json:"bytes"`
	Packets      uint64 `json:"packets"`
	SamplingRate uint64 `json:"sampling_rate"`
	InIf         uint64 `json:"in_if"`
	OutIf        uint64 `json:"out_if"`
	SrcAS        uint64 `json:"src_as"`
	DstAS        uint64 `json:"dst_as"`
	SrcSite      string `json:"src_site"`
	DstSite      string `json:"dst_site"`
	SrcRole      string `json:"src_role"`
	DstRole      string `json:"dst_role"`
	NextHop      string `json:"next_hop"`
	SrcVLAN      uint64 `json:"src_vlan"`
	DstVLAN      uint64 `json:"dst_vlan"`
}

// nanoFormat writes a flow's times to the nanosecond, as stored.
const nanoFormat = "2006-01-02T15:04:05.000000000Z"

func newFlowsResponse(f *query.Flows) FlowsResponse {
	out := FlowsResponse{
		Data: make([]WireFlow, len(f.Flows)),
		Meta: FlowsMeta{TimeRange: WireTimeRange{From: f.From.UTC().Format(time.RFC3339Nano), To: f.To.UTC().Format(time.RFC3339Nano)}},
	}
	if f.NextCursor != "" {
		c := f.NextCursor
		out.Meta.NextCursor = &c
	}
	for i, x := range f.Flows {
		out.Data[i] = WireFlow{
			TS: x.Time.UTC().Format(nanoFormat), FlowStart: x.FlowStart.UTC().Format(nanoFormat), FlowEnd: x.FlowEnd.UTC().Format(nanoFormat),
			ExporterIP: x.ExporterIP, ExporterName: x.ExporterName, ExporterSite: x.ExporterSite, FlowType: x.FlowType,
			SrcAddr: x.SrcAddr, DstAddr: x.DstAddr, SrcPort: x.SrcPort, DstPort: x.DstPort, Proto: x.Proto, TCPFlags: x.TCPFlags,
			Bytes: x.Bytes, Packets: x.Packets, SamplingRate: x.SamplingRate, InIf: x.InIf, OutIf: x.OutIf,
			SrcAS: x.SrcAS, DstAS: x.DstAS, SrcSite: x.SrcSite, DstSite: x.DstSite, SrcRole: x.SrcRole, DstRole: x.DstRole,
			NextHop: x.NextHop, SrcVLAN: x.SrcVLAN, DstVLAN: x.DstVLAN,
		}
	}
	return out
}

// Catalog is GET /v1/dimensions' answer: what a query may ask for.
type Catalog struct {
	Dimensions        []WireDimension   `json:"dimensions"`
	Metrics           []string          `json:"metrics"`
	Granularities     []WireGranularity `json:"granularities"`
	MaxRawRangeSecond int64             `json:"max_raw_range_seconds"`
}

// WireDimension is one dimension: its value type, the operators a filter
// may apply to it, and whether the rollups carry it.
type WireDimension struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Ops         []string `json:"ops"`
	Rollup      bool     `json:"rollup"`
	Description string   `json:"description"`
}

// WireGranularity is a bucket length a query may ask for.
type WireGranularity struct {
	Name    string `json:"name"`
	Seconds int64  `json:"seconds"`
}

func newCatalog() Catalog {
	c := Catalog{MaxRawRangeSecond: int64(query.MaxRawRange.Seconds())}
	for _, d := range query.Dimensions() {
		wd := WireDimension{Name: d.Name, Type: string(d.Kind), Rollup: d.Rollup, Description: d.Description, Ops: []string{}}
		for _, op := range []query.Op{query.OpIn, query.OpNotIn, query.OpInCIDR, query.OpNotInCIDR} {
			for _, k := range query.Ops[op] {
				if k == d.Kind {
					wd.Ops = append(wd.Ops, string(op))
				}
			}
		}
		c.Dimensions = append(c.Dimensions, wd)
	}
	for _, m := range query.Metrics {
		c.Metrics = append(c.Metrics, string(m))
	}
	for _, g := range query.Granularities {
		c.Granularities = append(c.Granularities, WireGranularity{Name: g.Name, Seconds: int64(g.Length.Seconds())})
	}
	return c
}

// valuesParams are the parameters GET /v1/dimensions/{dim}/values takes.
var valuesParams = []string{"q", "limit"}

// handleValues answers GET /v1/dimensions/{dim}/values: a dimension's
// values that saw traffic, matching what was typed, busiest first, for a
// filter's autocomplete. It runs as the caller's tenant, like any query.
func (s *Server) handleValues(w http.ResponseWriter, r *http.Request) {
	q, err := params(r, valuesParams)
	req := query.ValuesRequest{Dimension: r.PathValue("dim")}
	if err == nil && !slices.ContainsFunc(query.Dimensions(), func(d query.Dimension) bool { return d.Name == req.Dimension }) {
		err = fmt.Errorf("dim: unknown dimension %q; GET /v1/dimensions lists them", req.Dimension)
	}
	if err == nil {
		req.Q = q.Get("q")
		req.Limit, err = intParam(q.Get("limit"), "limit", 0, 1, query.MaxValues)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	_, qr := s.tenant(r)
	v, err := qr.Values(ctx, req)
	if err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, newValuesResponse(v))
}

// ValuesResponse is GET /v1/dimensions/{dim}/values' answer.
type ValuesResponse struct {
	Data []WireValue `json:"data"`
	Meta ValuesMeta  `json:"meta"`
}

// WireValue is one value of a dimension, what reference data calls it,
// and its bytes in the window.
type WireValue struct {
	Value any     `json:"value"`
	Label *string `json:"label"`
	Bytes float64 `json:"bytes"`
}

// ValuesMeta says where the values came from.
type ValuesMeta struct {
	Source    string        `json:"source"`
	TimeRange WireTimeRange `json:"time_range"`
}

func newValuesResponse(v *query.Values) ValuesResponse {
	out := ValuesResponse{Data: make([]WireValue, len(v.Values)), Meta: ValuesMeta{Source: string(v.Source),
		TimeRange: WireTimeRange{From: v.From.UTC().Format(timeFormat), To: v.To.UTC().Format(timeFormat)}}}
	for i, x := range v.Values {
		wv := WireValue{Value: x.Value, Bytes: float64(x.Bytes)}
		if x.Label != "" {
			l := x.Label
			wv.Label = &l
		}
		out.Data[i] = wv
	}
	return out
}
