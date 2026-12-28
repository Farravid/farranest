package httpapi

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/catalog"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/uptime"
)

// LinkProxyRoutes joins what the reverse proxy publishes with the containers
// behind it, after each scan and before AutoIncorporate:
//   - a Docker service gets the route's public address as its link
//     (https://nc.home.arpa, not localhost:8282, which only works on
//     the server itself);
//   - the route is then not a second card: its candidate is marked accepted;
//   - a route to a container without a card (an app inside gluetun's network,
//     or on the host network) keeps its candidate, tied to that container so
//     the card gets the container's monitor and usage;
//   - a route that got its card before its container was seen keeps that card,
//     which takes the container (joinRouteCard).
//
// Farranest's own route goes to the card of its container, whatever address the
// proxy reaches it at. Links and names a person edited are left alone.
func (s *Server) LinkProxyRoutes(ctx context.Context) {
	if s.Discovery == nil || s.Fleet == nil {
		return
	}
	var hubLinks []string // Farranest's own addresses
	if u := s.Settings.Get().General.PublicURL; u != "" {
		hubLinks = append(hubLinks, u)
	}
	// Last, when the hub's card has its final link.
	defer func() { s.oneHubCard(ctx, hubLinks) }()
	cs := s.Fleet.Containers(s.Fleet.LocalID())
	linkable := map[string]bool{}
	for i := range cs {
		if cs[i].MonitorID != nil {
			linkable[cs[i].Name] = true
		}
		if cs[i].ServiceID != nil && s.cardGone(ctx, *cs[i].ServiceID) {
			cs[i].ServiceID = nil
		}
	}
	s.linkable.Store(&linkable)
	hub := s.hubContainer()
	routes := s.Discovery.Routes()
	if len(routes) == 0 {
		if s.linkHub(ctx, hub, nil) {
			s.Hub.Publish("services", map[string]any{})
		}
		return
	}
	// Host and port: another app may be on another port of the same name.
	self := discovery.LinkHost(s.Settings.Get().General.PublicURL)
	changed := false
	var hubRoutes []string
	for _, rt := range routes {
		host := strings.ToLower(rt.Host)
		var candID int64
		var candState, candURL string
		err := s.Store.DB.QueryRowContext(ctx, `SELECT id,state,url FROM discovered WHERE source=? AND source_ref=?`, discovery.ProxySource, rt.Host).Scan(&candID, &candState, &candURL)
		if err != nil {
			continue // not scanned yet
		}
		if candURL == "" {
			candURL = "https://" + rt.Host
		}
		label, _, _ := strings.Cut(host, ".")
		c := linkedContainer(rt, label, cs)
		if c == nil {
			c = labelledContainer(candURL, cs)
		}
		if hub != nil && (self != "" && discovery.LinkHost(candURL) == self || c != nil && c.Name == hub.Name || s.hubUpstream(ctx, rt.Upstream, label)) {
			// Its card takes the link below, once every route is known. If the
			// card was dismissed or a label hides it, the route is not another way in.
			hubRoutes = append(hubRoutes, candURL)
			s.setCandidateState(ctx, candID, candState, "accepted")
			continue
		}
		owner := s.containerService(ctx, c)
		card := s.routeCard(ctx, rt.Host, c, cs)
		switch {
		case rt.PathOnly && s.serviceFrom(ctx, 0, discovery.ProxySource, rt.Host):
			// The host's card is not the app behind one of its paths.
			s.dependOnMachine(ctx, rt)
		case owner != 0 && !s.serviceFrom(ctx, owner, discovery.ProxySource, rt.Host):
			// The container already has its card: it takes the public link.
			if s.linkService(ctx, owner, candURL, label, false) {
				changed = true
			}
			s.setCandidateState(ctx, candID, candState, "accepted")
		case card != nil:
			if s.joinRouteCard(ctx, card, c) {
				changed = true
			}
		case c != nil && s.linkPendingDocker(ctx, c.Name, candURL, label):
			s.setCandidateState(ctx, candID, candState, "accepted")
		case c != nil && !rt.PathOnly:
			// A card of its own, watched through its container.
			s.Store.DB.ExecContext(ctx, `UPDATE discovered SET container=? WHERE id=?`, c.Name, candID)
			s.unmerge(ctx, candID, candState, rt)
		default:
			s.unmerge(ctx, candID, candState, rt)
			s.dependOnMachine(ctx, rt)
		}
	}
	hubLinks = append(hubLinks, hubRoutes...)
	if s.linkHub(ctx, hub, hubRoutes) {
		changed = true
	}
	if s.regroupServices(ctx) {
		changed = true
	}
	if changed {
		s.Hub.Publish("services", map[string]any{})
	}
}

