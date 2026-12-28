package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/redact"
)

// Commands written by an AI agent. One runs only if this hub's own records say
// that a person approved that text on that machine, a moment ago and for the
// first time: neither who asks nor what the request says is enough.

type commandInput struct {
	Command string `json:"command"`
	SHA256  string `json:"sha256"`
	Why     string `json:"why"`
	Seen    string `json:"seen"`
}

// commandPreview is what Farranest itself knows of a command, for the person
// who decides.
type commandPreview struct {
	MachineID int64  `json:"machineId"`
	Machine   string `json:"machine"`
	// Hostname is what the machine says of itself. Fingerprint, the start of its
	// key's: what tells it apart whatever its name is.
	Hostname    string `json:"hostname"`
	Fingerprint string `json:"fingerprint"`
	User        string `json:"user"`
	// Shown is the command with what can't be seen written out.
	Shown  string `json:"shown"`
	Odd    bool   `json:"odd"`
	SHA256 string `json:"sha256"`
	// HandsOff are the names of what is marked on that machine.
	HandsOff []string `json:"handsOff"`
	Minutes  int      `json:"minutes"`
	// Why is the reason of who asks, as it can be shown and kept.
	Why string `json:"why"`
	// Seen stands for the names and marks above: if they change, the card has to
	// be asked again.
	Seen string `json:"seen"`
}

