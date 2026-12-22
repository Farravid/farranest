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
	// All of them together take at most this long per read.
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
// nothing about the guest it runs in.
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
	answered bool      // Proxmox answered, if only to refuse
	failed   bool      // the last read failed (logged once)
}

// readMACs fills in the guests' MAC addresses, asking Proxmox only for the
// new guests and a few of the oldest readings. Without an agent that reports
// a MAC address there is nothing to compare, and it asks for none.
func (s *Service) readMACs(parent context.Context, src Source, nodes []Node, guests []Guest) {
	if s.Machines == nil || !slices.ContainsFunc(s.Machines(), func(m MachineRef) bool { return len(normMACs(m.MACs)) > 0 }) {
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
	for _, i := range append(fresh, due[:min(len(due), macsPerRead)]...) {
		if ctx.Err() != nil {
			break // the rest, in the next read
		}
		g := guests[i]
		c := cards[g.Ref]
		macs, err := src.GuestMACs(ctx, g.Node, g.Ref)
		if err != nil {
			if !c.failed {
				s.Log.Warn("proxmox: cannot read a guest's network cards; it is linked to its machine by name", "ref", g.Ref, "err", err)
			}
			var ae *APIError
			c.answered = c.answered || errors.As(err, &ae)
			c.failed = true
		} else {
			c.macs, c.answered, c.failed = macs, true, false
		}
		c.next = now.Add(macsEvery)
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

// links finds, for each guest, the machine with an agent that runs in it.
//
// A MAC address in common decides. When copies of a guest share it, or two
// machines report it, the name chooses among them. A machine without any in
// common goes by name, except to a guest whose address is another machine's
// or, when both have network cards to compare, a different one. A machine
// that still fits several guests is linked to none and listed as ambiguous.
func (s *Service) links(guests []Guest) (map[string]MachineRef, []Ambiguity) {
	out := map[string]MachineRef{}
	if s.Machines == nil {
		return out, nil
	}
	machines := s.Machines()
	for i := range machines {
		machines[i].MACs = normMACs(machines[i].MACs)
	}
	var amb []Ambiguity
	// pair links each machine to the guest it fits, if that is one and no
	// other machine is left fitting it, and returns the machines it settled
	// and the guests they fit.
	pair := func(ms []MachineRef, by string, fits func(MachineRef, Guest) bool) (settled map[int64]bool, taken map[string]bool) {
		settled, taken = map[int64]bool{}, map[string]bool{}
		of := map[string][]MachineRef{}
		for _, m := range ms {
			var all, named []Guest
			for _, g := range guests { // sorted by VMID: the order is stable
				if fits(m, g) {
					all = append(all, g)
					taken[g.Ref] = true
					if m.fitsName(g) {
						named = append(named, g)
					}
				}
			}
			if len(all) == 0 {
				continue
			}
			settled[m.ID] = true
			if len(all) > 1 && len(named) == 1 {
				all = named
			}
			if len(all) > 1 {
				a := Ambiguity{MachineID: m.ID, MachineName: m.Name, By: by}
				for _, g := range all {
					a.Guests = append(a.Guests, GuestName{g.Ref, g.Name})
				}
				amb = append(amb, a)
				continue
			}
			of[all[0].Ref] = append(of[all[0].Ref], m)
		}
		for _, g := range guests {
			ms := of[g.Ref]
			if len(ms) > 1 {
				ms = slices.DeleteFunc(ms, func(m MachineRef) bool { return !m.fitsName(g) })
			}
			if len(ms) == 1 {
				out[g.Ref] = ms[0]
			}
		}
		return settled, taken
	}
	settled, taken := pair(machines, "mac", func(m MachineRef, g Guest) bool {
		return slices.ContainsFunc(m.MACs, func(a string) bool { return slices.Contains(g.macs, a) })
	})
	rest := slices.DeleteFunc(machines, func(m MachineRef) bool { return settled[m.ID] })
	pair(rest, "name", func(m MachineRef, g Guest) bool {
		return m.fitsName(g) && !taken[g.Ref] && (len(g.macs) == 0 || !hardwareMAC(m.MACs))
	})
	sort.Slice(amb, func(i, j int) bool { return amb[i].MachineID < amb[j].MachineID })
	return out, amb
}
