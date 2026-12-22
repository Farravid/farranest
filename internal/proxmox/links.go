package proxmox

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// A machine with an agent and the guest it runs in are found by MAC address:
// the agent reports its interfaces' and the guest's configuration has its
// network cards'. The names are only a fallback.

const (
	// A guest's configuration is one request per guest, so it is read once
	// when the guest is first seen and again every macsEvery, at most
	// macsPerRead of those per read of the cluster.
	macsEvery   = 10 * time.Minute
	macsPerRead = 5
	// One that could not be read is asked for again sooner.
	macsRetry = time.Minute
	// Each request takes at most macTimeout, and all of them together at
	// most macsTimeout per read.
	macTimeout  = 3 * time.Second
	macsTimeout = 10 * time.Second
)

var netKeyRe = regexp.MustCompile(`^net\d+$`)

// GuestMACs reads the MAC addresses of a guest's network cards (net0,
// net1…) from its configuration, as normMACs gives them. ref is "qemu/101"
// or "lxc/200". It needs VM.Audit on /vms/<vmid>, as listing the guest does.
// current=1: the cards the guest runs with, not changes that wait for a restart.
func (c *Client) GuestMACs(ctx context.Context, node, ref string) ([]string, error) {
	var conf map[string]json.RawMessage
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/"+ref+"/config?current=1", &conf); err != nil {
		return nil, err
	}
	return configMACs(conf), nil
}

// configMACs finds them in "virtio=BC:24:11:00:00:01,bridge=vmbr0" (VMs) and
// "name=eth0,bridge=vmbr0,hwaddr=BC:24:11:00:00:02" (containers).
func configMACs(conf map[string]json.RawMessage) []string {
	var out []string
	for k, raw := range conf {
		var v string
		if !netKeyRe.MatchString(k) || json.Unmarshal(raw, &v) != nil {
			continue
		}
		for _, part := range strings.Split(v, ",") {
			_, val, _ := strings.Cut(part, "=")
			out = append(out, val)
		}
	}
	return normMACs(out)
}

