package agent

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/containers"
	"github.com/farravid/farranest/internal/dockerapi"
)

type Agent struct {
	Cfg     *Config
	State   *State
	Sys     System
	Units   Units
	Docker  *containers.Collector // nil: no container reporting
	Ops     *dockerapi.Client     // nil: container actions refused here
	Egress  *EgressWatcher        // connections to public addresses (homelab map)
	Compose *Compose
	Smart   *Smart // nil: no disk health on this system
	// Jobs and Packages: backups, automatic updates and system packages
	// (nil off Linux; Packages also nil without apt).
	Jobs     *Jobs
	Packages *Packages
	// Tasks applies Farranest's tasks (nil off Linux; refused without tasks.enabled).
	Tasks *Tasks
	// Restic reads restic repositories as root (nil off Linux; refused
	// without tasks.enabled).
	Restic  *Restic
	Log     *slog.Logger
	Version string
	// measureOnly (Windows): nothing here acts on the machine or reads its
	// files, whatever agent.yml says, so every command is refused.
	measureOnly bool

	checks checkSlots // of checks.run
	look   Look

	editMu    sync.Mutex // one change of an app's files at a time
	runDocker func(ctx context.Context, stdin []byte, args ...string) (out, msg []byte, err error)

	command commandSlot

	mu       sync.Mutex
	sess     *agentproto.Session
	leave    context.CancelFunc // ends the last connection, goodbye first; nil before the first one
	left     chan struct{}      // closed when that connection is over
	resume   chan struct{}      // closed by Resume; nil when the machine is not suspended
	streams  map[string]context.CancelFunc
	watched  map[string]bool
	reportCt bool
	// smartSent, jobsSent and pkgsSent are the versions of those readings
	// this session already sent.
	smartSent, jobsSent, pkgsSent int
}

// New wires an agent from its configuration.
func New(cfg *Config, st *State, log *slog.Logger, version string) *Agent {
	return newFor(runtime.GOOS, cfg, st, log, version)
}

func newFor(goos string, cfg *Config, st *State, log *slog.Logger, version string) *Agent {
	if goos == "windows" {
		return &Agent{Cfg: cfg, State: st, Sys: NewSystem(), Units: NewSystemd(cfg), Log: log, Version: version, measureOnly: true}
	}
	a := &Agent{Cfg: cfg, State: st, Sys: NewSystem(), Units: NewSystemd(cfg), Egress: NewEgressWatcher(), Compose: NewCompose(cfg), Smart: NewSmart(), Jobs: NewJobs(cfg), Packages: NewPackages(), Tasks: NewTasks(cfg), Restic: NewRestic(cfg, cfg.StateDir), Log: log, Version: version}
	if cfg.Docker.Endpoint != "" {
		a.Docker = &containers.Collector{Client: dockerapi.New(cfg.Docker.Endpoint)}
	}
	if cfg.Docker.Actions != "" {
		a.Ops = dockerapi.New(cfg.Docker.Actions)
	}
	return a
}

