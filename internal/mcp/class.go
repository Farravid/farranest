package mcp

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/caller"
)

// Class is how freely an assistant may use a tool (ARCHITECTURE.md, «Action
// classes»). API keys don't go by it: their permissions and the approvals do.
type Class string

const (
	// Look only reads: never asks.
	Look Class = "look"
	// Reversible can be undone, or does no lasting harm: in the chat it is
	// done and told.
	Reversible Class = "reversible"
	// Ask waits for a person: a card in the chat.
	Ask Class = "ask"
)

// class is the call's class. Without arguments, or with nothing declared, it
// is the strictest it can have.
func (t *tool) class(a args) Class {
	if t.ClassOf != nil {
		if a == nil {
			return Ask
		}
		return t.ClassOf(a)
	}
	if t.Class == "" {
		return Ask
	}
	return t.Class
}

func (t *tool) effect() bool { return t.class(nil) != Look }

// runbookClass: only the restart runbook is known to be harmless.
func runbookClass(a args) Class {
	if a.str("runbookId") == restartRunbook {
		return Reversible
	}
	return Ask
}

// Case is what a conversation is about. It comes from the person and from the
// page they have open, never from the model.
type Case struct {
	Said []string // the person's own messages
	Page string   // route of the web, "/containers/1:jellyfin"
}

// Verdict is what Farranest knows of a call before running it.
type Verdict struct {
	Class Class
	// Targets are the things it acts on, spelled the same whichever tool and
	// argument names them.
	Targets []string
	// InCase: every target was named by the person, is the page they have open,
	// or depends directly on one of those.
	InCase bool
}

// Judge classifies one call and checks its targets against the case with
// Farranest's own data, read as c.
func (s *Server) Judge(ctx context.Context, c caller.Caller, name string, raw map[string]any, cs Case) Verdict {
	t := find(name)
	if t == nil || !visible(t, c) {
		return Verdict{Class: Ask}
	}
	a, err := t.validate(raw)
	if err != nil {
		return Verdict{Class: t.class(nil)} // Invoke refuses it
	}
	v := Verdict{Class: t.class(a)}
	if t.On == nil || v.Class == Look {
		return v
	}
	w := &world{ctx: ctx, c: c, doer: s.Doer, cs: cs}
	v.Targets = t.On(w, a)
	if v.Class == Reversible && len(v.Targets) > 0 {
		v.InCase = !slices.ContainsFunc(v.Targets, func(k string) bool { return !w.inCase(k) })
	}
	return v
}

// --- targets ---

func key(kind string, id any) string {
	if n, ok := id.(int64); ok {
		return kind + ":" + strconv.FormatInt(n, 10)
	}
	return kind + ":" + id.(string)
}

func onContainer(w *world, a args) []string { return w.containerKeys(a.str("container")) }
func onTarget(w *world, a args) []string    { return w.containerKeys(a.str("target")) }
func onWindow(_ *world, a args) []string    { return []string{key("window", a.num("maintenanceId"))} }
func onRepo(_ *world, a args) []string      { return []string{key("repo", a.num("repoId"))} }

// onRun: going back or fixing an update acts on its container.
func onRun(w *world, a args) []string {
	if c := w.runContainer(id(a, "runId")); c != "" {
		return w.containerKeys(c)
	}
	return []string{key("run", a.num("runId"))}
}

func onDevice(_ *world, a args) []string {
	return []string{key("device", strings.ToLower(a.str("mac")))}
}
func onUnit(_ *world, a args) []string {
	return []string{key("unit", id(a, "machineId")+":"+a.str("unit"))}
}
func onMonitors(_ *world, a args) []string {
	var out []string
	for _, m := range a.ints("monitorIds") {
		out = append(out, key("monitor", m))
	}
	return out
}

// --- the case ---

type (
	containerRef struct {
		ID, Name  string
		MachineID int64
		ServiceID *int64
		MonitorID *int64
	}
	serviceRef struct {
		ID        int64
		Name      string
		MonitorID *int64
	}
	monitorRef struct {
		ID        int64
		Name      string
		ServiceID *int64
	}
	named struct {
		ID   int64
		Name string
	}
)

// world is Farranest's data as the caller sees it, read once per call judged.
type world struct {
	ctx  context.Context
	c    caller.Caller
	doer caller.Doer
	cs   Case

	containers []containerRef
	haveCtrs   bool
	machines   []named
	haveMach   bool
	known      map[string]bool
}

