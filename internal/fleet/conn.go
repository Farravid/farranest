package fleet

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/review"
)

// conn is one connected agent.
type conn struct {
	f       *Fleet
	sess    *agentproto.Session
	machine int64

	mu      sync.Mutex
	seq     int
	pending map[string]chan agentproto.Message
	streams map[string]func(agentproto.Message)
	// gone is closed when the agent disconnects: nothing will answer anymore.
	gone chan struct{}
}

func (c *conn) nextID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	return strconv.Itoa(c.seq)
}

// RemoteError is the agent's own answer refusing a command, as opposed to the
// command never reaching it (not connected, timeout).
type RemoteError struct{ Msg string }

func (e *RemoteError) Error() string { return e.Msg }

// noAnswer is why the answer to a command already sent will not come.
type noAnswer struct{ error }

func (e noAnswer) Unwrap() error { return e.error }

// Unanswered says of err that it came after the command was sent.
func Unanswered(err error) error { return noAnswer{err} }

// NoAnswer: the order went out and nobody knows how it ended, because some time
// ran out or the connection was lost. The time may be the agent's own, which is
// told in the text of its answer. A refusal, or a machine that was not connected,
// is not this.
func NoAnswer(err error) bool {
	var sent noAnswer
	return errors.As(err, &sent) || err != nil && slices.ContainsFunc(
		[]string{context.DeadlineExceeded.Error(), "Client.Timeout exceeded", dockerapi.ErrNoAnswer.Error()},
		func(s string) bool { return strings.Contains(err.Error(), s) })
}

// Call sends one command from the closed set and waits for its result.
func (c *conn) Call(ctx context.Context, name string, args any) (json.RawMessage, error) {
	if !agentproto.Commands[name] {
		return nil, fmt.Errorf("orden desconocida %q", name)
	}
	id := c.nextID()
	ch := make(chan agentproto.Message, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	m := agentproto.Msg("cmd", args)
	m.ID, m.Name = id, name
	if err := c.sess.SendMsg(m); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, Unanswered(ctx.Err())
	case <-c.gone:
		return nil, Unanswered(ErrNotConnected)
	case r := <-ch:
		if r.Error != "" {
			return nil, &RemoteError{Msg: r.Error}
		}
		return r.Data, nil
	}
}

// streamBuffer is how many lines wait for a slow reader before new ones are
// dropped: the agent's messages must keep flowing meanwhile.
const streamBuffer = 256

// Stream sends a following command (logs) and calls fn per line until ctx
// ends, the agent finishes or it disconnects; ending ctx sends "cancel". fn
// runs on this goroutine and never after Stream returns.
func (c *conn) Stream(ctx context.Context, name string, args any, fn func(agentproto.LogLine)) error {
	id := c.nextID()
	lines := make(chan agentproto.LogLine, streamBuffer)
	done := make(chan error, 1)
	c.mu.Lock()
	c.streams[id] = func(m agentproto.Message) {
		if m.Done {
			var err error
			if m.Error != "" {
				err = errors.New(m.Error)
			}
			select {
			case done <- err:
			default:
			}
			return
		}
		var l agentproto.LogLine
		if json.Unmarshal(m.Data, &l) == nil {
			select {
			case lines <- l:
			default: // the reader is behind: drop the line, not the agent
			}
		}
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.streams, id)
		c.mu.Unlock()
	}()
	m := agentproto.Msg("cmd", args)
	m.ID, m.Name = id, name
	if err := c.sess.SendMsg(m); err != nil {
		return err
	}
	for {
		select {
		case l := <-lines:
			fn(l)
		case <-ctx.Done():
			c.sess.SendMsg(agentproto.Message{Type: "cancel", ID: id})
			return nil
		case <-c.gone:
			return ErrNotConnected
		case err := <-done:
			// Lines sent before "done" may still be queued.
			for {
				select {
				case l := <-lines:
					fn(l)
				default:
					return err
				}
			}
		}
	}
}

// --- accepting agents ---

