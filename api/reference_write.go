package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strconv"

	"github.com/jp2195/flowsvc/refdata"
)

// ReferenceWriter changes reference data as one author; a *refdata.Store
// from As is the real one.
type ReferenceWriter interface {
	Set(ctx context.Context, s refdata.Set) error
	Delete(ctx context.Context, s refdata.Set) error
	Import(ctx context.Context, source string, s refdata.Set) (refdata.ImportResult, error)
}

// StoreReference serves reference data from st, each change recorded as
// made by the token that asked for it.
func StoreReference(st *refdata.Store) Reference { return storeRef{st} }

type storeRef struct{ *refdata.Store }

func (s storeRef) Write(by string) ReferenceWriter { return s.Store.As(by) }

// Write limits.
const (
	maxWriteRows   = 1000
	maxWriteBytes  = 1 << 20
	maxImportBytes = 16 << 20
)

// importParams are the parameters an import takes.
var importParams = []string{"source", "allow_empty"}

// Write bodies, one shape per kind. Every field but the key is optional and
// defaults to "" or 0, which is how a row says it does not know.
type (
	prefixRows struct {
		Rows []struct {
			Prefix string `json:"prefix"`
			Site   string `json:"site"`
			Role   string `json:"role"`
		} `json:"rows"`
	}
	deviceRows struct {
		Rows []struct {
			ExporterIP string `json:"exporter_ip"`
			Name       string `json:"name"`
			Site       string `json:"site"`
			Role       string `json:"role"`
		} `json:"rows"`
	}
	interfaceRows struct {
		Rows []struct {
			ExporterIP  string `json:"exporter_ip"`
			IfIndex     uint32 `json:"if_index"`
			Name        string `json:"name"`
			Description string `json:"description"`
			SpeedBps    uint64 `json:"speed_bps"`
		} `json:"rows"`
	}
	prefixKeys struct {
		Keys []struct {
			Prefix string `json:"prefix"`
		} `json:"keys"`
	}
	exporterKeys struct {
		Keys []struct {
			ExporterIP string `json:"exporter_ip"`
		} `json:"keys"`
	}
	interfaceKeys struct {
		Keys []struct {
			ExporterIP string `json:"exporter_ip"`
			IfIndex    uint32 `json:"if_index"`
		} `json:"keys"`
	}
)

// WriteResponse is a set's or a delete's answer.
type WriteResponse struct {
	Data WriteResult `json:"data"`
}

// WriteResult counts the rows written or the keys removed.
type WriteResult struct {
	Rows int `json:"rows"`
}

// ImportResponse is an import's answer.
type ImportResponse struct {
	Data WireImportResult `json:"data"`
}

// WireImportResult says what an import did. Warning is set when the
// snapshot counts but the source's older rows could not be cleared yet;
// the next import clears them.
type WireImportResult struct {
	Source     string  `json:"source"`
	Generation string  `json:"generation"`
	Rows       int     `json:"rows"`
	Warning    *string `json:"warning"`
}

func (s *Server) handleSetPrefixes(w http.ResponseWriter, r *http.Request) {
	var body prefixRows
	if !s.decodeLimited(w, r, &body, maxWriteBytes) {
		return
	}
	set := refdata.Set{Kind: refdata.KindPrefixes}
	for i, row := range body.Rows {
		p, err := netip.ParsePrefix(row.Prefix)
		if err != nil {
			writeError(w, http.StatusBadRequest, ErrInvalidParam, fmt.Sprintf("rows[%d].prefix: %q is not a prefix", i, row.Prefix))
			return
		}
		set.Prefixes = append(set.Prefixes, refdata.Prefix{Prefix: p, Site: row.Site, Role: row.Role})
	}
	s.write(w, r, set, false)
}

func (s *Server) handleSetDevices(w http.ResponseWriter, r *http.Request) {
	var body deviceRows
	if !s.decodeLimited(w, r, &body, maxWriteBytes) {
		return
	}
	set := refdata.Set{Kind: refdata.KindDevices}
	for i, row := range body.Rows {
		a, err := netip.ParseAddr(row.ExporterIP)
		if err != nil {
			writeError(w, http.StatusBadRequest, ErrInvalidParam, fmt.Sprintf("rows[%d].exporter_ip: %q is not an address", i, row.ExporterIP))
			return
		}
		set.Devices = append(set.Devices, refdata.Device{Exporter: a, Name: row.Name, Site: row.Site, Role: row.Role})
	}
	s.write(w, r, set, false)
}

func (s *Server) handleSetInterfaces(w http.ResponseWriter, r *http.Request) {
	var body interfaceRows
	if !s.decodeLimited(w, r, &body, maxWriteBytes) {
		return
	}
	set := refdata.Set{Kind: refdata.KindInterfaces}
	for i, row := range body.Rows {
		a, err := netip.ParseAddr(row.ExporterIP)
		if err != nil {
			writeError(w, http.StatusBadRequest, ErrInvalidParam, fmt.Sprintf("rows[%d].exporter_ip: %q is not an address", i, row.ExporterIP))
			return
		}
		set.Interfaces = append(set.Interfaces, refdata.Interface{Exporter: a, IfIndex: row.IfIndex, Name: row.Name,
			Description: row.Description, SpeedBps: row.SpeedBps})
	}
	s.write(w, r, set, false)
}