// hubContainer is the container this hub runs in, or nil outside Docker.
func (s *Server) hubContainer() *fleet.ContainerView {
	h := s.Discovery.HubContainer()
	if h.Ref == "" {
		return nil
	}
	return &fleet.ContainerView{Name: h.Name}
}

// hubUpstream: a route sends to a port the hub publishes, by an address of its
// own host. Without an agent there, nothing says whose the address is: it
// counts when no other machine has it, the route is named after Farranest and
// no general.publicUrl says where Farranest is.
func (s *Server) hubUpstream(ctx context.Context, upstream, label string) bool {
	h := s.Discovery.HubContainer()
	u, err := url.Parse(discovery.UpstreamURL(upstream))
	if err != nil {
		return false
	}
	if port, _ := strconv.Atoi(u.Port()); !slices.Contains(h.Ports, port) {
		return false
	}
	if hostLoopback(u.Hostname()) {
		return true
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil {
		return false
	}
	if slices.Contains(h.IPs, ip.String()) || s.Fleet.IsLocalAddr(ip) {
		return true
	}
	if s.Settings.Get().General.PublicURL != "" || !sameName(label, "farranest") && !sameName(label, h.Name) {
		return false
	}
	machine, disputed, _ := s.upstreamMachine(ctx, upstream)
	return machine == 0 && !disputed
}

// linkHub gives the hub's card, or its candidate, its link: the route that is
// general.publicUrl, the one it already has, or the first; without a route,
// what discovery found.
func (s *Server) linkHub(ctx context.Context, hub *fleet.ContainerView, routes []string) bool {
	if hub == nil {
		return false
	}
	var has string
	id := s.containerService(ctx, hub)
	if id != 0 {
		if row, err := s.loadService(ctx, id); err == nil {
			has = row.URL
		}
	}
	public := s.Settings.Get().General.PublicURL
	if len(routes) == 0 {
		var link string
		s.Store.DB.QueryRowContext(ctx, `SELECT url FROM discovered WHERE source='docker' AND source_ref=?`, s.Discovery.HubRef()).Scan(&link)
		if id == 0 || link == "" || public == "" && autoLink(link) && !autoLink(has) {
			return false // a published port is no better than the address it had
		}
		return s.linkService(ctx, id, link, "farranest", true)
	}
	link := routes[0]
	for _, r := range routes {
		if r == has {
			link = r
		}
	}
	for _, r := range routes {
		if discovery.LinkHost(r) == discovery.LinkHost(public) {
			link = r
		}
	}
	if id == 0 {
		s.linkPendingDocker(ctx, hub.Name, link, "farranest")
		return false
	}
	return s.linkService(ctx, id, link, "farranest", true)
}

// oneHubCard leaves out what discovery found of Farranest itself when there is
// already a card for one of its addresses, added by hand or by an earlier
// version, archived or not.
func (s *Server) oneHubCard(ctx context.Context, links []string) {
	ref := s.Discovery.HubRef()
	own := map[string]bool{}
	for _, l := range links {
		own[discovery.LinkHost(l)] = true
	}
	delete(own, "")
	list, err := discovery.List(ctx, s.Store.DB)
	if err != nil {
		return
	}
	var pending []discovery.Discovered
	for _, d := range list {
		if d.Source == "docker" && d.SourceRef == ref && ref != "" {
			own[discovery.LinkHost(d.URL)] = true // farranest.url
			pending = append(pending, d)
		} else if d.Source == discovery.ProxySource && own[discovery.LinkHost(d.URL)] {
			pending = append(pending, d)
		}
	}
	if len(pending) == 0 {
		return
	}
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT url FROM services`)
	if err != nil {
		return
	}
	has := false
	for rows.Next() {
		var u string
		if rows.Scan(&u) == nil && own[discovery.LinkHost(u)] {
			has = true
		}
	}
	rows.Close()
	if !has {
		return
	}
	for _, d := range pending {
		s.setCandidateState(ctx, d.ID, "pending", "accepted")
	}
}

// hubCard says whether a card or a candidate is Farranest itself: its container
// or, outside Docker, the route of its public address.
func (s *Server) hubCard(source, ref string) bool {
	if s.Discovery == nil || ref == "" {
		return false
	}
	switch source {
	case "docker":
		return ref == s.Discovery.HubRef()
	case discovery.ProxySource:
		return strings.EqualFold(ref, discovery.LinkHost(s.Settings.Get().General.PublicURL))
	}
	return false
}

// upstreamMachine is the monitor of the machine with an agent a route sends
// to by IP (llm → 192.168.1.30:8000, orion), or 0. disputed: two machines
// report that address now. byIP is false for a name, which says nothing about
// the machine behind it.
func (s *Server) upstreamMachine(ctx context.Context, upstream string) (monitor int64, disputed, byIP bool) {
	u, err := url.Parse(discovery.UpstreamURL(upstream))
	if err != nil || s.Fleet == nil {
		return 0, false, false
	}
	if _, err := netip.ParseAddr(u.Hostname()); err != nil {
		return 0, false, false
	}
	monitor, disputed = s.Fleet.MachineMonitorAt(ctx, u.Hostname())
	return monitor, disputed, true
}

// dependOnMachine makes the checks of a route's card depend on the machine
// behind it, for those made before monitorsForDiscovered did it: switched off
// on purpose, its services are off, not down. Checks a person created,
// edited or gave a parent, or the configuration file manages, are left alone.
// A machine Farranest set as the parent stops being it when the address is no
// longer its own, and when two machines dispute the address no one is:
// switching one off must not silence what is behind the other. One that is off
// stays while no machine reports the address: its last report may have left
// without it, with the network already down.
func (s *Server) dependOnMachine(ctx context.Context, rt discovery.ProxyRoute) {
	mid, disputed, byIP := s.upstreamMachine(ctx, rt.Upstream)
	if !byIP {
		return
	}
	var sid int64
	if s.Store.DB.QueryRowContext(ctx, `SELECT id FROM services WHERE source=? AND source_ref=?`, discovery.ProxySource, rt.Host).Scan(&sid) != nil {
		return
	}
	machine, _ := s.Engine.View(mid)
	var parents []int64
	if mid != 0 {
		parents = []int64{mid}
	}
	ids, err := s.monitorsOf(ctx, sid)
	if err != nil {
		s.Log.Warn("looking for the monitors of a route's card", "err", err)
		return
	}
	for _, id := range ids {
		v, ok := s.Engine.View(id)
		if !ok || v.Type != "http" || v.ArchivedAt != nil || v.ConfigKey != "" || slices.Equal(v.ParentIDs, parents) || s.editedByPerson(ctx, v.ID) {
			continue
		}
		var old uptime.View
		if len(v.ParentIDs) > 0 {
			var ok bool
			if old, ok = s.Engine.View(v.ParentIDs[0]); !ok || len(v.ParentIDs) > 1 || old.Type != "machine" {
				continue
			}
			if mid == 0 && !disputed && s.Fleet.IsOff(old.MachineID) {
				continue
			}
		}
		cfg := v.Config
		cfg.ParentIDs = parents
		if _, err := s.Engine.Update(ctx, cfg); err != nil {
			s.Log.Warn("depending on the machine", "name", v.Name, "err", err)
			continue
		}
		why := fmt.Sprintf("“%s” now depends on “%s”: the route leads to that machine, and a machine that is off is not an outage", v.Name, machine.Name)
		switch {
		case disputed:
			why = fmt.Sprintf("“%s” no longer depends on a machine: two of them report the address its route leads to", v.Name)
		case mid == 0:
			why = fmt.Sprintf("“%s” no longer depends on “%s”: its route does not lead to an address of that machine", v.Name, old.Name)
		}
		s.Audit.Record(ctx, "system", "monitor.update", fmt.Sprintf("monitor:%d", v.ID), why, nil)
	}
}

// unmerge puts back in the tray a route an earlier pass merged into a card
// that is gone.
func (s *Server) unmerge(ctx context.Context, id int64, state string, rt discovery.ProxyRoute) {
	if state != "accepted" || s.serviceFrom(ctx, 0, discovery.ProxySource, rt.Host) {
		return
	}
	s.setCandidateState(ctx, id, state, "pending")
}

func (s *Server) setCandidateState(ctx context.Context, id int64, from, to string) {
	if from == to || from == "dismissed" {
		return
	}
	s.Store.DB.ExecContext(ctx, `UPDATE discovered SET state=? WHERE id=?`, to, id)
}

// serviceFrom says whether a service (id, or any when 0) comes from that source.
func (s *Server) serviceFrom(ctx context.Context, id int64, source, ref string) bool {
	var n int
	s.Store.DB.QueryRowContext(ctx, `SELECT count(*) FROM services WHERE source=? AND source_ref=? AND (?=0 OR id=?)`, source, ref, id, id).Scan(&n)
	return n > 0
}

// containerService is the card of a container: through its monitor, or the
// Docker card discovered from it.
func (s *Server) containerService(ctx context.Context, c *fleet.ContainerView) int64 {
	if c == nil {
		return 0
	}
	if c.ServiceID != nil {
		return *c.ServiceID
	}
	var id int64
	s.Store.DB.QueryRowContext(ctx, `SELECT sv.id FROM services sv JOIN discovered d ON d.source=sv.source AND d.source_ref=sv.source_ref
		WHERE sv.source='docker' AND d.container=? ORDER BY sv.id LIMIT 1`, c.Name).Scan(&id)
	return id
}

// routeCard is the card made from a route, archived or not, when container c
// may be its app. A card with another container that is still there is not
// c's; nor is an archived card that had another one, there or not.
func (s *Server) routeCard(ctx context.Context, host string, c *fleet.ContainerView, cs []fleet.ContainerView) *serviceRow {
	if c == nil {
		return nil
	}
	row, err := scanService(s.Store.DB.QueryRowContext(ctx, `SELECT `+serviceCols+` FROM services WHERE source=? AND source_ref=? ORDER BY id LIMIT 1`, discovery.ProxySource, host))
	if err != nil {
		return nil
	}
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT json_extract(config,'$.target'), coalesce(json_extract(config,'$.machineId'),0) FROM monitors WHERE deleted_at IS NULL AND json_extract(config,'$.serviceId')=? AND json_extract(config,'$.type')='docker'`, row.ID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var machine int64
		if rows.Scan(&name, &machine) != nil {
			return nil
		}
		if machine != 0 && machine != s.Fleet.LocalID() { // cs does not say whether it is there
			return nil
		}
		if name != c.Name && (row.Archived || slices.ContainsFunc(cs, func(o fleet.ContainerView) bool { return o.Name == name })) {
			return nil
		}
	}
	return &row
}

