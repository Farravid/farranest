package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/containers"
	"github.com/farravid/farranest/internal/redact"
)

// Look answers the look.* commands. Its zero value reads this machine.
type Look struct {
	Proc string // default /proc
	// Journal runs journalctl with args and gives its output (tests replace it).
	Journal func(ctx context.Context, args []string) (io.ReadCloser, error)
	gate    gate
	sys     lookSystem
}

var errLookOff = errors.New("this machine does not let Farranest look inside it (allow.look is false in agent.yml)")

const (
	maxLookArgs  = 64 << 10
	lookAtOnce   = 2 // of each command
	lookTimeout  = 25 * time.Second
	maxJournal   = 1 << 20 // bytes of lines returned
	maxLookTotal = 1000    // rows of any list
)

// gate runs reads that may never return: on a dead network mount a system
// call waits for ever and nothing can cancel it. Each runs on its own
// goroutine, the caller stops waiting at the deadline, and its place stays
// taken until it really ends, so they never pile up.
type gate struct {
	mu sync.Mutex
	n  map[string]int
}

var (
	errLookBusy = errors.New("busy: that is already being read, or an earlier read is still stuck")
	errLookSlow = errors.New("the machine did not answer in time")
)

func bounded[T any](ctx context.Context, g *gate, key string, most int, limit time.Duration, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	g.mu.Lock()
	if g.n[key] >= most {
		g.mu.Unlock()
		return zero, errLookBusy
	}
	if g.n == nil {
		g.n = map[string]int{}
	}
	g.n[key]++
	g.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, limit)
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := fn(ctx)
		g.mu.Lock()
		if g.n[key]--; g.n[key] == 0 {
			delete(g.n, key)
		}
		g.mu.Unlock()
		ch <- result{v, err}
	}()
	defer cancel()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-ctx.Done():
		// fn may have ended at the same time, or be about to say what it has.
		select {
		case r := <-ch:
			return r.v, r.err
		case <-time.After(time.Second):
			return zero, errLookSlow
		}
	}
}

func (l *Look) proc() string {
	if l.Proc != "" {
		return l.Proc
	}
	return "/proc"
}

// lookFor checks a command's arguments and runs it.
func (a *Agent) lookFor(ctx context.Context, name string, data json.RawMessage) (any, error) {
	if !a.Cfg.CanLook() {
		return nil, errLookOff
	}
	if len(data) > maxLookArgs {
		return nil, errors.New("the request is too large")
	}
	run := func(fn func(context.Context) (any, error)) (any, error) {
		return bounded(ctx, &a.look.gate, name, lookAtOnce, lookTimeout, fn)
	}
	badArgs := errors.New("invalid arguments")
	args := func(v any) error {
		if json.Unmarshal(data, v) != nil {
			return badArgs
		}
		return nil
	}
	needDocker := func(ref string) error {
		switch {
		case !containerRef.MatchString(ref):
			return errors.New("invalid container name")
		case a.Docker == nil:
			return errors.New("this agent does not read Docker (docker.endpoint is empty in agent.yml)")
		}
		return nil
	}
	switch name {
	case "look.logs":
		var q agentproto.LookLogsArgs
		if err := args(&q); err != nil {
			return nil, err
		}
		if err := validLogs(&q); err != nil {
			return nil, err
		}
		if q.Source == "container" {
			if err := needDocker(q.Container); err != nil {
				return nil, err
			}
			return run(func(ctx context.Context) (any, error) { return containers.Search(ctx, a.Docker.Client, q) })
		}
		return run(func(ctx context.Context) (any, error) { return a.look.journal(ctx, q) })
	case "look.processes":
		return run(func(ctx context.Context) (any, error) { return a.look.processes(ctx) })
	case "look.disk":
		return run(func(ctx context.Context) (any, error) { return a.look.disk(ctx) })
	case "look.usage":
		var q agentproto.LookUsageArgs
		if err := args(&q); err != nil {
			return nil, err
		}
		return run(func(ctx context.Context) (any, error) { return a.look.usage(ctx, q.Path) })
	case "look.units":
		var q agentproto.LookUnitsArgs
		if err := args(&q); err != nil {
			return nil, err
		}
		if q.State != "" && !slices.Contains([]string{"active", "reloading", "inactive", "failed", "activating", "deactivating", "maintenance"}, q.State) || q.Type != "" && !slices.Contains(unitTypes, q.Type) {
			return nil, badArgs
		}
		return run(func(ctx context.Context) (any, error) { return a.look.units(ctx, q) })
	case "look.unit":
		var q agentproto.LookUnitArgs
		if err := args(&q); err != nil {
			return nil, err
		}
		if !anyUnit.MatchString(q.Unit) {
			return nil, errors.New("invalid unit name")
		}
		return run(func(ctx context.Context) (any, error) { return a.look.unit(ctx, q.Unit) })
	case "look.ports":
		return run(func(ctx context.Context) (any, error) { return a.look.ports(ctx) })
	case "look.container":
		var q agentproto.LookContainerArgs
		if err := args(&q); err != nil {
			return nil, err
		}
		if err := needDocker(q.Container); err != nil {
			return nil, err
		}
		return run(func(ctx context.Context) (any, error) { return containers.Detail(ctx, a.Docker.Client, q.Container) })
	case "look.files", "look.file":
		var q agentproto.LookFilesArgs
		if err := args(&q); err != nil {
			return nil, err
		}
		if !containerRef.MatchString(q.Container) {
			return nil, errors.New("invalid container name")
		}
		return run(func(ctx context.Context) (any, error) {
			app, err := a.appFiles(ctx, q)
			if err != nil {
				return nil, err
			}
			if name == "look.file" {
				return app.read(q.Path)
			}
			return app.list(ctx), nil
		})
	}
	return nil, fmt.Errorf("unknown_command: the agent has no command '%s'", name)
}

