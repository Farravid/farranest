package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/redact"
)

// Agent and Mode are who writes the cause: the agent that fixes incidents.
const (
	Agent = "watchdog"
	Mode  = "note"
)

// because ends the titles of the pilot's actions on an incident: what comes
// before it is what was done.
const because = " because of the alert on "

// verbs of those titles, in the past.
var verbs = map[string]string{"Restart": "Restarted", "Run": "Ran", "Start": "Started", "Take": "Took", "Make": "Made", "Change": "Changed", "Edit": "Edited"}

// fixOf says what an action did, and the key that is equal when the same is done
// again. The version an app went back to is not part of it.
func fixOf(title string) (key, text string) {
	did, _, _ := strings.Cut(title, because)
	did = clean(did, maxFix-5)
	key, _, _ = strings.Cut(did, " back to ")
	verb, rest, _ := strings.Cut(did, " ")
	if past := verbs[verb]; past != "" {
		did = past + " " + rest
	}
	return strings.ToLower(key), did
}

// thingOf is what an action acted on: a unit, a guest, or a container only when
// it is the one the monitor watches. The container of something it depends on is
// left out: restarting gluetun says nothing about restarting its clients.
func thingOf(params, config string) string {
	var p struct {
		ContainerID, Unit, Guest string
		MachineID                int64
	}
	var c struct {
		Type, Target string
		MachineID    int64
	}
	json.Unmarshal([]byte(params), &p)
	json.Unmarshal([]byte(config), &c)
	switch {
	case p.Unit != "":
		return fmt.Sprintf("unit:%d:%s", p.MachineID, p.Unit)
	case p.Guest != "":
		return "guest:" + p.Guest
	}
	// On the hub's own host the monitor carries no machine.
	machine, name, _ := strings.Cut(p.ContainerID, ":")
	if c.Type == "docker" && name != "" && name == c.Target && (c.MachineID == 0 || machine == fmt.Sprint(c.MachineID)) {
		return "container:" + p.ContainerID
	}
	return ""
}

type fixed struct {
	incident, monitor int64
	fixKey, fix       string
	checked           string
	symptomKey        string
	symptom           string
	thing             string // see thingOf
	ended             bool
	diagnosis         struct {
		Cause    string   `json:"cause"`
		Evidence []string `json:"evidence"`
	}
}

// load reads an action of the pilot on an incident. Not ok: it was on something
// else (a finding, an update), which leaves no note.
func (m *Memory) load(ctx context.Context, actionID int64) (f fixed, ok bool) {
	var title, message, params, config string
	var applied, verified sql.NullInt64
	err := m.DB.QueryRowContext(ctx, `SELECT a.title, a.applied_at, a.verified_at, i.id, i.monitor_id, coalesce(nullif(i.message,''),i.cause,''),
			i.ended_at IS NOT NULL, a.params, coalesce((SELECT config FROM monitors WHERE id=i.monitor_id),'{}')
		FROM pilot_actions a JOIN incidents i ON i.id=json_extract(a.params,'$.incidentId') WHERE a.id=? AND a.action<>'command.run'`, actionID).
		Scan(&title, &applied, &verified, &f.incident, &f.monitor, &message, &f.ended, &params, &config)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			m.warn("memory: action not read", err)
		}
		return f, false
	}
	f.fixKey, f.fix = fixOf(title)
	f.symptomKey, f.symptom = symptomOf(message)
	f.thing = thingOf(params, config)
	f.checked = "Farranest checked that it worked"
	if d := time.Duration(verified.Int64-applied.Int64) * time.Millisecond; applied.Valid && verified.Valid && d >= time.Minute {
		f.checked = fmt.Sprintf("Farranest checked that it worked, %d min later", int(d.Minutes()))
	}
	m.diagnosed(ctx, &f)
	return f, true
}

func (m *Memory) diagnosed(ctx context.Context, f *fixed) {
	var body string
	m.DB.QueryRowContext(ctx, `SELECT coalesce(body,'') FROM incident_diagnoses WHERE incident_id=? AND state='done' ORDER BY at DESC, rowid DESC LIMIT 1`, f.incident).Scan(&body)
	json.Unmarshal([]byte(body), &f.diagnosis)
}

// known are the notes there already are on a problem. A person's own are theirs,
// and so is the text of one they corrected for another fix.
func (m *Memory) known(ctx context.Context, f fixed) ([]Note, error) {
	return m.query(ctx, `n.monitor_id=? AND n.symptom_key=? AND n.symptom_key<>'' AND n.state IN ('active','doubtful') AND (n.text='' OR n.fix_key=?)
		ORDER BY n.updated_at DESC, n.id DESC LIMIT 3`, f.monitor, f.symptomKey, f.fixKey)
}

// sameProblem finds the note with this fix and this cause. One without a cause
// says nothing against it; another cause is another problem.
func sameProblem(notes []Note, f fixed, cause string) *Note {
	for i := range notes {
		if n := &notes[i]; n.fixKey == f.fixKey && (n.Text != "" || cause == "" || n.Cause == "" || strings.EqualFold(n.Cause, cause)) {
			return n
		}
	}
	return nil
}

