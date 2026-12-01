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
			ws.Key = make(map[string]any, len(s.Key))
			for j, v := range s.Key {
				ws.Key[ts.Dimensions[j]] = v
			}
		}
		out.Data.Series[i] = ws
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
