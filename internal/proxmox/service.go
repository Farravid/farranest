package proxmox

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/uptime"
)

// Source is what the service reads from Proxmox; Client is the real one, the
// demo has its own.
type Source interface {
	Resources(ctx context.Context) ([]Resource, error)
	Permissions(ctx context.Context, path string) (map[string]map[string]Flag, error)
	Version(ctx context.Context) (Version, error)
	GuestMACs(ctx context.Context, node, ref string) ([]string, error)
}

// MachineRef is a machine with an agent, to link it to the guest it runs in.
type MachineRef struct {
	ID        int64
	Name      string
	Hostname  string
	MonitorID int64
	Power     string // always | intermittent
	PowerSet  bool   // a person chose Power; otherwise its agent did
	// MACs of its network interfaces, as its agent reports them.
	MACs []string
	// ContestedMACs are those another machine reported first. They link it to
	// no guest, but it may be the one that runs in it (see followed).
	ContestedMACs []string
}

const (
	defaultEvery = 30 * time.Second
	// The token's privileges and the version are read again after this long
	// (and after every settings change).
	permsEvery = 10 * time.Minute
	refAPI     = "api"
)

// Service polls Proxmox, keeps the last inventory and owns the "pve" monitors.
type Service struct {
	DB       *sql.DB
	Settings *settings.Service
	Out      *outbound.Registry
	Engine   *uptime.Engine
	Hub      *events.Hub
	Audit    *audit.Log
	Log      *slog.Logger
	// Machines lists the machines with an agent (fleet), for linking.
	Machines func() []MachineRef
	// NewSource opens the API for a configuration; nil uses Client.
	NewSource func(c settings.Proxmox, secret string) (Source, error)
	Every     time.Duration
	Now       func() time.Time

	mu      sync.Mutex
	inv     Inventory
	resAt   time.Time // last successful read of the resources
	permsAt time.Time
	// permsFor: the URL, token ID and sealed secret the privileges were read
	// with. Other credentials are checked before anything else is read.
	permsFor string
	excess   []string
	missing  []string
	canStart bool // the token has StartPrivilege
	// src is reused between reads while srcFor (the whole connection) holds.
	src     Source
	srcFor  string
	version string
	wake    chan struct{}
	// cards: the guests' network cards as last read, by ref. Only Poll uses it.
	cards map[string]guestCards
	// warned: the ambiguous links already logged, so each is logged once.
	warned map[string]bool
	// askAgain: when (ms) to ask again about a missing guest Proxmox gave no
	// answer about. Only reconcile uses it, one pass at a time.
	askAgain map[string]int64
	// archived: the "pve" monitors were last set archived (connection off).
	archived, archivedSet bool
}

// Inventory is the cluster as last read, plus the connection's state.
type Inventory struct {
	// State: off (not configured or turned off), ok, error (the last read
	// failed; the lists are the previous ones) or refused (the token can
	// change things, so Farranest does not use it) or insufficient (the token
	// cannot see the whole cluster: what it sees is shown and checked, but
	// nothing missing from it is forgotten).
	State    string     `json:"state"`
	Error    string     `json:"error,omitempty"`
	Excess   []string   `json:"excess"`
	Missing  []string   `json:"missing"`
	Version  string     `json:"version,omitempty"`
	LastRead *time.Time `json:"lastRead"`
	// CanStart: the token lets Farranest start guests (StartPrivilege).
	CanStart bool `json:"canStart"`
	// APIMonitorID: the monitor of the connection itself.
	APIMonitorID int64     `json:"apiMonitorId,omitempty"`
	Nodes        []Node    `json:"nodes"`
	Guests       []Guest   `json:"guests"`
	Storage      []Storage `json:"storage"`
	// Ambiguous: machines not linked, or whose address others report too, for a
	// reason a person can remove.
	Ambiguous []Ambiguity `json:"ambiguous"`
	// netErr: the last failure was the network (connection, DNS, timeout),
	// so the engine checks Farranest's own network before counting it.
	netErr bool
}

