package httpapi

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/search"
	"github.com/farravid/farranest/internal/updates"
	"github.com/farravid/farranest/internal/uptime"
)

type serviceRow struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Group       string `json:"group"`
	Icon        string `json:"icon"`
	Description string `json:"description"`
	Source      string `json:"source"`
	SourceRef   string `json:"sourceRef"`
	MonitorID   *int64 `json:"monitorId"`
	Order       int    `json:"order"`
	CreatedAt   int64  `json:"createdAt"`
	// Archived services (phase 8) are kept but left out of Inicio.
	Archived bool `json:"archived"`
	// ArchivedMonitors are the monitors archiving this service archived; unarchive restores them.
	ArchivedMonitors []int64 `json:"-"`
	// KeptMonitors, only in the answer of archiving, names the monitors that go
	// on checking because the configuration file manages them.
	KeptMonitors []string `json:"keptMonitors,omitempty"`
	// LoginSet is what a person says about its sign-in: a provider, "none", or
	// "" to go by the farranest.login label and the proxy.
	LoginSet string `json:"loginSet"`
}

type serviceView struct {
	serviceRow
	GroupKey  string        `json:"groupKey"`
	Status    uptime.Status `json:"status"`
	Uptime24h *float64      `json:"uptime24h"`
	Latency   []float64     `json:"latency"`
	// Update is the pending version for its container (phase 5), or null.
	Update map[string]string `json:"update"`
	// Usage is what its containers use now, or null when it has none.
	Usage *serviceUsage `json:"usage"`
	// Login is the sign-in the proxy or the app asks for, or null.
	Login *discovery.Login `json:"login"`
	// Image is the address of the image a person gave it, if any.
	Image string `json:"image,omitempty"`
}

// serviceUsage adds up a card's containers: its own and the helpers of its
// compose project that have no card (database, cache, workers).
type serviceUsage struct {
	CPUPct     *float64 `json:"cpuPct"`
	MemBytes   *uint64  `json:"memBytes"`
	Containers []string `json:"containers"`
}

const serviceCols = `id,name,url,grp,icon,description,source,source_ref,monitor_id,ord,created_at,archived_at,archived_monitors,login`

func scanService(row interface{ Scan(...any) error }) (serviceRow, error) {
	var s serviceRow
	var mid, archived sql.NullInt64
	var archivedMons string
	err := row.Scan(&s.ID, &s.Name, &s.URL, &s.Group, &s.Icon, &s.Description, &s.Source, &s.SourceRef, &mid, &s.Order, &s.CreatedAt, &archived, &archivedMons, &s.LoginSet)
	if mid.Valid {
		v := mid.Int64
		s.MonitorID = &v
	}
	s.Archived = archived.Valid
	json.Unmarshal([]byte(archivedMons), &s.ArchivedMonitors)
	return s, err
}

func (s *Server) loadService(ctx context.Context, id int64) (serviceRow, error) {
	return scanService(s.Store.DB.QueryRowContext(ctx, `SELECT `+serviceCols+` FROM services WHERE id=?`, id))
}

