package httpapi

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/redact"
)

// Commands written by an AI agent. One runs only if this hub's own records say
// that a person approved that text on that machine, a moment ago and for the
// first time: neither who asks nor what the request says is enough.

type commandInput struct {
	Command string `json:"command"`
	SHA256  string `json:"sha256"`
	Why     string `json:"why"`
}

// commandPreview is what Farranest itself knows of a command, for the person
// who decides.
type commandPreview struct {
	MachineID int64  `json:"machineId"`
	Machine   string `json:"machine"`
	User      string `json:"user"`
	// Shown is the command with what can't be seen written out.
	Shown  string `json:"shown"`
	Odd    bool   `json:"odd"`
	SHA256 string `json:"sha256"`
	// HandsOff are the names of what is marked on that machine.
	HandsOff []string `json:"handsOff"`
	Minutes  int      `json:"minutes"`
}

type commandRun struct {
	ID       int64  `json:"id"`
	Machine  string `json:"machine"`
	State    string `json:"state"`
	ExitCode *int   `json:"exitCode"`
	Output   string `json:"output"`
	Dropped  int64  `json:"dropped"`
}

// commandStale: the machine has stopped it long ago, and nobody wrote how it
// ended (the hub was restarted meanwhile).
const commandStale = 2 * agentproto.CommandTime

func (s *Server) commandInput(w http.ResponseWriter, r *http.Request) (in commandInput, m fleet.CommandMachine, id int64, ok bool) {
	id, ok = pathID(r)
	if !ok || s.Fleet == nil {
		writeErr(w, 404, "not_found", "Not found")
		return in, m, id, false
	}
	if !decode(w, r, &in) {
		return in, m, id, false
	}
	if err := agentproto.CheckCommand(in.Command); err != nil {
		writeErr(w, 400, "bad_command", err.Error())
		return in, m, id, false
	}
	// It would be kept in the chat, the audit log and the AI provider. And with
	// a value hidden, nobody would approve what runs.
	if redact.Text(in.Command) != in.Command || strings.Contains(in.Command, redact.Masked) {
		writeErr(w, 400, "secret", "The command seems to carry a password or another secret: write it so that it reads the secret from a file on the machine")
		return in, m, id, false
	}
	m, err := s.Fleet.CommandMachine(id)
	if err != nil {
		s.fleetErr(w, err)
		return in, m, id, false
	}
	return in, m, id, true
}

func (s *Server) machineCommandPreview(w http.ResponseWriter, r *http.Request, c *req) {
	in, m, id, ok := s.commandInput(w, r)
	if !ok {
		return
	}
	marks, err := s.HandsOff.OnMachine(r.Context(), id)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	p := commandPreview{MachineID: id, Machine: m.Name, User: agentproto.CommandUser, SHA256: agentproto.CommandDigest(m.Fingerprint, in.Command),
		HandsOff: []string{}, Minutes: int(agentproto.CommandTime / time.Minute)}
	p.Shown, p.Odd = agentproto.ShownCommand(in.Command)
	for _, k := range marks {
		p.HandsOff = append(p.HandsOff, k.Name)
	}
	writeJSON(w, 200, p)
}

// commandApproval is a person's yes to one command.
type commandApproval struct {
	ref       string
	asked, by string
	until     time.Time
}

// approvedCommand finds in the records the approval this request comes from.
func (s *Server) approvedCommand(r *http.Request, c *req, machine int64, in commandInput) (a commandApproval, ok bool) {
	if c.User == nil || c.Via != "chat" || c.Unasked {
		return a, false
	}
	var id, at int64
	// The person pressed the card's button: only that leaves it running.
	if s.Store.DB.QueryRowContext(r.Context(), `SELECT a.id, a.created_at FROM chat_actions a JOIN chat_conversations v ON v.id=a.conversation_id
			WHERE v.user_id=? AND a.tool='run_command' AND a.state='running' AND a.created_at>?
			AND json_extract(a.args,'$.machineId')=? AND json_extract(a.args,'$.command')=? AND json_extract(a.args,'$.sha256')=?
			ORDER BY a.id LIMIT 1`, c.User.ID, time.Now().Add(-agentproto.CommandLife).UnixMilli(), machine, in.Command, in.SHA256).Scan(&id, &at) != nil {
		return a, false
	}
	return commandApproval{ref: fmt.Sprintf("chat:%d", id), asked: "chat", by: c.actor(), until: time.UnixMilli(at).Add(agentproto.CommandLife)}, true
}

