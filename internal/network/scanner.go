package network

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/settings"
)

// --- scanner status ---

type LastScan struct {
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt"`
	Devices   int       `json:"devices"`
	Errors    []string  `json:"errors"`
	// Kept so the map still has the scanner's networks after a restart.
	Subnets []string `json:"subnets,omitempty"`
}

type scannerState struct {
	Connected  bool                   `json:"connected"`
	Version    string                 `json:"version"`
	Last       *LastScan              `json:"lastScan"`
	Subnets    []string               `json:"subnets"`
	Interfaces []agentproto.Interface `json:"interfaces"`
	Interval   int                    `json:"interval"`
	Message    string                 `json:"message,omitempty"`
}

func (st *scannerState) loadLast(ctx context.Context, db *sql.DB) {
	var l LastScan
	if kvGet(ctx, db, kvLast, &l) {
		st.Last, st.Subnets = &l, l.Subnets
	}
}

func (st *scannerState) recordScan(res agentproto.ScanResult, _ int64) {
	errs := res.Errors
	if errs == nil {
		errs = []string{}
	}
	if len(res.Subnets) > 0 {
		st.Subnets = res.Subnets
	}
	st.Last = &LastScan{StartedAt: time.UnixMilli(res.StartedAt).UTC(), EndedAt: time.UnixMilli(res.EndedAt).UTC(), Devices: len(res.Devices), Errors: errs, Subnets: st.Subnets}
	if len(res.Interfaces) > 0 {
		st.Interfaces = res.Interfaces
	}
}

// Status is GET /api/v1/network/scanner.
func (s *Service) Status() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status
	cfg := s.Settings.Get().Network
	subnets := cfg.Subnets
	if len(subnets) == 0 {
		subnets = st.Subnets // the scanner's own networks
	}
	if subnets == nil {
		subnets = []string{}
	}
	ifs := st.Interfaces
	if ifs == nil {
		ifs = []agentproto.Interface{}
	}
	msg := st.Message
	if !st.Connected && msg == "" {
		msg = "farranest-scanner is not connected: start the farranest-scanner service of the compose. Without it, the device list is not updated."
	}
	return map[string]any{"connected": st.Connected, "version": st.Version, "lastScan": st.Last, "subnets": subnets,
		"interfaces": ifs, "interval": cfg.Interval, "message": msg}
}

// --- settings ---

// ValidateSettings: CIDRs in private ranges, at most 4096 addresses in total,
// interval 60..3600 s, dnsServer an IP (or empty).
func ValidateSettings(n *settings.Network) error {
	if n.Subnets == nil {
		n.Subnets = []string{}
	}
	if n.Interval == 0 {
		n.Interval = 300
	}
	if n.Interval < 60 || n.Interval > 3600 {
		return errors.New("The interval must be between 60 and 3600 seconds")
	}
	if n.AwayMinutes == 0 {
		n.AwayMinutes = 30
	}
	if n.AwayMinutes < 5 || n.AwayMinutes > 1440 {
		return errors.New("A device counts as gone after 5 to 1440 minutes")
	}
	total := 0
	for i, c := range n.Subnets {
		p, err := netip.ParsePrefix(c)
		if err != nil || !p.Addr().Is4() {
			return fmt.Errorf("'%s' is not an IPv4 subnet in CIDR format (192.0.2.0/24)", c)
		}
		p = p.Masked()
		if !p.Addr().IsPrivate() {
			return fmt.Errorf("'%s' is not a private network: Farranest only sweeps local networks", c)
		}
		if p.Bits() < 16 {
			return fmt.Errorf("'%s' is too large (/16 at most)", c)
		}
		total += 1 << (32 - p.Bits())
		n.Subnets[i] = p.String()
	}
	if total > 4096 {
		return errors.New("Too many addresses in total (4096 at most, for example 16 /24 networks)")
	}
	if n.DNSServer != "" {
		if _, err := netip.ParseAddr(n.DNSServer); err != nil {
			return errors.New("The DNS server must be an IP address")
		}
	}
	return nil
}

func (s *Service) config() agentproto.ScanConfig {
	n := s.Settings.Get().Network
	subs := n.Subnets
	if subs == nil {
		subs = []string{}
	}
	return agentproto.ScanConfig{Subnets: subs, Interval: n.Interval, DNSServer: n.DNSServer, PingTimeoutMs: 800}
}

// PushConfig sends the current settings to the connected scanner (on change).
func (s *Service) PushConfig() {
	s.mu.Lock()
	c := s.scanner
	s.mu.Unlock()
	if c != nil {
		c.send(agentproto.Msg("config", s.config()))
	}
}