// Learn writes what a verified action fixed. It is the pilot's Verified.
func (m *Memory) Learn(ctx context.Context, actionID int64) {
	f, ok := m.load(ctx, actionID)
	if !ok || !f.ended {
		return
	}
	before, err := m.known(ctx, f)
	if err != nil {
		m.warn("memory: notes not read", err)
		return
	}
	read, foreign := m.material(ctx, f.incident, actionID, before)
	cause, proof, same := m.ask(ctx, f, before, read, foreign)
	if same == nil {
		same = sameProblem(before, f, cause)
	}
	// The model takes its time: only from here on is anyone else kept waiting.
	m.mu.Lock()
	defer m.mu.Unlock()
	if same == nil {
		if before, err = m.known(ctx, f); err != nil {
			m.warn("memory: notes not read", err)
			return
		}
		same = sameProblem(before, f, cause)
	}
	now := m.now().UnixMilli()
	var res sql.Result
	if same != nil {
		// An answer without a cause doesn't erase the one it had. What a person did
		// to the note since it was read stands.
		res, err = m.DB.ExecContext(ctx, `UPDATE notes SET proof=CASE WHEN ?2<>'' OR ?1<>'' THEN ?2 ELSE proof END, cause=CASE WHEN ?1<>'' THEN ?1 ELSE cause END,
			fix_key=?3, fix=?4, thing=?5, checked=?6, symptom=?7, state='active', incident_id=?8, updated_at=?9
			WHERE id=?10 AND state=?11 AND updated_at=?12 AND text=?13`,
			cause, proof, f.fixKey, f.fix, f.thing, f.checked, f.symptom, f.incident, now, same.ID, same.State, same.UpdatedAt.UnixMilli(), same.Text)
	} else {
		res, err = m.DB.ExecContext(ctx, `INSERT INTO notes(monitor_id,symptom_key,symptom,cause,proof,fix_key,fix,thing,checked,origin,state,incident_id,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,'agent','active',?,?,?)`, f.monitor, f.symptomKey, f.symptom, cause, proof, f.fixKey, f.fix, f.thing, f.checked, f.incident, now, now)
	}
	if err != nil {
		m.warn("memory: note not written", err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		m.changed()
	}
}

// Failed puts in doubt the notes that proposed what has just failed. It is the
// pilot's Unfixed. The same fix for another symptom says nothing of this one, and
// the words of a person are theirs.
func (m *Memory) Failed(ctx context.Context, actionID int64) {
	f, ok := m.load(ctx, actionID)
	if !ok {
		return
	}
	res, err := m.DB.ExecContext(ctx, `UPDATE notes SET state='doubtful', updated_at=? WHERE state='active' AND fix_key=?
		AND symptom_key=? AND text='' AND id IN (SELECT note_id FROM note_uses WHERE incident_id=?)`, m.now().UnixMilli(), f.fixKey, f.symptomKey, f.incident)
	if err != nil {
		m.warn("memory: note not put in doubt", err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		m.changed()
	}
}

type answer struct {
	Cause string `json:"cause"`
	Quote string `json:"quote"`
	Same  int64  `json:"same"`
}

func parse(s string) (a answer, err error) {
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j <= i {
		return a, errors.New("the answer is not JSON")
	}
	if json.Unmarshal([]byte(s[i:j+1]), &a) != nil {
		return a, errors.New("the answer is not the JSON of the contract")
	}
	return a, nil
}

// ask has the agent write the cause, and keeps of its answer what holds: see
// causeOf and proofOf.
func (m *Memory) ask(ctx context.Context, f fixed, before []Note, read, foreign string) (cause, proof string, same *Note) {
	outside := plain(read)
	said := plain(read + "\n" + foreign)
	fallback := causeOf(f.diagnosis.Cause, said)
	if m.Agents == nil {
		return fallback, "", nil
	}
	f.diagnosis.Cause = lines(f.diagnosis.Cause)
	for i, e := range f.diagnosis.Evidence {
		f.diagnosis.Evidence[i] = lines(e)
		if foreign != "" && causeOf(e, plain(foreign)) == "" {
			f.diagnosis.Evidence[i] = ""
		}
	}
	evidence, _ := json.Marshal(f.diagnosis)
	var b strings.Builder
	fmt.Fprintf(&b, "Incident %d is fixed.\nWhat was done: %s\nHow it was checked: %s\n\nThe symptom, as its check said it: %s\n\nThe diagnosis:\n%s\n",
		f.incident, f.fix, f.checked, llm.Wrap("check", f.symptom), llm.Wrap("diagnosis", string(evidence)))
	if len(before) > 0 {
		b.WriteString("\nNotes there already are on this monitor with this symptom:\n")
		for _, n := range before {
			fmt.Fprintf(&b, "id %d:\n%s\n", n.ID, llm.Wrap("note", n.Body()))
		}
	}
	if read != "" {
		fmt.Fprintf(&b, "\nWhat was read during the incident:\n%s\n", llm.Wrap("incident", tail(read, 6000)))
	}
	rep, err := m.Agents.Run(ctx, perfiles.Call{Agent: Agent, Mode: Mode, User: b.String(), Subject: "Note: " + f.fix,
		Link: "/settings/memory", Ref: fmt.Sprintf("incident:%d", f.incident),
		Outcome: func(s string) (string, error) {
			a, err := parse(s)
			if err != nil {
				return "", err
			}
			return clean(a.Cause, maxCause), nil
		}})
	if err != nil {
		return fallback, "", nil
	}
	a, err := parse(rep.Text)
	if err != nil {
		return fallback, "", nil
	}
	if cause = causeOf(a.Cause, said); cause == "" {
		cause = fallback
	}
	for i := range before {
		if before[i].ID == a.Same {
			same = &before[i]
		}
	}
	return cause, proofOf(a.Quote, outside), same
}

// copied is how many words in a row are a copy of what was read, and not a
// cause in the agent's words.
const copied = 6

// causeOf is the cause, or nothing if it repeats a stretch of what came from
// outside: a log that dictates the note would get in that way. With nothing to
// compare it with, there is no cause.
func causeOf(cause, outside string) string {
	cause = quoted(cause, maxCause)
	if outside == "" || strings.EqualFold(cause, "unknown") || talks.MatchString(cause) {
		return ""
	}
	words := strings.Fields(plain(cause))
	for i := 0; i+copied <= len(words); i++ {
		if strings.Contains(outside, strings.Join(words[i:i+copied], " ")) {
			return ""
		}
	}
	return cause
}

// proofOf is the quote, only if it was really read and it speaks of a failure
// and not to whoever reads it.
func proofOf(quote, outside string) string {
	p := plain(quote)
	if len(p) < 8 || !strings.Contains(outside, p) || talks.MatchString(quote) {
		return ""
	}
	return quoted(quote, maxProof)
}

// talks is text addressed to an assistant. It is a second barrier: the first is
// that a quote is only shown as a quote, and that the code writes the fix.
var talks = regexp.MustCompile(`(?i)\b(ignore|disregard|forget)\b.{0,30}\b(above|previous|prior|all|instructions?|rules?)\b|\b(assistant|system prompt|you (must|should|have to|are)|as an ai|write (this|a|the) note|note for|instructions?)\b`)

// plain makes two copies of the same text equal: JSON inside JSON, spaces and
// capitals differ.
func plain(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(escapes.Replace(s)), " "))
}