// pruneLoop drops old copies, of the files edited (they have secrets) and of
// the apps' data.
func (a *Agent) pruneLoop(ctx context.Context, every time.Duration) {
	for {
		a.pruneEdits(time.Now())
		a.Compose.Prune(time.Now())
		a.Compose.PruneSnapshots(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// Run keeps a session with the hub open, reconnecting with backoff.
func (a *Agent) Run(ctx context.Context) error {
	if a.Egress != nil {
		go a.Egress.Run(ctx)
	}
	if a.Compose != nil || a.Restic != nil || a.Cfg.Allow.Commands {
		sweepTransient(ctx, a.Log)
	}
	if a.Compose != nil {
		go a.pruneLoop(ctx, 24*time.Hour)
		go a.Compose.StartStopped(ctx, a.Log)
	}
	if a.Smart != nil {
		go a.Smart.Run(ctx)
	}
	if a.Jobs != nil {
		go a.Jobs.Run(ctx)
	}
	if a.Packages != nil {
		go a.Packages.Run(ctx)
	}
	backoff := firstBackoff
	for {
		a.untilResume(ctx)
		accepted, err := a.once(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if a.untilResume(ctx) || err == nil {
			continue // suspended, and maybe resumed already
		}
		var p pendingErr
		if errors.As(err, &p) {
			a.Log.Warn("the hub has not approved this machine yet; approve it in Farranest (Review)", "fingerprint", a.State.Fingerprint())
		} else {
			a.Log.Warn("no connection to the hub", "err", err)
		}
		var wait time.Duration
		wait, backoff = retry(backoff, accepted, err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

const firstBackoff = 5 * time.Second

// retry says how long to wait before the next attempt and the backoff after
// it. A session the hub accepted starts again from firstBackoff: otherwise
// every restart of the hub left the agents a minute away from reconnecting.
func retry(backoff time.Duration, accepted bool, err error) (wait, next time.Duration) {
	if accepted {
		backoff = firstBackoff
	}
	var p pendingErr
	switch {
	case errors.As(err, &p):
		return time.Minute, backoff
	case err != nil:
		return backoff, min(backoff*2, time.Minute)
	}
	return backoff, backoff
}

type pendingErr struct{ msg string }

func (p pendingErr) Error() string { return "pending approval: " + p.msg }

// transport connects to the hub. ctx only covers connecting; conn, the whole
// life of the connection.
func (a *Agent) transport(ctx, conn context.Context, pinned bool) (agentproto.Transport, bool, error) {
	if a.Cfg.Socket != "" {
		if _, err := os.Stat(a.Cfg.Socket); err == nil {
			var d net.Dialer
			c, err := d.DialContext(ctx, "unix", a.Cfg.Socket)
			if err == nil {
				return &agentproto.StreamTransport{RW: c}, true, nil
			}
			if a.Cfg.Hub == "" {
				return nil, true, err
			}
		}
	}
	if a.Cfg.Hub == "" {
		return nil, false, errors.New("agent.yml does not say where the hub is (hub:) and there is no local socket")
	}
	if !pinned {
		// Pinning whatever answers would let anyone in the path between this
		// machine and the hub become its hub the first time it connects.
		return nil, false, errors.New("agent.yml has no hubKey: copy it from the command in Machines → Add machine (--hub-key) so the agent only trusts your Farranest")
	}
	u := strings.TrimRight(a.Cfg.Hub, "/") + "/api/v1/agent/ws"
	u = strings.Replace(strings.Replace(u, "https://", "wss://", 1), "http://", "ws://", 1)
	c, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}}})
	if err != nil {
		return nil, false, err
	}
	return agentproto.NewWS(conn, c), false, nil
}

// goodbyeTime is how long the agent has to say goodbye and close once it is
// told to stop or suspend. Windows waits about two seconds before it suspends.
const goodbyeTime = 1500 * time.Millisecond

// once runs one session; accepted says whether the hub let it in.
func (a *Agent) once(stop context.Context) (accepted bool, err error) {
	ctx, leave := context.WithCancel(stop)
	defer leave()
	defer func() {
		if ctx.Err() != nil && stop.Err() == nil {
			err = nil // Suspend ended it: nothing failed
		}
	}()
	left := make(chan struct{})
	defer close(left)
	a.mu.Lock()
	if a.resume != nil { // suspended since Run looked
		a.mu.Unlock()
		return false, nil
	}
	a.leave, a.left = leave, left
	a.mu.Unlock()
	var pin ed25519.PublicKey
	for _, k := range []string{a.State.HubKey, a.Cfg.HubKey} {
		if k != "" {
			if pin, err = agentproto.DecodeKey(k); err != nil {
				return false, err
			}
			break
		}
	}
	// The connection outlives ctx: a WebSocket whose context ends is cut at
	// once, and the goodbye would never leave.
	conn, cut := context.WithCancel(context.WithoutCancel(ctx))
	defer cut()
	t, local, err := a.transport(ctx, conn, pin != nil)
	if err != nil {
		return false, err
	}
	defer context.AfterFunc(ctx, func() {
		time.AfterFunc(goodbyeTime, func() {
			cut()
			t.Close() // the local socket has no context
		})
	})()
	// Over a WebSocket this waits for the hub to answer, which it does after
	// reading the goodbye.
	defer t.Close()
	token := ""
	if !a.State.Enrolled {
		token = a.Cfg.Token
	}
	inv := a.inventory()
	inv.Local = local
	sess, err := agentproto.Dial(t, a.State.Key(), pin, token, inv)
	if err != nil {
		return false, err
	}
	m, err := sess.RecvMsg()
	if err != nil {
		return false, err
	}
	var st agentproto.Status
	json.Unmarshal(m.Data, &st)
	switch st.State {
	case "accepted":
	case "pending":
		return false, pendingErr{st.Message}
	default:
		return false, fmt.Errorf("the hub rejects this machine: %s", st.Message)
	}
	if a.State.HubKey == "" || !a.State.Enrolled {
		a.State.HubKey, a.State.Enrolled = agentproto.EncodeKey(sess.PeerKey), true
		if err := a.State.Save(a.Cfg.StateDir); err != nil {
			a.Log.Warn("could not save the identity", "err", err)
		}
	}
	a.Log.Info("connected to the hub", "local", local, "machine", st.Machine)
	a.mu.Lock()
	a.sess, a.streams, a.reportCt = sess, map[string]context.CancelFunc{}, st.Containers
	a.smartSent, a.jobsSent, a.pkgsSent = 0, 0, 0
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		for _, c := range a.streams {
			c()
		}
		a.sess = nil
		a.mu.Unlock()
	}()
	err = a.serve(ctx, sess)
	if ctx.Err() == nil {
		return true, err
	}
	// The hub takes the silence after this message for a machine that is off,
	// not for an outage.
	reason := "suspend"
	if stop.Err() != nil {
		reason = "stop"
	}
	sess.SendMsg(agentproto.Msg("bye", map[string]string{"reason": reason}))
	return true, nil
}

func (a *Agent) send(m agentproto.Message) error {
	a.mu.Lock()
	s := a.sess
	a.mu.Unlock()
	if s == nil {
		return errors.New("no session")
	}
	return s.SendMsg(m)
}

// Suspend says goodbye and ends the session. Until Resume the agent does not
// connect or measure: a machine takes a while to fall asleep, and anything
// sent after the goodbye would make its silence look like an outage.
func (a *Agent) Suspend() {
	a.mu.Lock()
	if a.resume == nil {
		a.resume = make(chan struct{})
	}
	leave, left := a.leave, a.left
	a.mu.Unlock()
	if leave == nil {
		return
	}
	leave()
	select {
	case <-left:
	case <-time.After(2 * time.Second):
	}
}

// Resume undoes Suspend. Windows may announce the same resume twice.
func (a *Agent) Resume() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.resume != nil {
		close(a.resume)
		a.resume = nil
	}
}

// untilResume waits while the machine is suspended, and says whether it was.
func (a *Agent) untilResume(ctx context.Context) bool {
	a.mu.Lock()
	resume := a.resume
	a.mu.Unlock()
	if resume == nil {
		return false
	}
	select {
	case <-ctx.Done():
	case <-resume:
	}
	return true
}

// serve reports and answers the hub until the connection fails or ctx ends.
func (a *Agent) serve(ctx context.Context, sess *agentproto.Session) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		for {
			m, err := sess.RecvMsg()
			if err != nil {
				errc <- err
				return
			}
			if ctx.Err() != nil {
				continue // leaving: nothing new starts
			}
			go a.Handle(ctx, m, func(r agentproto.Message) {
				// A command cut short by leaving did not fail: without an
				// answer the hub knows it cannot tell how it ended.
				if ctx.Err() == nil {
					sess.SendMsg(r)
				}
			})
		}
	}()
	if ctx.Err() == nil {
		a.report(ctx, true)
	}
	tick := time.NewTicker(time.Duration(a.Cfg.Interval) * time.Second)
	defer tick.Stop()
	n := 0
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-errc:
			return err
		case <-tick.C:
			n++
			a.report(ctx, n%2 == 0)
		}
	}
}

