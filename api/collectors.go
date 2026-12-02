// collectors.go asks each configured flow-collector what it knows of its
// exporters: templates held, decode errors and template misses, which only
// the collector sees, as those datagrams never become flows.
//
// It decodes the collector's /status by field name and never imports
// collector/, so the API binary carries none of the ingest path. A
// collector that does not answer in time, answers with anything but a
// flow-collector's status, or is not configured at all makes its
// exporters' fields null (unknown); it never fails the request.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/jp2195/netkit/redact"
)

// DefaultCollectorTimeout is how long one request waits for every
// collector's /status together, when Options.CollectorTimeout is unset.
const DefaultCollectorTimeout = 2 * time.Second

// maxStatusBytes bounds a /status body. A collector tracks at most a few
// thousand exporters by default, a few hundred bytes each; this leaves
// room for a raised bound without letting a wrong URL fill memory.
const maxStatusBytes = 16 << 20

// statusClient polls collectors; each request's deadline comes from its
// context, one for the whole fan-out.
var statusClient = &http.Client{}

// collectorExporter is what one collector reports of one exporter.
type collectorExporter struct {
	CollectorID      string
	LastDatagram     time.Time
	Templates        int
	DecodeErrors     uint64
	TemplateMisses   uint64
	LastTemplateMiss *time.Time
}

// collectorView is every answering collector's exporters, merged.
type collectorView struct {
	configured, answered int
	exporters            map[netip.Addr]collectorExporter
}

// statusReport is the part of flow-collector's /status this reads.
type statusReport struct {
	CollectorID string `json:"collector_id"`
	Exporters   []struct {
		Addr             netip.Addr `json:"addr"`
		LastSeen         time.Time  `json:"last_seen"`
		DecodeErrors     uint64     `json:"decode_errors"`
		TemplatesMissing uint64     `json:"templates_missing"`
		Templates        int        `json:"templates"`
		LastTemplateMiss *time.Time `json:"last_template_miss"`
	} `json:"exporters"`
}

// pollCollectors fetches every configured collector's /status at once,
// within one timeout for them all, and merges what answered. An exporter
// two collectors report (one that moved between them) takes the report
// of the collector that heard it last.
func (s *Server) pollCollectors(ctx context.Context) collectorView {
	view := collectorView{configured: len(s.opts.Collectors), exporters: map[netip.Addr]collectorExporter{}}
	if len(s.opts.Collectors) == 0 {
		return view
	}
	timeout := s.opts.CollectorTimeout
	if timeout <= 0 {
		timeout = DefaultCollectorTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reports := make([]*statusReport, len(s.opts.Collectors))
	var wg sync.WaitGroup
	for i, u := range s.opts.Collectors {
		wg.Go(func() {
			rep, err := fetchStatus(ctx, u)
			if err != nil {
				s.logger.Warn("collector status unavailable; its exporters' collector fields are null", "err", redact.Err(err))
				return
			}
			reports[i] = rep
		})
	}
	wg.Wait()
	for _, rep := range reports {
		if rep == nil {
			continue
		}
		view.answered++
		for _, e := range rep.Exporters {
			a := e.Addr.Unmap()
			if prev, ok := view.exporters[a]; ok && !e.LastSeen.After(prev.LastDatagram) {
				continue
			}
			view.exporters[a] = collectorExporter{CollectorID: rep.CollectorID, LastDatagram: e.LastSeen,
				Templates: e.Templates, DecodeErrors: e.DecodeErrors, TemplateMisses: e.TemplatesMissing,
				LastTemplateMiss: e.LastTemplateMiss}
		}
	}
	return view
}

// fetchStatus reads one collector's /status.
func fetchStatus(ctx context.Context, url string) (*statusReport, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := statusClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("collector status %s: HTTP %d", url, resp.StatusCode)
	}
	var rep statusReport
	body := io.LimitReader(resp.Body, maxStatusBytes+1)
	if err := json.NewDecoder(body).Decode(&rep); err != nil {
		return nil, fmt.Errorf("collector status %s: %w", url, err)
	}
	// Any JSON object decodes; one with no collector_id is some other
	// service's answer, and reading it as a collector that knows no
	// exporter would turn unknown into a confident zero.
	if rep.CollectorID == "" {
		return nil, fmt.Errorf("collector status %s: %w", url, errNotACollector)
	}
	return &rep, nil
}

var errNotACollector = errors.New("answered with no collector_id; not a flow-collector /status")
