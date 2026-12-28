// Package handsoff keeps what a person marked as "hands off" and says whether a
// change touches it: the resource itself, or the container or machine it runs on.
package handsoff

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Kinds are what can be marked.
var Kinds = []string{"service", "container", "machine", "monitor"}

// Unknown is the key of a change whose resource can't be told: it touches
// every mark there is.
const Unknown = "unknown"

type Mark struct {
	Kind string    `json:"kind"`
	Ref  string    `json:"ref"`
	Name string    `json:"name"`
	At   time.Time `json:"at"`
	By   string    `json:"by"`
}

func (m Mark) key() string { return m.Kind + ":" + m.Ref }

// Note is why a change does not go on by itself.
func (m Mark) Note() string { return fmt.Sprintf("%s is marked as hands off", m.Name) }

// Container is what this package needs to know of one.
type Container struct {
	ID          string // "<machineId>:<name>"
	MachineID   int64
	Name        string
	NetworkMode string
	Project     string
	Service     string // in its compose file
	Local       bool
	ServiceID   int64
	MonitorID   int64
}

type Marks struct {
	DB         *sql.DB
	Containers func() []Container
}

func (m *Marks) List(ctx context.Context) ([]Mark, error) {
	rows, err := m.DB.QueryContext(ctx, `SELECT kind, ref, at, by FROM hands_off ORDER BY at DESC, kind, ref`)
	if err != nil {
		return nil, err
	}
	out := []Mark{}
	for rows.Next() {
		var k Mark
		var at int64
		if err := rows.Scan(&k.Kind, &k.Ref, &at, &k.By); err != nil {
			rows.Close()
			return nil, err
		}
		k.At = time.UnixMilli(at)
		out = append(out, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Name = m.Name(ctx, out[i].Kind, out[i].Ref)
	}
	return out, nil
}

// Name is what a person calls the resource.
func (m *Marks) Name(ctx context.Context, kind, ref string) string {
	name := ""
	switch kind {
	case "container":
		_, name, _ = strings.Cut(ref, ":")
	case "service":
		m.DB.QueryRowContext(ctx, `SELECT name FROM services WHERE id=?`, ref).Scan(&name)
	case "machine":
		m.DB.QueryRowContext(ctx, `SELECT name FROM machines WHERE id=?`, ref).Scan(&name)
	case "monitor":
		m.DB.QueryRowContext(ctx, `SELECT coalesce(json_extract(config,'$.name'),'') FROM monitors WHERE id=?`, ref).Scan(&name)
	}
	if name == "" {
		return kind + " " + ref
	}
	return name
}

var ErrNotFound = errors.New("there is no such resource")

// Set marks a resource; what is already marked stays as it was.
func (m *Marks) Set(ctx context.Context, kind, ref, by string) error {
	if !m.exists(ctx, kind, ref) {
		return ErrNotFound
	}
	_, err := m.DB.ExecContext(ctx, `INSERT INTO hands_off(kind,ref,at,by) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, kind, ref, time.Now().UnixMilli(), by)
	return err
}

func (m *Marks) Remove(ctx context.Context, kind, ref string) error {
	res, err := m.DB.ExecContext(ctx, `DELETE FROM hands_off WHERE kind=? AND ref=?`, kind, ref)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (m *Marks) exists(ctx context.Context, kind, ref string) bool {
	if kind == "container" {
		return slices.ContainsFunc(m.containers(), func(c Container) bool { return c.ID == ref })
	}
	table := map[string]string{"service": "services", "machine": "machines", "monitor": "monitors"}[kind]
	if id, err := strconv.ParseInt(ref, 10, 64); table == "" || err != nil || strconv.FormatInt(id, 10) != ref {
		return false
	}
	var n int
	err := m.DB.QueryRowContext(ctx, `SELECT count(*) FROM `+table+` WHERE id=?`, ref).Scan(&n)
	return err == nil && n > 0
}

func (m *Marks) containers() []Container {
	if m.Containers == nil {
		return nil
	}
	return m.Containers()
}

// Touched is the mark a change of these resources touches; nil when none. When
// the marks can't be read it answers that one is: a protection that fails must
// not let the change go on.
func (m *Marks) Touched(ctx context.Context, keys []string) *Mark {
	if m == nil || len(keys) == 0 {
		return nil
	}
	list, err := m.List(ctx)
	if err != nil {
		return &Mark{Name: "what could not be read"}
	}
	if len(list) == 0 {
		return nil
	}
	w := &walk{m: m, ctx: ctx, seen: map[string]bool{}}
	for _, k := range keys {
		w.change(k)
	}
	for i, k := range list {
		if w.all || w.seen[k.key()] {
			return &list[i]
		}
	}
	return nil
}

// OnMachine are the marks on a machine and on what it runs.
func (m *Marks) OnMachine(ctx context.Context, id int64) ([]Mark, error) {
	if m == nil {
		return nil, nil
	}
	list, err := m.List(ctx)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	w := &walk{m: m, ctx: ctx, seen: map[string]bool{}}
	w.machine(strconv.FormatInt(id, 10))
	return slices.DeleteFunc(list, func(k Mark) bool { return !w.all && !w.seen[k.key()] }), nil
}

// walk goes from what a change acts on to everything it reaches.
type walk struct {
	m      *Marks
	ctx    context.Context
	seen   map[string]bool
	all    bool
	loaded bool
	ctrs   []Container
	mons   []monitor
	edges  []edge
}

type monitor struct {
	id        int64
	Type      string `json:"type"`
	Target    string `json:"target"`
	ServiceID *int64 `json:"serviceId"`
	MachineID int64  `json:"machineId"`
}

type edge struct {
	From string `json:"from"`
	To   string `json:"to"`
	Kind string `json:"kind"`
}

func (w *walk) load() {
	if w.loaded {
		return
	}
	w.loaded = true
	w.ctrs = w.m.containers()
	rows, err := w.m.DB.QueryContext(w.ctx, `SELECT id, config FROM monitors`)
	if err != nil {
		w.all = true
		return
	}
	defer rows.Close()
	for rows.Next() {
		var c monitor
		var raw string
		if rows.Scan(&c.id, &raw) == nil && json.Unmarshal([]byte(raw), &c) == nil {
			w.mons = append(w.mons, c)
		}
	}
	var raw string
	if w.m.DB.QueryRowContext(w.ctx, `SELECT graph FROM homelab_state WHERE id=1`).Scan(&raw) == nil {
		var g struct {
			Edges []edge `json:"edges"`
		}
		json.Unmarshal([]byte(raw), &g)
		w.edges = g.Edges
	}
}

// ids are the first column of a query, as text. A failed query reaches everything.
func (w *walk) ids(q string, args ...any) []string {
	rows, err := w.m.DB.QueryContext(w.ctx, q, args...)
	if err != nil {
		w.all = true
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if rows.Scan(&s) == nil && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// owner follows a key to what it belongs to; gone, there is nothing to change.
func (w *walk) owner(kind, q string, args ...any) {
	for _, id := range w.ids(q, args...) {
		w.change(kind + ":" + id)
	}
}

// change reads the id as the routes do (refs.go). One that can't be read
// reaches everything.
func (w *walk) change(key string) {
	kind, ref, _ := strings.Cut(key, ":")
	ref, ok := w.canonical(kind, ref)
	if !ok {
		w.all = true
		return
	}
	switch kind {
	case "monitor":
		w.monitor(ref)
	case "service":
		w.service(ref)
	case "container":
		w.container(ref)
	case "machine":
		w.machine(ref)
	case "named": // a container by its name alone: any of that name
		for _, c := range w.m.containers() {
			if Named(c.ID, c.Name, ref) {
				w.container(c.ID)
			}
		}
	case "unit":
		w.machine(ref)
	case "task":
		w.owner("machine", `SELECT machine_id FROM tasks WHERE id=?`, ref)
	case "job":
		w.owner("machine", `SELECT machine_id FROM jobs WHERE id=?`, ref)
	case "repo":
		w.owner("machine", `SELECT machine_id FROM backup_repos WHERE id=?`, ref)
	case "guest":
		w.owner("machine", `SELECT machine_id FROM proxmox_links WHERE guest=?`, ref)
	case "incident":
		w.owner("monitor", `SELECT monitor_id FROM incidents WHERE id=?`, ref)
	case "run":
		w.owner("container", `SELECT container_id FROM update_runs WHERE id=?`, ref)
	case "fix":
		w.owner("container", `SELECT r.container_id FROM update_fixes f JOIN update_runs r ON r.id=f.run_id WHERE f.id=?`, ref)
	case "action":
		var target, params string
		if w.m.DB.QueryRowContext(w.ctx, `SELECT target, coalesce(params,'{}') FROM pilot_actions WHERE id=?`, ref).Scan(&target, &params) == nil {
			for _, k := range Action(target, json.RawMessage(params)) {
				w.change(k)
			}
		}
	case "window":
		var raw string
		if w.m.DB.QueryRowContext(w.ctx, `SELECT monitor_ids FROM maintenance WHERE id=?`, ref).Scan(&raw) == nil {
			for _, k := range window([]byte(raw)) {
				w.change(k)
			}
		}
	default:
		w.all = true
	}
}

// canonical is the id as the database and the marks have it.
func (w *walk) canonical(kind, ref string) (string, bool) {
	number := func(s string) (string, bool) {
		id, ok := ID(s)
		return strconv.FormatInt(id, 10), ok
	}
	switch kind {
	case "monitor", "service", "machine", "task", "job", "repo", "incident", "run", "fix", "action", "window":
		return number(ref)
	case "unit": // only its machine counts
		machine, _, _ := strings.Cut(ref, ":")
		return number(machine)
	case "guest":
		typ, vmid, _ := strings.Cut(ref, "/")
		n, ok := number(vmid)
		return typ + "/" + n, ok
	case "container":
		w.load()
		var local int64
		for _, c := range w.ctrs {
			if c.Local {
				local = c.MachineID
			}
		}
		machine, name := ParseContainer(ref, local)
		id := fmt.Sprintf("%d:%s", machine, name)
		// Docker also takes a container by its hash, which is nobody's name here.
		return id, slices.ContainsFunc(w.ctrs, func(c Container) bool { return c.ID == id })
	}
	return ref, true
}

// monitor: what watches a marked service, container or machine is part of it.
func (w *walk) monitor(ref string) {
	w.load()
	w.seen["monitor:"+ref] = true
	for _, s := range w.ids(`SELECT id FROM services WHERE monitor_id=?`, ref) {
		w.seen["service:"+s] = true
	}
	for _, s := range w.ids(`SELECT id FROM machines WHERE monitor_id=?`, ref) {
		w.seen["machine:"+s] = true
	}
	for _, c := range w.ctrs {
		if strconv.FormatInt(c.MonitorID, 10) == ref {
			w.seen["container:"+c.ID] = true
		}
	}
	for _, c := range w.mons {
		if strconv.FormatInt(c.id, 10) != ref {
			continue
		}
		if c.ServiceID != nil {
			w.seen[fmt.Sprintf("service:%d", *c.ServiceID)] = true
		}
		if c.MachineID != 0 {
			w.seen[fmt.Sprintf("machine:%d", c.MachineID)] = true
		}
	}
}

func (w *walk) service(ref string) {
	w.load()
	w.seen["service:"+ref] = true
	for _, id := range w.ids(`SELECT monitor_id FROM services WHERE id=? AND monitor_id IS NOT NULL`, ref) {
		w.seen["monitor:"+id] = true
	}
	for _, c := range w.mons {
		if c.ServiceID != nil && strconv.FormatInt(*c.ServiceID, 10) == ref {
			w.seen[fmt.Sprintf("monitor:%d", c.id)] = true
		}
	}
}

// container reaches what shows it, the machine it is part of and the
// containers that need it.
func (w *walk) container(id string) {
	if w.seen["container:"+id] && w.seen["in:"+id] {
		return
	}
	w.load()
	w.seen["container:"+id], w.seen["in:"+id] = true, true
	machine, name, _ := strings.Cut(id, ":")
	w.seen["machine:"+machine] = true
	node := "ctr:" + id
	for _, c := range w.ctrs {
		if strconv.FormatInt(c.MachineID, 10) == machine && c.NetworkMode == "container:"+name {
			w.container(c.ID)
		}
		if c.ID != id {
			continue
		}
		if c.MonitorID != 0 {
			w.seen[fmt.Sprintf("monitor:%d", c.MonitorID)] = true
		}
		if c.ServiceID != 0 {
			w.service(strconv.FormatInt(c.ServiceID, 10))
		}
		if c.Local {
			for _, s := range w.ids(`SELECT id FROM services WHERE source='docker' AND source_ref IN (?,?)`, name, c.Project+"/"+c.Service) {
				w.service(s)
			}
		}
	}
	for _, e := range w.edges {
		if e.To != node {
			continue
		}
		kind, ref, _ := strings.Cut(e.From, ":")
		switch {
		case kind == "svc":
			w.service(ref)
		case kind == "ctr" && slices.Contains([]string{"depends_on", "references", "vpn", "network_of"}, e.Kind):
			w.container(ref)
		}
	}
}

func (w *walk) machine(ref string) {
	if w.seen["in-machine:"+ref] {
		return
	}
	w.load()
	w.seen["machine:"+ref], w.seen["in-machine:"+ref] = true, true
	for _, c := range w.ctrs {
		if strconv.FormatInt(c.MachineID, 10) == ref {
			w.container(c.ID)
		}
	}
	for _, id := range w.ids(`SELECT s.id FROM services s JOIN machines m ON m.local=1 WHERE s.source='systemd' AND m.id=?`, ref) {
		w.service(id)
	}
	for _, e := range w.edges {
		if kind, id, _ := strings.Cut(e.From, ":"); kind == "svc" && e.To == "machine:"+ref {
			w.service(id)
		}
	}
	mine := w.ids(`SELECT monitor_id FROM machines WHERE id=? AND monitor_id IS NOT NULL`, ref)
	for _, c := range w.mons {
		if strconv.FormatInt(c.MachineID, 10) == ref {
			mine = append(mine, strconv.FormatInt(c.id, 10))
		}
	}
	for _, id := range mine {
		w.seen["monitor:"+id] = true
		// The guests a Proxmox node runs hang from its monitor.
		for _, guest := range w.ids(`SELECT l.machine_id FROM proxmox_links l, json_each(l.parents) p WHERE CAST(p.value AS TEXT)=?`, id) {
			w.machine(guest)
		}
	}
}