func (a *Agent) report(ctx context.Context, withUnits bool) {
	a.mu.Lock()
	first := a.watched == nil
	a.mu.Unlock()
	if withUnits || first {
		a.send(agentproto.Msg("hello", a.inventory()))
	}
	a.send(agentproto.Msg("metrics", a.Sys.Sample()))
	if a.Smart != nil {
		if r, v := a.Smart.Latest(); r != nil {
			a.mu.Lock()
			fresh := v != a.smartSent
			a.smartSent = v
			a.mu.Unlock()
			if fresh {
				a.send(agentproto.Msg("smart", r))
			}
		}
	}
	if a.Jobs != nil {
		if r, v := a.Jobs.Latest(); r != nil && a.fresh(&a.jobsSent, v) {
			a.send(agentproto.Msg("jobs", r))
		}
	}
	if a.Packages != nil {
		if r, v := a.Packages.Latest(); r != nil && a.fresh(&a.pkgsSent, v) {
			a.send(agentproto.Msg("packages", r))
		}
	}
	if a.Egress != nil {
		if e := a.Egress.Take(); e != nil {
			a.send(agentproto.Msg("egress", e))
		}
	}
	a.mu.Lock()
	ct := a.reportCt
	a.mu.Unlock()
	if ct && a.Docker != nil {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		list, err := a.Docker.Snapshot(c)
		cancel()
		if err == nil {
			a.send(agentproto.Msg("containers", list))
		}
	}
	if withUnits {
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		units, err := a.Units.List(c)
		cancel()
		if err == nil {
			w := map[string]bool{}
			for _, u := range units {
				w[u.Name] = true
			}
			a.mu.Lock()
			a.watched = w
			a.mu.Unlock()
			a.send(agentproto.Msg("units", units))
		}
	}
}

