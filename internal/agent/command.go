package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/redact"
)

// ErrCommandsOff: the machine's owner has not allowed it.
var ErrCommandsOff = errors.New("this machine does not run commands (allow.commands in agent.yml)")

var errCommandStopped = errors.New("stopped")

// commandSlot holds the one approved command that may run at a time.
type commandSlot struct {
	mu     sync.Mutex
	id     string
	cancel context.CancelCauseFunc
	// run is how it runs; nil: as this system does. For tests.
	run commandRunner
}

// commandRunner runs command as root with everything it starts, and returns how
// it exited (-1: it did not by itself). When ctx ends, all of it has to.
type commandRunner func(ctx context.Context, id, command string, out io.Writer) (int, error)

func (s *commandSlot) take(id string, cancel context.CancelCauseFunc) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.id != "" {
		return errors.New("another approved command is running on this machine: this one was not run")
	}
	s.id, s.cancel = id, cancel
	return nil
}

func (s *commandSlot) free() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.id, s.cancel = "", nil
}

func (s *commandSlot) stop(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.id == "" || s.id != id {
		return errors.New(agentproto.CommandNotRunning)
	}
	s.cancel(errCommandStopped)
	return nil
}

var commandID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// clockSkew is how far ahead of this machine's clock the hub's may be.
const clockSkew = 2 * time.Minute

// runCommand runs what a person approved. The hub has checked who approved it;
// this checks again what this machine can: its own permission, that the text is
// the approved one, for this machine, still in time, and never run before.
func (a *Agent) runCommand(ctx context.Context, q agentproto.CommandArgs) (*agentproto.CommandResult, error) {
	if !a.Cfg.Allow.Commands {
		return nil, ErrCommandsOff
	}
	run := a.command.run
	if run == nil {
		run = systemCommand
	}
	if err := a.checkCommand(q, time.Now()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if err := a.command.take(q.ID, cancel); err != nil {
		return nil, err
	}
	defer a.command.free()
	if err := spendCommand(a.Cfg.StateDir, q.ID, time.Now()); err != nil {
		return nil, err
	}
	ctx, done := context.WithTimeout(ctx, agentproto.CommandTime)
	defer done()
	a.Log.Info("approved command", "id", q.ID, "sha256", q.SHA256)
	var out capped
	exit, err := run(ctx, q.ID, q.Command, &out)
	r := &agentproto.CommandResult{Exit: exit}
	r.Printed, r.Dropped = out.result()
	switch {
	case err != nil:
		return nil, err
	case errors.Is(context.Cause(ctx), errCommandStopped):
		r.Exit, r.Ended = -1, "stopped"
	case ctx.Err() != nil:
		r.Exit, r.Ended = -1, "timeout"
	}
	a.Log.Info("approved command ended", "id", q.ID, "exit", r.Exit, "ended", r.Ended)
	return r, nil
}

func (a *Agent) checkCommand(q agentproto.CommandArgs, now time.Time) error {
	if !commandID.MatchString(q.ID) {
		return errors.New("the command has no valid ID")
	}
	if err := agentproto.CheckCommand(q.Command); err != nil {
		return err
	}
	own := a.State.Fingerprint()
	if q.Machine != own {
		return errors.New("the command was approved for another machine")
	}
	if q.SHA256 != agentproto.CommandDigest(own, q.Command) {
		return errors.New("the command is not the one that was approved")
	}
	if !now.Before(q.Expires) {
		return errors.New("the approval has expired, or this machine's clock is ahead")
	}
	if q.Expires.After(now.Add(agentproto.CommandLife + clockSkew)) {
		return errors.New("the approval lasts too long, or this machine's clock is behind")
	}
	return nil
}

// spentMu: two orders at once must not read the list before either writes it.
var spentMu sync.Mutex

// spendCommand writes down that id was used, on disk before the command runs, so
// that a restart in the middle does not forget it. If it can't, nothing runs.
func spendCommand(dir, id string, now time.Time) error {
	spentMu.Lock()
	defer spentMu.Unlock()
	path := filepath.Join(dir, "commands.json")
	spent := map[string]int64{}
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &spent)
	} else if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return fmt.Errorf("the list of commands already run can't be read, so nothing runs: %w", err)
	}
	if _, ok := spent[id]; ok {
		return errors.New("that approval was already used")
	}
	for k, t := range spent {
		// Far more than an approval lasts, in case the clock moves back.
		if now.Sub(time.Unix(t, 0)) > 30*24*time.Hour {
			delete(spent, k)
		}
	}
	spent[id] = now.Unix()
	b, _ = json.Marshal(spent)
	if err := writeSynced(path, b, 0o600); err != nil {
		return fmt.Errorf("the command can't be written down as used, so it does not run: %w", err)
	}
	return nil
}

// writeSynced replaces path in one step, and a power cut does not undo it or
// leave it empty.
func writeSynced(path string, b []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// capped keeps the start and the end of what is written to it, and counts the
// rest. It never blocks or fails, so the command goes on.
type capped struct {
	mu         sync.Mutex
	head, tail []byte
	dropped    int64
}

const cappedHalf = agentproto.CommandOutput / 2

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	if room := cappedHalf - len(c.head); room > 0 {
		k := min(room, len(p))
		c.head, p = append(c.head, p[:k]...), p[k:]
	}
	c.tail = append(c.tail, p...)
	if over := len(c.tail) - cappedHalf; over > 0 {
		c.dropped += int64(over)
		c.tail = bytes.Clone(c.tail[over:])
	}
	return n, nil
}

// result is what was kept, without secrets. The two ends are cleaned apart: a
// secret can be split between one of them and what was left out.
func (c *capped) result() (string, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dropped == 0 {
		return redact.Output(string(c.head) + string(c.tail)), 0
	}
	return redact.Head(string(c.head)) + fmt.Sprintf("\n[… %d bytes left out …]\n", c.dropped) + redact.Tail(string(c.tail)), c.dropped
}
