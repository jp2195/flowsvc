package events

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/jp2195/netkit/redact"
)

// Config is what the detectors look for. Zero values take the defaults.
type Config struct {
	// Source is every event's CloudEvents source: which flowsvc deployment
	// it describes, as a URI reference. Default "/flowsvc".
	Source         string            `yaml:"source"`
	ExporterSilent SilenceConfig     `yaml:"exporter_silence"`
	TopTalkers     TopTalkersConfig  `yaml:"top_talkers"`
	SiteTraffic    SiteTrafficConfig `yaml:"site_traffic"`
}

// Defaults fills in every zero value and reports what cannot be used.
func (c *Config) Defaults() error {
	c.Source = cmp.Or(c.Source, "/flowsvc")
	var errs []error
	if u, err := url.Parse(c.Source); err != nil || u.String() != c.Source {
		errs = append(errs, fmt.Errorf("source: %q is not a URI reference", c.Source))
	}
	errs = append(errs, c.ExporterSilent.defaults(), c.TopTalkers.defaults(), c.SiteTraffic.defaults())
	return errors.Join(errs...)
}

// Hooks are told what the runner does, for metrics. Any may be nil.
type Hooks struct {
	// Checked follows each detector's check: how long it took, and why it
	// failed.
	Checked func(detector string, took time.Duration, err error)
	// Published follows each event published: dup when the stream already
	// held it.
	Published func(t Type, dup bool)
	// Stored follows each look at how far flows are stored: every one
	// received before until is.
	Stored func(until time.Time)
	// PublishFailed follows an event that could not be published; it is
	// detected and tried again on the detector's next check.
	PublishFailed func(t Type)
}

// Publish is what the runner publishes through: *Publisher.
type Publish interface {
	Publish(ctx context.Context, e Event) (bool, error)
}

// detector is one kind of check, and when it is next due. check judges the
// flows stored at now, and reports whether it has more to judge at once.
type detector struct {
	name  string
	every time.Duration
	check func(ctx context.Context, src Source, now time.Time) (fs []found, more bool, err error)
	next  time.Time
}

// StoredUntil says how far the flows received are stored: every one received
// before the time it returns is in ClickHouse.
type StoredUntil func(ctx context.Context) (time.Time, error)

// Runner checks for events and publishes them, until its context ends.
//
// It judges flows as of the time they are all stored to, not of the clock:
// flows still waiting for a stopped or late flow-writer are not traffic that
// stopped.
type Runner struct {
	source  string
	src     Source
	stored  StoredUntil
	pub     Publish
	logger  *slog.Logger
	hooks   Hooks
	now     func() time.Time
	silence *silence
	talkers *topTalkers
	sites   *siteTraffic
	dets    []*detector
}

// retryAfter is how soon a detector whose check failed runs again.
const retryAfter = 30 * time.Second

// windowCheck is how often the window detectors look for a window due:
// they judge each one once, so most checks do nothing.
const windowCheck = 15 * time.Second

// NewRunner checks src, whose flows are stored up to stored, for cfg's events
// and publishes them with pub. cfg must have had Defaults applied.
func NewRunner(cfg Config, src Source, stored StoredUntil, pub Publish, logger *slog.Logger, hooks Hooks) *Runner {
	r := &Runner{source: cfg.Source, src: src, stored: stored, pub: pub, logger: logger, hooks: hooks, now: time.Now}
	r.silence = newSilence(cfg.ExporterSilent, cfg.Source)
	r.talkers = newTopTalkers(cfg.TopTalkers, cfg.Source)
	r.sites = newSiteTraffic(cfg.SiteTraffic, cfg.Source)
	r.dets = []*detector{
		{name: "exporter_silence", every: cfg.ExporterSilent.Every, check: r.silence.check},
		{name: "top_talkers", every: windowCheck, check: r.talkers.check},
		{name: "site_traffic", every: windowCheck, check: r.sites.check},
	}
	return r
}

// Recover rebuilds which exporters are silent, and which windows have been
// judged, from this deployment's events on FLOW_EVENTS. So a restarted
// flow-events neither repeats a silent event nor misses a resumed one, and
// goes on from the window it last reported a change in: those since are
// judged again, and any it was not there for, for the first time.
func (r *Runner) Recover(ctx context.Context, js jetstream.JetStream) error {
	n := 0
	err := read(ctx, js, Types, func(e Event, data json.RawMessage) error {
		if e.Source != r.source {
			return nil
		}
		n++
		r.silence.recover(e, data)
		// No window that has not ended was judged. Taking the word of an
		// event from a clock that ran ahead, or from anyone else who may
		// publish here, would leave every window until then unjudged.
		if e.Time.After(r.now()) {
			r.logger.Warn("ignored an event from the future", "type", e.Type, "subject", e.Subject, "time", e.Time)
			return nil
		}
		r.talkers.recover(e)
		r.sites.recover(e)
		return nil
	})
	if err != nil {
		return err
	}
	r.logger.Info("recovered state", "events", n, "silent", len(r.silence.silent))
	return nil
}

// Run checks and publishes until ctx ends.
func (r *Runner) Run(ctx context.Context) error {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		r.Tick(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// Tick runs every detector that is due.
func (r *Runner) Tick(ctx context.Context) {
	now := r.now()
	if !slices.ContainsFunc(r.dets, func(d *detector) bool { return !now.Before(d.next) }) {
		return
	}
	until, storedErr := r.stored(ctx)
	if storedErr == nil {
		if until.After(now) {
			until = now
		}
		if r.hooks.Stored != nil {
			r.hooks.Stored(until)
		}
	}
	for _, d := range r.dets {
		if now.Before(d.next) {
			continue
		}
		start := time.Now()
		var fs []found
		var more bool
		err := storedErr
		if err == nil {
			fs, more, err = d.check(ctx, r.src, until.UTC())
		}
		if r.hooks.Checked != nil {
			r.hooks.Checked(d.name, time.Since(start), err)
		}
		d.next = now.Add(d.every)
		if more {
			d.next = now
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			r.logger.Warn("check failed", "detector", d.name, "err", redact.Err(err), "retry_in", retryAfter)
			d.next = now.Add(retryAfter)
		}
		if !r.publish(ctx, fs) {
			d.next = now.Add(retryAfter)
		}
	}
}

// publish publishes fs in order, and stops at the first that fails: what
// is left is detected again.
func (r *Runner) publish(ctx context.Context, fs []found) bool {
	for _, f := range fs {
		t, _ := typeOf(f.event.Type)
		isNew, err := r.pub.Publish(ctx, f.event)
		if err != nil {
			if r.hooks.PublishFailed != nil {
				r.hooks.PublishFailed(t)
			}
			if ctx.Err() == nil {
				r.logger.Warn("publish failed", "type", f.event.Type, "subject", f.event.Subject, "err", err, "retry_in", retryAfter)
			}
			return false
		}
		if r.hooks.Published != nil {
			r.hooks.Published(t, !isNew)
		}
		if isNew {
			r.logger.Info("event", "type", f.event.Type, "subject", f.event.Subject, "id", f.event.ID)
		}
		if f.done != nil {
			f.done()
		}
	}
	return true
}