// fresh says whether version v was not sent yet in this session, and marks it sent.
func (a *Agent) fresh(sent *int, v int) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if v == *sent {
		return false
	}
	*sent = v
	return true
}

func (a *Agent) inventory() agentproto.Inventory {
	inv := a.Sys.Inventory()
	inv.AgentVersion, inv.Interval = a.Version, a.Cfg.Interval
	inv.Addrs, inv.Gateway = Addrs(), DefaultGateway()
	inv.Features = a.features()
	if a.Cfg.Name != "" {
		inv.Name = a.Cfg.Name
	}
	if a.Cfg.Power != "auto" {
		inv.Power = a.Cfg.Power
	}
	return inv
}

func (a *Agent) features() (out []string) {
	if a.measureOnly {
		return nil
	}
	out = append(out, agentproto.FeatureComposeEnv)
	if a.Tasks != nil {
		out = append(out, agentproto.FeatureTaskTriggers)
	}
	if a.Restic != nil {
		out = append(out, agentproto.FeatureResticInit)
	}
	if a.Cfg.Checks.Enabled {
		out = append(out, agentproto.FeatureChecks)
	} else {
		out = append(out, agentproto.FeatureChecksOff)
	}
	if a.Cfg.CanLook() {
		out = append(out, agentproto.FeatureLook)
	} else {
		out = append(out, agentproto.FeatureLookOff)
	}
	if a.Cfg.CanEdit() {
		out = append(out, agentproto.FeatureEdit)
	} else {
		out = append(out, agentproto.FeatureEditOff)
	}
	if a.Cfg.Allow.Commands {
		out = append(out, agentproto.FeatureCommands)
	} else {
		out = append(out, agentproto.FeatureCommandsOff)
	}
	return out
}

var containerRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// Handle answers one message from the hub. Only the commands listed in
// agentproto.Commands exist; anything else is refused, and unit restarts
// are refused unless agent.yml lists the unit, whatever the hub asks.
func (a *Agent) Handle(ctx context.Context, m agentproto.Message, reply func(agentproto.Message)) {
	if m.Type == "cancel" {
		a.mu.Lock()
		if c := a.streams[m.ID]; c != nil {
			c()
			delete(a.streams, m.ID)
		}
		a.mu.Unlock()
		return
	}
	if m.Type != "cmd" {
		return
	}
	res := func(data any, err error) {
		r := agentproto.Message{Type: "result", ID: m.ID, Name: m.Name}
		if err != nil {
			r.Error = err.Error()
		} else if data != nil {
			r.Data, _ = json.Marshal(data)
		}
		reply(r)
	}
	if !agentproto.Commands[m.Name] {
		res(nil, fmt.Errorf("unknown_command: the agent has no command '%s'", m.Name))
		return
	}
	if a.measureOnly {
		res(nil, errors.New("the agent for Windows only measures: it does nothing else on this machine"))
		return
	}
	if m.Name == "checks.run" { // several a minute: not worth a line each
		res(a.check(ctx, m.Data))
		return
	}
	a.Log.Info("hub command", "command", m.Name)
	if strings.HasPrefix(m.Name, "look.") {
		res(a.lookFor(ctx, m.Name, m.Data))
		return
	}
	switch m.Name {
	case "containers.start", "containers.stop", "containers.restart":
		var args agentproto.ContainerArgs
		json.Unmarshal(m.Data, &args)
		if !containerRef.MatchString(args.Container) {
			res(nil, errors.New("invalid container name"))
			return
		}
		if a.Ops == nil {
			res(nil, errors.New("this machine does not allow acting on containers (docker.actions is empty in agent.yml)"))
			return
		}
		c, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		res(nil, a.Ops.Action(c, args.Container, strings.TrimPrefix(m.Name, "containers.")))
	case "containers.stats":
		if a.Docker == nil {
			res(nil, errors.New("this machine does not report containers"))
			return
		}
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		res(a.Docker.Snapshot(c))
	case "containers.logs":
		var args agentproto.ContainerArgs
		json.Unmarshal(m.Data, &args)
		if !containerRef.MatchString(args.Container) || a.Docker == nil {
			res(nil, errors.New("invalid container or no access to Docker"))
			return
		}
		lines := min(max(args.Lines, 1), 2000)
		if !args.Follow {
			c, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			ls, err := a.Docker.Client.Logs(c, args.Container, lines)
			res(ls, err)
			return
		}
		sctx := a.stream(ctx, m.ID)
		err := a.Docker.Client.Follow(sctx, args.Container, lines, args.Since, func(t time.Time, stream, line string) {
			d, _ := json.Marshal(agentproto.LogLine{T: t.UnixMilli(), Line: line, Stream: stream})
			reply(agentproto.Message{Type: "stream", ID: m.ID, Data: d})
		})
		a.endStream(m.ID, reply, err)
	case "compose.read":
		var args agentproto.ComposeReadArgs
		json.Unmarshal(m.Data, &args)
		res(a.Compose.Read(args.Path))
	case "compose.write":
		var args agentproto.ComposeWriteArgs
		json.Unmarshal(m.Data, &args)
		res(a.Compose.Write(args))
	case "compose.restore":
		var args agentproto.ComposeRestoreArgs
		json.Unmarshal(m.Data, &args)
		res(nil, a.Compose.Restore(args))
	case "compose.forget":
		var args agentproto.ComposeForgetArgs
		json.Unmarshal(m.Data, &args)
		res(nil, a.Compose.Forget(args.ID))
	case "compose.up":
		var args agentproto.ComposeUpArgs
		json.Unmarshal(m.Data, &args)
		c, cancel := context.WithTimeout(ctx, 20*time.Minute)
		defer cancel()
		out, err := a.Compose.Up(c, args)
		res(map[string]string{"output": out}, err)
	case "compose.snapshot":
		var args agentproto.ComposeSnapshotArgs
		json.Unmarshal(m.Data, &args)
		res(a.Compose.Snapshot(ctx, args))
	case "compose.snapshot.restore":
		var args agentproto.ComposeSnapshotArgs
		json.Unmarshal(m.Data, &args)
		res(nil, a.Compose.RestoreSnapshot(ctx, args))
	case "compose.snapshot.forget":
		var args agentproto.ComposeForgetArgs
		json.Unmarshal(m.Data, &args)
		res(nil, a.Compose.ForgetSnapshot(ctx, args.ID))
	case "edit.preview", "edit.apply", "edit.up", "edit.restore", "edit.end":
		c, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		res(a.editFor(c, m.Name, m.Data))
	case "command.run":
		var args agentproto.CommandArgs
		json.Unmarshal(m.Data, &args)
		// Not tied to the connection: a command may cut it (a network restart),
		// and half of one is worse than all of it. Its own time ends it.
		res(a.runCommand(context.WithoutCancel(ctx), args))
	case "command.stop":
		var args agentproto.CommandArgs
		json.Unmarshal(m.Data, &args)
		res(nil, a.command.stop(args.ID))
	case "jobs.run":
		var args agentproto.JobArgs
		json.Unmarshal(m.Data, &args)
		if a.Jobs == nil {
			res(nil, errors.New("this machine does not report scheduled tasks"))
			return
		}
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		err := a.Jobs.Start(c, args.ID)
		if err == nil {
			go a.Jobs.Follow(context.WithoutCancel(ctx), args.ID, 5*time.Second)
		}
		res(nil, err)
	case "tasks.inspect":
		// It reads, but root's scripts and what they hold: only where Farranest
		// may take the task over, and only units this agent reported as tasks.
		var args agentproto.UnitArgs
		json.Unmarshal(m.Data, &args)
		if a.Tasks == nil {
			res(nil, errors.New("Farranest tasks only exist on Linux"))
			return
		}
		if !a.Cfg.Tasks.Enabled {
			res(nil, ErrTasksOff)
			return
		}
		if a.Jobs == nil || !a.Jobs.Watches(args.Unit) {
			res(nil, fmt.Errorf("%s is not one of this machine's scheduled tasks", args.Unit))
			return
		}
		res(Inspect(a.Cfg, "", args.Unit))
	case "restic.snapshots", "restic.stats", "restic.ls", "restic.check", "restic.restore", "restic.init":
		var args agentproto.ResticArgs
		json.Unmarshal(m.Data, &args)
		res(a.Restic.Do(ctx, m.Name, args))
	case "tasks.apply":
		var args agentproto.TasksApplyArgs
		json.Unmarshal(m.Data, &args)
		if a.Tasks == nil {
			res(nil, errors.New("Farranest tasks only exist on Linux"))
			return
		}
		c, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		out, err := a.Tasks.Apply(c, args)
		if err == nil && a.Jobs != nil {
			// The hub sees the new tasks (or their absence) at once.
			go a.Jobs.Refresh(context.WithoutCancel(ctx))
		}
		res(out, err)
	case "units.status":
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res(a.Units.List(c))
	case "units.restart":
		var args agentproto.UnitArgs
		json.Unmarshal(m.Data, &args)
		if !a.Cfg.CanRestart(args.Unit) {
			res(nil, ErrNotRestartable)
			return
		}
		c, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		res(nil, a.Units.Restart(c, args.Unit))
	case "units.logs":
		var args agentproto.UnitArgs
		json.Unmarshal(m.Data, &args)
		a.mu.Lock()
		watched := a.watched[args.Unit] || a.Cfg.Watches(args.Unit) || a.Cfg.CanRestart(args.Unit)
		a.mu.Unlock()
		watched = watched || (a.Jobs != nil && a.Jobs.Watches(args.Unit))
		if !ValidUnit(args.Unit) || !watched {
			res(nil, errors.New("that unit is not among those this agent watches (units.match)"))
			return
		}
		if !args.Follow {
			var out []agentproto.LogLine
			c, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			err := a.Units.Logs(c, args.Unit, args.Lines, false, func(l agentproto.LogLine) { out = append(out, l) })
			res(out, err)
			return
		}
		sctx := a.stream(ctx, m.ID)
		err := a.Units.Logs(sctx, args.Unit, args.Lines, true, func(l agentproto.LogLine) {
			d, _ := json.Marshal(l)
			reply(agentproto.Message{Type: "stream", ID: m.ID, Data: d})
		})
		a.endStream(m.ID, reply, err)
	}
}

func (a *Agent) stream(ctx context.Context, id string) context.Context {
	c, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	if a.streams == nil {
		a.streams = map[string]context.CancelFunc{}
	}
	a.streams[id] = cancel
	a.mu.Unlock()
	return c
}

func (a *Agent) endStream(id string, reply func(agentproto.Message), err error) {
	a.mu.Lock()
	if c := a.streams[id]; c != nil {
		c()
		delete(a.streams, id)
	}
	a.mu.Unlock()
	r := agentproto.Message{Type: "stream", ID: id, Done: true}
	if err != nil && !errors.Is(err, context.Canceled) {
		r.Error = err.Error()
	}
	reply(r)
}
