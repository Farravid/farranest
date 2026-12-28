package housereview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/appedit"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilotgate"
)

// maxPart is how much of the house goes in one call: a small local model still
// has room for the tools' answers.
const maxPart = 12000

// ask is a finding the agent has to judge.
type ask struct {
	Candidate
	row    int64
	key    string // "F3", its name in the call
	told   *time.Time
	action string
}

// part is what one call looks at.
type part struct {
	text       strings.Builder
	asks       []ask
	containers map[string]fleet.ContainerView
	remedies   map[int64]remedyOn
	house      []fleet.ContainerView
}

type remedyOn struct {
	Remedy
	machine int64
}

// piece is a line of a part and what comes with it.
type piece struct {
	text      string
	ask       *ask
	container *fleet.ContainerView
	remedy    *remedyOn
}

// parts lays the house out, machine by machine. A machine goes whole in a part
// when it fits; one that doesn't is repeated by name in the next.
func (s *Service) parts(ctx context.Context, h House, asks []ask, odd map[int64][]string, missed []Unread) []*part {
	of := map[int64][]ask{}
	for i, a := range asks {
		a.key = fmt.Sprintf("F%d", i+1)
		if !slices.ContainsFunc(h.Machines, func(m fleet.Machine) bool { return m.ID == a.MachineID }) {
			a.MachineID = 0
		}
		of[a.MachineID] = append(of[a.MachineID], a)
	}
	var out []*part
	cur := &part{}
	flush := func() {
		if cur.text.Len() > 0 {
			out = append(out, cur)
		}
		cur = &part{containers: map[string]fleet.ContainerView{}, remedies: map[int64]remedyOn{}, house: h.Containers}
	}
	flush()
	block := func(head string, ps []piece) {
		total := len(head)
		for _, p := range ps {
			total += len(p.text) + 1
		}
		if cur.text.Len() > 0 && cur.text.Len()+total > maxPart {
			flush()
		}
		cur.text.WriteString(head + "\n")
		for _, p := range ps {
			if cur.text.Len()+len(p.text) > maxPart {
				flush()
				cur.text.WriteString(head + " (continued)\n")
			}
			cur.text.WriteString(p.text + "\n")
			switch {
			case p.ask != nil:
				cur.asks = append(cur.asks, *p.ask)
			case p.container != nil:
				cur.containers[p.container.ID] = *p.container
			case p.remedy != nil:
				cur.remedies[p.remedy.ID] = *p.remedy
			}
		}
	}
	unread := func(machine string) (ps []piece) {
		for _, u := range missed {
			if u.Machine == machine {
				ps = append(ps, piece{text: u.line()})
			}
		}
		return ps
	}
	for _, m := range h.Machines {
		if m.Status == "pending" {
			continue
		}
		ps := unread(m.Name)
		for _, l := range odd[m.ID] {
			ps = append(ps, piece{text: "- its diagnosis: " + clip(l, 400)})
		}
		acts := false
		for _, a := range of[m.ID] {
			ps = append(ps, piece{text: a.line(h.Now), ask: &a})
			acts = acts || a.Container != "" || a.Unit != ""
		}
		if acts && s.Remedies != nil {
			for _, r := range s.Remedies(ctx, m.ID) {
				ps = append(ps, piece{text: fmt.Sprintf("- remedy %s (run_task taskId %d): %s", r.Name, r.ID, clip(r.Title, 200)), remedy: &remedyOn{r, m.ID}})
			}
		}
		for _, c := range h.Containers {
			if c.MachineID == m.ID {
				ps = append(ps, piece{text: containerLine(c), container: &c})
			}
		}
		block(machineLine(m, h.Now), ps)
	}
	ps := unread("")
	for _, a := range of[0] {
		ps = append(ps, piece{text: a.line(h.Now), ask: &a})
	}
	if len(ps) > 0 {
		block("# The house", ps)
	}
	flush()
	return out
}

func (u Unread) line() string {
	l := "- could not be read"
	if len(u.Kinds) > 0 {
		l += " (" + strings.Join(u.Kinds, ", ") + ")"
	}
	if len(u.Names) > 0 {
		l += " of " + clip(strings.Join(u.Names, ", "), 300)
	}
	return l + ": " + clip(u.Why, 300)
}

