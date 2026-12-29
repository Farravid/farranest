// Package network is the hub side of phase 4: the farranest-scanner link, the
// device inventory built from its sweeps, and unknown-device alerts
// (docs/architecture/network-scanner.md). The scanner itself is cmd/farranest-scanner.
package network

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
)

// Sender is the notify dispatcher (an interface so tests can record).
type Sender interface {
	Send(n notify.Notification)
}

type Service struct {
	DB       *sql.DB
	Hub      *events.Hub
	Notify   Sender
	Review   *review.Store
	Audit    *audit.Log
	Settings *settings.Service
	Log      *slog.Logger
	// PublicURL builds links in webhook events.
	PublicURL func() string
	Now       func() time.Time
	// DemoScan answers «scan now» when no real scanner is connected (FARRANEST_DEMO).
	DemoScan func()
	// InMaintenance reports a maintenance window that covers every monitor:
	// presence alerts wait while one is open.
	InMaintenance func(time.Time) bool

	// ingestMu: one sweep at a time, so two crossing sweeps (a «scan now» and
	// the scheduled one) cannot both record the same departure or alert.
	ingestMu sync.Mutex
	mu       sync.Mutex
	scanner  *scannerConn
	status   scannerState
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Device is the API view (docs/architecture/network-scanner.md).
type Device struct {
	MAC      string   `json:"mac"`
	IP       string   `json:"ip"`
	IPs      []IPSeen `json:"ips"`
	Vendor   string   `json:"vendor"`
	Random   bool     `json:"random"`
	Hostname string   `json:"hostname"`
	Names    Names    `json:"names"`
	Name     string   `json:"name"`
	Notes    string   `json:"notes"`
	Group    string   `json:"group"`
	Known    bool     `json:"known"`
	Muted    bool     `json:"muted"`
	Watch    bool     `json:"watch"`
	// AwaySince: when it was last seen, if it has missed the last two sweeps.
	AwaySince *time.Time `json:"awaySince"`
	Online    bool       `json:"online"`
	FirstSeen time.Time  `json:"firstSeen"`
	LastSeen  time.Time  `json:"lastSeen"`
	RTTMs     *float64   `json:"rttMs"`
	Via       []string   `json:"via"`
	New       bool       `json:"new"`
}

type Names struct {
	MDNS    string `json:"mdns"`
	NetBIOS string `json:"netbios"`
	DNS     string `json:"dns"`
}

type IPSeen struct {
	IP        string    `json:"ip"`
	FirstSeen time.Time `json:"firstSeen"`
	LastSeen  time.Time `json:"lastSeen"`
}

// newWindow: a device is «new» this long after it was first seen.
const newWindow = 7 * 24 * time.Hour

// Start registers the review and audit handlers. Call before ingesting.
func (s *Service) Start(ctx context.Context) error {
	s.Review.HandleApprove("device", func(ctx context.Context, data json.RawMessage) error {
		var d struct {
			MAC string `json:"mac"`
		}
		json.Unmarshal(data, &d)
		_, err := s.DB.ExecContext(ctx, `UPDATE devices SET known=1 WHERE mac=?`, d.MAC)
		s.Hub.Publish("device", map[string]any{"mac": d.MAC})
		return err
	})
	// Rejecting means «not mine»: it stays unknown and keeps standing out.
	s.Review.HandleReject("device", func(ctx context.Context, data json.RawMessage) error { return nil })
	s.Audit.Handle("device.restore", func(ctx context.Context, data json.RawMessage) error {
		var d snapshot
		if err := json.Unmarshal(data, &d); err != nil {
			return err
		}
		return s.restore(ctx, d)
	})
	s.mu.Lock()
	s.status.loadLast(ctx, s.DB)
	last := s.status.Subnets
	s.mu.Unlock()
	return s.seedSubnets(ctx, last)
}

// --- kv helpers ---

func kvGet(ctx context.Context, db *sql.DB, key string, v any) bool {
	var raw string
	if db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key=?`, key).Scan(&raw) != nil {
		return false
	}
	return json.Unmarshal([]byte(raw), v) == nil
}

// execer is the database or a transaction.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func kvPut(ctx context.Context, db execer, key string, v any) error {
	b, _ := json.Marshal(v)
	_, err := db.ExecContext(ctx, `INSERT INTO kv(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(b))
	return err
}

const (
	kvSeq      = "network_scan_seq"
	kvBaseline = "network_baseline_done"
	kvLast     = "network_last_scan"
	kvSubnets  = "network_known_subnets" // see sweptSubnets
)

// --- ingest ---

// Ingest stores one complete sweep. The first one after install sets the
// baseline (everything known), and so does the first good one of a subnet added
// later, for the devices found there; after that a new MAC is unknown and
// alerts once.
func (s *Service) Ingest(ctx context.Context, res agentproto.ScanResult) error {
	s.ingestMu.Lock()
	defer s.ingestMu.Unlock()
	now := s.now()
	var seq int64
	kvGet(ctx, s.DB, kvSeq, &seq)
	seq++
	if err := kvPut(ctx, s.DB, kvSeq, seq); err != nil {
		return err
	}
	var baselineDone bool
	kvGet(ctx, s.DB, kvBaseline, &baselineDone)
	baseline := !baselineDone && len(res.Devices) > 0

	cfg := s.Settings.Get().Network
	subnets := s.sweptSubnets(ctx, cfg, res, baselineDone)
	found := map[netip.Prefix]int{}
	var present []agentproto.ScanDevice // new ones, in a subnet just added
	var fresh []Device
	for _, d := range res.Devices {
		mac := normMAC(d.MAC)
		if mac == "" {
			continue
		}
		via, _ := json.Marshal(nonNil(d.Via))
		var exists int
		s.DB.QueryRowContext(ctx, `SELECT 1 FROM devices WHERE mac=?`, mac).Scan(&exists)
		if exists == 0 {
			known, notes := 0, ""
			if baseline {
				known, notes = 1, "present when Farranest was installed"
			} else if p, ok := subnets.added(d.IP); ok {
				present = append(present, d)
				found[p]++
				continue
			}
			if err := insertDevice(ctx, s.DB, d, known, notes, seq, now); err != nil {
				return err
			}
			if known == 0 {
				if v, ok := s.Device(ctx, mac); ok {
					fresh = append(fresh, v)
				}
			}
		} else {
			var prevIP string
			s.DB.QueryRowContext(ctx, `SELECT ip FROM devices WHERE mac=?`, mac).Scan(&prevIP)
			if d.IP != "" && prevIP != "" && d.IP != prevIP {
				s.addEvent(ctx, mac, now, "ip", d.IP, prevIP)
			}
			if _, err := s.DB.ExecContext(ctx, `UPDATE devices SET ip=?, vendor=CASE WHEN ?<>'' THEN ? ELSE vendor END, random=?,
				mdns=CASE WHEN ?<>'' THEN ? ELSE mdns END, netbios=CASE WHEN ?<>'' THEN ? ELSE netbios END, dns=CASE WHEN ?<>'' THEN ? ELSE dns END,
				last_seen=?, last_scan=?, rtt_ms=?, via=? WHERE mac=?`,
				d.IP, d.Vendor, d.Vendor, d.Random, d.Names.MDNS, d.Names.MDNS, d.Names.NetBIOS, d.Names.NetBIOS, d.Names.DNS, d.Names.DNS,
				now.UnixMilli(), seq, d.RTTMs, string(via), mac); err != nil {
				return err
			}
		}
		sawIP(ctx, s.DB, mac, d.IP, now)
	}
	if baseline {
		kvPut(ctx, s.DB, kvBaseline, true)
		s.Review.Added(ctx, "device", "baseline", fmt.Sprintf("%d devices on your network", len(res.Devices)),
			"First network sweep: everything found is marked as known. From now on, a new device alerts once.", nil)
		s.Audit.Record(ctx, "system", "network.baseline", "network", fmt.Sprintf("Network baseline: %d known devices", len(res.Devices)), nil)
	}
	if subnets.known != nil {
		if err := s.saveSubnets(ctx, subnets.known, present, seq, now); err != nil {
			return err
		}
	}
	if len(found) > 0 {
		s.subnetsAdded(ctx, found, cfg)
	}
	for _, d := range fresh {
		s.unknownAppeared(ctx, d, cfg)
	}
	if frozen, ok := s.holdUnswept(ctx, seq, res); ok {
		if err := s.presence(ctx, seq, cfg, frozen); err != nil {
			s.logf("network: presence", "err", err)
		}
	}

	s.mu.Lock()
	s.status.recordScan(res, seq)
	last := s.status.Last
	s.mu.Unlock()
	kvPut(ctx, s.DB, kvLast, last)
	s.Hub.Publish("scanner", map[string]any{"lastScan": last})
	s.Hub.Publish("device", map[string]any{"scan": seq, "new": len(fresh)})
	return nil
}

func insertDevice(ctx context.Context, db execer, d agentproto.ScanDevice, known int, notes string, seq int64, now time.Time) error {
	via, _ := json.Marshal(nonNil(d.Via))
	_, err := db.ExecContext(ctx, `INSERT INTO devices(mac,ip,vendor,random,mdns,netbios,dns,notes,known,first_seen,last_seen,last_scan,rtt_ms,via)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, normMAC(d.MAC), d.IP, d.Vendor, d.Random, d.Names.MDNS, d.Names.NetBIOS, d.Names.DNS, notes, known,
		now.UnixMilli(), now.UnixMilli(), seq, d.RTTMs, string(via))
	return err
}

func sawIP(ctx context.Context, db execer, mac, ip string, now time.Time) {
	if ip != "" {
		db.ExecContext(ctx, `INSERT INTO device_ips(mac,ip,first_seen,last_seen) VALUES(?,?,?,?)
			ON CONFLICT(mac,ip) DO UPDATE SET last_seen=excluded.last_seen`, mac, ip, now.UnixMilli(), now.UnixMilli())
	}
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// unknownAppeared alerts once per MAC and asks "Is this yours?" in the review.
func (s *Service) unknownAppeared(ctx context.Context, d Device, cfg settings.Network) {
	label := deviceLabel(d)
	s.Review.NeedsApproval(ctx, "device", d.MAC, fmt.Sprintf("Is this yours? %s", label),
		fmt.Sprintf("It showed up on the network with IP %s (%s). Approve it if you recognise it; otherwise it stays marked as unknown.", d.IP, vendorWord(d)),
		review.NewAction("device", map[string]string{"mac": d.MAC}))
	if !cfg.AlertUnknown || d.Muted || (d.Random && !cfg.AlertRandom) {
		return
	}
	n := notify.Notification{
		Kind:     "unknown_device",
		Title:    "Unknown device on the network",
		Message:  fmt.Sprintf("%s · %s · %s", label, d.IP, vendorWord(d)),
		Severity: notify.SeverityWarning,
		Tags:     []string{"warning", "satellite"},
		At:       s.now(),
		Event:    "device.unknown",
	}
	if base := s.publicURL(); base != "" {
		n.Click = base + "/#/network/" + d.MAC
	}
	if d.Random {
		// Phones change MAC per network: likely a visitor's phone, not an intruder.
		n.Priority = 2
		n.Message = fmt.Sprintf("%s · random MAC (probably a phone)", n.Message)
	}
	n.Webhook = s.webhookEvent(d)
	s.Notify.Send(n)
	s.DB.ExecContext(ctx, `UPDATE devices SET alerted_at=? WHERE mac=?`, s.now().UnixMilli(), d.MAC)
	s.Audit.Record(ctx, "system", "device.unknown", "device:"+d.MAC, fmt.Sprintf("Unknown device alert: %s", label), nil)
}

func (s *Service) publicURL() string {
	if s.PublicURL == nil {
		return ""
	}
	return strings.TrimRight(s.PublicURL(), "/")
}

// webhookEvent follows the agent payload style (version, event, untrusted, links).
func (s *Service) webhookEvent(d Device) *notify.WebhookEvent {
	base := s.publicURL()
	b, _ := json.Marshal(map[string]any{
		"version": 1, "event": "device.unknown", "at": s.now(),
		"device":    d,
		"summary":   "Unknown device: " + deviceLabel(d),
		"untrusted": []string{"device.hostname", "device.names", "device.vendor"},
		"links": map[string]string{
			"device": base + "/api/v1/devices/" + d.MAC,
			"ui":     base + "/#/network/" + d.MAC,
		},
	})
	return &notify.WebhookEvent{ID: "device-unknown-" + d.MAC, Body: b}
}

func deviceLabel(d Device) string {
	switch {
	case d.Name != "":
		return d.Name
	case d.Hostname != "":
		return d.Hostname
	}
	return d.MAC
}

func vendorWord(d Device) string {
	if d.Random {
		return "random MAC"
	}
	if d.Vendor != "" {
		return d.Vendor
	}
	return "unknown vendor"
}

func normMAC(m string) string {
	m = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(m), "-", ":"))
	if len(m) != 17 {
		return ""
	}
	return m
}

// --- queries ---

const devCols = `mac,ip,vendor,random,mdns,netbios,dns,name,notes,grp,known,muted,watch,away_since,first_seen,last_seen,last_scan,rtt_ms,via`

func (s *Service) scanDevice(row interface{ Scan(...any) error }, seq int64, now time.Time) (Device, error) {
	var d Device
	var first, last, lastScan int64
	var rtt sql.NullFloat64
	var via string
	var away sql.NullInt64
	if err := row.Scan(&d.MAC, &d.IP, &d.Vendor, &d.Random, &d.Names.MDNS, &d.Names.NetBIOS, &d.Names.DNS, &d.Name, &d.Notes, &d.Group,
		&d.Known, &d.Muted, &d.Watch, &away, &first, &last, &lastScan, &rtt, &via); err != nil {
		return d, err
	}
	if away.Valid {
		t := time.UnixMilli(away.Int64).UTC()
		d.AwaySince = &t
	}
	d.FirstSeen, d.LastSeen = time.UnixMilli(first).UTC(), time.UnixMilli(last).UTC()
	if rtt.Valid {
		v := rtt.Float64
		d.RTTMs = &v
	}
	json.Unmarshal([]byte(via), &d.Via)
	d.Via = nonNil(d.Via)
	d.Hostname = firstNonEmpty(d.Names.MDNS, d.Names.NetBIOS, d.Names.DNS)
	// Seen in the last two sweeps, and those sweeps are recent: if the scanner
	// stops, devices go offline instead of looking online forever.
	interval := time.Duration(s.Settings.Get().Network.Interval) * time.Second
	d.Online = seq > 0 && lastScan >= seq-1 && now.Sub(d.LastSeen) <= 2*interval+2*time.Minute
	d.New = now.Sub(d.FirstSeen) < newWindow
	d.IPs = []IPSeen{}
	return d, nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func (s *Service) seq(ctx context.Context) int64 {
	var seq int64
	kvGet(ctx, s.DB, kvSeq, &seq)
	return seq
}

func (s *Service) ips(ctx context.Context) map[string][]IPSeen {
	out := map[string][]IPSeen{}
	rows, err := s.DB.QueryContext(ctx, `SELECT mac,ip,first_seen,last_seen FROM device_ips ORDER BY last_seen DESC`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var mac string
		var x IPSeen
		var f, l int64
		if rows.Scan(&mac, &x.IP, &f, &l) == nil {
			x.FirstSeen, x.LastSeen = time.UnixMilli(f).UTC(), time.UnixMilli(l).UTC()
			out[mac] = append(out[mac], x)
		}
	}
	return out
}

// Devices lists by filter (all, unknown, new, online, random) and a free-text q.
func (s *Service) Devices(ctx context.Context, filter, q string) ([]Device, error) {
	seq, now, ips := s.seq(ctx), s.now(), s.ips(ctx) // before the rows: they need a connection too
	rows, err := s.DB.QueryContext(ctx, `SELECT `+devCols+` FROM devices`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	q = strings.ToLower(strings.TrimSpace(q))
	out := []Device{}
	for rows.Next() {
		d, err := s.scanDevice(rows, seq, now)
		if err != nil {
			return nil, err
		}
		if ip := ips[d.MAC]; ip != nil {
			d.IPs = ip
		}
		switch filter {
		case "unknown":
			if d.Known {
				continue
			}
		case "new":
			if !d.New {
				continue
			}
		case "online":
			if !d.Online {
				continue
			}
		case "random":
			if !d.Random {
				continue
			}
		}
		if q != "" && !strings.Contains(strings.ToLower(strings.Join([]string{d.MAC, d.IP, d.Name, d.Hostname, d.Vendor, d.Group, d.Notes}, " ")), q) {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Known != out[j].Known {
			return !out[i].Known // unknown first
		}
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		return ipLess(out[i].IP, out[j].IP)
	})
	return out, rows.Err()
}

func ipLess(a, b string) bool {
	x, e1 := netip.ParseAddr(a)
	y, e2 := netip.ParseAddr(b)
	if e1 != nil || e2 != nil {
		return a < b
	}
	return x.Less(y)
}

func (s *Service) Device(ctx context.Context, mac string) (Device, bool) {
	mac = normMAC(mac)
	seq := s.seq(ctx) // before the row, which holds its connection until it is scanned
	d, err := s.scanDevice(s.DB.QueryRowContext(ctx, `SELECT `+devCols+` FROM devices WHERE mac=?`, mac), seq, s.now())
	if err != nil {
		return Device{}, false
	}
	if ip := s.ips(ctx)[mac]; ip != nil {
		d.IPs = ip
	}
	return d, true
}

// Patch is what a person may change.
type Patch struct {
	Name  *string `json:"name"`
	Notes *string `json:"notes"`
	Group *string `json:"group"`
	Known *bool   `json:"known"`
	Muted *bool   `json:"muted"`
	Watch *bool   `json:"watch"`
}

var ErrNotFound = errors.New("That device does not exist") // capital: the catalogue translates it by this text

type snapshot struct {
	MAC                string
	Row                map[string]any
	IPs                []IPSeen
	Name, Notes, Group string
	Known, Muted       bool
	Watch              bool
	Deleted            bool
}

func (s *Service) Patch(ctx context.Context, mac string, p Patch, actor string) (Device, error) {
	prev, ok := s.Device(ctx, mac)
	if !ok {
		return Device{}, ErrNotFound
	}
	set := []string{}
	args := []any{}
	add := func(col string, v any) { set = append(set, col+"=?"); args = append(args, v) }
	if p.Name != nil {
		add("name", strings.TrimSpace(*p.Name))
	}
	if p.Notes != nil {
		add("notes", *p.Notes)
	}
	if p.Group != nil {
		add("grp", strings.TrimSpace(*p.Group))
	}
	if p.Known != nil {
		add("known", *p.Known)
	}
	if p.Muted != nil {
		add("muted", *p.Muted)
	}
	if p.Watch != nil {
		add("watch", *p.Watch)
		if *p.Watch && !prev.Watch {
			// Watching a device that is already gone: its return is news, an
			// alert about an absence the person can see is not.
			add("away_alerted", prev.AwaySince != nil)
		}
	}
	if len(set) == 0 {
		return prev, nil
	}
	args = append(args, prev.MAC)
	if _, err := s.DB.ExecContext(ctx, `UPDATE devices SET `+strings.Join(set, ",")+` WHERE mac=?`, args...); err != nil {
		return Device{}, err
	}
	if p.Known != nil && *p.Known {
		// Marked as known here: the open "Is this yours?" is answered too.
		s.DB.ExecContext(ctx, `UPDATE review_items SET state='approved', decided_at=?, decided_by=? WHERE kind='approval' AND resource='device' AND resource_id=? AND state='open' AND NOT `+review.Claimed,
			s.now().UnixMilli(), actor, prev.MAC)
		s.Hub.Publish("review", map[string]any{"device": prev.MAC})
	}
	s.Audit.Record(ctx, actor, "device.update", "device:"+prev.MAC, fmt.Sprintf("Edited the device '%s'", deviceLabel(prev)),
		audit.NewUndo("device.restore", snapshot{MAC: prev.MAC, Name: prev.Name, Notes: prev.Notes, Group: prev.Group, Known: prev.Known, Muted: prev.Muted, Watch: prev.Watch}))
	s.Hub.Publish("device", map[string]any{"mac": prev.MAC})
	d, _ := s.Device(ctx, prev.MAC)
	return d, nil
}

// Delete forgets a device and its IP history. If it comes back it is new
// (and unknown) again.
func (s *Service) Delete(ctx context.Context, mac, actor string) error {
	prev, ok := s.Device(ctx, mac)
	if !ok {
		return ErrNotFound
	}
	var away sql.NullInt64
	var alerted bool
	if err := s.DB.QueryRowContext(ctx, `SELECT away_since,away_alerted FROM devices WHERE mac=?`, prev.MAC).Scan(&away, &alerted); err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM devices WHERE mac=?`, prev.MAC); err != nil {
		return err
	}
	s.DB.ExecContext(ctx, `DELETE FROM device_ips WHERE mac=?`, prev.MAC)
	var lastScan int64
	if prev.Online {
		lastScan = s.seq(ctx)
	}
	row := map[string]any{"ip": prev.IP, "vendor": prev.Vendor, "random": prev.Random, "mdns": prev.Names.MDNS, "netbios": prev.Names.NetBIOS,
		"dns": prev.Names.DNS, "first": prev.FirstSeen.UnixMilli(), "last": prev.LastSeen.UnixMilli(), "lastScan": lastScan, "awaySince": away.Int64, "awayAlerted": alerted}
	s.Audit.Record(ctx, actor, "device.delete", "device:"+prev.MAC, fmt.Sprintf("Forgot the device '%s'", deviceLabel(prev)),
		audit.NewUndo("device.restore", snapshot{MAC: prev.MAC, Row: row, IPs: prev.IPs, Name: prev.Name, Notes: prev.Notes, Group: prev.Group,
			Known: prev.Known, Muted: prev.Muted, Watch: prev.Watch, Deleted: true}))
	s.Hub.Publish("device", map[string]any{"mac": prev.MAC, "deleted": true})
	return nil
}

func (s *Service) restore(ctx context.Context, d snapshot) error {
	if d.Deleted {
		r := d.Row
		num := func(k string) int64 { f, _ := r[k].(float64); return int64(f) }
		str := func(k string) string { v, _ := r[k].(string); return v }
		rnd, _ := r["random"].(bool)
		alerted, _ := r["awayAlerted"].(bool)
		if _, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO devices(mac,ip,vendor,random,mdns,netbios,dns,first_seen,last_seen,last_scan,alerted_at,away_since,away_alerted)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,nullif(?,0),?)`, d.MAC, str("ip"), str("vendor"), rnd, str("mdns"), str("netbios"), str("dns"),
			num("first"), num("last"), num("lastScan"), s.now().UnixMilli(), num("awaySince"), alerted); err != nil {
			return err
		}
		for _, ip := range d.IPs {
			s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO device_ips(mac,ip,first_seen,last_seen) VALUES(?,?,?,?)`, d.MAC, ip.IP, ip.FirstSeen.UnixMilli(), ip.LastSeen.UnixMilli())
		}
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE devices SET name=?, notes=?, grp=?, known=?, muted=?, watch=? WHERE mac=?`, d.Name, d.Notes, d.Group, d.Known, d.Muted, d.Watch, d.MAC)
	s.Hub.Publish("device", map[string]any{"mac": d.MAC})
	return err
}

// Widget is the Inicio summary.
type Widget struct {
	Total   int      `json:"total"`
	Online  int      `json:"online"`
	Unknown int      `json:"unknown"`
	New     []Device `json:"new"`
}

func (s *Service) Widget(ctx context.Context) (Widget, error) {
	all, err := s.Devices(ctx, "all", "")
	if err != nil {
		return Widget{}, err
	}
	w := Widget{Total: len(all), New: []Device{}}
	for _, d := range all {
		if d.Online {
			w.Online++
		}
		if !d.Known {
			w.Unknown++
		}
		if d.New {
			w.New = append(w.New, d)
		}
	}
	sort.Slice(w.New, func(i, j int) bool { return w.New[i].FirstSeen.After(w.New[j].FirstSeen) })
	if len(w.New) > 5 {
		w.New = w.New[:5]
	}
	return w, nil
}
