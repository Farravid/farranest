package mcp

import (
	"context"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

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
	// Named is the same for a change that asks anyway: its card warns when it is false.
	Named bool
	// Refused is why Farranest won't do it, with no card either.
	Refused string
	// Says is what the arguments do not tell a person about it.
	Says string
	// Names are those of what the arguments point at with an id, by argument.
	Names map[string]string
	// Pins are arguments to add to the call when a person approves it, so that
	// what is done is what they saw.
	Pins map[string]any
	// Exact are the arguments that name a container without its machine, with it. The
	// call is made with them, with a card or without it.
	Exact map[string]any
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
	if v.Class == Look {
		return v
	}
	w := &world{ctx: ctx, c: c, doer: s.Doer, cs: cs}
	v.Exact = w.exact(a)
	maps.Copy(a, v.Exact)
	if t.On == nil {
		v.Names = w.argNames(a)
		return v
	}
	if t.Refuses != nil {
		if v.Refused = t.Refuses(w, a); v.Refused != "" {
			return v
		}
	}
	v.Targets, v.Names = t.On(w, a), w.argNames(a)
	if t.Says != nil {
		v.Says = t.Says(w, a)
	}
	if t.Pins != nil {
		v.Pins = t.Pins(w, a)
	}
	if v.Class == Reversible && (t.Asks != nil && t.Asks(w, a) || slices.ContainsFunc(v.Targets, w.mayStopFarranest)) {
		v.Class = Ask
	}
	if len(v.Targets) > 0 {
		v.Named = !slices.ContainsFunc(v.Targets, func(k string) bool { return !w.inCase(k) })
		v.InCase = v.Named && v.Class == Reversible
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
		Name, URL string
		MonitorID *int64
	}
	monitorRef struct {
		ID        int64
		Name      string
		Type      string
		ServiceID *int64
		MachineID int64
		CheckFrom int64
		ParentIDs []int64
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
	archived   []serviceRef
	haveArch   bool
	known      map[string]bool
	messages   []message // what the person wrote
	names      []text    // of the containers and services
	monNames   []string
	monitors   []monitorRef // archived ones too
	edits      *editPreview // of the call judged
}

func (w *world) get(path string, v any) bool {
	st, body, err := w.doer.Do(w.ctx, w.c, "GET", "/api/v1/"+path, nil, nil)
	return err == nil && st == 200 && json.Unmarshal(body, v) == nil
}

func (w *world) ctrs() []containerRef {
	if !w.haveCtrs {
		w.haveCtrs = true
		if !w.get("containers", &w.containers) {
			w.containers = nil
		}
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

func (w *world) archivedSvcs() []serviceRef {
	if !w.haveArch {
		w.haveArch = true
		w.get("services?state=archived", &w.archived)
	}
	return w.archived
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

// mayStopFarranest: the target is part of Farranest (its containers carry the
// farranest.self label), gives it its network, directly or through others, or is
// the Docker it runs in. Also when it can't be told: a container that is not in
// the list, or a Docker when Farranest is not in it.
func (w *world) mayStopFarranest(k string) bool {
	kind, id, _ := strings.Cut(k, ":")
	switch kind {
	case "container":
		return !slices.ContainsFunc(w.ctrs(), func(c containerRef) bool { return c.ID == id }) || w.farranest()[id]
	case "unit":
		machine, unit, _ := strings.Cut(id, ":")
		if strings.HasPrefix(unit, "farranest") {
			return true
		}
		name, _, _ := strings.Cut(unit, ".")
		if !slices.Contains([]string{"docker", "containerd", "podman"}, name) {
			return false
		}
		listed := false
		for _, c := range w.ctrs() {
			if c.Self && strconv.FormatInt(c.MachineID, 10) == machine {
				return true
			}
			listed = listed || c.Self
		}
		return !listed
	}
	return false
}

// farranest are the containers Farranest needs to run: its own, those whose
// network they use, those whose network these use, and so on.
func (w *world) farranest() map[string]bool {
	needs := map[string]bool{}
	var add func(containerRef)
	add = func(c containerRef) {
		if needs[c.ID] {
			return
		}
		needs[c.ID] = true
		for _, o := range w.ctrs() {
			if o.MachineID == c.MachineID && c.NetworkMode == "container:"+o.Name {
				add(o)
			}
		}
	}
	for _, c := range w.ctrs() {
		if c.Self {
			add(c)
		}
	}
	return needs
}

// inCase reports whether one target belongs to the case.
func (w *world) inCase(k string) bool {
	kind, id, _ := strings.Cut(k, ":")
	switch kind {
	case "container":
		return w.theCase()[k] || w.dependsOnCase(k, id)
	case "monitor", "service":
		return w.theCase()[k]
	case "address":
		return w.saidAddress(id)
	case "machine":
		return w.page("/machines/") == id || w.onlyOneSaid(w.machs(), id)
	case "guest":
		return w.guestSaid(id)
	case "incident":
		return w.incidentInCase(id)
	case "discovered":
		var list []named
		w.get("discovered", &list)
		return w.onlyOneSaid(list, id)
	case "ignored":
		return w.ignoredSaid(id)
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
		return w.onlyOneSaid(list, id)
	case "unit":
		machine, unit, _ := strings.Cut(id, ":")
		return w.unitSaid(machine, unit)
	}
	return false
}

// onlyOneSaid: the person wrote its name and no other of the list has it.
func (w *world) onlyOneSaid(list []named, id string) bool {
	for _, n := range list {
		if strconv.FormatInt(n.ID, 10) == id {
			return w.said(n.Name) && !slices.ContainsFunc(list, func(o named) bool { return o.ID != n.ID && sameName(o.Name, n.Name) })
		}
	}
	return false
}

// ignoredSaid: the same on two machines needs the machine said too.
func (w *world) ignoredSaid(id string) bool {
	var list []struct{ Kind, Ref, Name, Machine string }
	w.get("ignored", &list)
	for _, n := range list {
		if n.Kind+":"+n.Ref != id {
			continue
		}
		alone := true
		for _, o := range list {
			if o != n && sameName(o.Name, n.Name) {
				alone = false
				if o.Machine == n.Machine {
					return false
				}
			}
		}
		return w.said(n.Name) && (alone || w.said(n.Machine))
	}
	return false
}

func (w *world) unitSaid(machine, unit string) bool {
	if !w.said(unit) && !w.said(strings.TrimSuffix(unit, ".service")) {
		return false
	}
	for _, m := range w.machs() {
		mid := strconv.FormatInt(m.ID, 10)
		var units []struct{ Name string }
		read := w.get("machines/"+mid+"/units", &units)
		if mid == machine {
			// Without accents two of them may be the same.
			if slices.ContainsFunc(units, func(u struct{ Name string }) bool { return u.Name != unit && sameName(u.Name, unit) }) {
				return false
			}
			if w.said(m.Name) {
				return true
			}
			continue
		}
		if !read || slices.ContainsFunc(units, func(u struct{ Name string }) bool { return u.Name == unit }) {
			return false
		}
	}
	return len(w.machs()) > 0
}

// theCase holds the containers and monitors the person named or has open:
//   - a service brings all its containers and monitors;
//   - a monitor, the containers it watches;
//   - a container, the monitors that watch nothing else.
//
// Archived services and monitors count too, but give way to one in use with
// the same name.
//
// Neither a container nor a monitor brings the rest of its service.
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
	ofSvc := map[int64][]containerRef{}
	var things []thing
	for _, c := range w.ctrs() {
		things = append(things, thing{"container", c.ID, c.Name, []int64{c.MachineID}, 0})
		if c.ServiceID != nil {
			ofSvc[*c.ServiceID] = append(ofSvc[*c.ServiceID], c)
		}
	}
	watched, monOn := map[int64][]containerRef{}, map[int64][]int64{}
	for _, m := range monitors {
		var svc int64
		if m.ServiceID != nil {
			svc = *m.ServiceID
		}
		watched[m.ID] = watches(m, w.ctrs(), ofSvc[svc])
		on := machinesOf(watched[m.ID])
		if on == nil && m.Place != nil {
			on = []int64{m.Place.MachineID}
		}
		if on == nil {
			on = machinesOf(ofSvc[svc])
		}
		monOn[m.ID] = on
		w.monNames = append(w.monNames, m.Name)
		things = append(things, thing{"monitor", strconv.FormatInt(m.ID, 10), m.Name, on, svc})
	}
	for _, s := range w.svcs() {
		on := machinesOf(ofSvc[s.ID])
		if on == nil && s.MonitorID != nil {
			on = monOn[*s.MonitorID]
		}
		things = append(things, thing{"service", strconv.FormatInt(s.ID, 10), s.Name, on, s.ID})
	}
	saidOf := map[string]bool{}
	for _, t := range things {
		saidOf[key(t.kind, t.id)] = w.said(t.name) && !w.ambiguous(t, things)
	}

	add := func(cs []containerRef) {
		for _, c := range cs {
			w.known[key("container", c.ID)] = true
		}
	}
	for _, s := range w.svcs() {
		if !saidOf[key("service", s.ID)] {
			continue
		}
		w.known[key("service", s.ID)] = true
		add(ofSvc[s.ID])
		if s.MonitorID != nil {
			w.known[key("monitor", *s.MonitorID)] = true
		}
	}
	for _, c := range w.ctrs() {
		if saidOf[key("container", c.ID)] || c.ID == openContainer {
			add([]containerRef{c})
		}
	}
	for _, m := range monitors {
		if k := key("monitor", m.ID); saidOf[k] || m.ID == openMonitor {
			w.known[k] = true
			add(watched[m.ID])
		}
	}
	for _, m := range monitors {
		if m.ServiceID != nil && saidOf[key("service", *m.ServiceID)] || len(watched[m.ID]) > 0 &&
			!slices.ContainsFunc(watched[m.ID], func(c containerRef) bool { return !w.known[key("container", c.ID)] }) {
			w.known[key("monitor", m.ID)] = true
		}
	}
	// The archived ones last: only for them is a name in use a doubt.
	var old []monitorRef
	w.get("monitors?all=1&state=archived", &old)
	for _, s := range w.archivedSvcs() {
		things = append(things, thing{"service", strconv.FormatInt(s.ID, 10), s.Name, nil, s.ID})
	}
	for _, m := range old {
		var svc int64
		if m.ServiceID != nil {
			svc = *m.ServiceID
		}
		things = append(things, thing{"monitor", strconv.FormatInt(m.ID, 10), m.Name, nil, svc})
	}
	clear := func(kind string, id int64) bool {
		i := slices.IndexFunc(things, func(t thing) bool { return t.kind == kind && t.id == strconv.FormatInt(id, 10) })
		return w.said(things[i].name) && !w.ambiguous(things[i], things)
	}
	for _, s := range w.archivedSvcs() {
		if clear("service", s.ID) {
			w.known[key("service", s.ID)] = true
		}
	}
	for _, m := range old {
		if clear("monitor", m.ID) || m.ID == openMonitor || m.ServiceID != nil && w.known[key("service", *m.ServiceID)] {
			w.known[key("monitor", m.ID)] = true
		}
	}
	return w.known
}

// watches are the containers a monitor tells about: its own, or, for the web
// check of a service, those it depends on, or the only one the service has.
func watches(m monitorRef, all, ofService []containerRef) []containerRef {
	pick := func(cs []containerRef, ids ...int64) (out []containerRef) {
		for _, c := range cs {
			if c.MonitorID != nil && slices.Contains(ids, *c.MonitorID) {
				out = append(out, c)
			}
		}
		return out
	}
	if own := pick(all, m.ID); own != nil {
		return own
	}
	if needs := pick(ofService, m.ParentIDs...); needs != nil {
		return needs
	}
	if len(ofService) == 1 {
		return ofService
	}
	return nil
}

func machinesOf(cs []containerRef) (out []int64) {
	for _, c := range cs {
		out = append(out, c.MachineID)
	}
	return out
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
		if o.kind == t.kind && o.id == t.id || !sameName(o.name, t.name) {
			continue
		}
		known := len(o.on) > 0 && len(t.on) > 0
		together := slices.ContainsFunc(o.on, func(m int64) bool { return slices.Contains(t.on, m) })
		if o.kind == t.kind && (!known || together && (t.service == 0 || o.service != t.service)) {
			return true
		}
		elsewhere = elsewhere || known && !together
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