// joinRouteCard gives a route's card the container behind it, seen after the
// card was made, or in place of one that is gone. The card stays as it is,
// with its name and its check, and the container is no second card. An archived
// card takes nothing, and its app does not come back as another one. A
// container whose monitor the configuration file manages can't be given a
// card: it stays detected.
func (s *Server) joinRouteCard(ctx context.Context, row *serviceRow, c *fleet.ContainerView) bool {
	noCard := func() bool {
		res, err := s.Store.DB.ExecContext(ctx, `UPDATE discovered SET state='accepted' WHERE source='docker' AND container=? AND state='pending'`, c.Name)
		if err != nil {
			return false
		}
		n, _ := res.RowsAffected()
		return n > 0
	}
	if row.Archived {
		if noCard() {
			// It may be another app that took the address: nothing tells.
			s.Audit.Record(ctx, "system", "discovered.archived", fmt.Sprintf("service:%d", row.ID),
				fmt.Sprintf("Container “%s” gets no card: it answers at the address of “%s”, which is archived", c.Name, row.Name), nil)
		}
		return false
	}
	if c.ServiceID != nil { // it already has it
		noCard()
		return false
	}
	if c.MonitorID == nil {
		return false
	}
	ctr, ok := s.Engine.View(*c.MonitorID)
	if !ok || ctr.ConfigKey != "" {
		return false
	}
	cfg := ctr.Config
	cfg.ServiceID = &row.ID
	if _, err := s.Engine.Update(ctx, cfg); err != nil {
		s.Log.Warn("giving a card its container", "name", row.Name, "err", err)
		return false
	}
	c.ServiceID = &row.ID // another route to the same container must not take it
	noCard()
	views := s.Engine.Views()
	var gone []int64 // the monitors of the containers this one replaces
	for _, v := range views {
		if v.Type != "docker" || v.ServiceID == nil || *v.ServiceID != row.ID || v.ID == ctr.ID {
			continue
		}
		gone = append(gone, v.ID)
		cfg := v.Config
		cfg.ServiceID = nil
		if _, err := s.Engine.Update(ctx, cfg); err != nil {
			s.Log.Warn("letting go of a container that is gone", "name", v.Name, "err", err)
		}
	}
	if row.MonitorID == nil && !s.serviceEditedByPerson(ctx, row.ID) || row.MonitorID != nil && slices.Contains(gone, *row.MonitorID) {
		row.MonitorID = &ctr.ID
		s.saveService(ctx, row)
	}
	for _, v := range views {
		if v.Type == "docker" || v.ServiceID == nil || *v.ServiceID != row.ID || v.ConfigKey != "" {
			continue
		}
		cfg := v.Config
		cfg.ParentIDs = slices.Clone(v.ParentIDs)
		for i, p := range cfg.ParentIDs {
			if slices.Contains(gone, p) {
				cfg.ParentIDs[i] = ctr.ID // left, a retired parent would silence the check
			}
		}
		if len(cfg.ParentIDs) == 0 && v.Type == "http" && !s.editedByPerson(ctx, v.ID) {
			cfg.ParentIDs = []int64{ctr.ID} // a stopped container is one alert, as in monitorsForDiscovered
		}
		if slices.Equal(cfg.ParentIDs, v.ParentIDs) {
			continue
		}
		if _, err := s.Engine.Update(ctx, cfg); err != nil {
			s.Log.Warn("depending on the container", "name", v.Name, "err", err)
		}
	}
	s.Audit.Record(ctx, "system", "service.link", fmt.Sprintf("service:%d", row.ID), fmt.Sprintf("“%s” now has its container, “%s”", row.Name, c.Name), nil)
	return true
}