type Node struct {
	Name      string   `json:"name"`
	Status    string   `json:"status"` // online, offline, unknown
	CPUPct    *float64 `json:"cpuPct"`
	Cores     int      `json:"cores"`
	Mem       int64    `json:"mem"`
	MaxMem    int64    `json:"maxMem"`
	Uptime    int64    `json:"uptime"`
	MonitorID int64    `json:"monitorId,omitempty"`
	// MonitorStatus is the monitor's state (filled by View).
	MonitorStatus string `json:"monitorStatus,omitempty"`
}

type Guest struct {
	Ref      string   `json:"ref"`  // qemu/101
	Kind     string   `json:"kind"` // qemu | lxc
	VMID     int      `json:"vmid"`
	Name     string   `json:"name"`
	Node     string   `json:"node"`
	Status   string   `json:"status"` // running, stopped, paused, unknown…
	Lock     string   `json:"lock,omitempty"`
	CPUPct   *float64 `json:"cpuPct"`
	Cores    int      `json:"cores"`
	Mem      int64    `json:"mem"`
	MaxMem   int64    `json:"maxMem"`
	Disk     int64    `json:"disk"`
	MaxDisk  int64    `json:"maxDisk"`
	Uptime   int64    `json:"uptime"`
	Tags     []string `json:"tags"`
	Template bool     `json:"template"`
	// Power: always | intermittent (stopped is off, not down).
	Power string `json:"power"`
	// PowerInherited: nobody chose it; it is intermittent because PowerMachine
	// is. PowerMachine without it: that machine is only by its agent's word,
	// so the guest does not follow it.
	PowerInherited bool   `json:"powerInherited,omitempty"`
	PowerMachine   string `json:"powerMachine,omitempty"`
	// Machine: the machine with a Farranest agent that runs in this guest.
	MachineID     int64  `json:"machineId,omitempty"`
	MachineName   string `json:"machineName,omitempty"`
	MonitorID     int64  `json:"monitorId,omitempty"`
	MonitorStatus string `json:"monitorStatus,omitempty"`
	MonitorSince  string `json:"monitorSince,omitempty"`
	Reason        string `json:"reason,omitempty"` // the monitor's last message when it is not up
	rtime         int64
	macs          []string // of its network cards
	macsKnown     bool     // false: not read yet
}

// Ambiguity is a machine linked to no guest, or to one others claim, and why (By):
//   - mac, name: it fits several guests, by the MAC address they share or by
//     name;
//   - machines: other machines (Others) report the guest's MAC address too;
//   - contested: it is linked, because it reported the guest's MAC address
//     first, and other machines (Others) report it too;
//   - cards: the guest has its name and other network cards.
type Ambiguity struct {
	MachineID   int64       `json:"machineId"`
	MachineName string      `json:"machineName"`
	By          string      `json:"by"`
	Guests      []GuestName `json:"guests"`
	Others      []string    `json:"others,omitempty"`
}

type GuestName struct {
	Ref  string `json:"ref"` // qemu/101
	Name string `json:"name"`
}

type Storage struct {
	ID     string `json:"id"` // storage/pve1/local-lvm
	Name   string `json:"name"`
	Node   string `json:"node"`
	Type   string `json:"type"` // dir, lvmthin, zfspool, pbs…
	Status string `json:"status"`
	Used   int64  `json:"used"`
	Total  int64  `json:"total"`
	Shared bool   `json:"shared"`
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) every() time.Duration {
	if s.Every > 0 {
		return s.Every
	}
	return defaultEvery
}

// Trigger asks for a read now (after a settings change).
func (s *Service) Trigger() {
	s.mu.Lock()
	w := s.wake
	s.mu.Unlock()
	if w != nil {
		select {
		case w <- struct{}{}:
		default:
		}
	}
}

// Run reads Proxmox every 30 s until ctx ends.
func (s *Service) Run(ctx context.Context) {
	s.mu.Lock()
	s.wake = make(chan struct{}, 1)
	w := s.wake
	s.mu.Unlock()
	t := time.NewTicker(s.every())
	defer t.Stop()
	for {
		s.Poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-w:
		}
	}
}