var (
	unitTypes = []string{"service", "timer", "socket", "mount", "automount", "path", "target", "slice", "scope", "swap", "device"}
	// anyUnit has no character journalctl would take as a pattern.
	anyUnit    = regexp.MustCompile(`^[A-Za-z0-9@._:\\-]{1,240}\.(` + strings.Join(unitTypes, "|") + `)$`)
	priorities = []string{"emerg", "alert", "crit", "err", "warning", "notice", "info", "debug"}
)

func validLogs(q *agentproto.LookLogsArgs) error {
	if q.Lines == 0 {
		q.Lines = 200
	}
	switch {
	case !slices.Contains([]string{"unit", "container", "kernel", "system"}, q.Source):
		return errors.New("invalid source: unit, container, kernel or system")
	case q.Source == "unit" && !anyUnit.MatchString(q.Unit):
		return errors.New("invalid unit name")
	case q.Boot != "" && q.Boot != "current" && q.Boot != "previous":
		return errors.New("invalid boot: current or previous")
	case q.Priority != "" && !slices.Contains(priorities, q.Priority):
		return errors.New("invalid priority: one of " + strings.Join(priorities, ", "))
	case q.Since < 0 || q.Until < 0 || q.Since > 1<<43 || q.Until > 1<<43 || q.Until > 0 && q.Since > q.Until:
		return errors.New("invalid times")
	case len([]rune(q.Text)) > agentproto.MaxLookText:
		return errors.New("the text to look for is too long")
	case q.Lines < 1 || q.Lines > agentproto.MaxLookLines:
		return fmt.Errorf("invalid lines: 1 to %d", agentproto.MaxLookLines)
	}
	return nil
}

// journalArgs writes journalctl's arguments. Every one is fixed or was
// checked by validLogs, and --reverse gives the newest first, so reading stops
// when there are enough.
func journalArgs(q agentproto.LookLogsArgs) []string {
	args := []string{"--no-pager", "--output=json", "--reverse", "--output-fields=MESSAGE,PRIORITY,_SYSTEMD_UNIT,UNIT,SYSLOG_IDENTIFIER"}
	if q.Since > 0 {
		args = append(args, "--since=@"+strconv.FormatInt(q.Since/1000, 10))
	}
	if q.Until > 0 {
		args = append(args, "--until=@"+strconv.FormatInt(q.Until/1000+1, 10))
	}
	switch q.Boot {
	case "current":
		args = append(args, "--boot=0")
	case "previous":
		args = append(args, "--boot=-1")
	}
	if q.Priority != "" {
		args = append(args, "--priority="+q.Priority)
	}
	switch q.Source {
	case "unit":
		args = append(args, "--unit="+q.Unit)
	case "kernel":
		args = append(args, "_TRANSPORT=kernel")
	}
	return args
}

// journalProcess is a running journalctl. Close stops it.
type journalProcess struct {
	io.Reader
	cmd    *exec.Cmd
	stop   context.CancelFunc
	stderr *bytes.Buffer
}

func (p *journalProcess) Close() error {
	p.stop()
	p.cmd.Wait()
	if s := strings.TrimSpace(p.stderr.String()); s != "" {
		return errors.New(containers.Cut(s, 300))
	}
	return nil
}

// headWriter keeps the first bytes written to it.
type headWriter struct{ b *bytes.Buffer }

func (w headWriter) Write(p []byte) (int, error) {
	if room := 1024 - w.b.Len(); room > 0 {
		w.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func runJournal(ctx context.Context, args []string) (io.ReadCloser, error) {
	ctx, stop := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, "journalctl", args...)
	cmd.Env = []string{"LANG=C.UTF-8", "SYSTEMD_COLORS=0"}
	p := &journalProcess{cmd: cmd, stop: stop, stderr: &bytes.Buffer{}}
	cmd.Stderr = headWriter{p.stderr}
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		stop()
		return nil, err
	}
	p.Reader = out
	return p, nil
}

