package configfile

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

// Machine is an approved machine, as the file names it.
type Machine struct {
	ID, MonitorID int64
	Name          string
	Local         bool // the hub's own: its containers carry no machine
}

// Service keeps Farranest equal to the file at Path ("" when there is none).
type Service struct {
	Path     string
	Store    *store.Store
	Engine   *uptime.Engine
	Settings *settings.Service
	Machines func() []Machine
	Notify   func(notify.Notification)
	Audit    *audit.Log
	Hub      *events.Hub
	Log      *slog.Logger

	poll    sync.Mutex // one check at a time
	pending string     // what the last check read
	applied string     // what was applied last

	mu       sync.Mutex
	st       state
	problems []Problem
}

const stateKey = "config_file"

// state survives a restart: what the file decides, and the last error told,
// so a person hears about each one once.
type state struct {
	Managed   settings.Managed `json:"managed"`
	AppliedAt *time.Time       `json:"appliedAt,omitempty"`
	Told      string           `json:"told,omitempty"`
}

// Status is what the web and the API show.
type Status struct {
	Enabled bool   `json:"enabled"`
	Path    string `json:"path,omitempty"`
	// State: off | ok | error (the last good version stays in use).
	State     string           `json:"state"`
	AppliedAt *time.Time       `json:"appliedAt,omitempty"`
	Monitors  int              `json:"monitors"`
	Managed   settings.Managed `json:"managed"`
	Problems  []Problem        `json:"problems"`
}

func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := Status{Enabled: s.Path != "", Path: s.Path, State: "off", AppliedAt: s.st.AppliedAt, Managed: s.st.Managed, Problems: append([]Problem{}, s.problems...)}
	if !out.Enabled {
		return out
	}
	out.Monitors = s.Engine.ManagedCount()
	if out.State = "ok"; len(out.Problems) > 0 {
		out.State = "error"
	}
	return out
}

const every = 10 * time.Second

// Start applies the file and then watches it until ctx ends.
func (s *Service) Start(ctx context.Context) error {
	if _, err := s.Store.GetJSON(ctx, stateKey, &s.st); err != nil {
		return err
	}
	if s.Path == "" {
		return s.release(ctx)
	}
	s.Settings.SetManaged(s.st.Managed)
	// Two looks here too: a file that is being written while Farranest starts
	// must not archive what it does not mention yet.
	s.Check(ctx)
	go func() {
		// Polling: a change of the file a bind mount or a git checkout
		// replaces gives no reliable file event inside the container.
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.Check(ctx)
			}
		}
	}()
	return nil
}

// release gives everything back to the web: there is no file any more.
func (s *Service) release(ctx context.Context) error {
	if s.st.AppliedAt == nil && s.Engine.ManagedCount() == 0 {
		return nil
	}
	if err := s.Engine.ReleaseManaged(ctx); err != nil {
		return err
	}
	s.st = state{}
	s.Settings.SetManaged(settings.Managed{})
	s.Log.Info("no configuration file is set: its monitors and settings can be changed from the web again")
	return s.Store.PutJSON(ctx, stateKey, s.st)
}

// Check reads the file and applies it once two checks in a row read the same,
// so a file being written is not read halfway.
func (s *Service) Check(ctx context.Context) {
	s.poll.Lock()
	defer s.poll.Unlock()
	var f *File
	raw, problems := load(s.Path)
	if problems == nil {
		f, problems = Parse(raw, readSecret)
	}
	var items []uptime.ManagedItem
	if f != nil {
		if problems = s.lost(f); problems == nil {
			items, problems = s.resolve(f)
		}
	}
	h := sha256.New()
	json.NewEncoder(h).Encode([]any{raw, problems, items})
	if f != nil {
		json.NewEncoder(h).Encode(f.secrets)
	}
	seen := hex.EncodeToString(h.Sum(nil))
	if seen != s.pending {
		s.pending = seen
		return
	}
	if len(problems) > 0 {
		s.applied = "" // back to the applied version: check it again and say so
		s.failed(ctx, problems)
		return
	}
	if seen == s.applied {
		return
	}
	if err := s.apply(ctx, f, items); err != nil {
		s.applied = ""
		var me *uptime.ManagedError
		if !errors.As(err, &me) {
			// The database, not the file: the next check tries again.
			s.Log.Error("configuration file not applied", "err", err)
			s.failed(ctx, []Problem{{Message: "The file is valid but could not be saved; Farranest keeps trying"}})
			return
		}
		pr := Problem{Entry: "monitors." + me.Key, Message: reason(me.Err)}
		for _, m := range f.Monitors {
			if m.Item.Key == me.Key {
				pr.Line = m.lineOf(errorField[me.Err.Error()])
			}
		}
		s.failed(ctx, []Problem{pr})
		return
	}
	s.applied = seen
}