func (s *Server) machineCommand(w http.ResponseWriter, r *http.Request, c *req) {
	in, m, id, ok := s.commandInput(w, r)
	if !ok {
		return
	}
	a, ok := s.approvedCommand(r, c, id, in)
	if !ok {
		writeErr(w, 403, "approval_required", "A command runs only when a person approves that same text for that machine, from the web and in the last 15 minutes")
		return
	}
	if in.SHA256 != agentproto.CommandDigest(m.Fingerprint, in.Command) {
		writeErr(w, 409, "machine_changed", "This is not the command or the machine that was approved: it was not run")
		return
	}
	raw := make([]byte, 16)
	rand.Read(raw)
	ref := hex.EncodeToString(raw)
	// Begun, it ends and is written down whoever leaves.
	ctx := context.WithoutCancel(r.Context())
	db := s.Store.DB
	now := time.Now()
	if _, err := db.ExecContext(ctx, `UPDATE commands SET state='unknown', ended_at=? WHERE state='running' AND started_at<?`, now.UnixMilli(), now.Add(-commandStale).UnixMilli()); err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	res, err := db.ExecContext(ctx, `INSERT INTO commands(ref,approval,machine_id,machine,command,sha256,why,asked_by,approved_by,started_at) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`,
		ref, a.ref, id, m.Name, in.Command, in.SHA256, in.Why, a.asked, a.by, now.UnixMilli())
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		var used int
		if db.QueryRowContext(ctx, `SELECT 1 FROM commands WHERE approval=?`, a.ref).Scan(&used) == nil {
			writeErr(w, 409, "used", "That approval was already used: it runs once")
			return
		}
		writeErr(w, 409, "busy", "Another approved command is running on this machine: this one was not run")
		return
	}
	run := commandRun{Machine: m.Name}
	run.ID, _ = res.LastInsertId()
	target := "machine:" + strconv.FormatInt(id, 10)
	shown, _ := agentproto.ShownCommand(in.Command)
	s.Audit.Record(ctx, a.by, "command.run", target, fmt.Sprintf("Approved a command on %s, asked by %s: %s", m.Name, a.asked, shown), nil)

	out, err := s.Fleet.RunCommand(ctx, id, agentproto.CommandArgs{ID: ref, Command: in.Command, Machine: m.Fingerprint, SHA256: in.SHA256, Expires: a.until})
	how := ""
	switch {
	case err == nil:
		run.State, run.Dropped, run.Output = "done", out.Dropped, commandOutput(out.Output)
		if out.Ended != "" {
			run.State = out.Ended
		}
		if out.Exit >= 0 {
			run.ExitCode = &out.Exit
		}
		switch run.State {
		case "timeout":
			how = fmt.Sprintf("stopped after %d minutes", int(agentproto.CommandTime/time.Minute))
		case "stopped":
			how = "stopped by a person"
		default:
			how = fmt.Sprintf("exit code %d", out.Exit)
		}
	case fleet.NoAnswer(err), errors.Is(err, fleet.ErrLookSlow), errors.Is(err, fleet.ErrLookAnswer),
		errors.As(err, new(*fleet.LookError)) && strings.HasPrefix(err.Error(), agentproto.CommandLost):
		run.State, how = "unknown", "how it ended is not known"
	default:
		run.State, run.Output, how = "failed", err.Error(), "it did not run: "+err.Error()
	}
	db.ExecContext(ctx, `UPDATE commands SET state=?, exit_code=?, output=?, ended_at=? WHERE id=?`, run.State, run.ExitCode, run.Output, time.Now().UnixMilli(), run.ID)
	s.Audit.Record(ctx, a.by, "command.ended", target, fmt.Sprintf("Command on %s: %s", m.Name, how), nil)
	var refused *fleet.LookError
	switch {
	case err == nil:
		writeJSON(w, 200, run)
	case run.State == "unknown":
		writeErr(w, 504, "no_answer", "The machine did not say how the command ended: it may have run")
	case errors.As(err, &refused):
		writeErr(w, 409, "refused", err.Error())
	default:
		s.fleetErr(w, err)
	}
}

func (s *Server) machineCommandStop(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok || s.Fleet == nil {
		writeErr(w, 404, "not_found", "Not found")
		return
	}
	var ref, name string
	err := s.Store.DB.QueryRowContext(r.Context(), `SELECT ref, machine FROM commands WHERE machine_id=? AND state='running'`, id).Scan(&ref, &name)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 409, "not_running", "No approved command is running on this machine")
		return
	}
	if err == nil {
		err = s.Fleet.StopCommand(r.Context(), id, ref)
	}
	if err != nil {
		s.editErr(w, err)
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "command.stop", "machine:"+strconv.FormatInt(id, 10), "Stopped the command that was running on "+name, nil)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// commandOutput is what a machine wrote, without its secrets and without what
// could change how it is read.
func commandOutput(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, redact.Text(s))
}