func (s *Server) saveService(ctx context.Context, row *serviceRow) (int64, error) {
	if row.CreatedAt == 0 {
		row.CreatedAt = time.Now().UnixMilli()
	}
	if row.ID == 0 && row.Order == 0 {
		s.Store.DB.QueryRowContext(ctx, `SELECT coalesce(max(ord),0)+1 FROM services`).Scan(&row.Order)
	}
	var archived any
	if row.Archived {
		archived = time.Now().UnixMilli()
	}
	mons, _ := json.Marshal(row.ArchivedMonitors)
	if row.ArchivedMonitors == nil {
		mons = []byte("[]")
	}
	args := []any{row.Name, row.URL, row.Group, row.Icon, row.Description, row.Source, row.SourceRef, row.MonitorID, row.Order, row.CreatedAt, archived, string(mons), row.LoginSet}
	if row.ID != 0 {
		_, err := s.Store.DB.ExecContext(ctx, `INSERT INTO services(id,`+strings.TrimPrefix(serviceCols, "id,")+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET name=excluded.name,url=excluded.url,grp=excluded.grp,icon=excluded.icon,description=excluded.description,
			source=excluded.source,source_ref=excluded.source_ref,monitor_id=excluded.monitor_id,ord=excluded.ord,login=excluded.login,
			archived_at=CASE WHEN excluded.archived_at IS NULL THEN NULL ELSE coalesce(services.archived_at, excluded.archived_at) END,
			archived_monitors=CASE WHEN excluded.archived_at IS NULL THEN '[]'
				WHEN excluded.archived_monitors='[]' THEN services.archived_monitors ELSE excluded.archived_monitors END`, append([]any{row.ID}, args...)...)
		return row.ID, err
	}
	res, err := s.Store.DB.ExecContext(ctx, `INSERT INTO services(`+strings.TrimPrefix(serviceCols, "id,")+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, args...)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err == nil {
		// Here and not when a card is deleted, so undoing that finds its monitors
		// and its hands off mark.
		s.untie(ctx, id)
		s.Store.DB.ExecContext(ctx, `DELETE FROM hands_off WHERE kind='service' AND ref=?`, strconv.FormatInt(id, 10))
	}
	return id, err
}

// serviceViews lists Inicio's services; archived ones only with archived.
func (s *Server) serviceViews(ctx context.Context, archived bool) ([]serviceView, error) {
	where := ` WHERE archived_at IS NULL`
	if archived {
		where = ""
	}
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT `+serviceCols+` FROM services`+where+` ORDER BY ord, name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	var list []serviceRow
	for rows.Next() {
		r, err := scanService(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, r)
	}
	rows.Close()
	images, err := s.imageHashes(ctx)
	if err != nil {
		return nil, err
	}
	mons := map[int64]uptime.View{}
	for _, v := range s.Engine.Views() {
		mons[v.ID] = v
	}
	var pending map[int64]map[string]string
	if s.Updates != nil {
		only := map[int64]updates.ContainerRef{}
		for _, r := range list {
			if r.Source == "docker" && s.hubCard(r.Source, r.SourceRef) && s.Fleet != nil {
				only[r.ID] = updates.ContainerRef{MachineID: s.Fleet.LocalID(), Name: s.Discovery.HubContainer().Name}
			}
		}
		pending = s.Updates.ByService(ctx, only)
	}
	var usage map[int64]*serviceUsage
	var labels map[int64]string
	var hubLabel string
	if s.Fleet != nil {
		cs := s.Fleet.Containers(0)
		usage, labels = usageByService(s.tieCards(cs, list)), labelLogins(cs, s.ownApp(ctx))
		if s.Discovery != nil {
			hubLabel = s.hubLogin(cs)
		}
	}
	login := func(string) *discovery.Login { return nil }
	if s.Discovery != nil {
		login = s.Discovery.Logins()
	}
	var monitored []int64
	for _, r := range list {
		if r.MonitorID != nil {
			monitored = append(monitored, *r.MonitorID)
		}
	}
	latencies := s.Engine.Latencies(ctx, monitored, 30)
	out := make([]serviceView, 0, len(list))
	for _, r := range list {
		v := serviceView{serviceRow: r, GroupKey: r.Group, Status: uptime.StatusUnknown, Latency: []float64{}, Update: pending[r.ID], Usage: usage[r.ID]}
		if h := images[r.ID]; h != "" {
			v.Image = imageAddress(r.ID, h)
		}
		label := labels[r.ID]
		if s.hubCard(r.Source, r.SourceRef) {
			label = cmp.Or(label, hubLabel)
		}
		v.Login = loginOf(r.LoginSet, label, login(r.URL))
		if r.MonitorID != nil {
			if m, ok := mons[*r.MonitorID]; ok {
				v.Status, v.Uptime24h = m.Status, m.Uptime24h
				if l := latencies[m.ID]; l != nil {
					v.Latency = l
				}
			} else {
				v.MonitorID = nil
			}
		}
		if v.MonitorID == nil && s.hubCard(r.Source, r.SourceRef) {
			// Nothing checks the hub from outside, but it is answering this request.
			v.Status = uptime.StatusUp
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) servicesList(w http.ResponseWriter, r *http.Request, c *req) {
	q := r.URL.Query()
	only := q.Get("state") == "archived"
	out, err := s.serviceViews(r.Context(), only || q.Get("archived") == "1")
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	out = slices.DeleteFunc(out, func(v serviceView) bool {
		return only && !v.Archived || !search.Matches(q.Get("q"), v.Name, v.URL, v.Group)
	})
	// Farranest's own group names (catalog.Groups) read in the person's
	// language; groupKey keeps the stored one, to group by.
	l10n.Keys(r, "group")
	writeJSON(w, 200, out)
}

// monitorFor creates the HTTP check that goes with a new service.
func (s *Server) monitorFor(ctx context.Context, name, rawURL string, serviceID int64) (*int64, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, nil
	}
	sid := serviceID
	v, err := s.Engine.Create(ctx, uptime.Config{Name: name, Type: "http", Target: rawURL, ExpectedStatus: appAnswers, Notify: true, ServiceID: &sid})
	if err != nil {
		return nil, err
	}
	return &v.ID, nil
}

type serviceInput struct {
	Name          *string `json:"name"`
	URL           *string `json:"url"`
	Group         *string `json:"group"`
	Icon          *string `json:"icon"`
	Description   *string `json:"description"`
	MonitorID     *int64  `json:"monitorId"`
	Order         *int    `json:"order"`
	LoginSet      *string `json:"loginSet"`
	CreateMonitor bool    `json:"createMonitor"`
}

func (in serviceInput) apply(row *serviceRow) {
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	set(&row.Name, in.Name)
	set(&row.URL, in.URL)
	set(&row.Group, in.Group)
	set(&row.Icon, in.Icon)
	set(&row.Description, in.Description)
	if in.LoginSet != nil {
		row.LoginSet = loginName(*in.LoginSet)
	}
	if in.Order != nil {
		row.Order = *in.Order
	}
	if in.MonitorID != nil {
		if *in.MonitorID == 0 {
			row.MonitorID = nil
		} else {
			v := *in.MonitorID
			row.MonitorID = &v
		}
	}
}

// validURL: an address a card can open. Cards from before this rule may have
// none, so an edit may leave it empty (see servicesUpdate); a new one may not.
func validURL(u string) bool {
	p, err := url.Parse(u)
	return err == nil && (p.Scheme == "http" || p.Scheme == "https") && p.Host != ""
}

func (s *Server) servicesCreate(w http.ResponseWriter, r *http.Request, c *req) {
	var in serviceInput
	if !decode(w, r, &in) {
		return
	}
	row := serviceRow{Source: "manual"}
	in.apply(&row)
	if row.Name == "" {
		writeErr(w, 400, "name_required", "Enter a name")
		return
	}
	if !validURL(row.URL) {
		writeErr(w, 400, "invalid_url", "The address must start with http:// or https://")
		return
	}
	if utf8.RuneCountInString(row.LoginSet) > maxLogin {
		writeErr(w, 400, "invalid_login", "The name of the sign-in service can have up to 40 characters")
		return
	}
	if row.Icon == "" {
		row.Icon = strings.ToLower(strings.ReplaceAll(row.Name, " ", "-"))
	}
	ctx := r.Context()
	id, err := s.saveService(ctx, &row)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	row.ID = id
	var created *int64 // a monitor it was given was there before, and stays
	if in.CreateMonitor && row.MonitorID == nil && row.URL != "" {
		if mid, err := s.monitorFor(ctx, row.Name, row.URL, id); err == nil && mid != nil {
			row.MonitorID, created = mid, mid
			s.saveService(ctx, &row)
		}
	}
	s.Audit.Record(ctx, c.actor(), "service.create", fmt.Sprintf("service:%d", id), fmt.Sprintf("Service “%s” added", row.Name),
		audit.NewUndo("service.remove", map[string]any{"id": id, "monitorId": created}))
	s.Hub.Publish("services", map[string]int64{"id": id})
	writeJSON(w, 201, row)
}

// loginUndo is what the card said about its sign-in. createdAt tells the card
// from a later one with the same id.
type loginUndo struct {
	ID        int64  `json:"id"`
	CreatedAt int64  `json:"createdAt"`
	LoginSet  string `json:"loginSet"`
}

func (s *Server) servicesPatch(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "bad_id", "")
		return
	}
	ctx := r.Context()
	prev, err := s.loadService(ctx, id)
	if err != nil {
		writeErr(w, 404, "not_found", "That service no longer exists")
		return
	}
	var in serviceInput
	if !decode(w, r, &in) {
		return
	}
	row := prev
	in.apply(&row)
	if row.Name == "" || (row.URL != "" && !validURL(row.URL)) {
		writeErr(w, 400, "invalid", "Check the name and the address")
		return
	}
	if utf8.RuneCountInString(row.LoginSet) > maxLogin {
		writeErr(w, 400, "invalid_login", "The name of the sign-in service can have up to 40 characters")
		return
	}
	before := serviceSnap{Service: prev}
	if in.CreateMonitor && row.MonitorID == nil && row.URL != "" {
		before.Created, _ = s.monitorFor(ctx, row.Name, row.URL, id)
		row.MonitorID = before.Created
	}
	action, undo, rest := "service.update", audit.NewUndo("service.restore", before), row
	rest.LoginSet = prev.LoginSet
	if row.LoginSet != prev.LoginSet && reflect.DeepEqual(rest, prev) {
		// The padlock is only information: the card goes on following its route
		// and its container (serviceEditedByPerson).
		action = "service.login"
		undo = audit.NewUndo("service.login", loginUndo{id, prev.CreatedAt, prev.LoginSet})
	}
	if _, err := s.saveService(ctx, &row); err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(ctx, c.actor(), action, fmt.Sprintf("service:%d", id), fmt.Sprintf("Service “%s” edited", row.Name), undo)
	s.Hub.Publish("services", map[string]int64{"id": id})
	writeJSON(w, 200, row)
}

type monitorSnap struct {
	Config uptime.Config `json:"config"`
	Token  string        `json:"token"`
	Card   *cardMove     `json:"card,omitempty"`
	// Created is when, for one that was deleted (Engine.Restore).
	Created int64 `json:"created,omitempty"`
	// UsedBy are the services that had it when it was deleted.
	UsedBy []usedBy `json:"usedBy,omitempty"`
	// Dependents stopped depending on it when it was deleted.
	Dependents []uptime.Dependent `json:"dependents,omitempty"`
}

type usedBy struct {
	ID        int64 `json:"id"`
	CreatedAt int64 `json:"createdAt"` // SQLite gives the number of a deleted service to the next one
}

// deletedMonitor is how a monitor is, taken before deleting it, to put it back.
func (s *Server) deletedMonitor(ctx context.Context, id int64) (*monitorSnap, bool) {
	cfg, token, ok := s.Engine.Snapshot(id)
	if !ok {
		return nil, false
	}
	snap := &monitorSnap{Config: cfg, Token: token, Created: s.Engine.CreatedAt(ctx, id)}
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT id, created_at FROM services WHERE monitor_id=?`, id)
	if err != nil {
		s.Log.Warn("reading the services of a monitor that is deleted", "err", err)
		return snap, true
	}
	defer rows.Close()
	for rows.Next() {
		var u usedBy
		if rows.Scan(&u.ID, &u.CreatedAt) == nil {
			snap.UsedBy = append(snap.UsedBy, u)
		}
	}
	return snap, true
}

// giveBack gives a restored monitor to the services that had it and have no other now.
func (s *Server) giveBack(ctx context.Context, d monitorSnap) {
	for _, u := range d.UsedBy {
		s.Store.DB.ExecContext(ctx, `UPDATE services SET monitor_id=? WHERE id=? AND created_at=? AND monitor_id IS NULL`, d.Config.ID, u.ID, u.CreatedAt)
	}
}

// cardMove: the change also took the monitor's card from one main monitor to another.
type cardMove struct {
	From *int64 `json:"from"` // the main monitor the card has now
	To   *int64 `json:"to"`   // the one it goes back to
}

// serviceSnap is how a card was: its monitor and its image when they were deleted with
// it, and the monitor the change created, which goes when the card is put back.
type serviceSnap struct {
	Service serviceRow    `json:"service"`
	Monitor *monitorSnap  `json:"monitor,omitempty"`
	Created *int64        `json:"created,omitempty"`
	Image   *serviceImage `json:"image,omitempty"`
}

func (s *Server) servicesDelete(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "bad_id", "")
		return
	}
	ctx := r.Context()
	prev, err := s.loadService(ctx, id)
	if err != nil {
		writeErr(w, 404, "not_found", "That service no longer exists")
		return
	}
	undo := serviceSnap{Service: prev, Image: s.serviceImageOf(ctx, id)}
	var own *monitorSnap
	// The check created for this service goes with it, unless the
	// configuration file asks for it.
	if prev.MonitorID != nil && !s.Engine.Managed(*prev.MonitorID) {
		if snap, ok := s.deletedMonitor(ctx, *prev.MonitorID); ok && snap.Config.ServiceID != nil && *snap.Config.ServiceID == id {
			own = snap
		}
	}
	if _, err := s.Store.DB.ExecContext(ctx, `DELETE FROM services WHERE id=?`, id); err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	if own != nil {
		if err := s.Engine.Delete(ctx, own.Config.ID); err != nil {
			s.Log.Error("deleting the monitor of a removed service", "monitor", own.Config.ID, "err", err)
		} else {
			undo.Monitor = own
		}
	}
	if prev.Source != "manual" {
		s.Store.DB.ExecContext(ctx, `UPDATE discovered SET state='dismissed' WHERE source=? AND source_ref=?`, prev.Source, prev.SourceRef)
	}
	s.Audit.Record(ctx, c.actor(), "service.delete", fmt.Sprintf("service:%d", id), fmt.Sprintf("Service “%s” removed", prev.Name), audit.NewUndo("service.restore", undo))
	s.Hub.Publish("services", map[string]int64{"id": id})
	w.WriteHeader(204)
}