// cardGone: no card has that id any more.
func (s *Server) cardGone(ctx context.Context, id int64) bool {
	var n int
	return s.Store.DB.QueryRowContext(ctx, `SELECT count(*) FROM services WHERE id=?`, id).Scan(&n) == nil && n == 0
}

// monitorsOf gives the ids of a card's monitors. Not Engine.Views, which reads
// the state of every monitor: this runs for every route and every card created.
func (s *Server) monitorsOf(ctx context.Context, service int64) ([]int64, error) {
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT id FROM monitors WHERE json_valid(config) AND json_extract(config,'$.serviceId')=?`, service)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// untie frees the monitors left by a card that was deleted. SQLite gives its id
// to the next card, which would take them for its own.
func (s *Server) untie(ctx context.Context, service int64) {
	ids, err := s.monitorsOf(ctx, service)
	if err != nil {
		s.Log.Warn("looking for the monitors of a deleted card", "err", err)
		return
	}
	for _, id := range ids {
		cfg, _, ok := s.Engine.Snapshot(id)
		if !ok || s.Engine.Managed(id) {
			continue
		}
		cfg.ServiceID = nil
		if _, err := s.Engine.Update(ctx, cfg); err != nil {
			s.Log.Warn("freeing the monitor of a deleted card", "name", cfg.Name, "err", err)
		}
	}
}

// linkService gives a card the route's address, unless a person chose its
// link or it already has a public one (replace: also then). A name that says
// nothing ("Web", "App") takes the route's.
func (s *Server) linkService(ctx context.Context, id int64, link, label string, replace bool) bool {
	row, err := s.loadService(ctx, id)
	if err != nil || s.serviceEditedByPerson(ctx, id) {
		return false
	}
	var why []string
	if row.URL != link && (replace || autoLink(row.URL)) {
		why = append(why, fmt.Sprintf("link from %s to %s", row.URL, link))
		row.URL = link
	}
	if name := trimGeneric(row.Name); name != row.Name {
		why = append(why, fmt.Sprintf("name from “%s” to “%s”", row.Name, name))
		row.Name = name
	} else if name := prettyLabel(label); genericName(row.Name) && name != row.Name {
		why = append(why, fmt.Sprintf("name from “%s” to “%s”", row.Name, name))
		row.Name = name
	}
	if len(why) == 0 {
		return false
	}
	if _, err := s.saveService(ctx, &row); err != nil {
		return false
	}
	s.Audit.Record(ctx, "system", "service.link", fmt.Sprintf("service:%d", id), fmt.Sprintf("“%s”: %s (proxy route)", row.Name, joinChanges(why)), nil)
	return true
}

// linkPendingDocker does the same for a Docker candidate still in the tray,
// so it is incorporated with the public link.
func (s *Server) linkPendingDocker(ctx context.Context, container, link, label string) bool {
	var id int64
	var name string
	if err := s.Store.DB.QueryRowContext(ctx, `SELECT id,name FROM discovered WHERE source='docker' AND container=? AND state='pending'`, container).Scan(&id, &name); err != nil {
		return false
	}
	if genericName(name) {
		name = prettyLabel(label)
	}
	s.Store.DB.ExecContext(ctx, `UPDATE discovered SET url=?, name=? WHERE id=?`, link, name, id)
	return true
}

// autoLink: a link Farranest made from a published port (http://host:8282), which
// a route's public address replaces.
func autoLink(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Port() != "" && (u.Path == "" || u.Path == "/")
}

var generic = map[string]bool{"web": true, "app": true, "server": true, "frontend": true, "backend": true, "main": true, "ui": true, "api": true}

func genericName(n string) bool { return generic[strings.ToLower(strings.TrimSpace(n))] }

// trimGeneric drops a last word that says nothing: "Dawarich App" → "Dawarich".
func trimGeneric(n string) string {
	f := strings.Fields(n)
	if len(f) > 1 && generic[strings.ToLower(f[len(f)-1])] {
		return strings.Join(f[:len(f)-1], " ")
	}
	return n
}

func prettyLabel(label string) string {
	words := strings.FieldsFunc(label, func(r rune) bool { return r == '-' || r == '_' })
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}

// regroupServices tidies the cards earlier versions made, unless a person
// edited them: a Docker card leaves the group of its compose project
// ("wud", "n8n") for the group of what it does (catalog); names Farranest made up
// take the app's spelling ("Qbittorrent" → "qBittorrent"); and the icon
// follows the name first ("Photon", not the "docker" in photon-docker).
func (s *Server) regroupServices(ctx context.Context) bool {
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT `+serviceCols+` FROM services WHERE source<>'manual'`)
	if err != nil {
		return false
	}
	var list []serviceRow
	for rows.Next() {
		if r, err := scanService(rows); err == nil {
			list = append(list, r)
		}
	}
	rows.Close()
	changed := false
	for _, r := range list {
		var image string
		s.Store.DB.QueryRowContext(ctx, `SELECT image FROM discovered WHERE source=? AND source_ref=?`, r.Source, r.SourceRef).Scan(&image)
		project, svc, _ := strings.Cut(r.SourceRef, "/")
		name := r.Name
		if r.Source == "docker" && genericName(name) && svc != "" {
			name = prettyLabel(project)
		}
		name = catalog.Name(name)
		icon, group, ok := catalog.Classify(name, r.SourceRef, discovery.IconSlug(image))
		if !ok {
			icon, group = r.Icon, r.Group
		}
		if r.Source != "docker" || r.Group != project && r.Group != r.SourceRef {
			group = r.Group // only the compose project's group was Farranest's guess
		}
		if name == r.Name && group == r.Group && icon == r.Icon || s.serviceEditedByPerson(ctx, r.ID) {
			continue
		}
		var why []string
		if name != r.Name {
			why = append(why, fmt.Sprintf("name was “%s”", r.Name))
		}
		if group != r.Group {
			why = append(why, fmt.Sprintf("group from “%s” to “%s”", r.Group, group))
		}
		if icon != r.Icon {
			why = append(why, fmt.Sprintf("icon from “%s” to “%s”", r.Icon, icon))
		}
		r.Name, r.Group, r.Icon = name, group, icon
		if _, err := s.saveService(ctx, &r); err != nil {
			continue
		}
		s.Audit.Record(ctx, "system", "service.regroup", fmt.Sprintf("service:%d", r.ID), fmt.Sprintf("“%s” updated: %s", name, joinChanges(why)), nil)
		changed = true
	}
	return changed
}

