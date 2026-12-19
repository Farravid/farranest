package scanner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// Scanner keeps a connection to the hub over the local socket and sweeps on
// the hub's schedule. It holds no state on disk: the container is read-only,
// so its identity lives in memory and it pairs again over the socket (which
// the hub trusts through filesystem permissions) after a restart.
type Scanner struct {
	Socket   string // FARRANEST_SCANNER_SOCKET, default /run/farranest-scanner/scanner.sock
	Version  string
	Hostname string
	Log      *slog.Logger
	// Scan is the sweep (tests replace it).
	Scan func(ctx context.Context, cfg agentproto.ScanConfig) agentproto.ScanResult

	key ed25519.PrivateKey
}

// DefaultConfig is used until the hub sends one.
var DefaultConfig = agentproto.ScanConfig{Interval: 300, PingTimeoutMs: 1000}

func (s *Scanner) defaults() {
	if s.Socket == "" {
		s.Socket = "/run/farranest-scanner/scanner.sock"
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
	if s.Scan == nil {
		s.Scan = Scan
	}
	if s.Hostname == "" {
		s.Hostname, _ = os.Hostname()
	}
	if s.key == nil {
		_, s.key, _ = ed25519.GenerateKey(rand.Reader)
	}
}

// Run connects, reconnecting with backoff (2 s → 1 min) until ctx ends.
func (s *Scanner) Run(ctx context.Context) error {
	s.defaults()
	wait := 2 * time.Second
	for ctx.Err() == nil {
		accepted, err := s.once(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if accepted {
			wait = 2 * time.Second
		}
		s.Log.Warn("no connection to Farranest; retrying", "err", err, "in", wait)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		wait = min(wait*2, time.Minute)
	}
	return nil
}

func (s *Scanner) once(ctx context.Context) (accepted bool, err error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", s.Socket)
	if err != nil {
		return false, err
	}
	t := &agentproto.StreamTransport{RW: c}
	defer t.Close()
	inv := agentproto.Inventory{Hostname: s.Hostname, OS: "linux", AgentVersion: s.Version, Role: "scanner", Local: true}
	// No hub key is pinned: the hub makes a new one each time it starts, and
	// farranest-scanner outlives a restart of Farranest. The socket's permissions are
	// what makes the other end Farranest.
	sess, err := agentproto.Dial(t, s.key, nil, "", inv)
	if err != nil {
		return false, err
	}
	_, ifaces, _ := DefaultSubnets(HostAddrsNow())
	if err := sess.SendMsg(agentproto.Msg("interfaces", ifaces)); err != nil {
		return false, err
	}
	return s.serve(ctx, sess)
}

// serve runs one session; accepted says whether the hub accepted the scanner.
func (s *Scanner) serve(ctx context.Context, sess *agentproto.Session) (accepted bool, err error) {
	msgs := make(chan agentproto.Message)
	errc := make(chan error, 1)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			m, err := sess.RecvMsg()
			if err != nil {
				errc <- err
				return
			}
			select {
			case msgs <- m:
			case <-stop:
				return
			}
		}
	}()
	go func() {
		<-ctx.Done()
		sess.Close()
	}()

	cfg := DefaultConfig
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	results := make(chan agentproto.ScanResult, 1)
	scanning := false
	start := func() {
		if scanning || !accepted {
			return
		}
		scanning = true
		c := cfg
		go func() { results <- s.Scan(ctx, c) }()
	}
	for {
		select {
		case err := <-errc:
			return accepted, err
		case <-ctx.Done():
			return accepted, nil
		case r := <-results:
			scanning = false
			if err := sess.SendMsg(agentproto.Msg("scan", r)); err != nil {
				return accepted, err
			}
			timer.Reset(time.Duration(interval(cfg)) * time.Second)
		case <-timer.C:
			start()
		case m := <-msgs:
			switch m.Type {
			case "status":
				var st agentproto.Status
				json.Unmarshal(m.Data, &st)
				if st.State != "accepted" {
					return false, fmt.Errorf("the hub does not accept the scanner: %s %s", st.State, st.Message)
				}
				accepted = true
				timer.Reset(2 * time.Second) // first sweep soon, the hub may still send its config
			case "config":
				var c agentproto.ScanConfig
				if json.Unmarshal(m.Data, &c) == nil {
					cfg = c
					accepted = true
					if !scanning {
						timer.Reset(time.Second)
					}
				}
			case "cmd":
				reply := agentproto.Message{Type: "result", ID: m.ID}
				if m.Name == "scan.now" {
					start()
				} else {
					// The scanner has a single command; anything else is refused.
					reply.Error = "unknown_command"
				}
				if err := sess.SendMsg(reply); err != nil {
					return accepted, err
				}
			}
		}
	}
}

func interval(c agentproto.ScanConfig) int {
	switch {
	case c.Interval < 60:
		return 60
	case c.Interval > 3600:
		return 3600
	}
	return c.Interval
}