func (w *world) get(path string, v any) bool {
	st, body, err := w.doer.Do(w.ctx, w.c, "GET", "/api/v1/"+path, nil, nil)
	return err == nil && st == 200 && json.Unmarshal(body, v) == nil
}

func (w *world) ctrs() []containerRef {
	if !w.haveCtrs {
		w.haveCtrs = true
		w.get("containers", &w.containers)
	}
	return w.containers
}

func (w *world) machs() []named {
	if !w.haveMach {
		w.haveMach = true
		w.get("machines", &w.machines)
	}
	return w.machines
}

// containerKeys: "1:jellyfin" and "jellyfin" are the same container. A bare
// name on several machines gives them all.
func (w *world) containerKeys(ref string) []string {
	if ref == "" {
		return nil
	}
	var out []string
	for _, c := range w.ctrs() {
		if c.ID == ref || strings.EqualFold(c.Name, ref) {
			out = append(out, key("container", c.ID))
		}
	}
	if out == nil {
		out = []string{key("container", ref)}
	}
	return out
}

func (w *world) runContainer(run string) string {
	var r struct{ ContainerID string }
	w.get("updates/runs/"+url.PathEscape(run), &r)
	return r.ContainerID
}

func same(p *int64, id int64) bool { return p != nil && *p == id }

// inCase reports whether one target belongs to the case.
func (w *world) inCase(k string) bool {
	kind, id, _ := strings.Cut(k, ":")
	switch kind {
	case "container":
		return w.theCase()[k] || w.dependsOnCase(k, id)
	case "monitor":
		return w.theCase()[k]
	case "window":
		var list []struct {
			ID         int64
			MonitorIDs []int64
		}
		w.get("maintenance", &list)
		for _, win := range list {
			// Without monitors it silences all of them.
			if strconv.FormatInt(win.ID, 10) == id && len(win.MonitorIDs) > 0 {
				return !slices.ContainsFunc(win.MonitorIDs, func(m int64) bool { return !w.theCase()[key("monitor", m)] })
			}
		}
	case "repo":
		if w.page("/automation/backups/repos/") == id {
			return true
		}
		var list []named
		w.get("backups/repos", &list)
		return slices.ContainsFunc(list, func(r named) bool { return strconv.FormatInt(r.ID, 10) == id && w.said(r.Name) })
	case "device":
		if strings.EqualFold(w.page("/infrastructure/network/"), id) || w.said(id) {
			return true
		}
		// Not by the names it announces: the device picks those.
		var d struct{ IP, Name string }
		return w.get("devices/"+url.PathEscape(id), &d) && (w.said(d.IP) || w.said(d.Name))
	case "unit":
		machine, unit, _ := strings.Cut(id, ":")
		return w.unitSaid(machine, unit)
	}
	return false
}

func (w *world) unitSaid(machine, unit string) bool {
	if !w.said(unit) && !w.said(strings.TrimSuffix(unit, ".service")) {
		return false
	}
	for _, m := range w.machs() {
		mid := strconv.FormatInt(m.ID, 10)
		if mid == machine {
			if w.said(m.Name) {
				return true
			}
			continue
		}
		var units []struct{ Name string }
		if !w.get("machines/"+mid+"/units", &units) || slices.ContainsFunc(units, func(u struct{ Name string }) bool { return u.Name == unit }) {
			return false
		}
	}
	return len(w.machs()) > 0
}