type commandRun struct {
	ID       int64  `json:"id"`
	Machine  string `json:"machine"`
	State    string `json:"state"`
	ExitCode *int   `json:"exitCode"`
	Output   string `json:"output"`
	Dropped  int64  `json:"dropped"`
	// Ended says it in words: a model that reads "stopped" takes it for the limit.
	Ended   string `json:"ended"`
	Seconds int    `json:"seconds"`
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
	if n := utf8.RuneCountInString(strings.TrimSpace(commandWhy(in.Why))); n == 0 || n > agentproto.CommandWhyMax {
		writeErr(w, 400, "bad_command", fmt.Sprintf("Say what the command is for, in %d characters at most", agentproto.CommandWhyMax))
		return in, m, id, false
	}
	// It would be kept in the chat, the audit log and the AI provider. And with
	// a value hidden, nobody would approve what runs.
	if plain := redact.Plain(in.Command); redact.FeedsPassword(in.Command) || redact.FeedsPassword(plain) || redact.Text(in.Command) != in.Command || redact.Text(plain) != plain || strings.Contains(in.Command, redact.Masked) {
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
	p := commandPreview{MachineID: id, Machine: agentproto.ShownName(m.Name), Hostname: agentproto.ShownName(m.Hostname), Fingerprint: shortFingerprint(m.Fingerprint),
		Why: commandWhy(in.Why), Seen: commandSeen(m, marks), User: agentproto.CommandUser, SHA256: agentproto.CommandDigest(m.Fingerprint, in.Command),
		HandsOff: []string{}, Minutes: int(agentproto.CommandTime / time.Minute)}
	p.Shown, p.Odd = agentproto.ShownCommand(in.Command)
	for _, k := range marks {
		p.HandsOff = append(p.HandsOff, agentproto.ShownName(k.Name))
	}
	writeJSON(w, 200, p)
}

func shortFingerprint(s string) string {
	const n = len("ed25519:") + 8
	if len(s) <= n {
		return agentproto.ShownName(s)
	}
	return agentproto.ShownName(s[:n]) + "…"
}

// commandSeen sums up what the card says of the machine and can change without
// the command or the machine being others.
func commandSeen(m fleet.CommandMachine, marks []handsoff.Mark) string {
	seen := []string{m.Name, m.Hostname}
	keys := make([]string, 0, len(marks))
	for _, k := range marks {
		keys = append(keys, k.Kind+":"+k.Ref)
	}
	slices.Sort(keys)
	b, _ := json.Marshal(append(seen, keys...))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// plainTypography: the signs models write in prose, which ShownCommand would
// write as codes.
var plainTypography = strings.NewReplacer("“", `"`, "”", `"`, "„", `"`, "«", `"`, "»", `"`, "‘", "'", "’", "'", "–", "-", "—", "-", "…", "...", "→", "->", "\u00a0", " ", "\t", " ")

// commandWhy is the reason the model gives, without secrets and with nothing
// that reads as something else.
func commandWhy(s string) string {
	s, _ = agentproto.ShownCommand(redact.Plain(plainTypography.Replace(s)))
	return redact.Text(s)
}

// commandApproval is a person's yes to one command.
type commandApproval struct {
	ref            string
	asked, by, why string
	until          time.Time
	incident       int64 // the one it was proposed for, or 0
}

// approvedCommand finds in the records the approval this request comes from.
func (s *Server) approvedCommand(r *http.Request, c *req, machine int64, in commandInput) (a commandApproval, ok bool) {
	if c.User == nil && c.Key == nil && c.Agent == "" {
		return s.approvedProposal(r, machine, in)
	}
	if c.User == nil || c.Via != "chat" || c.Unasked {
		return a, false
	}
	var id, at int64
	var why string
	// The person pressed the card's button: only that leaves it running.
	if s.Store.DB.QueryRowContext(r.Context(), `SELECT a.id, a.created_at, COALESCE(json_extract(a.args,'$.why'),'') FROM chat_actions a JOIN chat_conversations v ON v.id=a.conversation_id
			WHERE v.user_id=? AND a.tool='run_command' AND a.state='running' AND a.created_at>?
			AND json_extract(a.args,'$.machineId')=? AND json_extract(a.args,'$.command')=? AND json_extract(a.args,'$.sha256')=? AND json_extract(a.args,'$.seen')=? AND v.id=?
			ORDER BY a.id LIMIT 1`, c.User.ID, time.Now().Add(-agentproto.CommandLife).UnixMilli(), machine, in.Command, in.SHA256, in.Seen, c.Conv).Scan(&id, &at, &why) != nil {
		return a, false
	}
	return commandApproval{ref: fmt.Sprintf("chat:%d", id), asked: "chat", by: c.actor(), why: why, until: time.UnixMilli(at).Add(agentproto.CommandLife)}, true
}

// approvedProposal is the approval of a command that an agent proposed with
// nobody there. The pilot asks, and says only which proposal: who approved it,
// when, and what, is in the review item they decided on and in the action as it
// was proposed. While its approval is carried out, the item is still open with
// its decider written down, which is the only moment this holds.
func (s *Server) approvedProposal(r *http.Request, machine int64, in commandInput) (a commandApproval, ok bool) {
	id, err := strconv.ParseInt(r.Header.Get("X-Farranest-Pilot-Action"), 10, 64)
	if err != nil {
		return a, false
	}
	var at int64
	if s.Store.DB.QueryRowContext(r.Context(), `SELECT a.source, i.decided_at, i.decided_by, COALESCE(json_extract(a.params,'$.why'),''), COALESCE(json_extract(a.params,'$.incidentId'),0) FROM pilot_actions a JOIN review_items i ON i.id=a.review_id
			WHERE a.id=? AND a.action=? AND a.mode='ask' AND a.state='applying' AND i.kind='approval' AND i.state='open' AND i.decided_by<>'' AND i.decided_at>?
			AND json_extract(a.params,'$.machineId')=? AND json_extract(a.params,'$.command')=? AND json_extract(a.params,'$.sha256')=? AND json_extract(a.params,'$.seen')=?`,
		id, pilotgate.CommandRun, time.Now().Add(-agentproto.CommandLife).UnixMilli(), machine, in.Command, in.SHA256, in.Seen).Scan(&a.asked, &at, &a.by, &a.why, &a.incident) != nil {
		return a, false
	}
	a.ref, a.until = fmt.Sprintf("pilot:%d", id), time.UnixMilli(at).Add(agentproto.CommandLife)
	return a, true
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
	marks, err := s.HandsOff.OnMachine(r.Context(), id)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	if in.Seen != commandSeen(m, marks) {
		writeErr(w, 409, "machine_changed", "The machine's name, its hostname or what is marked as hands off on it changed after the card: it was not run. Ask for a new card")
		return
	}
	name := agentproto.ShownName(m.Name)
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
		ref, a.ref, id, name, in.Command, in.SHA256, a.why, a.asked, a.by, now.UnixMilli())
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
	run := commandRun{Machine: name}
	run.ID, _ = res.LastInsertId()
	tried := s.commandTried(ctx, a.incident, run.ID, a.by, name)
	target := "machine:" + strconv.FormatInt(id, 10)
	shown, _ := agentproto.ShownCommand(in.Command)
	s.Audit.Record(ctx, a.by, "command.run", target, fmt.Sprintf("Approved a command on %s, asked by %s: %s", name, a.asked, shown), nil)

	out, err := s.Fleet.RunCommand(ctx, id, agentproto.CommandArgs{ID: ref, Command: in.Command, Machine: m.Fingerprint, SHA256: in.SHA256, Expires: a.until})
	how := ""
	run.Seconds = int(time.Since(now).Round(time.Second) / time.Second)
	switch {
	case err == nil:
		run.State, run.Dropped, run.Output = "done", out.Dropped, redact.Output(out.Printed)
		if out.Ended != "" {
			run.State = out.Ended
		}
		if out.Exit >= 0 {
			run.ExitCode = &out.Exit
		}
		switch run.State {
		case "timeout":
			how = fmt.Sprintf("stopped after %d minutes", int(agentproto.CommandTime/time.Minute))
			run.Ended = fmt.Sprintf("Farranest stopped it at the limit of %d minutes, before it finished. Nobody stopped it by hand.", int(agentproto.CommandTime/time.Minute))
		case "stopped":
			how = "stopped by a person"
			run.Ended = fmt.Sprintf("A person stopped it by hand after %d seconds, before it finished. It did not reach the time limit.", run.Seconds)
		default:
			how = fmt.Sprintf("exit code %d", out.Exit)
			run.Ended = fmt.Sprintf("It ended by itself after %d seconds, with exit code %d.", run.Seconds, out.Exit)
		}
	case fleet.NoAnswer(err), errors.Is(err, fleet.ErrLookSlow), errors.Is(err, fleet.ErrLookAnswer),
		errors.As(err, new(*fleet.LookError)) && strings.HasPrefix(err.Error(), agentproto.CommandLost):
		run.State, how = "unknown", "how it ended is not known"
	default:
		run.State, run.Output, how = "failed", err.Error(), "it did not run: "+err.Error()
	}
	db.ExecContext(ctx, `UPDATE commands SET state=?, exit_code=?, ended_at=? WHERE id=?`, run.State, run.ExitCode, time.Now().UnixMilli(), run.ID)
	s.commandTriedEnded(ctx, a.incident, tried, run.State != "failed")
	s.Audit.Record(ctx, a.by, "command.ended", target, fmt.Sprintf("Command on %s: %s", name, how), nil)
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
		err = s.stopCommand(r.Context(), c.actor(), id, ref, name)
	}
	if err != nil {
		s.editErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) stopCommand(ctx context.Context, by string, machine int64, ref, name string) error {
	if err := s.Fleet.StopCommand(ctx, machine, ref); err != nil {
		return err
	}
	s.Audit.Record(ctx, by, "command.stop", "machine:"+strconv.FormatInt(machine, 10), "Stopped the command that was running on "+name, nil)
	return nil
}

// StopChatCommand stops the command of a card of the chat. False: it is not running.
func (s *Server) StopChatCommand(ctx context.Context, by string, action int64) (bool, error) {
	var id int64
	var ref, name string
	err := s.Store.DB.QueryRowContext(ctx, `SELECT machine_id, ref, machine FROM commands WHERE approval=? AND state='running'`, fmt.Sprintf("chat:%d", action)).Scan(&id, &ref, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = s.stopCommand(ctx, by, id, ref, name)
	// Written down before the machine starts it, and until it says how it ended.
	if err != nil && err.Error() == agentproto.CommandNotRunning {
		return false, nil
	}
	return true, err
}