func (l *Look) journal(ctx context.Context, q agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
	out := agentproto.LookLogs{Lines: []agentproto.LookLine{}}
	open := l.Journal
	if open == nil {
		open = runJournal
	}
	// Before the caller's deadline, to answer with what was found.
	rctx, cancel := context.WithTimeout(ctx, lookTimeout-7*time.Second)
	defer cancel()
	r, err := open(rctx, journalArgs(q))
	if errors.Is(err, exec.ErrNotFound) {
		return out, errors.New("this machine has no journalctl: it does not use systemd's journal, or the agent runs where it cannot see it")
	}
	if err != nil {
		return out, err
	}
	keys := map[string]*redact.KeyLines{}
	text, size := strings.ToLower(q.Text), 0
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		raw, tooLong, rerr := readLine(br, 1<<20)
		if len(raw) > 0 && !tooLong {
			if e, ok := journalLine(raw, keys); ok && e.T >= q.Since && (q.Until == 0 || e.T <= q.Until) && (text == "" || strings.Contains(strings.ToLower(e.Line), text)) {
				if len(out.Lines) == q.Lines || size+len(e.Line) > maxJournal {
					out.Truncated = true
					break
				}
				size += len(e.Line)
				out.Lines = append(out.Lines, e)
			}
		}
		if rerr != nil {
			break
		}
	}
	late := rctx.Err() != nil
	why := journalError(r.Close())
	switch {
	case late:
		out.Truncated, out.Note = true, "Stopped after 18 seconds of looking: narrow the times"
	case len(out.Lines) == 0 && why != nil:
		return out, why
	case errors.Is(why, errJournalClosed):
		out.Note = "Only part of the journal: " + why.Error()
	}
	slices.Reverse(out.Lines)
	return out, nil
}

var errJournalClosed = errors.New("the agent may not read the whole journal: add its user to the systemd-journal group (usermod -aG systemd-journal farranest-agent) and restart the agent")

// journalError says what to do about what journalctl complains of.
func journalError(err error) error {
	if err == nil {
		return nil
	}
	s := strings.ToLower(err.Error())
	has := func(subs ...string) bool {
		return slices.ContainsFunc(subs, func(sub string) bool { return strings.Contains(s, sub) })
	}
	switch {
	case has("not seeing messages from other users", "insufficient permissions", "permission denied"):
		return errJournalClosed
	case has("no persistent journal", "boot id", "boot entry", "specified boot"):
		return errors.New("the journal of that boot is not kept: with Storage=persistent in /etc/systemd/journald.conf the next ones will be")
	case has("no journal files"):
		return errors.New("this machine keeps no journal: journald does not run here, or stores nothing (Storage=none)")
	}
	return err
}

// readLine reads up to a line break, keeping at most limit bytes in memory.
func readLine(br *bufio.Reader, limit int) (line []byte, tooLong bool, err error) {
	for {
		part, err := br.ReadSlice('\n')
		if len(line)+len(part) > limit {
			line, tooLong = nil, true
		}
		if !tooLong {
			line = append(line, part...)
		}
		if err != bufio.ErrBufferFull {
			if tooLong {
				line = []byte{'\n'}
			}
			return line, tooLong, err
		}
	}
}

// journalLine reads an entry. keys follows, for each process, a private key
// written over several of them.
func journalLine(raw []byte, keys map[string]*redact.KeyLines) (agentproto.LookLine, bool) {
	var e map[string]any
	if json.Unmarshal(raw, &e) != nil {
		return agentproto.LookLine{}, false
	}
	str := func(k string) string { s, _ := e[k].(string); return s }
	l := agentproto.LookLine{T: journalTime(e["__REALTIME_TIMESTAMP"]), Unit: str("UNIT"), Process: str("SYSLOG_IDENTIFIER")}
	if l.Unit == "" { // UNIT: what systemd itself says about one
		l.Unit = str("_SYSTEMD_UNIT")
	}
	if n, err := strconv.Atoi(str("PRIORITY")); err == nil && n >= 0 && n < len(priorities) {
		l.Priority = priorities[n]
	}
	if m, ok := e["MESSAGE"]; ok && m == nil {
		l.Line = "(a message too long for journalctl to show)"
	} else {
		from := l.Unit + "|" + l.Process
		if keys[from] == nil {
			keys[from] = &redact.KeyLines{Backwards: true}
		}
		l.Line = containers.Message(keys[from].Line(journalMessage(m)))
	}
	return l, true
}