// open returns the source for c, the same one (and HTTP client) while the
// connection does not change.
func (s *Service) open(c settings.Proxmox) (Source, error) {
	key := strings.Join([]string{c.URL, c.TokenID, c.Secret, c.Fingerprint, c.CA}, "\x00")
	s.mu.Lock()
	if s.src != nil && s.srcFor == key {
		src := s.src
		s.mu.Unlock()
		return src, nil
	}
	s.mu.Unlock()
	secret := s.Settings.Reveal(settings.FieldProxmoxSecret, c.Secret)
	var src Source
	var err error
	if s.NewSource != nil {
		src, err = s.NewSource(c, secret)
	} else {
		src, err = NewClient(c, secret, s.Out)
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.src, s.srcFor = src, key
	s.cards = nil // they may be another cluster's
	s.mu.Unlock()
	return src, nil
}

// Poll reads the cluster once: one request for every node, guest and
// storage, and the token's privileges every 10 minutes.
func (s *Service) Poll(ctx context.Context) {
	c := s.Settings.Get().Proxmox
	if !c.Enabled || c.URL == "" {
		s.mu.Lock()
		s.inv = Inventory{State: "off"}
		s.resAt = time.Time{}
		s.mu.Unlock()
		s.archiveMonitors(ctx, true)
		return
	}
	s.archiveMonitors(ctx, false)
	src, err := s.open(c)
	if err != nil {
		s.fail(ctx, "error", err)
		return
	}
	// The requests get 20 s; the monitors' bookkeeping after them gets its
	// own time (ensureMonitors), not what the requests left.
	rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// The privileges belong to these credentials: new ones are checked
	// before anything is read with them. The same ones are checked again
	// every 10 min, since a person can grant the token more in Proxmox.
	creds := strings.Join([]string{c.URL, c.TokenID, c.Secret}, "\x00")
	s.mu.Lock()
	stale := s.permsFor != creds || s.now().Sub(s.permsAt) >= permsEvery
	s.mu.Unlock()
	if stale {
		perms, err := src.Permissions(rctx, "")
		if err != nil {
			s.mu.Lock()
			s.permsFor = "" // unknown: nothing is read until they are
			s.mu.Unlock()
			s.fail(ctx, "error", err)
			return
		}
		v, _ := src.Version(rctx)
		s.mu.Lock()
		s.excess, s.missing, s.permsAt, s.permsFor, s.version = Excess(perms), Missing(perms), s.now(), creds, v.Version
		s.canStart = mayStart(perms)
		s.mu.Unlock()
	}
	s.mu.Lock()
	excess := s.excess
	s.mu.Unlock()
	if len(excess) > 0 {
		s.fail(ctx, "refused", fmt.Errorf("The token can change things in Proxmox (%s): give Farranest a token with only the PVEAuditor role", strings.Join(excess, ", ")))
		return
	}
	res, err := src.Resources(rctx)
	if err != nil {
		s.fail(ctx, "error", err)
		return
	}
	s.store(ctx, src, res)
}

// fail keeps the last lists (marked by State) and records why.
func (s *Service) fail(ctx context.Context, state string, err error) {
	s.mu.Lock()
	var oe *net.OpError
	s.inv.State, s.inv.Error = state, Explain(err)
	s.inv.netErr = errors.As(err, &oe) || errors.Is(err, context.DeadlineExceeded)
	s.inv.Excess, s.inv.Missing = nonNil(s.excess), nonNil(s.missing)
	if state == "refused" {
		s.inv.Nodes, s.inv.Guests, s.inv.Storage = []Node{}, []Guest{}, []Storage{}
		s.resAt = time.Time{}
	}
	s.mu.Unlock()
	s.ensureMonitors(ctx)
	s.publish()
}

// Explain turns a connection error into a sentence a person can act on.
func Explain(err error) string {
	var fe *FingerprintError
	var ve *tls.CertificateVerificationError
	var ae *APIError
	switch {
	case errors.As(err, &fe):
		return "The server's certificate does not match the saved fingerprint (it has " + fe.Got + ")"
	case errors.As(err, &ve):
		msg := "Proxmox's certificate is not trusted: paste its fingerprint or its CA"
		if len(ve.UnverifiedCertificates) > 0 {
			msg += " (the server has " + Fingerprint(ve.UnverifiedCertificates[0]) + ")"
		}
		return msg
	case errors.As(err, &ae) && ae.Status == 401:
		return "Proxmox refused the token: check the token ID and its secret"
	case errors.As(err, &ae) && ae.Status == 403:
		return "The token may not read this: give it the PVEAuditor role on /"
	case errors.Is(err, outbound.ErrAirgap):
		return "Airgap mode is on and this Proxmox is outside home"
	}
	return err.Error()
}

func missingMsg(missing []string) string {
	return fmt.Sprintf("The token cannot see the whole cluster (it lacks %s): give the PVEAuditor role on /, with propagate, to the token and to the user it belongs to, and remove any other permission they have on /nodes or /vms", strings.Join(missing, ", "))
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// store turns the resources into the inventory and the monitors.
func (s *Service) store(ctx context.Context, src Source, res []Resource) {
	inv := Inventory{State: "ok", Nodes: []Node{}, Guests: []Guest{}, Storage: []Storage{}}
	s.mu.Lock()
	if len(s.missing) > 0 {
		inv.State, inv.Error = "insufficient", missingMsg(s.missing)
	}
	s.mu.Unlock()
	for _, r := range res {
		switch r.Type {
		case "node":
			inv.Nodes = append(inv.Nodes, Node{Name: r.Node, Status: r.Status, CPUPct: pctOf(r), Cores: int(r.MaxCPU), Mem: r.Mem, MaxMem: r.MaxMem, Uptime: r.Uptime})
		case "qemu", "lxc":
			if r.Template {
				continue
			}
			name := r.Name
			if name == "" {
				name = strconv.Itoa(r.VMID)
			}
			inv.Guests = append(inv.Guests, Guest{Ref: r.Type + "/" + strconv.Itoa(r.VMID), Kind: r.Type, VMID: r.VMID, Name: name, Node: r.Node, Status: r.Status, Lock: r.Lock,
				CPUPct: pctOf(r), Cores: int(r.MaxCPU), Mem: r.Mem, MaxMem: r.MaxMem, Disk: r.Disk, MaxDisk: r.MaxDisk, Uptime: r.Uptime, Tags: tags(r.Tags), rtime: r.RTime})
		case "storage":
			inv.Storage = append(inv.Storage, Storage{ID: r.ID, Name: r.Storage, Node: r.Node, Type: r.PluginType, Status: r.Status, Used: r.Disk, Total: r.MaxDisk, Shared: bool(r.Shared)})
		}
	}
	sort.Slice(inv.Nodes, func(i, j int) bool { return inv.Nodes[i].Name < inv.Nodes[j].Name })
	sort.Slice(inv.Guests, func(i, j int) bool { return inv.Guests[i].VMID < inv.Guests[j].VMID })
	sort.Slice(inv.Storage, func(i, j int) bool { return inv.Storage[i].ID < inv.Storage[j].ID })
	s.readMACs(ctx, src, inv.Nodes, inv.Guests)
	now := s.now()
	s.mu.Lock()
	inv.Excess, inv.Missing, inv.Version = nonNil(s.excess), nonNil(s.missing), s.version
	inv.CanStart = s.canStart
	inv.LastRead = &now
	s.inv, s.resAt = inv, now
	s.mu.Unlock()
	s.ensureMonitors(ctx)
	s.publish()
}

func (s *Service) publish() {
	if s.Hub != nil {
		s.Hub.Publish("proxmox", map[string]any{})
	}
}

// pctOf is CPU use in percent; nil for a guest that is not running.
func pctOf(r Resource) *float64 {
	if r.Status != "running" && r.Status != "online" {
		return nil
	}
	v := r.CPU * 100
	return &v
}

// tags splits Proxmox's tag list ("web;prod", also with commas or spaces).
func tags(s string) []string {
	out := []string{}
	for _, t := range strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == ',' || r == ' ' }) {
		out = append(out, t)
	}
	return out
}