func (s *Server) discoveredList(w http.ResponseWriter, r *http.Request, c *req) {
	out, err := discovery.List(r.Context(), s.Store.DB)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	q := r.URL.Query().Get("q")
	writeJSON(w, 200, slices.DeleteFunc(out, func(d discovery.Discovered) bool { return !search.Matches(q, d.Name, d.URL) }))
}

func (s *Server) discoveredByID(ctx context.Context, id int64) (discovery.Discovered, string, error) {
	var d discovery.Discovered
	var state, ports string
	var first int64
	err := s.Store.DB.QueryRowContext(ctx, `SELECT id,name,url,grp,icon,source,source_ref,image,ports,first_seen,state,check_url,no_check,protected,unit,container FROM discovered WHERE id=?`, id).
		Scan(&d.ID, &d.Name, &d.URL, &d.Group, &d.Icon, &d.Source, &d.SourceRef, &d.Image, &ports, &first, &state, &d.CheckURL, &d.NoCheck, &d.Protected, &d.Unit, &d.Container)
	json.Unmarshal([]byte(ports), &d.Ports)
	d.FirstSeen = time.UnixMilli(first)
	return d, state, err
}

func (s *Server) discoveredAccept(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "bad_id", "")
		return
	}
	var body struct {
		CreateMonitor bool `json:"createMonitor"`
	}
	if !decode(w, r, &body) {
		return
	}
	ctx := r.Context()
	d, state, err := s.discoveredByID(ctx, id)
	if err != nil || state != "pending" {
		writeErr(w, 404, "not_found", "It is no longer in the discovered tray")
		return
	}
	row, created, err := s.acceptDiscovered(ctx, id, d, body.CreateMonitor)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(ctx, c.actor(), "discovered.accept", fmt.Sprintf("service:%d", row.ID), fmt.Sprintf("“%s” added from discovered", d.Name),
		audit.NewUndo("discovered.revert", map[string]any{"discoveredId": id, "serviceId": row.ID, "monitorIds": created}))
	writeJSON(w, 201, row)
}