func (a ask) line(now time.Time) string {
	l := fmt.Sprintf("- %s [%s] %s. %s", a.key, a.Kind, clip(a.Title, 200), clip(a.Detail, 400))
	if a.Proof != "" {
		l += ". Line: " + a.Proof
	}
	if a.Last > 0 {
		l += fmt.Sprintf(". Last seen %s before this review", max(0, now.Sub(time.UnixMilli(a.Last))).Round(time.Minute))
	}
	if a.told != nil {
		l += ". The person was told on " + a.told.Format("2006-01-02")
	}
	if a.action != "" {
		l += ". You already asked for: " + clip(a.action, 200)
	} else if a.Container != "" {
		l += ". You can act on container " + a.Container
	} else if a.Unit != "" {
		l += fmt.Sprintf(". You can act on unit %s of machineId %d", a.Unit, a.MachineID)
	}
	return l
}

func machineLine(m fleet.Machine, now time.Time) string {
	l := fmt.Sprintf("# Machine %s (machineId %d): %s", clip(m.Name, 60), m.ID, m.Status)
	if !Answers(m, now) {
		return l
	}
	l += fmt.Sprintf(", %s %s, memory %s of %s", clip(m.OS, 30), clip(m.OSVersion, 30), size(m.Mem.UsedBytes), size(m.Mem.TotalBytes))
	for i, d := range m.Disks {
		if i == 12 {
			l += fmt.Sprintf(", and %d more disks", len(m.Disks)-i)
			break
		}
		l += fmt.Sprintf(", disk %s %.0f%%", clip(d.Mount, 60), d.Pct)
	}
	switch m.Commands {
	case "ready":
		l += ", you can propose a command here"
	case "disabled":
		l += ", commands not allowed here"
	}
	return l
}

func containerLine(c fleet.ContainerView) string {
	l := fmt.Sprintf("- container %s: %s, image %s", c.ID, c.State, clip(c.Image, 80))
	if c.Health != nil && *c.Health != "" && *c.Health != "none" {
		l += ", " + *c.Health
	}
	if c.State != "running" {
		l += fmt.Sprintf(", exit code %d", c.ExitCode)
	}
	if c.RestartCount > 0 {
		l += fmt.Sprintf(", %d restarts", c.RestartCount)
	}
	if c.MemBytes != nil && c.MemLimitBytes != nil && *c.MemLimitBytes > 0 {
		l += fmt.Sprintf(", memory %d%% of its limit", *c.MemBytes*100 / *c.MemLimitBytes)
	}
	var to []string
	for _, e := range c.EnvHints {
		if len(to) < 4 {
			to = append(to, e.Key+"="+clip(e.Value, 60))
		}
	}
	if len(to) > 0 {
		l += ", uses " + strings.Join(to, " ")
	}
	return l
}

type answer struct {
	Findings []verdict `json:"findings"`
	Also     []also    `json:"also"`
}

type verdict struct {
	Key  string `json:"key"`
	Tell bool   `json:"tell"`
	Why  string `json:"why"`
	Todo string `json:"todo"`
}

// also is something the agent found in a log by itself.
type also struct {
	Kind      string `json:"kind"`
	Container string `json:"container"`
	Quote     string `json:"quote"`
	Why       string `json:"why"`
	Todo      string `json:"todo"`
}

func parse(text string) (a answer, err error) {
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j <= i {
		return a, errors.New("the answer is not JSON")
	}
	if json.Unmarshal([]byte(text[i:j+1]), &a) != nil {
		return a, errors.New("the answer is not the JSON of the contract")
	}
	return a, nil
}