// ServeWS is GET /api/v1/agent/ws. The HTTP layer has no session: who the
// agent is gets decided by the handshake.
func (f *Fleet) ServeWS(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		return
	}
	ctx := r.Context()
	f.serveTransport(ctx, agentproto.NewHubWS(ctx, c), false)
}

// ListenUnix serves the local socket shared with the agent on the hub's own
// host. Whoever can open it is trusted as "this host": keep its directory
// readable only by the agent's group (deploy/systemd/farranest-agent.tmpfiles).
func (f *Fleet) ListenUnix(ctx context.Context, path string) error {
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
			if uid, err := peerUID(c); err != nil || uid == f.refusedUID {
				f.Log.Warn("agent: the local socket rejects this connection", "uid", uid, "err", err)
				c.Close()
				continue
			}
			go f.serveTransport(ctx, &agentproto.StreamTransport{RW: c}, true)
		}
	}()
	return nil
}

func (f *Fleet) serveTransport(ctx context.Context, t agentproto.Transport, local bool) {
	defer t.Close()
	type res struct {
		s   *agentproto.Session
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := agentproto.Accept(t, f.key)
		ch <- res{s, err}
	}()
	var sess *agentproto.Session
	select {
	case r := <-ch:
		if r.err != nil {
			f.Log.Debug("agente: saludo fallido", "err", r.err)
			return
		}
		sess = r.s
	case <-time.After(15 * time.Second):
		return
	case <-ctx.Done():
		return
	}
	if sess.Hello.Inventory.Role == "scanner" {
		// farranest-scanner has its own socket (scanner.sock) and is not a machine.
		sess.SendMsg(agentproto.Msg("status", agentproto.Status{State: "rejected", Message: "farranest-scanner connects through scanner.sock, not as an agent"}))
		return
	}
	id, st := f.admit(ctx, sess, local)
	if a, ok := t.(interface{ Admit() }); ok && st.State == "accepted" {
		a.Admit()
	}
	if err := sess.SendMsg(agentproto.Msg("status", st)); err != nil || st.State != "accepted" {
		return
	}
	c := &conn{f: f, sess: sess, machine: id, pending: map[string]chan agentproto.Message{}, streams: map[string]func(agentproto.Message){}, gone: make(chan struct{})}
	f.throttle(ctx, id) // reconnecting without pause waits too
	f.attach(ctx, id, c, sess.Hello.Inventory)
	defer f.detach(ctx, id, c)
	defer close(c.gone)
	for {
		m, err := sess.RecvMsg()
		if err != nil || f.superseded(c) {
			return
		}
		asked := c.asked(m)
		f.onMessage(ctx, c, m)
		// The wait comes before reading the next one: a message that waits
		// after being read is up to 8 MiB of memory.
		if m = (agentproto.Message{}); !asked {
			f.throttle(ctx, id)
		}
	}
}

// superseded: the machine has connected again since c.
func (f *Fleet) superseded(c *conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.ms[c.machine]
	return m == nil || m.conn != c
}

// maxPending caps machines waiting for approval (agents without a token).
const maxPending = 20

func tokenHash(tok string) []byte {
	h := sha256.Sum256([]byte(tok))
	return h[:]
}