// acceptDiscovered turns a candidate into a service (and its monitors).
func (s *Server) acceptDiscovered(ctx context.Context, id int64, d discovery.Discovered, createMonitor bool) (serviceRow, []int64, error) {
	row := serviceRow{Name: d.Name, URL: d.URL, Group: d.Group, Icon: d.Icon, Source: d.Source, SourceRef: d.SourceRef}
	sid, err := s.saveService(ctx, &row)
	if err != nil {
		return row, nil, err
	}
	row.ID = sid
	var created []int64
	if createMonitor {
		var main int64
		created, main = s.monitorsForDiscovered(ctx, d, sid)
		if main != 0 {
			row.MonitorID = &main
			s.saveService(ctx, &row)
		}
	}
	s.Store.DB.ExecContext(ctx, `UPDATE discovered SET state='accepted' WHERE id=?`, id)
	s.Hub.Publish("services", map[string]int64{"id": sid})
	s.Hub.Publish("discovered", map[string]int64{"id": id})
	return row, created, nil
}

type autoItem struct {
	Ref          string  `json:"ref"`
	DiscoveredID int64   `json:"discoveredId"`
	ServiceID    int64   `json:"serviceId"`
	MonitorIDs   []int64 `json:"monitorIds"`
}

// AutoIncorporate applies the principle "Farranest configures itself" to what
// discovery found: every pending candidate becomes a service with its
// monitors, and one review item summarises the pass (undo removes them and
// remembers the decision).
func (s *Server) AutoIncorporate(ctx context.Context) {
	list, err := discovery.List(ctx, s.Store.DB)
	if err != nil || len(list) == 0 {
		return
	}
	var items []autoItem
	var names []string
	for _, d := range list {
		if s.waitsForFleet(d) {
			continue
		}
		ref := d.Source + ":" + d.SourceRef
		if review.Ignored(ctx, s.Store.DB, "service", ref) {
			s.Store.DB.ExecContext(ctx, `UPDATE discovered SET state='dismissed' WHERE id=?`, d.ID)
			continue
		}
		actor, pid := "system", int64(0)
		if s.Pilot != nil {
			params, _ := json.Marshal(map[string]int64{"discoveredId": d.ID})
			title := "Add “%s” to Overview with its monitor"
			if s.hubCard(d.Source, d.SourceRef) {
				title = "Add “%s” to Overview"
			}
			dec := s.Pilot.Decide(ctx, pilotgate.Request{Action: pilotgate.ServicesAccept, Target: fmt.Sprintf("discovered:%d", d.ID),
				Title:  fmt.Sprintf(title, d.Name),
				Reason: fmt.Sprintf("Detected by %s (%s). %s.", d.Source, d.SourceRef, s.incorporateSummary(d)),
				Source: "rule", Params: params})
			if dec.Mode != pilotgate.Auto {
				continue // Ask: the pilot queued an approval; Never: it waits in Detected
			}
			actor, pid = "pilot", dec.ID
		}
		row, created, err := s.acceptDiscovered(ctx, d.ID, d, true)
		if pid != 0 {
			s.Pilot.Done(ctx, pid, err)
		}
		if err != nil {
			s.Log.Warn("adding discovered service", "name", d.Name, "err", err)
			continue
		}
		items = append(items, autoItem{Ref: ref, DiscoveredID: d.ID, ServiceID: row.ID, MonitorIDs: created})
		names = append(names, d.Name)
		s.Audit.Record(ctx, actor, "service.incorporate", fmt.Sprintf("service:%d", row.ID), fmt.Sprintf("“%s” added automatically from %s", d.Name, d.Source), nil)
	}
	if len(items) == 0 {
		return
	}
	// Few at a time: one item each, easy to remove one by one. A first scan
	// with many: one grouped item.
	if len(items) <= 3 {
		for i, it := range items {
			d := list[0]
			for _, x := range list {
				if x.ID == it.DiscoveredID {
					d = x
				}
			}
			s.Review.Added(ctx, "service", it.ServiceID, names[i], s.incorporateSummary(d), review.NewAction("service.forget", map[string]any{"items": []autoItem{it}}))
		}
		return
	}
	shown := names
	if len(shown) > 8 {
		shown = append(append([]string{}, shown[:8]...), "…")
	}
	summary := fmt.Sprintf("With their card and monitors: %s.", strings.Join(shown, ", "))
	var noCheck []string
	for _, it := range items {
		for _, d := range list {
			if d.ID == it.DiscoveredID && d.NoCheck != "" && !s.hubCard(d.Source, d.SourceRef) {
				noCheck = append(noCheck, d.Name)
			}
		}
	}
	if len(noCheck) > 0 {
		summary = fmt.Sprintf("With their card and monitors: %s. No HTTP check for these, because their label turns it off, their port is not a web one or it is published only on the host's loopback (127.0.0.1 or ::1), which Farranest cannot reach from its container (the container's monitor watches them): %s.", strings.Join(shown, ", "), strings.Join(noCheck, ", "))
	}
	s.Review.Added(ctx, "service", "batch", fmt.Sprintf("%d services added to Overview", len(items)),
		summary, review.NewAction("service.forget", map[string]any{"items": items}))
}

