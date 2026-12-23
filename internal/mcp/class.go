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
	"github.com/farravid/farranest/internal/discovery"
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
	if v.Class == Reversible && (t.Asks != nil && t.Asks(w, a) || slices.ContainsFunc(v.Targets, w.stopsFarranest)) {
		v.Class = Ask
	}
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
		// NetworkMode is "container:<name>" on another one's network.
		NetworkMode string
		Self        bool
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
		Place     *struct{ MachineID int64 }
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
	services   []serviceRef
	haveSvcs   bool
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

func (w *world) svcs() []serviceRef {
	if !w.haveSvcs {
		w.haveSvcs = true
		w.get("services", &w.services)
	}
	return w.services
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

// notLastUpdate: going back from anything but the last update skips versions,
// from a going back it goes up, and from a version changed since then nobody
// knows. Only the last update can be undone without asking.
func notLastUpdate(w *world, a args) bool {
	type version struct{ Tag, Digest string }
	var d struct {
		CurrentTag, CurrentDigest string
		History                   []struct {
			ID       int64
			To       version
			RevertOf *int64
		}
	}
	ctr := w.runContainer(id(a, "runId"))
	if ctr == "" || !w.get("updates/"+url.PathEscape(ctr), &d) || len(d.History) == 0 {
		return true
	}
	last := d.History[0]
	return last.ID != a.num("runId") || last.RevertOf != nil || last.To.Tag != d.CurrentTag ||
		last.To.Digest != "" && d.CurrentDigest != "" && last.To.Digest != d.CurrentDigest
}

// stopsFarranest: the target is part of Farranest (its containers carry the
// farranest.self label), gives it its network, or is the Docker it runs in.
func (w *world) stopsFarranest(k string) bool {
	kind, id, _ := strings.Cut(k, ":")
	switch kind {
	case "container":
		for _, c := range w.ctrs() {
			if c.ID != id {
				continue
			}
			return c.Self || slices.ContainsFunc(w.ctrs(), func(o containerRef) bool {
				return o.Self && o.MachineID == c.MachineID && o.NetworkMode == "container:"+c.Name
			})
		}
	case "unit":
		machine, unit, _ := strings.Cut(id, ":")
		if strings.HasPrefix(unit, "farranest") {
			return true
		}
		name, _, _ := strings.Cut(unit, ".")
		return slices.Contains([]string{"docker", "containerd", "podman"}, name) &&
			slices.ContainsFunc(w.ctrs(), func(c containerRef) bool { return c.Self && strconv.FormatInt(c.MachineID, 10) == machine })
	}
	return false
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

// theCase holds the containers and monitors the person named or has open. The
// name of a service gives all its containers; that of a container, or its
// monitor, only that container, also when its monitor is the service's.
func (w *world) theCase() map[string]bool {
	if w.known != nil {
		return w.known
	}
	w.known = map[string]bool{}
	var monitors []monitorRef
	w.get("monitors?all=1", &monitors)

	openMonitor := atoi(w.page("/monitors/"))
	openContainer := w.page("/containers/")
	if run := w.page("/containers/runs/"); run != "" {
		openContainer = w.runContainer(run)
	}

	// Where everything with a name is, to tell when a name is not enough.
	bySvc, byMon := map[int64][]int64{}, map[int64][]int64{}
	var things []thing
	for _, c := range w.ctrs() {
		things = append(things, thing{"container", c.ID, c.Name, []int64{c.MachineID}, 0})
		if c.ServiceID != nil {
			bySvc[*c.ServiceID] = append(bySvc[*c.ServiceID], c.MachineID)
		}
		if c.MonitorID != nil {
			byMon[*c.MonitorID] = []int64{c.MachineID}
		}
	}
	for _, m := range monitors {
		on := byMon[m.ID]
		if on == nil && m.Place != nil {
			on = []int64{m.Place.MachineID}
		}
		var svc int64
		if m.ServiceID != nil {
			svc = *m.ServiceID
			if on == nil {
				on = bySvc[svc]
			}
		}
		byMon[m.ID] = on
		things = append(things, thing{"monitor", strconv.FormatInt(m.ID, 10), m.Name, on, svc})
	}
	for _, s := range w.svcs() {
		on := bySvc[s.ID]
		if on == nil && s.MonitorID != nil {
			on = byMon[*s.MonitorID]
		}
		things = append(things, thing{"service", strconv.FormatInt(s.ID, 10), s.Name, on, s.ID})
	}
	saidOf := map[string]bool{}
	for _, t := range things {
		saidOf[key(t.kind, t.id)] = w.said(t.name) && !w.ambiguous(t, things)
	}

	svc := map[int64]bool{}
	for _, s := range w.svcs() {
		if svc[s.ID] = saidOf[key("service", s.ID)]; svc[s.ID] && s.MonitorID != nil {
			w.known[key("monitor", *s.MonitorID)] = true
		}
	}
	for _, m := range monitors {
		if k := key("monitor", m.ID); saidOf[k] || m.ID == openMonitor || m.ServiceID != nil && svc[*m.ServiceID] {
			w.known[k] = true
		}
	}
	for _, c := range w.ctrs() {
		k := key("container", c.ID)
		own := c.MonitorID != nil && (*c.MonitorID == openMonitor || saidOf[key("monitor", *c.MonitorID)])
		if !saidOf[k] && !own && c.ID != openContainer && !(c.ServiceID != nil && svc[*c.ServiceID]) {
			continue
		}
		w.known[k] = true
		if c.MonitorID != nil {
			w.known[key("monitor", *c.MonitorID)] = true
		}
		// The service's monitor watches this container alone when it has no others.
		if c.ServiceID != nil && len(bySvc[*c.ServiceID]) == 1 {
			for _, s := range w.svcs() {
				if s.ID == *c.ServiceID && s.MonitorID != nil {
					w.known[key("monitor", *s.MonitorID)] = true
				}
			}
		}
	}
	return w.known
}

// thing is something with a name and the machines it is on, if known.
type thing struct {
	kind, id, name string
	on             []int64
	service        int64
}

// ambiguous: something else has this name and what the person wrote does not
// tell them apart. A container, its service and their monitors on one machine
// are the same thing.
func (w *world) ambiguous(t thing, all []thing) bool {
	elsewhere := false
	for _, o := range all {
		if o.kind == t.kind && o.id == t.id || !strings.EqualFold(strings.TrimSpace(o.name), strings.TrimSpace(t.name)) {
			continue
		}
		together := slices.ContainsFunc(o.on, func(m int64) bool { return slices.Contains(t.on, m) })
		switch {
		case together:
			if o.kind == t.kind && o.service != 0 && t.service != 0 && o.service != t.service {
				return true
			}
		case len(o.on) > 0 && len(t.on) > 0:
			elsewhere = true
		case o.kind == t.kind:
			return true
		}
	}
	return elsewhere && !slices.ContainsFunc(w.machs(), func(m named) bool { return slices.Contains(t.on, m.ID) && w.said(m.Name) })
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
// counts for immich-server). Neither a name under three letters nor a generic one
// counts, because anyone writes those without meaning it; nor one inside the
// longer name of a container or service ("photos server" is not Photos).
func (w *world) said(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if utf8.RuneCountInString(name) < 3 || generic(name) {
		return false
	}
	var longer []string
	add := func(o string) {
		o = strings.ToLower(strings.TrimSpace(o))
		if len(o) > len(name) && hasWord(spaced(o), spaced(name)) {
			longer = append(longer, o)
		}
	}
	for _, c := range w.ctrs() {
		add(c.Name)
	}
	for _, s := range w.svcs() {
		add(s.Name)
	}
	return slices.ContainsFunc(w.cs.Said, func(text string) bool {
		text = strings.ToLower(text)
		for _, o := range longer {
			text = without(without(text, o), spaced(o))
		}
		return hasWord(text, name) || hasWord(text, spaced(name))
	})
}

func spaced(name string) string {
	return strings.NewReplacer("-", " ", "_", " ", ".", " ").Replace(name)
}

// genericWords are names of things that are also everyday words, besides those
// that discovery knows as compose services.
var genericWords = []string{"docker", "containerd", "podman", "proxy", "cache", "database", "worker", "monitor", "service", "container",
	"machine", "host", "network", "backup", "backups", "local", "remote", "data", "test", "prod", "dev", "home", "site",
	"servidor", "servicio", "contenedor", "red", "copia", "copias", "datos", "prueba"}

// generic: every part of the name is an everyday word or a number.
func generic(name string) bool {
	return !slices.ContainsFunc(strings.Fields(spaced(name)), func(p string) bool {
		_, err := strconv.Atoi(p)
		return err != nil && !discovery.GenericName(p) && !slices.Contains(genericWords, p)
	})
}

func hasWord(text, word string) bool { return wordAt(text, word) >= 0 }

// without takes out every place where word stands on its own.
func without(text, word string) string {
	for i := wordAt(text, word); i >= 0; i = wordAt(text, word) {
		text = text[:i] + "|" + text[i+len(word):]
	}
	return text
}

// wordAt is where word stands on its own in text, or -1.
func wordAt(text, word string) int {
	alnum := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	part := func(r rune) bool { return alnum(r) || r == '-' || r == '_' }
	for from := 0; ; {
		i := strings.Index(text[from:], word)
		if i < 0 {
			return -1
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
			return i
		}
		_, n = utf8.DecodeRuneInString(text[i:])
		from = i + n
	}
}
