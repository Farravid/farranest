package fleet

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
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

func capped[T any](list []T) []T {
	if len(list) > maxReported {
		return list[:maxReported]
	}
	return list
}

// cleanText keeps the printable characters of s, up to maxInventoryText.
// Without this, line breaks or text direction marks could make an approval
// say something else.
func cleanText(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if !unicode.IsPrint(r) || r == unicode.ReplacementChar {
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
	inv.Addrs = capped(inv.Addrs)
	return inv
}

// throttle holds back the connection of a machine that sends messages faster
// than an agent does. Messages are delayed, never dropped, and every
// connection of the machine shares the allowance.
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
	if _, err := f.DB.ExecContext(ctx, `DELETE FROM machines WHERE id=?`, old.id); err != nil {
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

func keyOf(a agentproto.Addr) addrKey {
	p, _ := netip.ParsePrefix(a.CIDR)
	return addrKey{p.Addr(), strings.ToLower(a.MAC)}
}

func (f *Fleet) liveLocked(m *mstate) bool {
	return m.peer != nil || (m.byeAt.IsZero() && f.clock().Sub(m.lastSeen) < addrHold)
}

// claimAddrsLocked marks as contested the addresses that m starts reporting
// while another live machine holds them. m keeps those it already held.
func (f *Fleet) claimAddrsLocked(m *mstate, addrs []agentproto.Addr) []agentproto.Addr {
	ips, macs := map[netip.Addr]bool{}, map[string]bool{}
	for _, o := range f.ms {
		if o == m || o.approval != "approved" || !f.liveLocked(o) {
			continue
		}
		for _, a := range o.addrs {
			if a.Contested {
				continue
			}
			k := keyOf(a)
			if k.ip.IsValid() {
				ips[k.ip] = true
			}
			if k.mac != "" {
				macs[k.mac] = true
			}
		}
	}
	held := map[addrKey]bool{}
	for _, a := range m.addrs {
		if !a.Contested {
			held[keyOf(a)] = true
		}
	}
	out := make([]agentproto.Addr, len(addrs))
	for i, a := range addrs {
		k := keyOf(a)
		a.Contested = !held[k] && (ips[k.ip] || macs[k.mac])
		out[i] = a
	}
	return out
}