// lost names the sections that are gone while they manage something: that is
// more often a mistake than a decision.
func (s *Service) lost(f *File) (problems []Problem) {
	if !f.HasMonitors && s.Engine.ManagedCount() > 0 {
		problems = append(problems, Problem{Message: "The “monitors” section is missing: write “monitors: {}” to retire them all"})
	}
	if !f.HasChannels && len(s.Settings.Managed().Channels) > 0 {
		problems = append(problems, Problem{Message: "The “channels” of “notifications” are missing: write “channels: {}” there to turn them all off"})
	}
	return problems
}

// resolve turns the machines the file names into their monitors.
func (s *Service) resolve(f *File) (items []uptime.ManagedItem, problems []Problem) {
	byName := map[string][]Machine{}
	for _, m := range s.Machines() {
		byName[m.Name] = append(byName[m.Name], m)
	}
	find := func(m Monitor, field, name string) (Machine, bool) {
		if l := byName[name]; len(l) == 1 {
			return l[0], true
		}
		msg := "No approved machine is called “%s”"
		if len(byName[name]) > 1 {
			msg = "More than one machine is called “%s”"
		}
		problems = append(problems, Problem{Line: m.lineOf(field), Entry: "monitors." + m.Item.Key, Message: fmt.Sprintf(msg, name)})
		return Machine{}, false
	}
	for _, m := range f.Monitors {
		it := m.Item
		if m.Machine != "" {
			if x, ok := find(m, "machine", m.Machine); ok && !x.Local {
				it.Config.MachineID = x.ID
			}
		}
		if m.CheckFrom != "" {
			if x, ok := find(m, "checkFrom", m.CheckFrom); ok {
				it.Config.CheckFrom = x.ID
			}
		}
		for _, name := range m.Machines {
			if x, ok := find(m, "dependsOn", name); ok && x.MonitorID != 0 {
				it.Config.ParentIDs = append(slices.Clone(it.Config.ParentIDs), x.MonitorID)
			}
		}
		items = append(items, it)
	}
	return items, problems
}

// change is what the file writes besides the monitors, in their transaction.
type change struct {
	*settings.ManagedUpdate
	st state
}

func (c change) Write(ctx context.Context, tx *sql.Tx) error {
	if err := c.ManagedUpdate.Write(ctx, tx); err != nil {
		return err
	}
	return store.PutJSONTx(ctx, tx, stateKey, c.st)
}

func (s *Service) apply(ctx context.Context, f *File, items []uptime.ManagedItem) error {
	s.mu.Lock()
	before := s.st
	s.mu.Unlock()
	at := time.Now().UTC().Truncate(time.Second)
	next := state{AppliedAt: &at, Managed: settings.Managed{QuietHours: f.Quiet != nil, Ntfy: f.Ntfy != nil}}
	for _, c := range f.Channels {
		next.Managed.Channels = append(next.Managed.Channels, c.ID)
	}
	up := &settings.ManagedUpdate{S: s.Settings, Managed: next.Managed, Change: func(a *settings.All) error {
		return s.notifications(&a.Notifications, f, before.Managed)
	}}
	res, err := s.Engine.ApplyManaged(ctx, items, change{up, next})
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.st, s.problems = next, nil
	s.mu.Unlock()
	if up.Dirty {
		s.Settings.Changed()
		s.Hub.Publish("settings", map[string]string{"section": "notifications"})
	}
	if !res.Empty() || up.Dirty {
		msg := fmt.Sprintf("Configuration file applied: %d monitors added, %d changed, %d retired", len(res.Created), len(res.Updated), len(res.Retired))
		if up.Dirty {
			msg = fmt.Sprintf("%s; notification settings changed", msg)
		}
		s.Audit.Record(ctx, "system", "config.apply", "config-file", msg, nil)
		s.Log.Info("configuration file applied", "added", res.Created, "changed", res.Updated, "retired", res.Retired, "settings", up.Dirty)
	}
	if before.Told != "" {
		s.Notify(notify.Notification{Kind: "config-file", Severity: notify.SeverityInfo, Tags: []string{"white_check_mark"},
			Title: "The configuration file is valid again", Message: "Farranest applied it"})
	}
	s.Hub.Publish("config-file", map[string]any{})
	return nil
}