// admit decides whether an agent that proved its key may report:
//   - a known, approved key: yes
//   - the local socket: yes, it is this host (paired automatically)
//   - a valid one-time token: yes, and the token is spent
//   - anything else: pending, with its fingerprint, until a person approves
func (f *Fleet) admit(ctx context.Context, sess *agentproto.Session, local bool) (int64, agentproto.Status) {
	fp := agentproto.Fingerprint(sess.PeerKey)
	inv := cleanInventory(sess.Hello.Inventory)
	f.mu.Lock()
	var m *mstate
	for _, x := range f.ms {
		if x.fingerprint == fp {
			m = x
		}
	}
	if m == nil && local {
		// A local machine created before its agent connected (or after a re-install).
		for _, x := range f.ms {
			if x.local && x.approval == "approved" {
				m = x
			}
		}
	}
	f.mu.Unlock()

	tokenOK := sess.Hello.Token != "" && f.useToken(ctx, sess.Hello.Token)
	switch {
	case m != nil && m.approval == "rejected" && !tokenOK:
		return m.id, agentproto.Status{State: "rejected", Message: "This machine was rejected in Farranest"}
	case m != nil && (m.approval == "approved" || tokenOK || local):
		f.mu.Lock()
		if m.fingerprint != fp {
			if !local && !tokenOK && m.fingerprint != "" {
				f.mu.Unlock()
				return 0, agentproto.Status{State: "rejected", Message: "the key does not match"}
			}
			m.fingerprint, m.pub = fp, sess.PeerKey
		}
		wasPending := m.approval == "pending"
		m.approval = "approved"
		if local {
			m.local = true
		}
		f.saveLocked(ctx, m)
		f.mu.Unlock()
		if wasPending {
			f.closeApprovals(ctx, m.id, "approved")
		}
		return m.id, agentproto.Status{State: "accepted", Machine: m.id, Containers: !local}
	case m != nil:
		f.mu.Lock()
		m.knocked = f.clock()
		f.mu.Unlock()
		return m.id, agentproto.Status{State: "pending", Message: fmt.Sprintf("Waiting for approval in Farranest · %s", fp)}
	}

	// "Remove" on a machine means it is not added again. A sign-up token is a
	// person adding it on purpose; the local socket is this host.
	if !local && !tokenOK && review.Ignored(ctx, f.DB, "machine", fp) {
		return 0, agentproto.Status{State: "rejected", Message: "This machine was removed in Farranest; use a new sign-up token to add it again"}
	}

	nm := &mstate{name: displayName(inv), hostname: inv.Hostname, os: inv.OS, osVersion: inv.OSVersion, chassis: inv.Chassis, arch: inv.Arch,
		version: inv.AgentVersion, power: inv.Power, local: local, fingerprint: fp, pub: sess.PeerKey, approval: "approved"}
	if local {
		nm.power = "always" // the hub's own host is never "normally off"
	}
	if nm.power != "intermittent" {
		nm.power = "always"
	}
	var sameName string
	if !local && !tokenOK {
		// /agent/ws needs no login: without a cap, anyone who reaches it
		// could fill the database and the review list with fake machines.
		// Counting and adding under one lock, or parallel hellos all see
		// room under the cap.
		nm.approval, nm.status, nm.knocked = "pending", "pending", f.clock()
		f.mu.Lock()
		pending := 0
		for _, x := range f.ms {
			if x.fingerprint == fp { // the same key, in a parallel hello
				f.mu.Unlock()
				return x.id, agentproto.Status{State: "pending", Message: fmt.Sprintf("Waiting for approval in Farranest · %s", fp)}
			}
			if x.approval == "pending" {
				pending++
			}
		}
		if pending >= maxPending && !f.evictPendingLocked(ctx) {
			f.mu.Unlock()
			return 0, agentproto.Status{State: "rejected", Message: "There are too many machines waiting for approval; resolve them or use a sign-up token"}
		}
		err := f.create(ctx, nm)
		if err == nil {
			f.ms[nm.id] = nm
			sameName = f.sameNameLocked(nm)
		}
		f.mu.Unlock()
		if err != nil {
			return 0, agentproto.Status{State: "rejected", Message: err.Error()}
		}
	} else {
		if err := f.create(ctx, nm); err != nil {
			return 0, agentproto.Status{State: "rejected", Message: err.Error()}
		}
		f.mu.Lock()
		f.ms[nm.id] = nm
		f.mu.Unlock()
	}
	if nm.approval == "pending" {
		f.Review.NeedsApproval(ctx, "machine", nm.id, fmt.Sprintf("Trust %s?", nm.name),
			trustSummary(inv.OSVersion, inv.Arch, fp, sameName),
			review.NewAction("machine", map[string]any{"machineId": nm.id, "fingerprint": fp}))
		f.Hub.Publish("machine", map[string]any{"id": nm.id})
		return nm.id, agentproto.Status{State: "pending", Message: fmt.Sprintf("Waiting for approval in Farranest · %s", fp)}
	}
	how := "a sign-up token"
	if local {
		how = "this host's local socket"
	}
	f.Review.Added(ctx, "machine", nm.id, fmt.Sprintf("%s added", nm.name),
		fmt.Sprintf("Registered using %s (%s). Default thresholds on; “%s” because it is %s.", how, nm.osVersion, powerWord(nm.power), chassisWord(nm.chassis, local)),
		review.NewAction("machine.forget", map[string]any{"machineId": nm.id, "fingerprint": fp}))
	f.Audit.Record(ctx, "system", "machine.add", fmt.Sprintf("machine:%d", nm.id), fmt.Sprintf("Machine “%s” added using %s", nm.name, how), nil)
	return nm.id, agentproto.Status{State: "accepted", Machine: nm.id, Containers: !local}
}

