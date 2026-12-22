package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/jp2195/flowsvc/decode"
	"github.com/jp2195/flowsvc/mapping"
)

// state is what exporters have announced, as state_file holds it.
type state struct {
	Templates []decode.SavedTemplate `json:"templates"`
	Rates     []mapping.SavedRate    `json:"sampling_rates"`
}

// loadState restores what cfg.StateFile holds and has not expired. The file
// only saves a wait for exporters to resend, so one that is missing or
// unreadable is reported and the collector starts without it.
func loadState(cfg Config, t *decode.Templates, s *mapping.Sampling, now time.Time) {
	if cfg.StateFile == "" {
		return
	}
	b, err := os.ReadFile(cfg.StateFile)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var st state
	if err == nil {
		err = json.Unmarshal(b, &st)
	}
	if err != nil {
		slog.Warn("state file not read: waiting for exporters to resend their templates", "err", err)
		return
	}
	slog.Info("state restored", "templates", t.Restore(st.Templates, now.Add(-cfg.TemplateExpiry)),
		"sampling_rates", s.Restore(st.Rates, now.Add(-cfg.SamplingExpiry)))
}

// saveState replaces cfg.StateFile. The new file is complete before it takes
// the old one's place.
func saveState(cfg Config, t *decode.Templates, s *mapping.Sampling) error {
	if cfg.StateFile == "" {
		return nil
	}
	b, err := json.Marshal(state{Templates: t.Save(), Rates: s.Save()})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(cfg.StateFile), ".state-*")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), cfg.StateFile)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
