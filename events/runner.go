package events

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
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
	// PublishFailed follows an event that could not be published; it is
	// detected and tried again on the detector's next check.
	PublishFailed func(t Type)
}

// Publish is what the runner publishes through: *Publisher.
type Publish interface {
	Publish(ctx context.Context, e Event) (bool, error)
}

type detector struct {
	name  string
	every time.Duration
	check func(ctx context.Context, src Source, now time.Time) ([]found, error)
	next  time.Time
}

// Runner checks for events and publishes them, until its context ends.
type Runner struct {
	src     Source
	pub     Publish
	logger  *slog.Logger
	hooks   Hooks
	now     func() time.Time
	silence *silence
	dets    []*detector
}

// retryAfter is how soon a detector whose check failed runs again.
const retryAfter = 30 * time.Second

// windowCheck is how often the window detectors look for a window due:
// they judge each one once, so most checks do nothing.
const windowCheck = 15 * time.Second

// NewRunner checks src for cfg's events and publishes them with pub. cfg
// must have had Defaults applied.
func NewRunner(cfg Config, src Source, pub Publish, logger *slog.Logger, hooks Hooks) *Runner {
	r := &Runner{src: src, pub: pub, logger: logger, hooks: hooks, now: time.Now}
	r.silence = newSilence(cfg.ExporterSilent, cfg.Source)
	talkers := newTopTalkers(cfg.TopTalkers, cfg.Source)
	sites := newSiteTraffic(cfg.SiteTraffic, cfg.Source)
	r.dets = []*detector{
		{name: "exporter_silence", every: cfg.ExporterSilent.Every, check: r.silence.check},
		{name: "top_talkers", every: windowCheck, check: talkers.check},
		{name: "site_traffic", every: windowCheck, check: sites.check},
	}
	return r
}

// Recover rebuilds which exporters are silent from the events FLOW_EVENTS
// holds, so a restarted flow-events neither repeats a silent event nor
// misses a resumed one.
func (r *Runner) Recover(ctx context.Context, js jetstream.JetStream) error {
	n := 0
	err := read(ctx, js, []Type{ExporterSilent, ExporterResumed}, func(e Event, data json.RawMessage) error {
		n++
		return r.silence.recover(e, data)
	})
	if err != nil {
		return err
	}
	r.logger.Info("recovered exporter state", "events", n, "silent", len(r.silence.silent))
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
	for _, d := range r.dets {
		if now.Before(d.next) {
			continue
		}
		start := time.Now()
		fs, err := d.check(ctx, r.src, now.UTC())
		if r.hooks.Checked != nil {
			r.hooks.Checked(d.name, time.Since(start), err)
		}
		d.next = now.Add(d.every)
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
