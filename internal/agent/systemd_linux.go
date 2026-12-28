package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/hostscan"
)

// Systemd reads unit state over the system D-Bus and logs with journalctl.
// Restarts go through D-Bus too; polkit (deploy/polkit) limits them to the
// units in units.restartable, and the agent checks the same list first.
type Systemd struct {
	Cfg *Config

	mu      sync.Mutex
	conn    *dbus.Conn
	ports   map[string][]int
	portsAt time.Time
}

func NewSystemd(cfg *Config) Units { return &Systemd{Cfg: cfg} }

func (s *Systemd) bus() (*dbus.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil && s.conn.Connected() {
		return s.conn, nil
	}
	c, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	s.conn = c
	return c, nil
}

type unitStatus struct {
	Name, Description, Load, Active, Sub, Following string
	Path                                            dbus.ObjectPath
	JobID                                           uint32
	JobType                                         string
	JobPath                                         dbus.ObjectPath
}

// listening maps units to the ports they listen on (same scan as farranest
// hostscan; needs CAP_DAC_READ_SEARCH and CAP_SYS_PTRACE to see other
// users' sockets). Refreshed every 2 minutes.
func (s *Systemd) listening() map[string][]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.portsAt) < 2*time.Minute && s.ports != nil {
		return s.ports
	}
	out := map[string][]int{}
	if rep, err := hostscan.Scan("/proc"); err == nil {
		for _, u := range rep.Units {
			for _, p := range u.Ports {
				out[u.Unit] = append(out[u.Unit], p.Port)
			}
		}
	}
	for k := range out {
		sort.Ints(out[k])
	}
	s.ports, s.portsAt = out, time.Now()
	return out
}

func (s *Systemd) List(ctx context.Context) ([]agentproto.Unit, error) {
	c, err := s.bus()
	if err != nil {
		return nil, err
	}
	var all []unitStatus
	obj := c.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1")
	if err := obj.CallWithContext(ctx, "org.freedesktop.systemd1.Manager.ListUnits", 0).Store(&all); err != nil {
		return nil, err
	}
	ports := s.listening()
	out := []agentproto.Unit{}
	for _, u := range all {
		if !strings.HasSuffix(u.Name, ".service") || u.Load != "loaded" {
			continue
		}
		watch := s.Cfg.Watches(u.Name) || s.Cfg.CanRestart(u.Name)
		if s.Cfg.Auto() && (len(ports[u.Name]) > 0 || u.Active == "failed") {
			watch = true
		}
		if !watch {
			continue
		}
		unit := agentproto.Unit{Name: u.Name, Description: u.Description, ActiveState: u.Active, SubState: u.Sub, Ports: ports[u.Name], Restartable: s.Cfg.CanRestart(u.Name)}
		if unit.Ports == nil {
			unit.Ports = []int{}
		}
		uo := c.Object("org.freedesktop.systemd1", u.Path)
		if v, err := uo.GetProperty("org.freedesktop.systemd1.Unit.StateChangeTimestamp"); err == nil {
			if us, ok := v.Value().(uint64); ok && us > 0 {
				t := time.UnixMicro(int64(us)).UTC().Format(time.RFC3339)
				unit.Since = &t
			}
		}
		if v, err := uo.GetProperty("org.freedesktop.systemd1.Service.NRestarts"); err == nil {
			if n, ok := v.Value().(uint32); ok {
				unit.Restarts = int(n)
			}
		}
		if v, err := uo.GetProperty("org.freedesktop.systemd1.Service.MainPID"); err == nil {
			if n, ok := v.Value().(uint32); ok && n > 0 {
				p := int(n)
				unit.MainPID = &p
			}
		}
		out = append(out, unit)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Systemd) Restart(ctx context.Context, unit string) error {
	if !ValidUnit(unit) || !s.Cfg.CanRestart(unit) {
		return ErrNotRestartable
	}
	c, err := s.bus()
	if err != nil {
		return err
	}
	var job dbus.ObjectPath
	return c.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1").
		CallWithContext(ctx, "org.freedesktop.systemd1.Manager.RestartUnit", 0, unit, "replace").Store(&job)
}

// Logs runs journalctl with fixed arguments; the unit name is validated
// against a strict pattern and must be one this agent watches.
func (s *Systemd) Logs(ctx context.Context, unit string, lines int, follow bool, fn func(agentproto.LogLine)) error {
	if !ValidUnit(unit) {
		return errors.New("invalid unit name")
	}
	if lines <= 0 || lines > 2000 {
		lines = 200
	}
	args := []string{"--no-pager", "--all", "-o", "json", "-n", strconv.Itoa(lines), "-u", unit}
	if follow {
		args = append(args, "-f")
	}
	run, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(run, "journalctl", args...)
	cmd.Env = []string{"LANG=C.UTF-8", "SYSTEMD_COLORS=0"}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var e map[string]any
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		fn(agentproto.LogLine{T: journalTime(e["__REALTIME_TIMESTAMP"]), Line: journalMessage(e["MESSAGE"]), Stream: "journal"})
	}
	if sc.Err() != nil {
		stop() // nobody reads it any more: it would never end
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return nil
	}
	if sc.Err() != nil {
		return sc.Err()
	}
	return err
}
