package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/jp2195/netkit/redact"

	"github.com/jp2195/flowsvc/query"
)

// Querier answers queries; *query.Q is the real one.
type Querier interface {
	Timeseries(ctx context.Context, r query.TimeseriesRequest) (*query.Timeseries, error)
	TopN(ctx context.Context, r query.TopNRequest) (*query.TopN, error)
	Sankey(ctx context.Context, r query.SankeyRequest) (*query.Sankey, error)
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
	var req query.TimeseriesRequest
	if !s.decode(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	ts, err := s.opts.Query.Timeseries(ctx, req)
	if err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, newTimeseriesResponse(ts))
}

// handleTopN answers POST /v1/query/topn.
func (s *Server) handleTopN(w http.ResponseWriter, r *http.Request) {
	var req query.TopNRequest
	if !s.decode(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	t, err := s.opts.Query.TopN(ctx, req)
	if err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, newTopNResponse(t))
}

// handleSankey answers POST /v1/query/sankey.
func (s *Server) handleSankey(w http.ResponseWriter, r *http.Request) {
	var req query.SankeyRequest
	if !s.decode(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	sk, err := s.opts.Query.Sankey(ctx, req)
	if err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, newSankeyResponse(sk))
}

// handleDimensions answers GET /v1/dimensions.
func (s *Server) handleDimensions(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, newCatalog())
}

// decode reads a JSON request body into v, refusing unknown fields,
// duplicate keys, trailing data and bodies over maxBodyBytes. On failure it
// has written the 400 and returns false.
func (s *Server) decode(w http.ResponseWriter, r *http.Request, v any) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err == nil {
		err = checkDuplicateKeys(body)
	}
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		err = dec.Decode(v)
		if err == nil {
			if _, terr := dec.Token(); !errors.Is(terr, io.EOF) {
				err = errors.New("unexpected data after the JSON object")
			}
		}
	}
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			err = fmt.Errorf("larger than %d bytes", maxBodyBytes)
		}
		writeError(w, http.StatusBadRequest, ErrInvalidParam, "body: "+err.Error())
		return false
	}
	return true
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
	if query.IsInvalid(err) {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	ref := hex.EncodeToString(b[:])
	s.logger.Error("query failed", "ref", ref, "route", r.Pattern, "caller", Caller(r.Context()), "err", redact.Err(err))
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
	Source      string        `json:"source"`
	Granularity string        `json:"granularity"`
	Metric      string        `json:"metric"`
	Dimensions  []string      `json:"dimensions"`
	TimeRange   WireTimeRange `json:"time_range"`
}

// WireTimeRange is a half-open interval [from, to).
type WireTimeRange struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func newTimeseriesResponse(ts *query.Timeseries) TimeseriesResponse {
	out := TimeseriesResponse{
		Data: TimeseriesData{Timestamps: make([]string, len(ts.Timestamps)), Series: make([]WireSeries, len(ts.Series))},
		Meta: QueryMeta{
			Source: string(ts.Source), Granularity: ts.Granularity, Metric: string(ts.Metric),
			Dimensions: ts.Dimensions,
			TimeRange:  WireTimeRange{From: ts.From.UTC().Format(timeFormat), To: ts.To.UTC().Format(timeFormat)},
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
	Source     string        `json:"source"`
	Metric     string        `json:"metric"`
	Dimensions []string      `json:"dimensions"`
	TimeRange  WireTimeRange `json:"time_range"`
}

func newRangeMeta(src query.Source, m query.Metric, dims []string, from, to time.Time) RangeMeta {
	return RangeMeta{Source: string(src), Metric: string(m), Dimensions: dims,
		TimeRange: WireTimeRange{From: from.UTC().Format(timeFormat), To: to.UTC().Format(timeFormat)}}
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
		Meta: newRangeMeta(t.Source, t.Metric, t.Dimensions, t.From, t.To),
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
		Meta: newRangeMeta(s.Source, s.Metric, s.Dimensions, s.From, s.To),
	}
	for i, n := range s.Nodes {
		out.Data.Nodes[i] = WireNode{Dimension: n.Dimension, Value: n.Value}
	}
	for i, l := range s.Links {
		out.Data.Links[i] = WireLink{Source: l.Source, Target: l.Target, Value: l.Value}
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
