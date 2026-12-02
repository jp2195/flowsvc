package api

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"github.com/jp2195/flowsvc/query"
)

// Exporter states, as the contract's ExporterState enumerates them.
const (
	StateSending          = "sending"
	StateSilent           = "silent"
	StateNoSamplingRate   = "no_sampling_rate"
	StateMissingTemplates = "missing_templates"
)

// exportersParams are the parameters the exporter routes take.
var exportersParams = []string{"window"}

// exporterState is what most needs saying about an exporter, first match
// wins: its collector dropping records for want of a template (which may
// be why it is silent), no flows in the recent window, flows stored
// unscaled for want of a sampling rate, or none of these.
func exporterState(e query.ExporterTraffic, c *collectorExporter, now time.Time) string {
	switch {
	case c != nil && c.LastTemplateMiss != nil && now.Sub(*c.LastTemplateMiss) < query.RecentWindow:
		return StateMissingTemplates
	case !e.Recent:
		return StateSilent
	case slices.Contains(e.SamplingRates, 0):
		return StateNoSamplingRate
	}
	return StateSending
}

// readWindow reads the exporter routes' parameters.
func readWindow(r *http.Request) (time.Duration, error) {
	q, err := params(r, exportersParams)
	if err != nil {
		return 0, err
	}
	return query.ParseWindow(q.Get("window"))
}

// readExporter reads the {ip} path parameter: an address, IPv4 or IPv6,
// with no zone. An IPv4-mapped address is its IPv4 address.
func readExporter(r *http.Request) (netip.Addr, error) {
	a, err := netip.ParseAddr(r.PathValue("ip"))
	if err != nil || a.Zone() != "" {
		return netip.Addr{}, errors.New("ip: want an IPv4 or IPv6 address, such as 192.0.2.1 or 2001:db8::1")
	}
	return a.Unmap(), nil
}

// withCollectors runs ask, a tenant query, while the collectors are
// polled, and returns both once both are done.
func (s *Server) withCollectors(ctx context.Context, ask func(context.Context) error) (collectorView, error) {
	done := make(chan collectorView, 1)
	go func() { done <- s.pollCollectors(ctx) }()
	err := ask(ctx)
	return <-done, err
}