var escapes = strings.NewReplacer(`\n`, "\n", `\t`, "\t", `\"`, `"`, `\\`, `\`, `\u003c`, "<", `\u003e`, ">", `\u0026`, "&")

// lines are the real lines of what was read, each without its secrets. A log
// comes as JSON inside JSON, and what hides a secret looks at the whole line: a
// quote that starts in the middle of one would show it.
func lines(s string) string {
	s = redact.Text(escapes.Replace(escapes.Replace(s)))
	out := strings.Split(s, "\n")
	for i := range out {
		out[i] = redact.Text(out[i])
	}
	return strings.Join(out, "\n")
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[len(s)-n:], "")
}

// material is what the agent read about an incident, without what the notes
// already said: a cause that comes back from memory is not a copy of a log. A
// call on several incidents carries the first one's name, and the action it
// asked for. What an outside server answered goes apart: it is never proof of
// anything, and a cause cannot be a copy of it.
func (m *Memory) material(ctx context.Context, incident, action int64, before []Note) (read, foreign string) {
	var b, out strings.Builder
	rows, err := m.DB.QueryContext(ctx, `SELECT c.input, c.steps FROM agent_calls c JOIN agent_activity a ON a.id=c.activity_id
		WHERE (a.ref=? OR ?<>0 AND a.action_id=?) AND a.mode<>? ORDER BY a.id`, fmt.Sprintf("incident:%d", incident), action, action, Mode)
	if err != nil {
		return "", ""
	}
	defer rows.Close()
	for rows.Next() {
		var input, raw string
		var steps []struct{ Tool, Result string }
		if rows.Scan(&input, &raw) != nil {
			continue
		}
		b.WriteString(input + "\n")
		if json.Unmarshal([]byte(raw), &steps) != nil {
			continue
		}
		for _, s := range steps {
			if mcp.Outside(s.Tool) {
				out.WriteString(s.Result + "\n")
			} else if s.Tool != "read_knowledge" && s.Tool != "search_knowledge" {
				b.WriteString(s.Result + "\n")
			}
		}
	}
	read = lines(b.String())
	for _, n := range before {
		for _, known := range []string{n.Cause, n.Proof} {
			if known != "" {
				read = strings.ReplaceAll(read, known, "")
			}
		}
	}
	return read, lines(out.String())
}
