package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jp2195/netkit/redact"
	"github.com/jp2195/netkit/secret"
)

// LinkedModule is another module this one's screens link to, through the
// cross-module URL contract: the routing module's /routing/as/<asn> and
// /routing/prefix/<prefix>, say. A link renders only while the module's
// own discovery (GET <url>/v1/module) answers with its id.
type LinkedModule struct {
	// ID is the module's id, as its discovery document must give it.
	ID string `yaml:"id"`
	// URL is where the module is served: its UI's routes and its /v1 API
	// both hang off it. https, or http for a module on the same host.
	URL string `yaml:"url"`
	// Token, if set, is the bearer token its discovery takes.
	Token secret.APIToken `yaml:"token"`
}

// Check reports why m cannot be used, or nil.
func (m LinkedModule) Check() error {
	if m.ID == "" || strings.ContainsAny(m.ID, "/ ?#") {
		return fmt.Errorf("id %q: want a module id, such as routing", m.ID)
	}
	if m.ID == ModuleID {
		return fmt.Errorf("id %q is this module's own", m.ID)
	}
	u, err := url.Parse(m.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(m.URL, "/") {
		return fmt.Errorf("%s: url %q: want http(s)://host[/path], with no credentials, query, fragment or trailing slash", m.ID, m.URL)
	}
	return nil
}

// WireModuleLink is a linked module whose discovery confirmed it.
type WireModuleLink struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

// Link refresh timing.
const (
	// LinkRefresh is how often each linked module's discovery is asked
	// again, so a module switched on or off shows within it.
	LinkRefresh = 5 * time.Minute
	// linkTimeout bounds one discovery request.
	linkTimeout = 5 * time.Second
	// maxModuleBytes bounds a discovery document.
	maxModuleBytes = 64 << 10
)

// linker keeps which linked modules their discovery confirms.
type linker struct {
	modules []LinkedModule
	client  *http.Client
	logger  *slog.Logger

	mu        sync.Mutex
	confirmed map[string]bool
}

func newLinker(modules []LinkedModule, client *http.Client, logger *slog.Logger) *linker {
	if client == nil {
		client = &http.Client{Timeout: linkTimeout}
	}
	return &linker{modules: modules, client: client, logger: logger, confirmed: map[string]bool{}}
}

// links returns the confirmed modules, in configuration order.
func (l *linker) links() []WireModuleLink {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []WireModuleLink{}
	for _, m := range l.modules {
		if l.confirmed[m.ID] {
			out = append(out, WireModuleLink{ID: m.ID, URL: m.URL})
		}
	}
	return out
}

// refresh asks every linked module's discovery once, and records which
// answered with their id. A module that does not answer, or answers as
// another, is not linked to until it does.
func (l *linker) refresh(ctx context.Context) {
	for _, m := range l.modules {
		err := l.confirm(ctx, m)
		if ctx.Err() != nil {
			// Stopped, not answered: an interrupted check says nothing of
			// the module, so what was known stands.
			return
		}
		l.mu.Lock()
		was := l.confirmed[m.ID]
		l.confirmed[m.ID] = err == nil
		l.mu.Unlock()
		switch {
		case err != nil:
			l.logger.Warn("linked module not confirmed; its links are hidden", "module", m.ID, "url", m.URL, "err", redact.Err(err))
		case err == nil && !was:
			l.logger.Info("linked module confirmed", "module", m.ID, "url", m.URL)
		}
	}
}

// confirm asks m's discovery, and reports why it does not confirm m.
func (l *linker) confirm(ctx context.Context, m LinkedModule) error {
	ctx, cancel := context.WithTimeout(ctx, linkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.URL+"/v1/module", nil)
	if err != nil {
		return err
	}
	if !m.Token.Empty() {
		req.Header.Set("Authorization", "Bearer "+m.Token.RevealSecret())
	}
	req.Header.Set("Accept", "application/json")
	resp, err := l.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("discovery answered %s", resp.Status)
	}
	var doc struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxModuleBytes)).Decode(&doc); err != nil {
		return fmt.Errorf("discovery is not a module document: %w", err)
	}
	if doc.ID != m.ID {
		return fmt.Errorf("discovery names module %q, not %q", doc.ID, m.ID)
	}
	return nil
}

// run refreshes every LinkRefresh until ctx ends, starting now.
func (l *linker) run(ctx context.Context, every time.Duration) {
	if len(l.modules) == 0 {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		l.refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunLinks keeps the linked modules' confirmation current until ctx ends:
// call it once, in its own goroutine, after NewServer.
func (s *Server) RunLinks(ctx context.Context) { s.links.run(ctx, LinkRefresh) }

// errRepeatedLink is CheckLinkedModules' answer to a repeated id.
var errRepeatedLink = errors.New("each module may be linked once")

// CheckLinkedModules reports why ms cannot be used, or nil.
func CheckLinkedModules(ms []LinkedModule) error {
	seen := map[string]bool{}
	for i, m := range ms {
		if err := m.Check(); err != nil {
			return fmt.Errorf("linked_modules[%d]: %w", i, err)
		}
		if seen[m.ID] {
			return fmt.Errorf("linked_modules[%d]: %s again: %w", i, m.ID, errRepeatedLink)
		}
		seen[m.ID] = true
	}
	return nil
}