// notifications writes the file's settings into n. A channel that left the
// file is turned off and kept, so its history and its address are not lost.
func (s *Service) notifications(n *settings.Notifications, f *File, before settings.Managed) error {
	seal := func(field, plain, old string) (string, error) {
		if plain == "" || old != "" && s.Settings.Reveal(field, old) == plain {
			if plain == "" {
				return "", nil
			}
			return old, nil
		}
		return s.Settings.Seal(field, plain)
	}
	if f.Quiet != nil {
		n.Quiet = *f.Quiet
	}
	if f.Ntfy != nil {
		nt := *f.Ntfy
		var err error
		if nt.Token, err = seal(settings.FieldNtfyToken, nt.Token, n.Ntfy.Token); err != nil {
			return err
		}
		n.Ntfy = nt
	}
	index := func(id string) int {
		return slices.IndexFunc(n.Shoutrrr, func(c settings.ShoutrrrConf) bool { return c.ID == id })
	}
	for _, c := range f.Channels {
		i := index(c.ID)
		old := ""
		if i >= 0 {
			old = n.Shoutrrr[i].URL
		}
		var err error
		if c.URL, err = seal(settings.FieldShoutrrrURL, c.URL, old); err != nil {
			return err
		}
		if i >= 0 {
			n.Shoutrrr[i] = c
		} else {
			n.Shoutrrr = append(n.Shoutrrr, c)
		}
	}
	for _, id := range before.Channels {
		gone := !slices.ContainsFunc(f.Channels, func(c settings.ShoutrrrConf) bool { return c.ID == id })
		if i := index(id); gone && i >= 0 {
			n.Shoutrrr[i].Enabled = false
		}
	}
	return nil
}

// failed records why the file is not in use. Each different error is told once.
func (s *Service) failed(ctx context.Context, problems []Problem) {
	lines := make([]string, len(problems))
	for i, p := range problems {
		lines[i] = p.String()
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	id := hex.EncodeToString(sum[:8])
	s.mu.Lock()
	changed := !slices.Equal(s.problems, problems)
	s.problems = problems
	told := s.st.Told == id
	s.st.Told = id
	st := s.st
	s.mu.Unlock()
	if changed {
		s.Log.Error("the configuration file is not valid; the last good version stays in use", "path", s.Path, "problems", lines)
		s.Hub.Publish("config-file", map[string]any{})
	}
	if told {
		return
	}
	if err := s.Store.PutJSON(ctx, stateKey, st); err != nil {
		s.Log.Warn("configuration file state", "err", err)
	}
	p, msg := problems[0], ""
	switch {
	case p.Line > 0 && p.Entry != "":
		msg = fmt.Sprintf("Line %d, “%s”: %s", p.Line, p.Entry, p.Message)
	case p.Line > 0:
		msg = fmt.Sprintf("Line %d: %s", p.Line, p.Message)
	default:
		msg = p.Message
	}
	if n := len(problems) - 1; n > 0 {
		msg = fmt.Sprintf("%s (and %d more problems)", msg, n)
	}
	s.Notify(notify.Notification{Kind: "config-file", Severity: notify.SeverityWarning, Tags: []string{"warning"},
		Title: "The configuration file has a problem; the last good version stays in use", Message: msg})
}