// Inventory is the last read, as it is (no monitor states).
func (s *Service) Inventory() Inventory {
	s.mu.Lock()
	defer s.mu.Unlock()
	inv := s.inv
	if inv.State == "" {
		inv.State = "off"
	}
	inv.Nodes = append([]Node{}, inv.Nodes...)
	inv.Guests = append([]Guest{}, inv.Guests...)
	inv.Storage = append([]Storage{}, inv.Storage...)
	inv.Excess, inv.Missing = nonNil(inv.Excess), nonNil(inv.Missing)
	inv.Ambiguous = []Ambiguity{}
	return inv
}

// View is the inventory with each monitor's state, power and linked machine;
// it reads the monitors and the objects table once.
func (s *Service) View(ctx context.Context) Inventory {
	inv := s.Inventory()
	objs, _ := s.objects(ctx) // without them, the inventory shows no monitors
	mons := map[int64]uptime.View{}
	if s.Engine != nil {
		for _, v := range s.Engine.Views() {
			if v.Type == "pve" {
				mons[v.ID] = v
			}
		}
	}
	inv.APIMonitorID = objs[refAPI].monitorID
	for i := range inv.Nodes {
		n := &inv.Nodes[i]
		n.MonitorID = objs["node/"+n.Name].monitorID
		if v, ok := mons[n.MonitorID]; ok {
			n.MonitorStatus = string(v.Status)
		}
	}
	saved, _ := s.savedLinks(ctx)
	links, amb := s.links(inv.Guests, saved)
	machines := s.machines()
	inv.Ambiguous = amb
	if inv.Ambiguous == nil {
		inv.Ambiguous = []Ambiguity{}
	}
	for i := range inv.Guests {
		g := &inv.Guests[i]
		o := objs[g.Ref]
		g.Power, g.MonitorID = o.power, o.monitorID
		if g.Power == "" {
			g.Power = "always"
		}
		if m, ok := links[g.Ref]; ok {
			g.MachineID, g.MachineName = m.ID, m.Name
		}
		if g.Power == "always" && !o.powerSet {
			m, marked := followed(*g, o.powerFrom, machines)
			g.PowerMachine = m.Name
			if marked {
				g.Power, g.PowerInherited = "intermittent", true
			}
		}
		if v, ok := mons[g.MonitorID]; ok {
			g.MonitorStatus = string(v.Status)
			if v.StatusSince != nil {
				g.MonitorSince = v.StatusSince.UTC().Format(time.RFC3339)
			}
			if v.Status != uptime.StatusUp {
				g.Reason = v.LastMessage
			}
		}
	}
	return inv
}