// theCase holds the containers and monitors the person named or has open, with
// what is the same thing seen from elsewhere: a container, its service and
// the monitors that watch them.
func (w *world) theCase() map[string]bool {
	if w.known != nil {
		return w.known
	}
	w.known = map[string]bool{}
	var services []serviceRef
	var monitors []monitorRef
	w.get("services", &services)
	w.get("monitors?all=1", &monitors)

	openMonitor := w.page("/monitors/")
	openContainer := w.page("/containers/")
	if run := w.page("/containers/runs/"); run != "" {
		openContainer = w.runContainer(run)
	}
	svc, mon := map[int64]bool{}, map[int64]bool{}
	for _, m := range monitors {
		mon[m.ID] = strconv.FormatInt(m.ID, 10) == openMonitor || w.said(m.Name)
	}
	for _, s := range services {
		svc[s.ID] = w.said(s.Name) || s.MonitorID != nil && mon[*s.MonitorID]
	}
	for _, c := range w.ctrs() {
		open := c.ID == openContainer || same(c.MonitorID, atoi(openMonitor))
		if !open {
			if !w.said(c.Name) && !(c.MonitorID != nil && mon[*c.MonitorID]) && !(c.ServiceID != nil && svc[*c.ServiceID]) {
				continue
			}
			if w.ambiguous(c) {
				if c.MonitorID != nil {
					delete(mon, *c.MonitorID)
				}
				continue
			}
		}
		w.known[key("container", c.ID)] = true
		if c.MonitorID != nil {
			mon[*c.MonitorID] = true
		}
		// Its service's monitor watches it too; its service's other containers
		// are not the same thing.
		for _, s := range services {
			if same(c.ServiceID, s.ID) && s.MonitorID != nil {
				mon[*s.MonitorID] = true
			}
		}
	}
	for _, s := range services {
		if svc[s.ID] && s.MonitorID != nil {
			mon[*s.MonitorID] = true
		}
	}
	for _, m := range monitors {
		if mon[m.ID] || m.ServiceID != nil && svc[*m.ServiceID] {
			w.known[key("monitor", m.ID)] = true
		}
	}
	return w.known
}

// ambiguous: another machine has a container with this name and the person
// did not say which machine.
func (w *world) ambiguous(c containerRef) bool {
	if !slices.ContainsFunc(w.ctrs(), func(o containerRef) bool { return o.ID != c.ID && strings.EqualFold(o.Name, c.Name) }) {
		return false
	}
	return !slices.ContainsFunc(w.machs(), func(m named) bool { return m.ID == c.MachineID && w.said(m.Name) })
}

// dependsOnCase: the map has a fact (not a guess) that says the container
// needs one of the case.
func (w *world) dependsOnCase(k, id string) bool {
	if len(w.theCase()) == 0 {
		return false
	}
	var d struct {
		Edges []struct {
			From, To, Kind string
			Inferred       bool
		}
	}
	node := "ctr:" + id
	w.get("homelab/nodes/"+url.PathEscape(node), &d)
	for _, e := range d.Edges {
		if e.From == node && !e.Inferred && slices.Contains([]string{"depends_on", "network_of", "vpn"}, e.Kind) &&
			w.theCase()[key("container", strings.TrimPrefix(e.To, "ctr:"))] {
			return true
		}
	}
	return false
}

func atoi(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }

// page is the id of the open page when it is under prefix, "" otherwise.
func (w *world) page(prefix string) string {
	p, _, _ := strings.Cut(w.cs.Page, "?")
	rest, ok := strings.CutPrefix(p, prefix)
	if !ok {
		return ""
	}
	if prefix == "/containers/" {
		rest = strings.TrimSuffix(rest, "/update")
	}
	id, err := url.PathUnescape(rest)
	if err != nil || strings.Contains(rest, "/") {
		return ""
	}
	return id
}

// said: the person wrote this name as a word of its own ("immich server"
// counts for immich-server). Names under three letters are too easy to say by
// accident.
func (w *world) said(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if utf8.RuneCountInString(name) < 3 {
		return false
	}
	spaced := strings.NewReplacer("-", " ", "_", " ", ".", " ").Replace(name)
	return slices.ContainsFunc(w.cs.Said, func(text string) bool {
		text = strings.ToLower(text)
		return hasWord(text, name) || hasWord(text, spaced)
	})
}

func hasWord(text, word string) bool {
	alnum := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	part := func(r rune) bool { return alnum(r) || r == '-' || r == '_' }
	for from := 0; ; {
		i := strings.Index(text[from:], word)
		if i < 0 {
			return false
		}
		i += from
		before, after := text[:i], text[i+len(word):]
		b, n := utf8.DecodeLastRuneInString(before)
		joined := n > 0 && part(b)
		if b == '.' {
			p, m := utf8.DecodeLastRuneInString(before[:len(before)-1])
			joined = m > 0 && alnum(p)
		}
		a, n := utf8.DecodeRuneInString(after)
		joined = joined || n > 0 && part(a)
		if a == '.' {
			p, m := utf8.DecodeRuneInString(after[1:])
			joined = joined || m > 0 && alnum(p)
		}
		if !joined {
			return true
		}
		_, n = utf8.DecodeRuneInString(text[i:])
		from = i + n
	}
}