// labelledContainer is the only container whose farranest.url is that address,
// for a route that leads to an address that names no container.
func labelledContainer(link string, cs []fleet.ContainerView) *fleet.ContainerView {
	var found *fleet.ContainerView
	for i := range cs {
		if strings.EqualFold(cs[i].Labels["farranest.enable"], "false") || !strings.EqualFold(strings.TrimRight(cs[i].Labels["farranest.url"], "/"), strings.TrimRight(link, "/")) {
			continue
		}
		if found != nil {
			return nil
		}
		found = &cs[i]
	}
	return found
}

// linkedContainer is the container behind a route: the one the adapter
// names (Traefik's @docker service, a label adapter), else routeContainer's
// guess from the upstream. Traefik names a compose container's service after
// the compose service, alone or as "service-project", not after the
// container, so those count too.
func linkedContainer(rt discovery.ProxyRoute, label string, cs []fleet.ContainerView) *fleet.ContainerView {
	if n := rt.Container; n != "" {
		for i := range cs {
			if cs[i].Name == n {
				return &cs[i]
			}
		}
		for i := range cs {
			if svc := cs[i].ComposeService; svc != nil && (*svc == n || cs[i].ComposeProject != nil && *svc+"-"+*cs[i].ComposeProject == n) {
				return &cs[i]
			}
		}
	}
	return routeContainer(rt.Upstream, label, cs)
}