func displayName(inv agentproto.Inventory) string {
	if inv.Name != "" {
		return inv.Name
	}
	if inv.Hostname != "" {
		return inv.Hostname
	}
	return "machine"
}

func powerWord(p string) string {
	if p == "intermittent" {
		return "off is normal"
	}
	return "always on"
}

func chassisWord(ch string, local bool) string {
	if local {
		return "Farranest's own server"
	}
	switch ch {
	case "desktop":
		return "a desktop PC"
	case "laptop":
		return "a laptop"
	case "server":
		return "a server"
	case "mini-pc":
		return "a mini PC"
	case "vm":
		return "a virtual machine"
	}
	return "a machine of unknown type"
}

func (f *Fleet) closeApprovals(ctx context.Context, id int64, state string) {
	f.DB.ExecContext(ctx, `UPDATE review_items SET state=?, decided_at=?, decided_by='system' WHERE kind='approval' AND resource='machine' AND resource_id=? AND state='open' AND NOT `+review.Claimed, state, f.clock().UnixMilli(), strconv.FormatInt(id, 10))
	f.Hub.Publish("review", map[string]any{"machineId": id})
}

func (f *Fleet) attach(ctx context.Context, id int64, p Peer, inv agentproto.Inventory) {
	f.mu.Lock()
	m := f.ms[id]
	var old, name string
	var prev *conn
	if m != nil {
		if c, ok := p.(*conn); ok {
			prev, m.conn = m.conn, c
		}
		f.heardLocked(ctx, m, f.clock())
		m.peer = p
		old = f.applyInventoryLocked(m, inv)
		name = m.name
		f.saveLocked(ctx, m)
	}
	f.mu.Unlock()
	// One connection per machine. The previous one is usually half closed
	// (the machine lost its network), so nothing waits for its goodbye.
	if prev != nil && prev.sess != nil {
		prev.sess.CloseNow()
	}
	f.renamed(ctx, id, old, name)
	f.recordDisputes(ctx, id)
	f.ensureMonitor(ctx, id)
	f.Hub.Publish("machine", map[string]any{"id": id})
	if p != nil {
		f.connectSyncs.Go(func() { f.syncTasksOnConnect(context.WithoutCancel(ctx), id) })
	}
}