// fleetWait is how long a container waits for the fleet to list it. The fleet
// reads Docker every 30 s, so past this it is not going to.
const fleetWait = 5 * time.Minute

// waitsForFleet: the last LinkProxyRoutes did not have this container yet, so
// it could not tell whether a route's card is its card. The next pass will.
func (s *Server) waitsForFleet(d discovery.Discovered) bool {
	known := s.linkable.Load()
	return known != nil && d.Source == "docker" && !s.hubCard(d.Source, d.SourceRef) && !(*known)[d.Container] && time.Since(d.FirstSeen) < fleetWait
}

func (s *Server) incorporateSummary(d discovery.Discovered) string {
	login := ""
	if d.Protected && s.Discovery != nil {
		if l := s.Discovery.Logins()(d.URL); l != nil {
			login = l.Provider
		}
	}
	switch {
	case s.hubCard(d.Source, d.SourceRef):
		return "Farranest itself: card on Overview. No check: Farranest cannot tell you that it is down itself"
	case d.Source == "docker" && d.NoCheck != "":
		return fmt.Sprintf("New container: card on Overview. %s", strings.TrimSuffix(d.NoCheck, "."))
	case d.Source == "docker":
		return "New container: card on Overview, container monitor and HTTP check if it publishes an address"
	case d.Protected && d.Container != "":
		if login == "" {
			return "Route the proxy restricts: no HTTP check (from outside the proxy answers, not the service); its container's monitor watches it"
		}
		return fmt.Sprintf("Route behind the %s login: no HTTP check (from outside only the login page answers); its container's monitor watches it", login)
	case d.Protected && d.CheckURL != "":
		if login == "" {
			return fmt.Sprintf("Route the proxy restricts: watched from inside at %s", d.CheckURL)
		}
		return fmt.Sprintf("Route behind the %s login: watched from inside at %s", login, d.CheckURL)
	case d.Protected:
		if login == "" {
			return "Route the proxy restricts: no HTTP check (from outside the proxy answers, not the service)"
		}
		return fmt.Sprintf("Route behind the %s login: no HTTP check (from outside only the login page answers)", login)
	case d.Source == "systemd":
		return "systemd service with a port: TCP check"
	}
	return fmt.Sprintf("Route from %s: card on Overview and HTTP check", d.Source)
}

