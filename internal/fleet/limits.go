package fleet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/uptime"
)

// Limits on what an agent can make the hub store. They sit well above what a
// real machine reports: they only stop a hostile or broken agent.
const (
	// maxReported caps each list of a report (containers, units, disks…).
	maxReported = 1000
	maxDisks    = 256
	maxGPUs     = 64
	maxFeatures = 32
	// maxAddrs also limits how much of a network one agent can claim.
	maxAddrs = 128
	// maxSampleValues caps the readings kept in memory for one machine: one
	// that reports every second with 35 series fills keepSamples.
	maxSampleValues = 300_000
	// smartGap: the agent reads its disks every 5 minutes at most, so closer
	// readings leave no history.
	smartGap = time.Minute
	// maxDisputesSaid caps the address disputes remembered as already in the
	// audit log, per machine.
	maxDisputesSaid = 1000
	// maxMachineMonitors caps the monitors Farranest creates on its own for
	// one machine: a list whose names change in every report stays under
	// maxReported and would still add monitors forever.
	maxMachineMonitors = 2000
	// maxInventoryText caps, in characters, each text of an inventory: a
	// pending agent, which nobody has trusted yet, chooses them all.
	maxInventoryText = 64

	// An agent sends up to 8 messages per report, and the shortest interval
	// agent.yml accepts is 1 s.
	messageEvery = 100 * time.Millisecond
	messageBurst = 100

	// pendingSilence: a pending agent retries every minute, so one silent
	// for this long can give up its place in the queue.
	pendingSilence = 10 * time.Minute
	// addrHold is how long a silent machine keeps its addresses from being
	// claimed by another. After that, DHCP may have handed them out again.
	addrHold = 10 * time.Minute
)

func capped[T any](list []T, limit int) []T {
	return list[:min(len(list), limit)]
}

// cut: a list this long may have lost its end, so what is missing from it
// says nothing.
func cut[T any](list []T) bool { return len(list) >= maxReported }

// truncatedLocked names the lists of m that reached their cap.
func (m *mstate) truncatedLocked() []string {
	var out []string
	if cut(m.containers) {
		out = append(out, "containers")
	}
	if cut(m.units) {
		out = append(out, "units")
	}
	if cut(m.jobs) {
		out = append(out, "jobs")
	}
	if m.latest != nil && len(m.latest.Disks) >= maxDisks || len(m.smart) >= maxDisks {
		out = append(out, "disks")
	}
	return out
}