// routeContainer finds the container a reverse_proxy upstream reaches on the
// proxy's own host. label is the route's first DNS label ("sonarr").
//   - A port on the host (127.0.0.1:8989): the container that publishes it.
//     When that container lends its network to others (gluetun), the one
//     among them that exposes the port, or that the route is named after.
//   - Not published: a host-network container that exposes it or is named
//     like the route (homeassistant, chat-bot).
//   - A name (immich_server:2283): that container or compose service.
func routeContainer(up, label string, cs []fleet.ContainerView) *fleet.ContainerView {
	raw := strings.TrimSpace(up)
	if raw == "" {
		return nil
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	p := port + "/tcp"
	if hostLoopback(host) {
		for i := range cs {
			if !hasItem(cs[i].Ports, p) {
				continue
			}
			var guests []*fleet.ContainerView
			for j := range cs {
				if cs[j].NetworkMode == "container:"+cs[i].Name {
					guests = append(guests, &cs[j])
				}
			}
			// The route's name first: images declare ports they don't use
			// (searxng exposes 8080, like qbittorrent).
			for _, g := range guests {
				if sameName(g.Name, label) {
					return g
				}
			}
			for _, g := range guests {
				if hasItem(g.ExposedPorts, p) {
					return g
				}
			}
			return &cs[i]
		}
		for i := range cs {
			if cs[i].NetworkMode == "host" && hasItem(cs[i].ExposedPorts, p) {
				return &cs[i]
			}
		}
		for i := range cs {
			if cs[i].NetworkMode == "host" && sameName(cs[i].Name, label) {
				return &cs[i]
			}
		}
		return nil
	}
	for i := range cs {
		if cs[i].Name == host || cs[i].ComposeService != nil && *cs[i].ComposeService == host {
			return &cs[i]
		}
	}
	return nil
}

func hostLoopback(h string) bool {
	if h == "localhost" || h == "host.docker.internal" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func hasItem(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func sameName(a, b string) bool {
	norm := strings.NewReplacer("-", "", "_", "", ".", "").Replace
	return a != "" && b != "" && norm(strings.ToLower(a)) == norm(strings.ToLower(b))
}

// cardOf tells the card of a container, or 0. A container belongs to the card its monitor names. The other containers of
// its compose project, on the same machine and with no card of their own,
// count for the card whose container is named like the project (nextcloud,
// paperless), or for the only card in the project.
func cardOf(cs []fleet.ContainerView) func(fleet.ContainerView) int64 {
	type key struct {
		m int64
		p string
	}
	project := func(c fleet.ContainerView) string {
		if c.ComposeProject != nil {
			return *c.ComposeProject
		}
		return ""
	}
	cards := map[key]map[int64]bool{}
	named := map[key]int64{}
	for _, c := range cs {
		if c.ServiceID == nil || project(c) == "" {
			continue
		}
		k := key{c.MachineID, project(c)}
		if cards[k] == nil {
			cards[k] = map[int64]bool{}
		}
		cards[k][*c.ServiceID] = true
		if c.Name == k.p {
			named[k] = *c.ServiceID
		}
	}
	return func(c fleet.ContainerView) int64 {
		k := key{c.MachineID, project(c)}
		switch {
		case c.ServiceID != nil:
			return *c.ServiceID
		case k.p == "":
			return 0
		case named[k] != 0:
			return named[k]
		case len(cards[k]) == 1:
			for only := range cards[k] {
				return only
			}
		}
		return 0
	}
}

// tieCards gives each card that no container monitor names its container, from
// what the card already says: Farranest's own, the container Docker discovery
// made it from, else the one the proxy sends its address to. Only containers of
// the hub's Docker, and none when two fit, or two cards claim one.
func (s *Server) tieCards(cs []fleet.ContainerView, cards []serviceRow) []fleet.ContainerView {
	cs = slices.Clone(cs)
	var local []fleet.ContainerView
	tied := map[int64]bool{}
	for _, c := range cs {
		if c.Local {
			local = append(local, c)
		}
		if c.ServiceID != nil {
			tied[*c.ServiceID] = true
		}
	}
	reversed := slices.Clone(local)
	slices.Reverse(reversed)
	var routes []discovery.ProxyRoute
	hub, public := "", ""
	if s.Discovery != nil {
		routes, hub = s.Discovery.Routes(), s.Discovery.HubContainer().Name
		public = discovery.LinkHost(s.Settings.Get().General.PublicURL)
	}
	only := func(fits func(fleet.ContainerView) bool) string {
		id := ""
		for _, c := range local {
			if !fits(c) {
				continue
			}
			if id != "" {
				return ""
			}
			id = c.ID
		}
		return id
	}
	bySource := func(card serviceRow) string {
		isHub := s.hubCard(card.Source, card.SourceRef) || public != "" && discovery.LinkHost(card.URL) == public
		switch {
		case isHub:
			return only(func(c fleet.ContainerView) bool { return c.Name == hub })
		case card.Source != "docker":
			return ""
		}
		project, svc, compose := strings.Cut(card.SourceRef, "/")
		return only(func(c fleet.ContainerView) bool {
			if !compose {
				return c.Name == card.SourceRef
			}
			return c.ComposeProject != nil && *c.ComposeProject == project && c.ComposeService != nil && *c.ComposeService == svc
		})
	}
	byRoute := func(card serviceRow) string {
		id := ""
		for _, rt := range routes {
			own := card.Source == discovery.ProxySource && card.SourceRef == rt.Host
			if rt.PathOnly || !own && discovery.LinkHost(card.URL) != discovery.LinkHost("https://"+rt.Host) {
				continue
			}
			// linkedContainer takes the first that fits: read both ways, a
			// different answer says there are two.
			label, _, _ := strings.Cut(strings.ToLower(rt.Host), ".")
			c, d := linkedContainer(rt, label, local), linkedContainer(rt, label, reversed)
			if c == nil {
				c, d = labelledContainer(card.URL, local), labelledContainer(card.URL, local)
			}
			if c == nil {
				continue
			}
			if c.ID != d.ID || id != "" && id != c.ID {
				return ""
			}
			id = c.ID
		}
		return id
	}
	for _, match := range []func(serviceRow) string{bySource, byRoute} {
		claims := map[string][]int64{}
		for _, card := range cards {
			if !tied[card.ID] && !card.Archived {
				if id := match(card); id != "" {
					claims[id] = append(claims[id], card.ID)
				}
			}
		}
		for i := range cs {
			if ids := claims[cs[i].ID]; len(ids) == 1 && cs[i].ServiceID == nil {
				cs[i].ServiceID = &ids[0]
				tied[ids[0]] = true
			}
		}
	}
	return cs
}

// usageByService adds up the CPU and memory of each card's containers (cardOf).
func usageByService(cs []fleet.ContainerView) map[int64]*serviceUsage {
	card := cardOf(cs)
	out := map[int64]*serviceUsage{}
	for _, c := range cs {
		if c.State != "running" {
			continue
		}
		id := card(c)
		if id == 0 {
			continue
		}
		u := out[id]
		if u == nil {
			u = &serviceUsage{}
			out[id] = u
		}
		u.Containers = append(u.Containers, c.Name)
		if c.CPUPct != nil {
			v := *c.CPUPct
			if u.CPUPct != nil {
				v += *u.CPUPct
			}
			u.CPUPct = &v
		}
		if c.MemBytes != nil {
			v := *c.MemBytes
			if u.MemBytes != nil {
				v += *u.MemBytes
			}
			u.MemBytes = &v
		}
	}
	return out
}