type object struct {
	power     string
	powerSet  bool  // a person chose it
	powerFrom int64 // the machine it follows
	monitorID int64
	watch     bool
	rtime     int64
	name      string
	// auto: the parents Farranest gave the monitor (others are a person's).
	auto []int64
	// missingReads and missingSince count the reads without it.
	missingReads int
	missingSince int64
}

// forgotten: gone long enough that its monitor was deleted; the row stays
// in case the same object comes back.
//
// Gone this long, a guest that comes back under its VMID with another name
// and no registration time is taken as another guest. Watched or not: a row
// with watch=0 counts the same reads, so its watch=0 is not lost to one
// missed read and a rename.
func (o object) forgotten(now int64) bool {
	return o.missingReads >= forgetReads && now-o.missingSince >= forgetAfter.Milliseconds()
}

// objects reads every row, or fails whole: a partial map would look like
// objects that are gone.
func (s *Service) objects(ctx context.Context) (map[string]object, error) {
	out := map[string]object{}
	rows, err := s.DB.QueryContext(ctx, `SELECT ref, power, power_set, power_from, coalesce(monitor_id,0), watch, rtime, name, parents, missing_reads, missing_since FROM proxmox_objects`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ref, parents string
		var o object
		if err := rows.Scan(&ref, &o.power, &o.powerSet, &o.powerFrom, &o.monitorID, &o.watch, &o.rtime, &o.name, &parents, &o.missingReads, &o.missingSince); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(parents), &o.auto)
		out[ref] = o
	}
	return out, rows.Err()
}