// handleExporters answers GET /v1/exporters.
func (s *Server) handleExporters(w http.ResponseWriter, r *http.Request) {
	window, err := readWindow(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	_, qr := s.tenant(r)
	var ex *query.Exporters
	view, err := s.withCollectors(ctx, func(ctx context.Context) (err error) {
		ex, err = qr.Exporters(ctx, query.ExportersRequest{Window: window})
		return err
	})
	if err != nil {
		s.writeQueryError(w, r, err)
		return
	}
	out := ExportersResponse{Data: make([]WireExporter, len(ex.Exporters)), Meta: newExportersMeta(ex, view)}
	for i, e := range ex.Exporters {
		out.Data[i] = newWireExporter(e, view, ex.Now)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleExporter answers GET /v1/exporters/{ip}.
func (s *Server) handleExporter(w http.ResponseWriter, r *http.Request) {
	ip, err := readExporter(r)
	var window time.Duration
	if err == nil {
		window, err = readWindow(r)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	_, qr := s.tenant(r)
	var d *query.ExporterDetail
	view, err := s.withCollectors(ctx, func(ctx context.Context) (err error) {
		d, err = qr.Exporter(ctx, query.ExporterRequest{Exporter: ip, Window: window})
		return err
	})
	if err != nil {
		s.writeExporterError(w, r, ip, window, err)
		return
	}
	series := WireExporterSeries{Granularity: d.Granularity, Timestamps: make([]string, len(d.Timestamps)), FlowsPerSecond: d.FlowsPerSecond}
	for i, t := range d.Timestamps {
		series.Timestamps[i] = t.UTC().Format(timeFormat)
	}
	writeJSON(w, http.StatusOK, ExporterResponse{
		Data: WireExporterDetail{WireExporter: newWireExporter(d.Exporter, view, d.Now), Series: series},
		Meta: newExportersMeta(&d.Exporters, view),
	})
}

// handleExporterInterfaces answers GET /v1/exporters/{ip}/interfaces.
func (s *Server) handleExporterInterfaces(w http.ResponseWriter, r *http.Request) {
	ip, err := readExporter(r)
	var window time.Duration
	if err == nil {
		window, err = readWindow(r)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, ErrInvalidParam, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	_, qr := s.tenant(r)
	ifs, err := qr.ExporterInterfaces(ctx, query.InterfacesRequest{Exporter: ip, Window: window})
	if err != nil {
		s.writeExporterError(w, r, ip, window, err)
		return
	}
	writeJSON(w, http.StatusOK, newInterfacesResponse(ifs))
}

// writeExporterError answers 404 for an exporter with no flows in the
// window, and any other failure as a query's.
func (s *Server) writeExporterError(w http.ResponseWriter, r *http.Request, ip netip.Addr, window time.Duration, err error) {
	if errors.Is(err, query.ErrNotFound) {
		writeError(w, http.StatusNotFound, ErrNotFound,
			"no flows from "+ip.String()+" in the last "+query.FormatWindow(window)+"; a longer window may find it")
		return
	}
	s.writeQueryError(w, r, err)
}

// ExportersResponse is GET /v1/exporters' answer.
type ExportersResponse struct {
	Data []WireExporter `json:"data"`
	Meta ExportersMeta  `json:"meta"`
}

// ExporterResponse is GET /v1/exporters/{ip}'s answer.
type ExporterResponse struct {
	Data WireExporterDetail `json:"data"`
	Meta ExportersMeta      `json:"meta"`
}

// ExportersMeta says what the exporter fields cover: the window for rates,
// the recent window for state, protocols and sampling rates, and how many
// configured collectors answered for the collector fields.
type ExportersMeta struct {
	TimeRange   WireTimeRange       `json:"time_range"`
	RecentRange WireTimeRange       `json:"recent_range"`
	Collectors  WireCollectorsCount `json:"collectors"`
}

// WireCollectorsCount is how many collectors flow-api asks for their view
// of exporters, and how many answered.
type WireCollectorsCount struct {
	Configured int `json:"configured"`
	Answered   int `json:"answered"`
}

func newExportersMeta(ex *query.Exporters, view collectorView) ExportersMeta {
	return ExportersMeta{
		TimeRange:   WireTimeRange{From: ex.From.UTC().Format(timeFormat), To: ex.To.UTC().Format(timeFormat)},
		RecentRange: WireTimeRange{From: ex.RecentFrom.UTC().Format(timeFormat), To: ex.Now.UTC().Format(timeFormat)},
		Collectors:  WireCollectorsCount{Configured: view.configured, Answered: view.answered},
	}
}

// WireExporter is one exporter: what its flows show, and what its
// collector says, null when no answering collector reports it.
type WireExporter struct {
	ExporterIP     string   `json:"exporter_ip"`
	Name           string   `json:"name"`
	Site           string   `json:"site"`
	State          string   `json:"state"`
	FlowTypes      []string `json:"flow_types"`
	SamplingRates  []uint64 `json:"sampling_rates"`
	FlowsPerSecond float64  `json:"flows_per_second"`
	BytesPerSecond float64  `json:"bytes_per_second"`
	LastSeen       string   `json:"last_seen"`
	CollectorID    *string  `json:"collector_id"`
	LastDatagram   *string  `json:"last_datagram"`
	Templates      *int     `json:"templates"`
	DecodeErrors   *uint64  `json:"decode_errors"`
	TemplateMisses *uint64  `json:"template_misses"`
}

func newWireExporter(e query.ExporterTraffic, view collectorView, now time.Time) WireExporter {
	out := WireExporter{
		ExporterIP: e.IP.String(), Name: e.Name, Site: e.Site, FlowTypes: e.FlowTypes, SamplingRates: e.SamplingRates,
		FlowsPerSecond: e.FlowsPerSecond, BytesPerSecond: e.BytesPerSecond, LastSeen: e.LastSeen.UTC().Format(nanoFormat),
	}
	if out.FlowTypes == nil {
		out.FlowTypes = []string{}
	}
	if out.SamplingRates == nil {
		out.SamplingRates = []uint64{}
	}
	var c *collectorExporter
	if ce, ok := view.exporters[e.IP]; ok {
		c = &ce
		last := ce.LastDatagram.UTC().Format(nanoFormat)
		out.CollectorID, out.LastDatagram = &ce.CollectorID, &last
		out.Templates, out.DecodeErrors, out.TemplateMisses = &ce.Templates, &ce.DecodeErrors, &ce.TemplateMisses
	}
	out.State = exporterState(e, c, now)
	return out
}

// WireExporterDetail is one exporter and its flows per second.
type WireExporterDetail struct {
	WireExporter
	Series WireExporterSeries `json:"series"`
}

// WireExporterSeries is a flows-per-second series on its own timestamps.
type WireExporterSeries struct {
	Granularity    string    `json:"granularity"`
	Timestamps     []string  `json:"timestamps"`
	FlowsPerSecond []float64 `json:"flows_per_second"`
}

// InterfacesResponse is GET /v1/exporters/{ip}/interfaces' answer.
type InterfacesResponse struct {
	Data []WireExporterInterface `json:"data"`
	Meta InterfacesMeta          `json:"meta"`
}

// InterfacesMeta names the exporter and the window.
type InterfacesMeta struct {
	ExporterIP string        `json:"exporter_ip"`
	TimeRange  WireTimeRange `json:"time_range"`
}

// WireExporterInterface is one interface seen in traffic.
type WireExporterInterface struct {
	IfIndex        uint64   `json:"if_index"`
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	SpeedBps       *uint64  `json:"speed_bps"`
	InBps          float64  `json:"in_bps"`
	OutBps         float64  `json:"out_bps"`
	InBpsP95       float64  `json:"in_bps_p95"`
	OutBpsP95      float64  `json:"out_bps_p95"`
	InUtilization  *float64 `json:"in_utilization"`
	OutUtilization *float64 `json:"out_utilization"`
}

func newInterfacesResponse(ifs *query.Interfaces) InterfacesResponse {
	out := InterfacesResponse{
		Data: make([]WireExporterInterface, len(ifs.Interfaces)),
		Meta: InterfacesMeta{ExporterIP: ifs.Exporter.String(),
			TimeRange: WireTimeRange{From: ifs.From.UTC().Format(timeFormat), To: ifs.To.UTC().Format(timeFormat)}},
	}
	for i, f := range ifs.Interfaces {
		wi := WireExporterInterface{IfIndex: f.IfIndex, Name: f.Name, Description: f.Description,
			InBps: f.InBps, OutBps: f.OutBps, InBpsP95: f.InP95, OutBpsP95: f.OutP95}
		if f.SpeedBps > 0 {
			speed := f.SpeedBps
			inU, outU := f.InP95/float64(speed), f.OutP95/float64(speed)
			wi.SpeedBps, wi.InUtilization, wi.OutUtilization = &speed, &inU, &outU
		}
		out.Data[i] = wi
	}
	return out
}