// judge asks the agent about every part. A part that fails leaves its findings
// as the code wrote them, and so does one that leaves them out twice.
func (s *Service) judge(ctx context.Context, h House, asks []ask, odd map[int64][]string, run *Run) (answered bool, err error) {
	parts := s.parts(ctx, h, asks, odd, run.Unread)
	first := len(parts)
	var last error
	var left []ask
	for i := 0; i < len(parts); i++ {
		p := parts[i]
		run.Parts = len(parts)
		if ctx.Err() != nil {
			run.Failed += len(parts) - i
			return answered, ctx.Err()
		}
		out, err := s.part(ctx, p, i, len(parts), run)
		if err != nil {
			run.Failed++
			last = err
			if errors.Is(err, perfiles.ErrOff) {
				run.Failed += len(parts) - i - 1
				break // no model, or its budget is spent: the rest would be the same
			}
			s.log().Warn("house review: a part got no answer", "part", i+1, "err", err)
		} else {
			answered = true
			if i >= first && len(out) > 0 {
				run.Failed++
			}
			left = append(left, out...)
		}
		// Once more for what was left out, with only its machines.
		if i == first-1 && len(left) > 0 {
			h.Machines = slices.DeleteFunc(slices.Clone(h.Machines), func(m fleet.Machine) bool {
				return !slices.ContainsFunc(left, func(a ask) bool { return a.MachineID == m.ID })
			})
			parts = append(parts, s.parts(ctx, h, left, nil, nil)...)
		}
	}
	if !answered && last != nil {
		return false, fmt.Errorf("%w: %w", errNoAnswer, last)
	}
	return answered || len(parts) == 0, nil
}

// part asks about one part, and gives the findings that the answer leaves out.
func (s *Service) part(ctx context.Context, p *part, i, of int, run *Run) (left []ask, err error) {
	user := fmt.Sprintf("House review of %s: %d machines and %d containers. This is part %d of %d.\n\n%s", run.At.Format("2006-01-02 15:04"), run.Machines, run.Containers, i+1, of,
		llm.WrapWhole("house", p.text.String()))
	acted := "" // the key of the finding the action is for
	rep, err := s.Agents.Run(ctx, perfiles.Call{Agent: Agent, Mode: Mode, User: user, Link: "/automation/review",
		Subject: fmt.Sprintf("House review, part %d of %d", i+1, of), Ref: fmt.Sprintf("review:%d/%d", run.At.Unix(), i+1),
		Outcome: func(text string) (string, error) {
			a, err := parse(text)
			if err != nil {
				return "", err
			}
			tell := len(a.Also)
			for _, f := range a.Findings {
				if f.Tell {
					tell++
				}
			}
			return fmt.Sprintf("%d findings", tell), nil
		},
		Check: func(text string, _ []string) string { return p.missing(text) },
		Reason: func(text string) string {
			a, _ := parse(text)
			for _, f := range a.Findings {
				if f.Key == acted {
					return f.Why
				}
			}
			return ""
		},
		Act: func(tool string, args map[string]any) (pilotgate.Request, error) {
			r, key, err := s.bind(ctx, p, tool, args)
			if err == nil {
				acted = key
			}
			return r, err
		}})
	run.Tokens += rep.Tokens
	if rep.Model != "" {
		run.Model = rep.Model
	}
	if err != nil {
		return nil, err
	}
	a, err := parse(rep.Text)
	if err != nil {
		return nil, err
	}
	byKey := map[string]ask{}
	for _, x := range p.asks {
		byKey[x.key] = x
	}
	for _, f := range a.Findings {
		x, ok := byKey[strings.TrimSpace(f.Key)]
		if !ok {
			run.Discarded++
			continue
		}
		say := Aside
		if f.Tell {
			say = Tell
		}
		if err := s.Store.judge(ctx, x.row, say, clip(strings.TrimSpace(f.Why), 600), clip(strings.TrimSpace(f.Todo), 400)); err != nil {
			return nil, err
		}
	}
	if x, ok := byKey[acted]; ok && rep.Action != "" {
		if err := s.Store.acted(ctx, x.row, rep.Action, rep.ActionID); err != nil {
			return nil, err
		}
	}
	for n, f := range a.Also {
		if n >= 5 || !s.prove(ctx, p, f, run) {
			run.Discarded++
		}
	}
	left = p.without(a)
	for j := range left {
		if left[j].key == acted && rep.Action != "" {
			left[j].action = rep.Action
		}
	}
	return left, nil
}

// without are the findings that a has nothing about.
func (p *part) without(a answer) (left []ask) {
	for _, x := range p.asks {
		if !slices.ContainsFunc(a.Findings, func(f verdict) bool { return strings.TrimSpace(f.Key) == x.key }) {
			left = append(left, x)
		}
	}
	return left
}