// SetPower marks a guest that is stopped on purpose now and then
// (intermittent: stopped is off, not down) or one that must always run.
func (s *Service) SetPower(ctx context.Context, ref, power string) (string, error) {
	if power != "always" && power != "intermittent" {
		return "", errors.New("invalid_power")
	}
	if !strings.HasPrefix(ref, "qemu/") && !strings.HasPrefix(ref, "lxc/") {
		return "", sql.ErrNoRows
	}
	var prev string
	if err := s.DB.QueryRowContext(ctx, `SELECT power FROM proxmox_objects WHERE ref=?`, ref).Scan(&prev); err != nil {
		return "", err
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE proxmox_objects SET power=?, power_set=1 WHERE ref=?`, power, ref); err != nil {
		return "", err
	}
	s.powerChanged(ctx, ref)
	return prev, nil
}

func (s *Service) powerChanged(ctx context.Context, ref string) {
	if s.Engine != nil {
		var mid int64
		s.DB.QueryRowContext(ctx, `SELECT coalesce(monitor_id,0) FROM proxmox_objects WHERE ref=?`, ref).Scan(&mid)
		if mid != 0 {
			s.Engine.CheckNow(ctx, mid)
		}
	}
	s.publish()
}

// PowerWas is how a guest was marked, and which guest it was: Proxmox gives
// the number of a deleted one to the next.
type PowerWas struct {
	Ref      string `json:"ref"`
	Name     string `json:"name"`
	RTime    int64  `json:"rtime"`
	Power    string `json:"power"`
	PowerSet bool   `json:"powerSet"`
}

func (s *Service) SavedPower(ctx context.Context, ref string) (PowerWas, error) {
	w := PowerWas{Ref: ref}
	err := s.DB.QueryRowContext(ctx, `SELECT name, rtime, power, power_set FROM proxmox_objects WHERE ref=?`, ref).Scan(&w.Name, &w.RTime, &w.Power, &w.PowerSet)
	return w, err
}

// RestorePower marks a guest as it was, also when nobody had marked it.
func (s *Service) RestorePower(ctx context.Context, was PowerWas) error {
	cur, err := s.SavedPower(ctx, was.Ref)
	if err != nil {
		return err
	}
	if !sameObject(object{rtime: was.RTime, name: was.Name}, cur.RTime, cur.Name, true) {
		return fmt.Errorf("that guest no longer exists and “%s” has its number now", cur.Name)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE proxmox_objects SET power=?, power_set=? WHERE ref=?`, was.Power, was.PowerSet, was.Ref); err != nil {
		return err
	}
	s.powerChanged(ctx, was.Ref)
	return nil
}

// Observe is the check of a "pve" monitor, from the last read: the API
// itself, a node or a guest.
func (s *Service) Observe(cfg uptime.Config) uptime.Observation {
	now := s.now()
	s.mu.Lock()
	inv, resAt := s.inv, s.resAt
	s.mu.Unlock()
	o := uptime.Observation{At: now}
	if cfg.Target == refAPI {
		switch inv.State {
		case "ok":
			o.Outcome, o.Message = uptime.OutcomeOK, "Proxmox answers"
		case "insufficient":
			o.Outcome, o.Kind, o.Message = uptime.OutcomeDegraded, "proxmox_token", inv.Error
		case "refused":
			o.Outcome, o.Kind, o.Message = uptime.OutcomeFail, "proxmox_token", inv.Error
		case "error":
			o.Outcome, o.Message, o.NetError = uptime.OutcomeFail, inv.Error, inv.netErr
		default:
			o.Outcome, o.Message = uptime.OutcomeInconclusive, "The Proxmox connection is off"
		}
		return o
	}
	if inv.State != "ok" && inv.State != "insufficient" || now.Sub(resAt) > 3*s.every() {
		o.Outcome, o.Message = uptime.OutcomeInconclusive, "No fresh reading from Proxmox"
		return o
	}
	if name, ok := strings.CutPrefix(cfg.Target, "node/"); ok {
		for _, n := range inv.Nodes {
			if n.Name == name {
				if n.Status == "online" {
					o.Outcome, o.Message = uptime.OutcomeOK, "Online"
				} else {
					o.Outcome, o.Kind, o.Message = uptime.OutcomeFail, "node_offline", fmt.Sprintf("Node %s is %s", name, n.Status)
				}
				return o
			}
		}
		// Forgotten (its monitor deleted) only after several reads without it.
		o.Outcome, o.Message = uptime.OutcomeInconclusive, "Not in the last read from Proxmox"
		return o
	}
	for _, g := range inv.Guests {
		if g.Ref != cfg.Target {
			continue
		}
		nodeUp := false
		for _, n := range inv.Nodes {
			nodeUp = nodeUp || (n.Name == g.Node && n.Status == "online")
		}
		switch {
		case !nodeUp:
			o.Outcome, o.Message = uptime.OutcomeInconclusive, fmt.Sprintf("Node %s does not answer", g.Node)
		case g.Status == "running":
			o.Outcome, o.Message = uptime.OutcomeOK, "Running"
		case g.Status == "stopped" && g.Lock != "":
			// A stop-mode backup, a migration or a snapshot stops it for a while.
			o.Outcome, o.Message = uptime.OutcomeInconclusive, fmt.Sprintf("Stopped while Proxmox holds it (lock: %s)", g.Lock)
		case g.Status == "stopped" && s.offIsNormal(g):
			o.Outcome, o.Message = uptime.OutcomeHostOff, "Stopped: normal for this guest"
		case g.Status == "stopped":
			o.Outcome, o.Kind, o.Message = uptime.OutcomeFail, "guest_stopped", "Stopped"
		default:
			o.Outcome, o.Message = uptime.OutcomeDegraded, fmt.Sprintf("Proxmox says %s", g.Status)
		}
		return o
	}
	o.Outcome, o.Message = uptime.OutcomeInconclusive, "Not in the last read from Proxmox"
	return o
}

