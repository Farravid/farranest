package network

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/settings"
)

// seedSubnets counts as known what an installation from before kvSubnets had
// configured or already swept: only what is added from now on is new.
func (s *Service) seedSubnets(ctx context.Context, last []string) error {
	var done bool
	var known []string
	if kvGet(ctx, s.DB, kvBaseline, &done); !done || kvGet(ctx, s.DB, kvSubnets, &known) {
		return nil
	}
	known = append(slices.Clone(s.Settings.Get().Network.Subnets), last...)
	if len(known) == 0 {
		return nil // the next sweep says them
	}
	return kvPut(ctx, s.DB, kvSubnets, known)
}

// sweptSubnets is what a sweep says about its subnets.
type sweptSubnets struct {
	fresh, old []netip.Prefix // swept well for the first time, and before
	known      []string       // what to keep in kvSubnets (nil: nothing yet)
}

// added returns the new subnet ip is in. A larger one around a known one is
// new only outside it.
func (w sweptSubnets) added(ip string) (netip.Prefix, bool) {
	a, err := netip.ParseAddr(ip)
	has := func(p netip.Prefix) bool { return p.Contains(a) }
	if err != nil || slices.ContainsFunc(w.old, has) {
		return netip.Prefix{}, false
	}
	i := slices.IndexFunc(w.fresh, has)
	if i < 0 {
		return netip.Prefix{}, false
	}
	return w.fresh[i], true
}

// sweptSubnets tells the subnets this sweep covers well for the first time
// from the known ones. A subnet without devices is not covered yet: with its
// interface still down, a sweep finds nothing and reports no error.
func (s *Service) sweptSubnets(ctx context.Context, cfg settings.Network, res agentproto.ScanResult, baselineDone bool) sweptSubnets {
	known := []string{}
	if !kvGet(ctx, s.DB, kvSubnets, &known) && baselineDone {
		if len(res.Subnets) == 0 {
			return sweptSubnets{}
		}
		return sweptSubnets{known: res.Subnets}
	}
	var w sweptSubnets
	for _, c := range known {
		if p, err := netip.ParsePrefix(c); err == nil {
			w.old = append(w.old, p.Masked())
		}
	}
	// A subnet is forgotten when it leaves the settings, unless one there
	// overlaps it: with another mask, the part already swept is not new. The
	// scanner's own networks stay: one that drops for a while is not new when it
	// returns.
	gone := func(c string) bool {
		return len(cfg.Subnets) > 0 && !slices.ContainsFunc(cfg.Subnets, func(o string) bool {
			a, errA := netip.ParsePrefix(c)
			b, errB := netip.ParsePrefix(o)
			return c == o || errA == nil && errB == nil && a.Overlaps(b)
		})
	}
	w.known = slices.DeleteFunc(known, gone)
	failed, all := failedSubnets(res.Errors)
	if all {
		return w
	}
	for _, c := range res.Subnets {
		p, err := netip.ParsePrefix(c)
		if err != nil || gone(c) || slices.Contains(w.known, c) || slices.Contains(failed, p.Masked()) {
			continue
		}
		if slices.ContainsFunc(res.Devices, func(d agentproto.ScanDevice) bool {
			a, err := netip.ParseAddr(d.IP)
			return err == nil && p.Contains(a)
		}) {
			w.known, w.fresh = append(w.known, c), append(w.fresh, p.Masked())
		}
	}
	return w
}

// saveSubnets keeps the known subnets together with the devices that were
// already in the ones just added. If one were saved without the other, those
// devices would be known and nobody told.
func (s *Service) saveSubnets(ctx context.Context, known []string, present []agentproto.ScanDevice, seq int64, now time.Time) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, d := range present {
		if err := insertDevice(ctx, tx, d, 1, "present when its subnet was added", seq, now); err != nil {
			return err
		}
		sawIP(ctx, tx, normMAC(d.MAC), d.IP, now)
	}
	if err := kvPut(ctx, tx, kvSubnets, known); err != nil {
		return err
	}
	return tx.Commit()
}

// subnetsAdded tells once of the devices that were already in the subnets a
// person just added, instead of once per device.
func (s *Service) subnetsAdded(ctx context.Context, found map[netip.Prefix]int, cfg settings.Network) {
	total, names := 0, []string{}
	for _, p := range slices.SortedFunc(maps.Keys(found), func(a, b netip.Prefix) int {
		return cmp.Or(a.Addr().Compare(b.Addr()), cmp.Compare(a.Bits(), b.Bits()))
	}) {
		total += found[p]
		names = append(names, p.String())
	}
	where := strings.Join(names, ", ")
	title := fmt.Sprintf("New subnet on the network scanner: %s", where)
	msg := fmt.Sprintf("Devices found there and marked as known: %d. Look at the list in case one is not yours. From now on, a new device there alerts once.", total)
	s.Review.Added(ctx, "device", "subnet", title, msg, nil)
	s.Audit.Record(ctx, "system", "network.subnet", "network", fmt.Sprintf("Subnet %s added to the network scanner: %d known devices", where, total), nil)
	if !cfg.AlertUnknown {
		return
	}
	n := notify.Notification{Kind: "subnet_added", Title: title, Message: msg, Severity: notify.SeverityWarning, Tags: []string{"satellite"}, At: s.now()}
	if base := s.publicURL(); base != "" {
		n.Click = base + "/#/infrastructure/network"
	}
	s.Notify.Send(n)
}