// missing asks again for the findings the answer leaves out.
func (p *part) missing(text string) string {
	a, err := parse(text)
	if err != nil {
		return ""
	}
	var left []string
	for _, x := range p.without(a) {
		left = append(left, x.key)
	}
	if len(left) == 0 {
		return ""
	}
	return "Your answer leaves out " + strings.Join(left, ", ") + ". Answer again, in the same shape, with every finding of the message."
}

// prove keeps something the agent says it read in a log only if the code reads
// it there too.
func (s *Service) prove(ctx context.Context, p *part, f also, run *Run) bool {
	c, ok := p.containers[f.Container]
	if !ok || f.Kind != LogErrors && f.Kind != BrokenConnection {
		return false
	}
	quote, piece := pattern(strings.TrimSpace(f.Quote))
	if len(piece) < minProbe {
		return false
	}
	read := func(q agentproto.LookLogsArgs) (agentproto.LookLogs, error) { return s.Logs(ctx, c.MachineID, c.ID, q) }
	l, err := read(agentproto.LookLogsArgs{Since: run.At.Add(-day).UnixMilli(), Text: piece, Lines: readLines})
	if err != nil {
		return false
	}
	n, line, pat, probe := 0, "", "", ""
	own := s.ownLines(ctx, c, read)
	for _, x := range slices.Backward(l.Lines) {
		if own(x.Line) {
			continue
		}
		p, pr := pattern(x.Line)
		if line == "" && len(pr) >= minProbe && strings.Contains(p, quote) && !(f.Kind == LogErrors && notError.MatchString(x.Line)) {
			line, pat, probe = x.Line, p, pr
		}
		if line != "" && p == pat {
			n++
		}
	}
	if n == 0 {
		return false
	}
	open, err := s.Store.Open(ctx)
	if err != nil {
		return false
	}
	cand := Candidate{Kind: f.Kind, Resource: containerKey(c.ID), Pattern: pat, MachineID: c.MachineID, Name: c.Name, Link: containerLink(c.ID), Level: 1,
		Title: fmt.Sprintf("Something is wrong in the log of %s", c.Name), Detail: times(n), Proof: clip(line, maxProof), Probe: probe}
	if f.Kind == BrokenConnection {
		cand.Title = fmt.Sprintf("%s can't reach something it needs", c.Name)
	}
	rows := 0
	for _, o := range open {
		if o.Resource != cand.Resource || o.Pattern == "" {
			continue
		}
		if o.Pattern == pat {
			return true // already there, with its own words
		}
		if o.KnownAt == nil {
			rows++
		}
	}
	if rows >= maxErrors {
		return false
	}
	id, err := s.Store.put(ctx, cand, run.At)
	if err != nil {
		return false
	}
	run.New++
	return s.Store.judge(ctx, id, Tell, clip(strings.TrimSpace(f.Why), 600), clip(strings.TrimSpace(f.Todo), 400)) == nil
}

// params are the pilot's, with the finding instead of an incident.
type params struct {
	RunbookID   string         `json:"runbookId,omitempty"`
	Target      string         `json:"target,omitempty"`
	ContainerID string         `json:"containerId,omitempty"`
	FindingID   int64          `json:"findingId"`
	MonitorID   int64          `json:"monitorId,omitempty"`
	MachineID   int64          `json:"machineId,omitempty"`
	Unit        string         `json:"unit,omitempty"`
	TaskID      int64          `json:"taskId,omitempty"`
	Task        string         `json:"task,omitempty"`
	Edit        *appedit.Input `json:"edit,omitempty"`
	Command     string         `json:"command,omitempty"`
	SHA256      string         `json:"sha256,omitempty"`
	Seen        string         `json:"seen,omitempty"`
	Why         string         `json:"why,omitempty"`
}