// syncTasksOnConnect sends a machine that just connected the tasks it should
// have, if Farranest has any for it (a machine whose last task was deleted while
// it was away is fixed by its first jobs report).
func (f *Fleet) syncTasksOnConnect(ctx context.Context, id int64) {
	var n int
	if f.DB.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE machine_id=?`, id).Scan(&n) == nil && n > 0 {
		f.SyncTasks(ctx, id)
	}
}

// applyInventoryLocked stores what the agent reports. It returns the old name
// when the machine took the agent's: the local machine is created before its
// agent connects, named after the hostname Farranest sees, which in a container is
// the container ID.
func (f *Fleet) applyInventoryLocked(m *mstate, inv agentproto.Inventory) (renamedFrom string) {
	inv = cleanInventory(inv)
	if inv.Hostname != "" {
		m.hostname = inv.Hostname
	}
	if m.local && !m.nameSet && (inv.Name != "" || inv.Hostname != "") && displayName(inv) != m.name {
		renamedFrom, m.name = m.name, displayName(inv)
	}
	if inv.OS != "" {
		m.os = inv.OS
	}
	if inv.OSVersion != "" {
		m.osVersion = inv.OSVersion
	}
	if inv.Chassis != "" {
		m.chassis = inv.Chassis
	}
	if inv.Arch != "" {
		m.arch = inv.Arch
	}
	if inv.AgentVersion != "" {
		m.version = inv.AgentVersion
	}
	if inv.OS != "" {
		// A real hello (not the demo's empty one): an older agent says none.
		m.features = inv.Features
	}
	if inv.Interval > 0 {
		m.interval = time.Duration(inv.Interval) * time.Second
	}
	if !m.powerSet && !m.local && (inv.Power == "always" || inv.Power == "intermittent") {
		m.power = inv.Power
	}
	// An agent that reports no addresses (older version) keeps the last ones.
	if len(inv.Addrs) > 0 {
		m.addrs, m.gateway = f.claimAddrsLocked(m, inv.Addrs), inv.Gateway
	}
	return renamedFrom
}

// renamed carries a name taken from the agent to the machine's monitors and
// leaves a trace in the audit.
func (f *Fleet) renamed(ctx context.Context, id int64, old, name string) {
	if old == "" {
		return
	}
	f.renameMonitors(ctx, id, old, name)
	f.Audit.Record(ctx, "system", "machine.rename", fmt.Sprintf("machine:%d", id), fmt.Sprintf("Machine “%s” renamed to “%s”, the name its agent reports", old, name), nil)
}

func (f *Fleet) detach(ctx context.Context, id int64, p Peer) {
	f.mu.Lock()
	if m := f.ms[id]; m != nil {
		if c, ok := p.(*conn); ok && m.conn == c {
			m.conn = nil
		}
		if m.peer == p {
			m.peer = nil
			f.saveLocked(ctx, m)
		}
	}
	f.mu.Unlock()
	f.Hub.Publish("machine", map[string]any{"id": id})
}

// report decodes a report into v, cut down to the limits (clamp.go).
func (f *Fleet) report(c *conn, m agentproto.Message, v any) bool {
	if err := decodeReport(m.Data, v); err != nil {
		f.Log.Warn("agent: report refused", "machine", c.machine, "type", m.Type, "err", err)
		return false
	}
	return true
}

func (f *Fleet) onMessage(ctx context.Context, c *conn, m agentproto.Message) {
	switch m.Type {
	case "hello":
		var inv agentproto.Inventory
		if f.report(c, m, &inv) {
			f.mu.Lock()
			var old, name string
			if ms := f.ms[c.machine]; ms != nil {
				addrs, gw := ms.addrs, ms.gateway
				old = f.applyInventoryLocked(ms, inv)
				f.heardLocked(ctx, ms, f.clock())
				// The map merges a scanned device into its machine by these
				// addresses: keep them across a restart of Farranest.
				moved := gw != ms.gateway || !slices.Equal(addrs, ms.addrs)
				if name = ms.name; old != "" || moved {
					f.saveLocked(ctx, ms)
				}
			}
			f.mu.Unlock()
			f.recordDisputes(ctx, c.machine)
			if old != "" {
				f.renamed(ctx, c.machine, old, name)
				f.Hub.Publish("machine", map[string]any{"id": c.machine})
			}
		}
	case "metrics":
		var mt agentproto.Metrics
		if f.report(c, m, &mt) {
			f.Ingest(ctx, c.machine, mt)
		}
	case "containers":
		var list []agentproto.Container
		if f.report(c, m, &list) {
			f.SetContainers(ctx, c.machine, list)
		}
	case "egress":
		var e agentproto.Egress
		if f.report(c, m, &e) {
			f.IngestEgress(ctx, c.machine, e)
		}
	case "smart":
		var r agentproto.SmartReport
		if f.report(c, m, &r) {
			f.IngestSmart(ctx, c.machine, r)
		}
	case "jobs":
		var r agentproto.JobsReport
		if f.report(c, m, &r) {
			f.IngestJobs(ctx, c.machine, r)
		}
	case "packages":
		var r agentproto.PackagesReport
		if f.report(c, m, &r) {
			f.IngestPackages(ctx, c.machine, r)
		}
	case "units":
		var list []agentproto.Unit
		if f.report(c, m, &list) {
			f.SetUnits(ctx, c.machine, list)
		}
	case "bye":
		f.Bye(ctx, c.machine)
	case "result":
		c.mu.Lock()
		ch := c.pending[m.ID]
		c.mu.Unlock()
		if ch != nil {
			select {
			case ch <- m:
			default: // a second answer to the same command
			}
		}
	case "stream":
		c.mu.Lock()
		fn := c.streams[m.ID]
		c.mu.Unlock()
		if fn != nil {
			fn(m)
		}
	}
}

// Bye: the machine is going away on purpose. It becomes "off" right away and
// nothing alerts.
func (f *Fleet) Bye(ctx context.Context, id int64) {
	f.mu.Lock()
	if m := f.ms[id]; m != nil {
		m.byeAt = f.clock()
		if !m.lastSeen.Before(m.byeAt) {
			m.lastSeen = m.byeAt.Add(-time.Millisecond)
		}
		m.peer = nil
		f.saveLocked(ctx, m)
	}
	f.mu.Unlock()
	f.Hub.Publish("machine", map[string]any{"id": id})
}

// --- enrollment ---

type Enrollment struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
	HubKey    string    `json:"hubKey"`
	// Insecure: the public URL is http://, so Commands.Linux and Windows run a
	// script the person downloaded by hand instead of piping it from the hub.
	Insecure bool `json:"insecure,omitempty"`
	Commands struct {
		Linux   string `json:"linux"`
		Windows string `json:"windows"` // PowerShell, as administrator
		Compose string `json:"compose"`
	} `json:"commands"`
}

// Enroll creates a one-time token valid for 24 hours and the commands that
// install the agent with it.
func (f *Fleet) Enroll(ctx context.Context, actor, publicURL string) (Enrollment, error) {
	b := make([]byte, 24)
	rand.Read(b)
	tok := "farranestenr_" + base64.RawURLEncoding.EncodeToString(b)
	now := f.clock()
	exp := now.Add(24 * time.Hour)
	if _, err := f.DB.ExecContext(ctx, `INSERT INTO enroll_tokens(hash,created_by,created_at,expires_at) VALUES(?,?,?,?)`, tokenHash(tok), actor, now.UnixMilli(), exp.UnixMilli()); err != nil {
		return Enrollment{}, err
	}
	e := Enrollment{Token: tok, ExpiresAt: exp, HubKey: agentproto.EncodeKey(f.PublicKey())}
	hub := publicURL
	if hub == "" {
		hub = "https://farranest.example"
	}
	// The scripts are served by the hub itself (GET /api/v1/agent/install.sh)
	// and pin the hub key from the first contact.
	if strings.HasPrefix(hub, "http://") {
		// Over plain http:// anyone on the path could hand out their own
		// install.sh, which runs as root: no pipe, the person fetches the
		// script by a trusted route (the UI says how).
		e.Insecure = true
		e.Commands.Windows = `powershell -ExecutionPolicy Bypass -File .\install.ps1`
		e.Commands.Linux = fmt.Sprintf("sudo sh install.sh --hub %s --hub-key %s --token %s", hub, e.HubKey, tok)
	} else {
		e.Commands.Windows = fmt.Sprintf("& ([scriptblock]::Create((irm %s/api/v1/agent/install.ps1)))", hub)
		e.Commands.Linux = fmt.Sprintf("curl -fsSL %s/api/v1/agent/install.sh | sudo sh -s -- --hub %s --hub-key %s --token %s", hub, hub, e.HubKey, tok)
	}
	e.Commands.Linux += f.agentPins()
	e.Commands.Windows += fmt.Sprintf(" -Hub %s -HubKey %s -Token %s", hub, e.HubKey, tok) + f.windowsPins()
	e.Commands.Compose = fmt.Sprintf(`services:
  farranest-agent:
    image: ghcr.io/farravid/farranest-agent:latest
    restart: unless-stopped
    network_mode: host
    pid: host
    read_only: true
    cap_drop: [ALL]
    environment:
      FARRANEST_HUB: %s
      FARRANEST_HUB_KEY: %s
      FARRANEST_TOKEN: %s
    volumes:
      - /sys:/sys:ro
      - farranest-agent:/var/lib/farranest-agent
volumes:
  farranest-agent:
`, hub, e.HubKey, tok)
	return e, nil
}

// agentPins are the options that make install.sh accept only the agent this
// hub ships: its hashes, and the release it came from (the image leaves its tag
// in "release") or the hub itself when it was built apart from one. Empty
// without binaries, as when running from source.
func (f *Fleet) agentPins() string {
	var sums []string
	for _, arch := range []string{"amd64", "arm64"} {
		b, err := os.ReadFile(filepath.Join(f.AgentDist, "farranest-agent-linux-"+arch))
		if err != nil {
			continue
		}
		sums = append(sums, fmt.Sprintf("%s:%x", arch, sha256.Sum256(b)))
	}
	if f.AgentDist == "" || len(sums) == 0 {
		return ""
	}
	from := " --from-hub"
	if tag := f.agentRelease(); tag != "" {
		from = " --version " + tag
	}
	return from + " --sha256 " + strings.Join(sums, ",")
}

// windowsPins is agentPins for install.ps1.
func (f *Fleet) windowsPins() string {
	b, err := os.ReadFile(filepath.Join(f.AgentDist, "farranest-agent-windows-amd64.exe"))
	if f.AgentDist == "" || err != nil {
		return ""
	}
	from := " -FromHub"
	if tag := f.agentRelease(); tag != "" {
		from = " -Version " + tag
	}
	return fmt.Sprintf("%s -Sha256 %x", from, sha256.Sum256(b))
}

func (f *Fleet) agentRelease() string {
	tag, _ := os.ReadFile(filepath.Join(f.AgentDist, "release"))
	return strings.TrimSpace(string(tag))
}

// useToken spends a token if it exists, is unused and has not expired.
func (f *Fleet) useToken(ctx context.Context, tok string) bool {
	res, err := f.DB.ExecContext(ctx, `UPDATE enroll_tokens SET used_at=? WHERE hash=? AND used_at IS NULL AND expires_at>?`, f.clock().UnixMilli(), tokenHash(tok), f.clock().UnixMilli())
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

// Approve trusts a pending machine (review approval). The agent retries every
// minute and is accepted on its next attempt. fingerprint is the one the
// person saw: this host's agent keeps its id when it comes back with a new key.
// Empty only for approvals stored before they carried it.
func (f *Fleet) Approve(ctx context.Context, id int64, fingerprint string) error {
	f.mu.Lock()
	m := f.ms[id]
	if m == nil {
		f.mu.Unlock()
		return sql.ErrNoRows
	}
	if fingerprint != "" && m.fingerprint != fingerprint {
		f.mu.Unlock()
		return ErrMachineChanged
	}
	m.approval, m.status, m.statusSince = "approved", "off", f.clock()
	f.saveLocked(ctx, m)
	name := m.name
	f.mu.Unlock()
	f.ensureMonitor(ctx, id)
	f.Audit.Record(ctx, "system", "machine.approve", fmt.Sprintf("machine:%d", id), fmt.Sprintf("Machine “%s” approved", name), nil)
	f.Hub.Publish("machine", map[string]any{"id": id})
	return nil
}

// Reject keeps the key on record as rejected, so the same agent stays out.
func (f *Fleet) Reject(ctx context.Context, id int64, fingerprint string) error {
	f.mu.Lock()
	m := f.ms[id]
	if m == nil {
		f.mu.Unlock()
		return sql.ErrNoRows
	}
	if fingerprint != "" && m.fingerprint != fingerprint {
		f.mu.Unlock()
		return ErrMachineChanged
	}
	m.approval, m.status = "rejected", "off"
	f.saveLocked(ctx, m)
	name := m.name
	f.mu.Unlock()
	f.pauseCheckedFrom(ctx, id, name)
	f.Hub.Publish("machine", map[string]any{"id": id})
	return nil
}