// --- the scanner link ---

// scannerConn is the connected farranest-scanner. There is at most one.
type scannerConn struct {
	sess *agentproto.Session
	mu   sync.Mutex
	seq  int
}

func (c *scannerConn) send(m agentproto.Message) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sess.SendMsg(m)
}

var ErrNoScanner = errors.New("farranest-scanner is not connected")

// ScanNow asks the scanner for a sweep right away (closed command «scan.now»).
func (s *Service) ScanNow() error {
	s.mu.Lock()
	c := s.scanner
	s.mu.Unlock()
	if c == nil {
		if s.DemoScan != nil {
			go s.DemoScan()
			return nil
		}
		return ErrNoScanner
	}
	c.mu.Lock()
	c.seq++
	id := strconv.Itoa(c.seq)
	c.mu.Unlock()
	m := agentproto.Message{Type: "cmd", ID: id, Name: "scan.now"}
	return c.send(m)
}

// ListenUnix serves the scanner socket. Whoever can open it is trusted as
// this host's scanner (filesystem permissions, like the local agent). The
// hub key is created per start: the scanner pins it again after a restart.
func (s *Service) ListenUnix(ctx context.Context, path string) error {
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o770); err != nil {
		return err
	}
	os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	os.Chmod(path, 0o660)
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go s.Serve(ctx, &agentproto.StreamTransport{RW: c}, key)
		}
	}()
	return nil
}

// Serve runs one scanner connection: handshake, role check, config, then
// interfaces/scan messages until it drops.
func (s *Service) Serve(ctx context.Context, t agentproto.Transport, key ed25519.PrivateKey) {
	defer t.Close()
	type res struct {
		s   *agentproto.Session
		err error
	}
	ch := make(chan res, 1)
	go func() {
		sess, err := agentproto.Accept(t, key)
		ch <- res{sess, err}
	}()
	var sess *agentproto.Session
	select {
	case r := <-ch:
		if r.err != nil {
			s.logf("scanner: handshake failed", "err", r.err)
			return
		}
		sess = r.s
	case <-time.After(15 * time.Second):
		return
	case <-ctx.Done():
		return
	}
	inv := sess.Hello.Inventory
	if inv.Role != "scanner" {
		sess.SendMsg(agentproto.Msg("status", agentproto.Status{State: "rejected", Message: "This socket is only for farranest-scanner; agents use agent.sock"}))
		return
	}
	if err := sess.SendMsg(agentproto.Msg("status", agentproto.Status{State: "accepted"})); err != nil {
		return
	}
	c := &scannerConn{sess: sess}
	s.mu.Lock()
	prev := s.scanner
	s.scanner = c
	s.status.Connected, s.status.Version, s.status.Message = true, inv.AgentVersion, ""
	s.mu.Unlock()
	if prev != nil {
		prev.sess.Close() // a newer scanner replaces the old link
	}
	if s.Log != nil {
		s.Log.Info("farranest-scanner connected (hub key pinned for this Farranest session)", "version", inv.AgentVersion, "host", inv.Hostname)
	}
	s.Hub.Publish("scanner", map[string]any{"connected": true})
	c.send(agentproto.Msg("config", s.config()))
	defer func() {
		s.mu.Lock()
		if s.scanner == c {
			s.scanner = nil
			s.status.Connected = false
		}
		s.mu.Unlock()
		s.Hub.Publish("scanner", map[string]any{"connected": false})
	}()
	for {
		m, err := sess.RecvMsg()
		if err != nil {
			return
		}
		switch m.Type {
		case "interfaces":
			var ifs []agentproto.Interface
			if json.Unmarshal(m.Data, &ifs) == nil {
				s.mu.Lock()
				s.status.Interfaces = ifs
				s.mu.Unlock()
				s.Hub.Publish("scanner", map[string]any{"interfaces": len(ifs)})
			}
		case "scan":
			var r agentproto.ScanResult
			if json.Unmarshal(m.Data, &r) == nil {
				if err := s.Ingest(ctx, r); err != nil {
					s.logf("scanner: could not save the sweep", "err", err)
				}
			}
		}
	}
}

// SetDemoStatus lets the demo pretend a scanner is connected.
func (s *Service) SetDemoStatus(version string, ifs []agentproto.Interface, subnets []string) {
	s.mu.Lock()
	s.status.Connected, s.status.Version, s.status.Interfaces, s.status.Subnets = true, version, ifs, subnets
	s.mu.Unlock()
}

func (s *Service) logf(msg string, args ...any) {
	if s.Log != nil {
		s.Log.Warn(msg, args...)
	}
}