// offIsNormal: the guest is stopped now and then, because a person said so,
// because it was stopped when first seen, or because the machine it follows is.
func (s *Service) offIsNormal(g Guest) bool {
	var power string
	var set bool
	var from int64
	s.DB.QueryRow(`SELECT power, power_set, power_from FROM proxmox_objects WHERE ref=?`, g.Ref).Scan(&power, &set, &from)
	if set || power == "intermittent" {
		return power == "intermittent"
	}
	_, marked := followed(g, from, s.machines())
	return marked
}

// Destinations is the Proxmox API in Outbound connections.
func (s *Service) Destinations() []outbound.Destination {
	c := s.Settings.Get().Proxmox
	if c.URL == "" {
		return nil
	}
	return []outbound.Destination{{ID: DestinationID, Destination: outbound.Host(c.URL), Purpose: "Read nodes, VMs and containers from Proxmox VE, and start the guests you allow",
		Module: "infrastructure", Optional: Optional(c.URL), Enabled: c.Enabled, URL: c.URL}}
}

// TestResult is what «Test» shows before saving.
type TestResult struct {
	OK      bool     `json:"ok"`
	Error   string   `json:"error,omitempty"`
	Version string   `json:"version,omitempty"`
	Nodes   int      `json:"nodes"`
	Guests  int      `json:"guests"`
	Excess  []string `json:"excess"`
	Missing []string `json:"missing"`
}

// Test reads a configuration once without keeping anything.
func (s *Service) Test(ctx context.Context, c settings.Proxmox, secret string) TestResult {
	out := TestResult{Excess: []string{}, Missing: []string{}}
	var src Source
	var err error
	if s.NewSource != nil {
		src, err = s.NewSource(c, secret)
	} else {
		src, err = NewClient(c, secret, s.Out)
	}
	if err != nil {
		out.Error = Explain(err)
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	perms, err := src.Permissions(ctx, "")
	if err != nil {
		out.Error = Explain(err)
		return out
	}
	out.Excess, out.Missing = Excess(perms), nonNil(Missing(perms))
	if v, err := src.Version(ctx); err == nil {
		out.Version = v.Version
	}
	if len(out.Excess) > 0 {
		// Nothing is read with a token that can change things.
		out.Error = fmt.Sprintf("The token can change things in Proxmox (%s): give Farranest a token with only the PVEAuditor role", strings.Join(out.Excess, ", "))
		return out
	}
	res, err := src.Resources(ctx)
	if err != nil {
		out.Error = Explain(err)
		return out
	}
	for _, r := range res {
		switch {
		case r.Type == "node":
			out.Nodes++
		case (r.Type == "qemu" || r.Type == "lxc") && !bool(r.Template):
			out.Guests++
		}
	}
	// What it sees is counted, but a partial view is not a working connection.
	out.OK = len(out.Missing) == 0
	if !out.OK {
		out.Error = missingMsg(out.Missing)
	}
	return out
}