// forgetServices undoes automatic incorporations and remembers them.
func (s *Server) forgetServices(ctx context.Context, data json.RawMessage) error {
	var d struct {
		Items []autoItem `json:"items"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	for _, it := range d.Items {
		review.Ignore(ctx, s.Store.DB, "service", it.Ref)
		for _, mid := range it.MonitorIDs {
			s.Engine.Delete(ctx, mid)
		}
		s.Store.DB.ExecContext(ctx, `DELETE FROM services WHERE id=?`, it.ServiceID)
		s.untie(ctx, it.ServiceID)
		s.Store.DB.ExecContext(ctx, `UPDATE discovered SET state='dismissed' WHERE id=?`, it.DiscoveredID)
	}
	s.Hub.Publish("services", map[string]any{})
	s.Hub.Publish("monitor", map[string]any{})
	return nil
}

// appAnswers is what the HTTP checks Farranest creates for a card expect, wherever
// the card came from. A 5xx says the app fails or the proxy can't reach it;
// a 404 is what a proxy without a route for the host says (Traefik). Anything
// else is the app answering (one with its own sign-in says 401).
const appAnswers = "200-403,405-499"

// monitorsForDiscovered creates the checks that fit where the service came from:
//   - Docker: a container-state monitor (stopped, crash loop, OOM) and, with a
//     URL, an HTTP monitor that depends on it, so a stopped container is one alert
//     (TCP when it only publishes ports that aren't a web).
//   - Caddyfile behind forward_auth: HTTP on the upstream (the public URL would
//     answer with the Authelia login page).
//   - systemd: TCP on the listening port.
//   - Farranest itself: none. A check that stops with what it watches never fails.
func (s *Server) monitorsForDiscovered(ctx context.Context, d discovery.Discovered, sid int64) (out []int64, main int64) {
	if s.hubCard(d.Source, d.SourceRef) {
		return nil, 0
	}
	create := func(cfg uptime.Config) *int64 {
		cfg.Notify, cfg.ServiceID = true, &sid
		v, err := s.Engine.Create(ctx, cfg)
		if err != nil {
			s.Log.Warn("create monitor for discovered", "name", d.Name, "err", err)
			return nil
		}
		out = append(out, v.ID)
		main = v.ID
		return &v.ID
	}
	var parents []int64
	if d.Container != "" {
		// Phase 2 may already watch this container (fleet incorporates every
		// container): reuse that monitor instead of a second one.
		for _, v := range s.Engine.Views() {
			if v.Type == "docker" && v.Target == d.Container && (v.MachineID == 0 || s.Fleet == nil || v.MachineID == s.Fleet.LocalID()) {
				parents, main = []int64{v.ID}, v.ID
				if v.ServiceID == nil || s.cardGone(ctx, *v.ServiceID) {
					cfg := v.Config
					cfg.ServiceID = &sid
					s.Engine.Update(ctx, cfg)
				}
			}
		}
		if parents == nil {
			if id := create(uptime.Config{Name: d.Container, Type: "docker", Target: d.Container}); id != nil {
				parents = []int64{*id}
			}
		}
	}
	switch d.Source {
	case "docker":
		// The card link is for the browser; Farranest checks from its own container.
		target := d.CheckURL
		if target == "" && d.NoCheck == "" {
			target = d.URL // found by a version before CheckURL: FixDockerChecks corrects it after the next scan
		}
		if httpTarget(target) {
			create(uptime.Config{Name: d.Name, Type: "http", Target: target, ExpectedStatus: appAnswers, ParentIDs: parents})
		} else if hp, ok := strings.CutPrefix(target, "tcp://"); ok {
			// Only ports that aren't a web (DNS, a database…): check the port takes connections.
			create(uptime.Config{Name: d.Name, Type: "tcp", Target: hp, ParentIDs: parents})
		}
	case "systemd":
		if hp := strings.TrimPrefix(d.CheckURL, "tcp://"); hp != "" && hp != d.CheckURL {
			create(uptime.Config{Name: d.Name, Type: "tcp", Target: hp})
		}
	default:
		// The upstream may be out of Farranest's reach: the proxy's loopback is
		// Farranest's own container from here, and a container name only resolves
		// on the proxy's networks. A route tied to a container goes through
		// the proxy; the container's monitor watches the rest.
		check := d.CheckURL
		if u, err := url.Parse(check); err == nil && hostLoopback(u.Hostname()) || d.Container != "" {
			check = ""
		}
		if parents == nil {
			// On another machine with an agent: switched off, it is off, not down.
			if mid, _, _ := s.upstreamMachine(ctx, d.CheckURL); mid != 0 {
				parents = []int64{mid}
			}
		}
		switch {
		case d.Protected && httpTarget(check):
			create(uptime.Config{Name: d.Name, Type: "http", Target: check, ExpectedStatus: appAnswers, ParentIDs: parents})
		case d.Protected:
			// Through the proxy the login page answers whether the app is up
			// or not: that check could never fail. Its container's monitor
			// (if any) watches it.
		case httpTarget(d.URL):
			create(uptime.Config{Name: d.Name, Type: "http", Target: d.URL, ExpectedStatus: appAnswers, ParentIDs: parents})
		}
	}
	return out, main
}

// FixDockerChecks corrects the HTTP checks earlier versions created for Docker
// services that can never pass, once a scan has said how the service's ports
// are published now:
//   - against localhost:<port>, which from Farranest's container is Farranest itself;
//   - against a port known not to be a web (DNS's 53 and the like, see
//     discovery.NotHTTPPort), picked because it was the first one published.
//
// The check moves to the web port Farranest reaches (checkUrl), or is archived,
// not deleted, when there is none: the container monitor keeps watching the
// service. A check a person created or edited (any audit entry on it by
// someone other than Farranest) is left alone.
func (s *Server) FixDockerChecks(ctx context.Context) {
	for _, v := range s.Engine.Views() {
		if v.Type != "http" || v.ArchivedAt != nil || v.ServiceID == nil || v.ConfigKey != "" {
			continue
		}
		old, err := url.Parse(v.Target)
		if err != nil || old.Port() == "" || old.Path != "" && old.Path != "/" {
			continue
		}
		var link, checkURL, noCheck, image, cardURL string
		var mainID sql.NullInt64
		err = s.Store.DB.QueryRowContext(ctx, `SELECT d.url, d.check_url, d.no_check, d.image, sv.url, sv.monitor_id FROM services sv
			JOIN discovered d ON d.source=sv.source AND d.source_ref=sv.source_ref WHERE sv.id=? AND sv.source='docker'`, *v.ServiceID).
			Scan(&link, &checkURL, &noCheck, &image, &cardURL, &mainID)
		if err != nil || checkURL == "" && noCheck == "" {
			continue // not a Docker service, or not scanned since this version
		}
		port, _ := strconv.Atoi(old.Port())
		var why string
		switch {
		case old.Hostname() == "localhost":
			// The candidate describes one published port: only a check on that one is known.
			if lu, err := url.Parse(link); err != nil || lu.Port() != old.Port() {
				continue
			}
			why = "localhost was Farranest's own container"
		case discovery.NotHTTPPort(port, image):
			why = fmt.Sprintf("port %d is not a web port", port)
		default:
			continue
		}
		if s.editedByPerson(ctx, v.ID) {
			continue
		}
		target := fmt.Sprintf("monitor:%d", v.ID)
		if httpTarget(checkURL) {
			cfg := v.Config
			cfg.Target = checkURL
			if _, err := s.Engine.Update(ctx, cfg); err != nil {
				s.Log.Warn("fixing Docker monitor", "name", v.Name, "err", err)
				continue
			}
			// The open incident was about the old target; the new one starts from scratch.
			s.Store.DB.ExecContext(ctx, `UPDATE incidents SET ended_at=? WHERE monitor_id=? AND ended_at IS NULL`, time.Now().UnixMilli(), v.ID)
			s.Audit.Record(ctx, "system", "monitor.update", target, fmt.Sprintf("Monitor “%s” fixed: from %s to %s (%s)", v.Name, v.Target, checkURL, why), nil)
			// The card linked to the same wrong port; follow the new link unless a person chose it.
			if cu, err := url.Parse(cardURL); err == nil && cu.Port() == old.Port() && old.Hostname() != "localhost" && link != cardURL && !s.serviceEditedByPerson(ctx, *v.ServiceID) {
				s.Store.DB.ExecContext(ctx, `UPDATE services SET url=? WHERE id=?`, link, *v.ServiceID)
				s.Hub.Publish("services", map[string]int64{"id": *v.ServiceID})
			}
			continue
		}
		var snap monitorSnap
		snap.Config, snap.Token, _ = s.Engine.Snapshot(v.ID)
		if _, err := s.Engine.SetArchived(ctx, v.ID, true); err != nil {
			s.Log.Warn("archiving Docker monitor", "name", v.Name, "err", err)
			continue
		}
		if mainID.Valid && mainID.Int64 == v.ID {
			// The card follows the container monitor, which still watches the service.
			var parent *int64
			if len(v.ParentIDs) > 0 {
				parent = &v.ParentIDs[0]
			}
			snap.Card = &cardMove{From: parent, To: &v.ID}
			s.Store.DB.ExecContext(ctx, `UPDATE services SET monitor_id=? WHERE id=?`, parent, *v.ServiceID)
			s.Hub.Publish("services", map[string]int64{"id": *v.ServiceID})
		}
		reason := noCheck
		if reason == "" {
			reason = "its label does not ask for an HTTP check; the container's monitor watches it"
		}
		if old.Hostname() != "localhost" {
			reason = fmt.Sprintf("%s; the container's monitor watches it", why)
		}
		s.Audit.Record(ctx, "system", "monitor.archive", target, fmt.Sprintf("Monitor “%s” archived: %s", v.Name, reason), audit.NewUndo("monitor.restore", snap))
	}
}

// FixLoginChecks deals with the HTTP checks earlier versions created on the
// public address of a route behind forward_auth (allowLoginPage): the login
// page answers whether the app is up or not, so they never fail. They are
// kept (with their history, and under their name for runbooks); each check
// says it only sees the login page, and the service's card follows its
// container's monitor instead. A check a person created or edited, or a card
// a person edited, is left alone.
func (s *Server) FixLoginChecks(ctx context.Context) {
	for _, v := range s.Engine.Views() {
		if v.Type != "http" || !v.AllowLoginPage || v.ArchivedAt != nil || v.ServiceID == nil || len(v.ParentIDs) == 0 {
			continue
		}
		parent, ok := s.Engine.View(v.ParentIDs[0])
		if !ok || parent.Type != "docker" || s.editedByPerson(ctx, v.ID) || s.serviceEditedByPerson(ctx, *v.ServiceID) {
			continue
		}
		res, err := s.Store.DB.ExecContext(ctx, `UPDATE services SET monitor_id=? WHERE id=? AND monitor_id=?`, parent.ID, *v.ServiceID, v.ID)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		s.Audit.Record(ctx, "system", "service.update", fmt.Sprintf("service:%d", *v.ServiceID),
			fmt.Sprintf("The card now follows “%s”: “%s” only sees the login page, not whether the app responds", parent.Name, v.Name), nil)
		s.Hub.Publish("services", map[string]int64{"id": *v.ServiceID})
	}
}

// editedByPerson: someone other than Farranest created or changed the monitor.
func (s *Server) editedByPerson(ctx context.Context, id int64) bool {
	var n int
	s.Store.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit WHERE target=? AND actor_kind<>'system' AND actor<>'pilot'`, fmt.Sprintf("monitor:%d", id)).Scan(&n)
	return n > 0
}