func (s *Server) handleDeletePrefixes(w http.ResponseWriter, r *http.Request) {
	var body prefixKeys
	if !s.decodeLimited(w, r, &body, maxWriteBytes) {
		return
	}
	set := refdata.Set{Kind: refdata.KindPrefixes}
	for i, k := range body.Keys {
		p, err := netip.ParsePrefix(k.Prefix)
		if err != nil {
			writeError(w, http.StatusBadRequest, ErrInvalidParam, fmt.Sprintf("keys[%d].prefix: %q is not a prefix", i, k.Prefix))
			return
		}
		set.Prefixes = append(set.Prefixes, refdata.Prefix{Prefix: p})
	}
	s.write(w, r, set, true)
}

func (s *Server) handleDeleteDevices(w http.ResponseWriter, r *http.Request) {
	var body exporterKeys
	if !s.decodeLimited(w, r, &body, maxWriteBytes) {
		return
	}
	set := refdata.Set{Kind: refdata.KindDevices}
	for i, k := range body.Keys {
		a, err := netip.ParseAddr(k.ExporterIP)
		if err != nil {
			writeError(w, http.StatusBadRequest, ErrInvalidParam, fmt.Sprintf("keys[%d].exporter_ip: %q is not an address", i, k.ExporterIP))
			return
		}
		set.Devices = append(set.Devices, refdata.Device{Exporter: a})
	}
	s.write(w, r, set, true)
}

func (s *Server) handleDeleteInterfaces(w http.ResponseWriter, r *http.Request) {
	var body interfaceKeys
	if !s.decodeLimited(w, r, &body, maxWriteBytes) {
		return
	}
	set := refdata.Set{Kind: refdata.KindInterfaces}
	for i, k := range body.Keys {
		a, err := netip.ParseAddr(k.ExporterIP)
		if err != nil {
			writeError(w, http.StatusBadRequest, ErrInvalidParam, fmt.Sprintf("keys[%d].exporter_ip: %q is not an address", i, k.ExporterIP))
			return
		}
		set.Interfaces = append(set.Interfaces, refdata.Interface{Exporter: a, IfIndex: k.IfIndex})
	}
	s.write(w, r, set, true)
}

// write sets, or with remove deletes, set's rows as the caller's own.
// Rows are validated whole first: one bad row, and none are written.
func (s *Server) write(w http.ResponseWriter, r *http.Request, set refdata.Set, remove bool) {
	if n := set.Len(); n == 0 || n > maxWriteRows {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, fmt.Sprintf("give 1 to %d rows", maxWriteRows))
		return
	}
	if err := set.Normalize(); err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	wr := s.opts.Reference.Write(Caller(r.Context()))
	var err error
	if remove {
		err = wr.Delete(ctx, set)
	} else {
		err = wr.Set(ctx, set)
	}
	if err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, WriteResponse{Data: WriteResult{Rows: set.Len()}})
}

func (s *Server) handleImportPrefixes(w http.ResponseWriter, r *http.Request) {
	s.importRows(w, r, refdata.KindPrefixes)
}

func (s *Server) handleImportDevices(w http.ResponseWriter, r *http.Request) {
	s.importRows(w, r, refdata.KindDevices)
}

func (s *Server) handleImportInterfaces(w http.ResponseWriter, r *http.Request) {
	s.importRows(w, r, refdata.KindInterfaces)
}

// importRows makes the request body, a CSV or JSON Lines file as flowctl
// ref import reads, the whole of one source's rows of kind k.
func (s *Server) importRows(w http.ResponseWriter, r *http.Request, k refdata.Kind) {
	q, err := params(r, importParams)
	source := q.Get("source")
	if err == nil {
		err = refdata.ValidSource(source)
	}
	allowEmpty := false
	if err == nil && q.Has("allow_empty") {
		allowEmpty, err = strconv.ParseBool(q.Get("allow_empty"))
		if err != nil {
			err = errors.New("allow_empty: want true or false")
		}
	}
	var set refdata.Set
	if err == nil {
		var b []byte
		b, err = io.ReadAll(http.MaxBytesReader(w, r.Body, maxImportBytes))
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			err = fmt.Errorf("body: larger than %d MiB", maxImportBytes>>20)
		}
		if err == nil {
			set, err = refdata.ParseFile(k, bytes.NewReader(b))
		}
	}
	if err == nil && set.Len() == 0 && !allowEmpty {
		err = fmt.Errorf("the file holds no rows; importing it removes every %s %s sent before, so it takes allow_empty=true", k, source)
	}
	if err == nil {
		err = set.Normalize()
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	res, err := s.opts.Reference.Write(Caller(r.Context())).Import(ctx, source, set)
	if err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	out := WireImportResult{Source: source, Generation: strconv.FormatUint(res.Generation, 10), Rows: res.Rows}
	if res.CleanupErr != nil {
		s.logger.Warn("import cleanup", "source", source, "kind", string(k), "err", res.CleanupErr)
		msg := "the import counts, but " + source + "'s older rows were not cleared yet; the next import clears them"
		out.Warning = &msg
	}
	writeJSON(w, http.StatusOK, ImportResponse{Data: out})
}