// normMACs keeps the Ethernet addresses of in, in one form and once each: a
// bridge usually has the address of its network card.
func normMACs(in []string) []string {
	var out []string
	for _, s := range in {
		m, err := net.ParseMAC(strings.TrimSpace(s))
		if err != nil || len(m) != 6 || m.String() == "00:00:00:00:00:00" {
			continue
		}
		out = append(out, m.String())
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// hardwareMAC: some address is a network card's (a real one or one Proxmox
// gave), not one generated inside the machine, as bridges get, which says
// nothing about the guest it runs in. Before 8.1, Proxmox gave random
// addresses of that same kind (without a mac_prefix): they cannot be told
// from a bridge's, so they count as such. Equal addresses link all the same.
func hardwareMAC(macs []string) bool {
	return slices.ContainsFunc(macs, func(s string) bool {
		m, err := net.ParseMAC(s)
		return err == nil && m[0]&2 == 0
	})
}

// guestCards is what the last read of a guest's configuration said.
type guestCards struct {
	macs []string
	// id: another registration or name under the same VMID may be another guest.
	id       string
	next     time.Time // when to read it again
	answered bool      // Proxmox gave them, or said the token may not read them
	failed   bool      // the last read failed (logged once)
}

// readMACs fills in the guests' MAC addresses, asking Proxmox only for the
// new guests and a few of the oldest readings. Without an agent that reports
// a MAC address there is nothing to compare, and it asks for none.
//
// A request that runs out of time says its node hangs: the node's other
// guests wait for the next read, so they do not use up the time of the rest.
func (s *Service) readMACs(parent context.Context, src Source, nodes []Node, guests []Guest) {
	if s.Machines == nil || !slices.ContainsFunc(s.Machines(), func(m MachineRef) bool { return len(normMACs(slices.Concat(m.MACs, m.ContestedMACs))) > 0 }) {
		for i := range guests {
			guests[i].macsKnown = true
		}
		return
	}
	online := map[string]bool{}
	for _, n := range nodes {
		online[n.Name] = n.Status == "online"
	}
	now := s.now()
	cards := map[string]guestCards{} // a guest that is gone is dropped
	var fresh, due []int
	for i, g := range guests {
		id := strconv.FormatInt(g.rtime, 10) + " " + g.Name
		c, ok := s.cards[g.Ref]
		if !ok || c.id != id {
			c, ok = guestCards{id: id}, false
		}
		cards[g.Ref] = c
		switch {
		case !online[g.Node]: // the node itself answers for its guests
		case !ok || c.next.IsZero():
			fresh = append(fresh, i)
		case !now.Before(c.next):
			due = append(due, i)
		}
	}
	sort.SliceStable(due, func(a, b int) bool { return cards[guests[due[a]].Ref].next.Before(cards[guests[due[b]].Ref].next) })
	ctx, cancel := context.WithTimeout(parent, macsTimeout)
	defer cancel()
	hung := map[string]bool{}
	again := 0
	for k, i := range append(fresh, due...) {
		g := guests[i]
		if hung[g.Node] {
			continue
		}
		if k >= len(fresh) {
			if again == macsPerRead {
				break
			}
			again++
		}
		gctx, done := context.WithTimeout(ctx, macTimeout)
		macs, err := src.GuestMACs(gctx, g.Node, g.Ref)
		done()
		if err != nil && ctx.Err() != nil {
			break // out of time for all: this one and the rest, in the next read
		}
		c := cards[g.Ref]
		c.next = now.Add(macsEvery)
		if err != nil {
			if !c.failed {
				s.Log.Warn("proxmox: cannot read a guest's network cards; it is linked to its machine by name", "ref", g.Ref, "err", err)
			}
			hung[g.Node] = errors.Is(err, context.DeadlineExceeded)
			var ae *APIError
			if errors.As(err, &ae) && ae.Status == 403 {
				c.answered = true
			} else {
				c.next = now.Add(macsRetry) // a node that is starting, say
			}
			c.failed = true
		} else {
			c.macs, c.answered, c.failed = macs, true, false
		}
		cards[g.Ref] = c
	}
	s.cards = cards
	for i := range guests {
		c := cards[guests[i].Ref]
		guests[i].macs, guests[i].macsKnown = c.macs, c.answered
	}
}

// fitsName: the guest has the machine's name, host name or its first label.
func (m MachineRef) fitsName(g Guest) bool {
	for _, k := range []string{m.Name, m.Hostname, strings.SplitN(m.Hostname, ".", 2)[0]} {
		if k = strings.TrimSpace(k); k != "" && strings.EqualFold(k, g.Name) {
			return true
		}
	}
	return false
}

// shares: one of the addresses is the guest's.
func shares(macs []string, g Guest) bool {
	return slices.ContainsFunc(macs, func(a string) bool { return slices.Contains(g.macs, a) })
}

// link is the machine that runs in a guest. byMAC: they share a MAC address;
// otherwise only a name, which an agent can choose.
type link struct {
	MachineRef
	byMAC bool
}

// links finds, for each guest, the machine with an agent that runs in it.
// saved is what savedLinks gives: the guest of each machine's last link by
// MAC address stands for the address while it cannot be read.
//
// A MAC address in common decides. When copies of a guest share it, the
// machine runs in the only one that is running, or, with all of them stopped,
// in the one it ran in; otherwise the name chooses. The name also chooses
// between two machines that report the same address. A machine without any in
// common goes by name, except to a guest whose address is another machine's
// or, when both have network cards to compare, a different one. The machines
// left out for a reason a person can remove are listed as ambiguous, and so is
// a link whose address other machines report too: it can stop the guest from
// following its machine (see followed).
func (s *Service) links(guests []Guest, saved map[int64]savedLink) (map[string]link, []Ambiguity) {
	out := map[string]link{}
	machines := s.machines()
	var amb []Ambiguity
	// pair links each machine to the guest it fits, if that is one and no
	// other machine is left fitting it, and returns the machines it settled
	// and how many fit each guest.
	pair := func(ms []MachineRef, by string, fits func(MachineRef, Guest) bool) (settled map[int64]bool, taken map[string]int) {
		settled, taken = map[int64]bool{}, map[string]int{}
		for _, m := range ms {
			for _, g := range guests {
				if fits(m, g) {
					taken[g.Ref]++
				}
			}
		}
		of := map[string][]MachineRef{}
		for _, m := range ms {
			var all, named, running, last []Guest
			alone := true              // no other machine fits any of them
			for _, g := range guests { // sorted by VMID: the order is stable
				if !fits(m, g) {
					continue
				}
				all = append(all, g)
				alone = alone && taken[g.Ref] == 1
				if m.fitsName(g) {
					named = append(named, g)
				}
				if g.Status == "running" {
					running = append(running, g)
				}
				if saved[m.ID].guest == g.Ref {
					last = append(last, g)
				}
			}
			if len(all) == 0 {
				continue
			}
			settled[m.ID] = true
			if len(all) > 1 {
				switch {
				case by == "mac" && alone && len(running) == 1:
					all = running
				case by == "mac" && len(running) == 0 && len(last) == 1:
					all = last
				case len(named) == 1:
					all = named
				}
			}
			if len(all) > 1 {
				amb = append(amb, Ambiguity{MachineID: m.ID, MachineName: m.Name, By: by, Guests: guestNames(all)})
				continue
			}
			of[all[0].Ref] = append(of[all[0].Ref], m)
		}
		for _, g := range guests {
			all := of[g.Ref]
			ms := all
			if len(all) > 1 {
				ms = nil
				for _, m := range all {
					if m.fitsName(g) {
						ms = append(ms, m)
					}
				}
			}
			if len(ms) == 1 {
				out[g.Ref] = link{ms[0], by == "mac"}
			} else if len(all) > 1 && by == "mac" {
				a := Ambiguity{MachineID: all[0].ID, MachineName: all[0].Name, By: "machines", Guests: guestNames([]Guest{g})}
				for _, m := range all[1:] {
					a.Others = append(a.Others, m.Name)
				}
				amb = append(amb, a)
			}
		}
		return settled, taken
	}
	settled, taken := pair(machines, "mac", func(m MachineRef, g Guest) bool {
		return shares(m.MACs, g) ||
			!g.macsKnown && saved[m.ID].guest == g.Ref
	})
	rest := slices.DeleteFunc(slices.Clone(machines), func(m MachineRef) bool { return settled[m.ID] })
	named, _ := pair(rest, "name", func(m MachineRef, g Guest) bool {
		return m.fitsName(g) && taken[g.Ref] == 0 && (len(g.macs) == 0 || shares(m.ContestedMACs, g) || !hardwareMAC(slices.Concat(m.MACs, m.ContestedMACs)))
	})
	for _, m := range rest {
		if named[m.ID] {
			continue
		}
		var other []Guest // the name fits; the network cards do not
		for _, g := range guests {
			if _, ok := out[g.Ref]; !ok && m.fitsName(g) && taken[g.Ref] == 0 {
				other = append(other, g)
			}
		}
		if len(other) > 0 {
			amb = append(amb, Ambiguity{MachineID: m.ID, MachineName: m.Name, By: "cards", Guests: guestNames(other)})
		}
	}
	for _, g := range guests {
		var others []string
		for _, m := range machines {
			if shares(m.ContestedMACs, g) && out[g.Ref].ID != m.ID {
				others = append(others, m.Name)
			}
		}
		if len(others) == 0 {
			continue
		}
		if l := out[g.Ref]; l.byMAC {
			amb = append(amb, Ambiguity{MachineID: l.ID, MachineName: l.Name, By: "contested", Guests: guestNames([]Guest{g}), Others: others})
		} else if i := slices.IndexFunc(amb, func(a Ambiguity) bool { return a.By == "machines" && a.Guests[0].Ref == g.Ref }); i >= 0 {
			for _, o := range others {
				if o != amb[i].MachineName && !slices.Contains(amb[i].Others, o) {
					amb[i].Others = append(amb[i].Others, o)
				}
			}
		}
	}
	sort.SliceStable(amb, func(i, j int) bool { return amb[i].MachineID < amb[j].MachineID })
	return out, amb
}

func guestNames(gs []Guest) []GuestName {
	out := make([]GuestName, 0, len(gs))
	for _, g := range gs {
		out = append(out, GuestName{g.Ref, g.Name})
	}
	return out
}

// machines are those with an agent, by ID and with their MAC addresses as
// Proxmox writes them.
func (s *Service) machines() []MachineRef {
	if s.Machines == nil {
		return nil
	}
	ms := slices.Clone(s.Machines())
	sort.Slice(ms, func(i, j int) bool { return ms[i].ID < ms[j].ID })
	for i := range ms {
		ms[i].MACs, ms[i].ContestedMACs = normMACs(ms[i].MACs), normMACs(ms[i].ContestedMACs)
	}
	return ms
}

// followed is the machine whose power a guest follows when nobody chose the
// guest's: one with its MAC address that is switched off now and then. All
// the copies with the address follow it, linked or not: which one the machine
// runs in changes when another copy starts, and a copy that stops then is no
// failure. from is the machine it followed so far, which stands for the
// address while it cannot be read.
//
// marked: a person said the machine is switched off now and then. The agent
// chooses both the address and its own power, so without a person's word the
// guest does not follow it. Nor does it when a machine with the address is
// always on, also if another one reported the address first: following the
// other one would hide that this one is down.
func followed(g Guest, from int64, machines []MachineRef) (m MachineRef, marked bool) {
	for _, c := range machines {
		if c.Power != "intermittent" && shares(c.ContestedMACs, g) {
			return MachineRef{}, false
		}
		if !slices.ContainsFunc(c.MACs, func(a string) bool {
			return slices.Contains(g.macs, a) || !g.macsKnown && c.ID == from
		}) {
			continue
		}
		if c.Power != "intermittent" {
			return MachineRef{}, false
		}
		if m.ID == 0 || c.PowerSet && (!marked || c.ID == from) {
			m, marked = c, c.PowerSet
		}
	}
	return m, marked
}