// serviceEditedByPerson: someone other than Farranest edited the service's card.
func (s *Server) serviceEditedByPerson(ctx context.Context, id int64) bool {
	var n int
	s.Store.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit WHERE target=? AND action='service.update' AND actor_kind<>'system' AND actor<>'pilot'`, fmt.Sprintf("service:%d", id)).Scan(&n)
	return n > 0
}

func httpTarget(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (s *Server) discoveredDismiss(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "bad_id", "")
		return
	}
	ctx := r.Context()
	d, state, err := s.discoveredByID(ctx, id)
	if err != nil || state != "pending" {
		writeErr(w, 404, "not_found", "It is no longer in the discovered tray")
		return
	}
	s.Store.DB.ExecContext(ctx, `UPDATE discovered SET state='dismissed' WHERE id=?`, id)
	s.Audit.Record(ctx, c.actor(), "discovered.dismiss", fmt.Sprintf("discovered:%d", id), fmt.Sprintf("“%s” dismissed; it will not be proposed again", d.Name),
		audit.NewUndo("discovered.pending", map[string]int64{"id": id}))
	s.Hub.Publish("discovered", map[string]int64{"id": id})
	w.WriteHeader(204)
}

func (s *Server) discoveryScan(w http.ResponseWriter, r *http.Request, c *req) {
	s.Discovery.Trigger()
	writeJSON(w, 202, map[string]bool{"started": true})
}

func (s *Server) providersList(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, s.Discovery.Status())
}

// setServiceArchived archives a service (it leaves Inicio) with the monitors
// that belong to it, or brings it back with the monitors it archived. Nothing
// is deleted: history and settings stay.
func (s *Server) setServiceArchived(ctx context.Context, id int64, archived bool) (serviceRow, error) {
	row, err := s.loadService(ctx, id)
	if err != nil || row.Archived == archived {
		return row, err
	}
	var kept []string
	if archived {
		var mons []int64
		own := func(mid int64) {
			for _, m := range mons {
				if m == mid {
					return
				}
			}
			if v, ok := s.Engine.View(mid); ok && v.ArchivedAt == nil {
				if _, err := s.Engine.SetArchived(ctx, mid, true); err == nil {
					mons = append(mons, mid)
				} else if errors.Is(err, uptime.ErrManaged) && !slices.Contains(kept, v.Name) {
					kept = append(kept, v.Name)
				}
			}
		}
		if row.MonitorID != nil {
			own(*row.MonitorID)
		}
		for _, v := range s.Engine.Views() {
			if v.ServiceID != nil && *v.ServiceID == id {
				own(v.ID)
			}
		}
		b, _ := json.Marshal(append([]int64{}, mons...))
		if _, err := s.Store.DB.ExecContext(ctx, `UPDATE services SET archived_at=?, archived_monitors=? WHERE id=?`, time.Now().UnixMilli(), string(b), id); err != nil {
			return row, err
		}
	} else {
		for _, mid := range row.ArchivedMonitors {
			s.Engine.SetArchived(ctx, mid, false)
		}
		if _, err := s.Store.DB.ExecContext(ctx, `UPDATE services SET archived_at=NULL, archived_monitors='[]' WHERE id=?`, id); err != nil {
			return row, err
		}
	}
	s.Hub.Publish("services", map[string]int64{"id": id})
	row, err = s.loadService(ctx, id)
	row.KeptMonitors = kept
	return row, err
}

func (s *Server) servicesArchive(w http.ResponseWriter, r *http.Request, c *req) {
	s.serviceArchiveRoute(w, r, c, true)
}

func (s *Server) servicesUnarchive(w http.ResponseWriter, r *http.Request, c *req) {
	s.serviceArchiveRoute(w, r, c, false)
}

func (s *Server) serviceArchiveRoute(w http.ResponseWriter, r *http.Request, c *req, archived bool) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "bad_id", "")
		return
	}
	ctx := r.Context()
	prev, err := s.loadService(ctx, id)
	if err != nil {
		writeErr(w, 404, "not_found", "That service no longer exists")
		return
	}
	row, err := s.setServiceArchived(ctx, id, archived)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	if prev.Archived != archived {
		action, summary, undo := "service.archive", fmt.Sprintf("Service “%s” archived (leaves Overview; its history is kept)", row.Name), "service.unarchive"
		if !archived {
			action, summary, undo = "service.unarchive", fmt.Sprintf("Service “%s” unarchived", row.Name), "service.archive"
		}
		s.Audit.Record(ctx, c.actor(), action, fmt.Sprintf("service:%d", id), summary, audit.NewUndo(undo, map[string]int64{"id": id}))
	}
	writeJSON(w, 200, row)
}
