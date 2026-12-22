package mapping

import (
	"net/netip"
	"time"
)

// SavedRate is one learned sampling rate in a form that can be written out
// and read back (see decode.SavedTemplate).
type SavedRate struct {
	Exporter  netip.Addr `json:"exporter"`
	Domain    uint32     `json:"domain"`
	Sampler   uint64     `json:"sampler"`
	Rate      uint32     `json:"rate"`
	Refreshed time.Time  `json:"refreshed"`
}

// Save returns every learned rate.
func (s *Sampling) Save() []SavedRate {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]SavedRate, 0, len(s.learned))
	for k, v := range s.learned {
		out = append(out, SavedRate{k.exporter, k.domain, k.sampler, v.rate, v.refreshed})
	}
	return out
}

// Restore learns the rates in saved that were refreshed since cutoff, within
// the store's limits, and returns how many it took. A rate the store already
// has was announced since, and stays.
func (s *Sampling) Restore(saved []SavedRate, cutoff time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range saved {
		k := samplerKey{r.Exporter, r.Domain, r.Sampler}
		if _, have := s.learned[k]; have || r.Rate == 0 || r.Refreshed.Before(cutoff) {
			continue
		}
		if s.put(k, learnedRate{r.Rate, r.Refreshed}) {
			n++
		}
	}
	return n
}

// put stores a rate, or reports that a limit refuses it. The caller holds
// mu.
func (s *Sampling) put(k samplerKey, lr learnedRate) bool {
	if _, known := s.learned[k]; !known {
		if len(s.learned) >= s.limits.Total || s.perExporter[k.exporter] >= s.limits.PerExporter {
			return false
		}
		s.perExporter[k.exporter]++
	}
	s.learned[k] = lr
	if any := (exporterSampler{k.exporter, k.sampler}); k.sampler != 0 && !lr.refreshed.Before(s.anyDomain[any].refreshed) {
		s.anyDomain[any] = lr
	}
	return true
}