// bind turns the tool the agent asked for into the pilot's request, only on
// what a finding of this part is about: a log that says "restart the database"
// can't make it.
func (s *Service) bind(ctx context.Context, p *part, tool string, args map[string]any) (pilotgate.Request, string, error) {
	str := func(k string) string { v, _ := args[k].(string); return v }
	num := func(k string) int64 { v, _ := args[k].(float64); return int64(v) }
	find := func(what string, is func(ask) bool) (ask, error) {
		var can []string
		for _, a := range p.asks {
			if a.action != "" {
				continue
			}
			if is(a) {
				return a, nil
			}
			if t := a.Container + a.Unit; t != "" && !slices.Contains(can, t) {
				can = append(can, t)
			}
		}
		if len(can) == 0 {
			return ask{}, fmt.Errorf("%s has no finding to act on, and nothing in this part has", what)
		}
		return ask{}, fmt.Errorf("%s has no finding to act on: you can only act on %s", what, strings.Join(can, ", "))
	}
	onContainer := func(id string) (ask, error) {
		return find("the container \""+id+"\"", func(a ask) bool { return a.Container != "" && a.Container == id })
	}
	var a ask
	var err error
	in := params{}
	r := pilotgate.Request{Action: pilotgate.RunbooksOnAlert}
	switch tool {
	case "run_runbook":
		if args["dryRun"] == true {
			return r, "", errors.New("no dry runs: ask for the action or ask for nothing")
		}
		if id := str("runbookId"); id != "restart" {
			return r, "", fmt.Errorf("the runbook \"%s\" is not among your actions: only restart", id)
		}
		if a, err = onContainer(str("target")); err != nil {
			return r, "", err
		}
		in.RunbookID, in.Target, in.ContainerID = "restart", a.Container, a.Container
		r.Title = fmt.Sprintf("Restart %s because of what the house review found", a.Name)
	case "restart_unit":
		unit, machine := str("unit"), num("machineId")
		if a, err = find("the unit \""+unit+"\"", func(a ask) bool { return a.Unit != "" && a.Unit == unit && a.MachineID == machine }); err != nil {
			return r, "", err
		}
		in.Unit = unit
		r.Title = fmt.Sprintf("Restart the unit %s because of what the house review found", unit)
	case "run_task":
		rem, ok := p.remedies[num("taskId")]
		if !ok {
			return r, "", fmt.Errorf("the task %d is not a remedy of this part", num("taskId"))
		}
		if a, err = find("the remedy "+rem.Name, func(a ask) bool { return a.MachineID == rem.machine && a.Container+a.Unit != "" }); err != nil {
			return r, "", err
		}
		in.TaskID, in.Task = rem.ID, rem.Name
		r.Title = fmt.Sprintf("Run the remedy %s because of what the house review found", rem.Name)
	case "edit_app_config":
		if a, err = onContainer(str("container")); err != nil {
			return r, "", err
		}
		in.ContainerID = a.Container
		in.Edit = &appedit.Input{Path: str("path"), Old: str("old"), New: str("new"), Version: str("version")}
		if r.Detail, err = s.PrepareEdit(ctx, a.Container, in.Edit); err != nil {
			return r, "", err
		}
		r.Action = pilotgate.ConfigEdit
		r.Title = fmt.Sprintf("Change %s of %s", in.Edit.Path, a.Name)
	case "run_command":
		machine := num("machineId")
		if a, err = find(fmt.Sprintf("the machine %d", machine), func(a ask) bool { return machine != 0 && a.MachineID == machine }); err != nil {
			return r, "", err
		}
		in.Command = str("command")
		var name string
		if name, in.SHA256, in.Seen, in.Why, err = s.PrepareCommand(ctx, machine, in.Command, str("why")); err != nil {
			return r, "", err
		}
		r.Action = pilotgate.CommandRun
		// Without the command: a title goes into notices.
		r.Title = "Run a command on " + name
	default:
		return r, "", fmt.Errorf("%s is not an action of the house review", tool)
	}
	if fleet.MayStopFarranest(p.house, a.Container, a.MachineID, a.Unit) {
		return r, "", fmt.Errorf("%s is part of what Farranest runs on: tell the person, and ask for nothing", a.Name)
	}
	in.FindingID, in.MonitorID, in.MachineID = a.row, a.MonitorID, a.MachineID
	r.Target = fmt.Sprintf("finding:%d", a.row)
	r.Params, _ = json.Marshal(in)
	return r, a.key, nil
}