// invisible: Go counts it as printable, but it shows as nothing or as a gap:
// with one, "nas" is another name that reads the same.
func invisible(r rune) bool {
	return r == '\u2800' || unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// cleanText keeps the visible characters of s, up to maxInventoryText.
// Without this, line breaks or text direction marks could make an approval
// say something else.
func cleanText(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if !unicode.IsPrint(r) || r == unicode.ReplacementChar || invisible(r) {
			continue
		}
		if n++; n > maxInventoryText {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func cleanInventory(inv agentproto.Inventory) agentproto.Inventory {
	for _, s := range []*string{&inv.Hostname, &inv.Name, &inv.OS, &inv.OSVersion, &inv.Arch, &inv.Chassis, &inv.AgentVersion, &inv.Gateway} {
		*s = cleanText(*s)
	}
	inv.Addrs = append([]agentproto.Addr(nil), capped(inv.Addrs, maxAddrs)...)
	for i := range inv.Addrs {
		a := &inv.Addrs[i]
		a.Iface, a.CIDR, a.MAC = cleanText(a.Iface), cleanText(a.CIDR), cleanText(a.MAC)
	}
	inv.Features = append([]string(nil), capped(inv.Features, maxFeatures)...)
	for i := range inv.Features {
		inv.Features[i] = cleanText(inv.Features[i])
	}
	return inv
}

// throttle holds back the connection of a machine that sends messages faster
// than an agent does. Messages are delayed, never dropped, and the machine
// keeps its allowance when it connects again.
func (f *Fleet) throttle(ctx context.Context, id int64) {
	now := time.Now()
	f.mu.Lock()
	m := f.ms[id]
	if m == nil {
		f.mu.Unlock()
		return
	}
	if from := now.Add(-messageBurst * messageEvery); m.nextMessage.Before(from) {
		m.nextMessage = from
	}
	m.nextMessage = m.nextMessage.Add(messageEvery)
	wait := m.nextMessage.Sub(now)
	f.mu.Unlock()
	if wait <= 0 {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(wait):
	}
}

// asked: the message answers a command or a log stream the hub started.
func (c *conn) asked(m agentproto.Message) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch m.Type {
	case "result":
		return c.pending[m.ID] != nil
	case "stream":
		return c.streams[m.ID] != nil
	}
	return false
}

var errMonitorCap = errors.New("this machine has too many monitors")

// monitorCreator creates monitors for machine id until it has
// maxMachineMonitors, counting those in views. The first refusal leaves a
// trace in the audit.
func (f *Fleet) monitorCreator(ctx context.Context, id int64, views []uptime.View) func(uptime.Config) (uptime.View, error) {
	n := 0
	for _, v := range views {
		if v.MachineID == id {
			n++
		}
	}
	return func(cfg uptime.Config) (uptime.View, error) {
		if n >= maxMachineMonitors {
			f.mu.Lock()
			m := f.ms[id]
			first := m != nil && !m.monitorCapSaid
			var name string
			if first {
				m.monitorCapSaid, name = true, m.name
			}
			f.mu.Unlock()
			if first {
				f.Log.Warn("too many monitors for one machine", "machine", id, "max", maxMachineMonitors)
				f.Audit.Record(ctx, "system", "machine.monitor_cap", fmt.Sprintf("machine:%d", id),
					fmt.Sprintf("Machine “%s” has %d monitors: Farranest adds no more on its own", name, maxMachineMonitors), nil)
			}
			return uptime.View{}, errMonitorCap
		}
		v, err := f.Engine.Create(ctx, cfg)
		if err == nil {
			n++
		}
		return v, err
	}
}

// --- names ---

// sameNameLocked is the approved machine that a pending one could be taken
// for: one with the same name or hostname, ignoring case and domain.
func (f *Fleet) sameNameLocked(p *mstate) string {
	if p.approval != "pending" {
		return ""
	}
	short := func(s string) string {
		s, _, _ = strings.Cut(strings.ToLower(s), ".")
		return s
	}
	var found *mstate
	for _, m := range f.ms {
		if m.approval != "approved" || (found != nil && found.id < m.id) {
			continue
		}
		for _, a := range []string{p.name, p.hostname} {
			if a = short(a); a != "" && (a == short(m.name) || a == short(m.hostname)) {
				found = m
			}
		}
	}
	if found == nil {
		return ""
	}
	return found.name
}

// trustSummary is the text of a pending machine's approval.
func trustSummary(osVersion, arch, fp, sameName string) string {
	if sameName != "" {
		return fmt.Sprintf("“%s” is already an approved machine and this agent has a different key. Unless you have just reinstalled its agent, reject it: another device may be using its name. System: %s %s. Fingerprint: %s.", sameName, osVersion, arch, fp)
	}
	return fmt.Sprintf("An agent without a sign-up token wants to send data and accept container and service commands. System: %s %s. Fingerprint: %s. Approve it only if you recognise the machine.", osVersion, arch, fp)
}

// evictPendingLocked frees the place of the pending machine that has been
// silent longest, if any passed pendingSilence. Its approval closes with it.
func (f *Fleet) evictPendingLocked(ctx context.Context) bool {
	var old *mstate
	for _, m := range f.ms {
		if m.approval == "pending" && f.clock().Sub(m.knocked) > pendingSilence && (old == nil || m.knocked.Before(old.knocked)) {
			old = m
		}
	}
	if old == nil {
		return false
	}
	f.closeApprovals(ctx, old.id, "rejected")
	// Only an eviction leaves an approval rejected by "system". The earlier
	// ones go, or a flood of agents would grow the table for good; the newest
	// row stays because SQLite gives the highest id out again.
	f.DB.ExecContext(ctx, `DELETE FROM review_items WHERE kind='approval' AND resource='machine' AND state='rejected' AND decided_by='system'
		AND id < (SELECT max(id) FROM review_items)`)
	if err := f.deleteRow(ctx, old.id); err != nil {
		return false
	}
	delete(f.ms, old.id)
	f.Hub.Publish("machine", map[string]any{"id": old.id, "deleted": true})
	return true
}

// --- addresses ---

type addrKey struct {
	ip  netip.Addr
	mac string
}

// keyOf reads the MAC address as the Proxmox links do: in any of its forms.
// Otherwise an agent could write another machine's with dashes and take it
// without a dispute.
func keyOf(a agentproto.Addr) addrKey {
	p, _ := netip.ParsePrefix(a.CIDR)
	mac := strings.ToLower(strings.TrimSpace(a.MAC))
	if hw, err := net.ParseMAC(mac); err == nil {
		mac = hw.String()
	}
	return addrKey{p.Addr(), mac}
}

// holdsLocked: m reported not long ago, also when it said goodbye since then
// or its connection is half closed. Its addresses are still its own.
func (f *Fleet) holdsLocked(m *mstate) bool {
	return !m.lastSeen.IsZero() && f.clock().Sub(m.lastSeen) < addrHold
}

// claimAddrsLocked marks as contested the addresses that m starts reporting
// while another machine holds them, the IP and the MAC address each on its own:
// a cloned VM shares only the second. m keeps those it already held. What it
// takes or tries to take from another machine is left in m.disputes for the
// audit log.
func (f *Fleet) claimAddrsLocked(m *mstate, addrs []agentproto.Addr) []agentproto.Addr {
	type owner struct {
		name  string
		holds bool
	}
	ips, macs := map[netip.Addr]owner{}, map[string]owner{}
	for _, o := range f.ms {
		if o == m || o.approval != "approved" {
			continue
		}
		ow := owner{o.name, f.holdsLocked(o)}
		for _, a := range o.addrs {
			k := keyOf(a)
			if k.ip.IsValid() && !a.ContestedIP() && !ips[k.ip].holds {
				ips[k.ip] = ow
			}
			if k.mac != "" && !a.ContestedMAC() && !macs[k.mac].holds {
				macs[k.mac] = ow
			}
		}
	}
	before := map[addrKey]agentproto.Addr{}
	for _, a := range m.addrs {
		before[keyOf(a)] = a
	}
	out := make([]agentproto.Addr, len(addrs))
	for i, a := range addrs {
		k := keyOf(a)
		was, known := before[k]
		ow, byIP := ips[k.ip], true
		if o := macs[k.mac]; ow.name == "" || (o.holds && !ow.holds) {
			ow, byIP = o, false
		}
		ip := ips[k.ip].holds && (!known || was.ContestedIP())
		mac := macs[k.mac].holds && (!known || was.ContestedMAC())
		a.Contested, a.ContestedPart = ip || mac, ""
		if ip != mac {
			a.ContestedPart = firstOf(ip, "ip", "mac")
		}
		if ow.name != "" && (!known || a.Contested != was.Contested) && len(m.disputeSaid) < maxDisputesSaid {
			d := fmt.Sprintf("%s (%s)", firstOf(byIP, k.ip.String(), k.mac), ow.name)
			if !m.disputeSaid[d] {
				if m.disputeSaid == nil {
					m.disputeSaid = map[string]bool{}
				}
				m.disputeSaid[d] = true
				m.disputes = append(m.disputes, d)
			}
		}
		out[i] = a
	}
	return out
}

func firstOf(ok bool, a, b string) string {
	if ok {
		return a
	}
	return b
}

// recordDisputes writes in the audit log the addresses of other machines that
// machine id has just started to report, in one entry.
func (f *Fleet) recordDisputes(ctx context.Context, id int64) {
	f.mu.Lock()
	var list []string
	var name string
	if m := f.ms[id]; m != nil {
		list, m.disputes, name = m.disputes, nil, m.name
	}
	f.mu.Unlock()
	if len(list) == 0 {
		return
	}
	more := ""
	if n := len(list) - 10; n > 0 {
		list, more = list[:10], fmt.Sprintf(" +%d", n)
	}
	f.Audit.Record(ctx, "system", "machine.addr_dispute", fmt.Sprintf("machine:%d", id),
		fmt.Sprintf("Machine “%s” reports addresses another machine already has: %s", name, strings.Join(list, ", ")+more), nil)
}

// machineAt is the remote machine with that IP. disputed: another one that is
// on reports it too, and Farranest can't tell whose it is. Which of them came
// first says nothing: a claimer may have been there before the real owner.
func (f *Fleet) machineAt(ip netip.Addr) (id int64, disputed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var on []int64
	var off *mstate
	for mid, m := range f.ms {
		if m.local || m.approval != "approved" {
			continue
		}
		i := slices.IndexFunc(m.addrs, func(a agentproto.Addr) bool { return keyOf(a).ip == ip })
		if i < 0 {
			continue
		}
		switch isOn := f.holdsLocked(m); {
		case isOn && m.addrs[i].ContestedIP():
			disputed = true
		case isOn:
			on = append(on, mid)
		case m.addrs[i].ContestedIP():
		case off == nil, m.lastSeen.After(off.lastSeen), m.lastSeen.Equal(off.lastSeen) && mid < off.id:
			off = m
		}
	}
	switch {
	case disputed || len(on) > 1:
		return 0, true
	case len(on) == 1:
		return on[0], false
	// Of those that are off, the last one seen: the others lost the address
	// through DHCP, or are the same machine before its agent was reinstalled.
	case off != nil:
		return off.id, false
	}
	return 0, false
}

// IsOff: machine id is approved and not talking to the hub.
func (f *Fleet) IsOff(id int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[id]
	return m != nil && m.approval == "approved" && f.rawLocked(m, f.clock()) != "up"
}

// IsLocalAddr: the agent of the machine Farranest runs on reports that IP.
func (f *Fleet) IsLocalAddr(ip netip.Addr) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.ms {
		if m.local && slices.ContainsFunc(m.addrs, func(a agentproto.Addr) bool { return keyOf(a).ip == ip }) {
			return true
		}
	}
	return false
}

// MachineMonitorAt is the monitor of the remote machine with that IP among its
// addresses (0: none), for what the proxy sends there to depend on. When the
// address is disputed there is none: whoever holds the address could silence
// the alerts of what is behind it.
func (f *Fleet) MachineMonitorAt(ctx context.Context, ip string) (monitor int64, disputed bool) {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return 0, false
	}
	id, disputed := f.machineAt(addr)
	if id == 0 {
		return 0, disputed
	}
	return f.ensureMonitor(ctx, id), false
}
