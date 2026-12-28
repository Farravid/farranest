package demo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/farravid/farranest/internal/chat"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/llm"
)

// ChatProvider is the demo's scripted model: it picks tools by keywords in
// the person's last message and then summarises the real results Farranest gave
// back, streaming word by word like a local model would.
type ChatProvider struct{}

var callSeq atomic.Int64

type chatResult struct {
	name string
	text string
	data any
}

// ProbeAI answers the demo's discovery for an Ollama port.
func ProbeAI(_ context.Context, base string) ([]string, error) {
	if strings.Contains(base, ":11434") {
		return []string{"nomic-embed-text:latest", "llama3.2:3b", "qwen2.5:14b"}, nil
	}
	return nil, errors.New("connection refused")
}

func (ChatProvider) Stream(ctx context.Context, r llm.Request, onText func(string)) (llm.Msg, error) {
	q, results := lastTurn(r.Messages)
	avail := map[string]bool{}
	for _, t := range r.Tools {
		avail[t.Name] = true
	}
	text, calls := chatPlan(q, results, avail, r.Tools == nil)
	if avail["ping_farranest"] { // Settings → AI, "Test"
		text, calls = "Test.", []llm.ToolCall{newCall("ping_farranest", map[string]any{})}
	}
	words := strings.SplitAfter(text, " ")
	for i, w := range words {
		if onText != nil {
			onText(w)
		}
		if i < len(words)-1 {
			select {
			case <-ctx.Done():
				return llm.Msg{Role: "assistant", Text: strings.Join(words[:i+1], "")}, ctx.Err()
			case <-time.After(time.Duration(20+(i*7)%20) * time.Millisecond):
			}
		}
	}
	if goesOver(q) && len(calls) > 0 {
		select {
		case <-ctx.Done():
			return llm.Msg{Role: "assistant", Text: text}, ctx.Err()
		case <-time.After(reviewStep):
		}
	}
	return llm.Msg{Role: "assistant", Text: text, Calls: calls}, nil
}

// reviewStep is what a slow model takes to think each step of the long answer.
const reviewStep = 15 * time.Second

// goesOver: the question that shows a long answer, to leave it working and come back.
func goesOver(question string) bool { return hasAny(normQ(question), "go over", "repasa") }

var reviewTools = []struct{ tool, text string }{
	{"uptime_summary", "I'll go over it step by step, starting with the monitors…"},
	{"list_machines", "Now the machines…"},
	{"list_containers", "Now what runs on them…"},
	{"list_updates", "Now the pending updates…"},
	{"list_incidents", "And last, the open incidents…"},
}

func lastTurn(msgs []llm.Msg) (string, []chatResult) {
	start := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" && msgs[i].Text != chat.GoOn {
			start = i
			break
		}
	}
	if start < 0 {
		return "", nil
	}
	var out []chatResult
	for _, m := range msgs[start+1:] {
		if m.Role != "tool" {
			continue
		}
		body := m.Text
		if i := strings.Index(body, ">>>\n"); strings.HasPrefix(body, "<<<untrusted_data") && i >= 0 {
			body = strings.TrimSuffix(body[i+4:], "\n<<<end>>>")
		}
		var v any
		json.NewDecoder(strings.NewReader(body)).Decode(&v) // a cut list ends with a note
		out = append(out, chatResult{name: m.Name, text: body, data: v})
	}
	q := msgs[start].Text
	if _, wrote, ok := strings.Cut(q, chat.Wrote); ok {
		q = wrote
	}
	return q, out
}

func normQ(s string) string {
	s = strings.ToLower(s)
	return strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u").Replace(s) // spanish:ok folds Spanish accents
}

func hasAny(s string, words ...string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

func newCall(name string, args map[string]any) llm.ToolCall {
	b, _ := json.Marshal(args)
	return llm.ToolCall{ID: fmt.Sprintf("demo_%d", callSeq.Add(1)), Name: name, Args: b}
}

func findResult(rs []chatResult, name string) *chatResult {
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i].name == name {
			return &rs[i]
		}
	}
	return nil
}

// spanishQ: a question in Spanish. The scripted model answers in the
// language it is asked in, as a real one does: it writes English and
// translates each line with the l10n catalog.
var spanishQ = regexp.MustCompile(`(?i)[áéíóúñ¿¡]|\b(qu[eé]|c[oó]mo|est[aá]n?|mis|hay|reinicia|dime|cu[aá]les|tengo|del?|las?|los)\b`) // spanish:ok detects a Spanish question

// teller translates the scripted answers into the question's language.
type teller func(string) string

func tellerFor(question string) teller {
	if spanishQ.MatchString(question) {
		return func(s string) string { return l10n.Translate(l10n.ES, s) }
	}
	return func(s string) string { return s }
}

// lines translates each line on its own: l10n translates whole messages.
func (tr teller) lines(ls ...string) string {
	for i, l := range ls {
		ls[i] = tr(l)
	}
	return strings.Join(ls, "\n")
}

// plan decides the next step of the scripted conversation. The keywords
// cover both languages the web speaks.
func chatPlan(question string, rs []chatResult, avail map[string]bool, last bool) (string, []llm.ToolCall) {
	q := normQ(question)
	tr := tellerFor(question)
	need := func(names ...string) bool {
		for _, n := range names {
			if !avail[n] {
				return false
			}
		}
		return true
	}
	switch {
	case goesOver(q):
		for _, step := range reviewTools {
			if !last && avail[step.tool] && findResult(rs, step.tool) == nil {
				return tr(step.text), []llm.ToolCall{newCall(step.tool, map[string]any{})}
			}
		}
		return statusAnswer(tr, findResult(rs, "uptime_summary"), nil) + "\n\n" + machinesAnswer(tr, findResult(rs, "list_machines")) +
			"\n\n" + incidentsAnswer(tr, findResult(rs, "list_incidents")), nil

	case hasAny(q, "look up", "on the web", "internet", "busca en"):
		if r := findResult(rs, outsideSearch); r != nil || last {
			return searchAnswer(tr, r), nil
		}
		if !need(outsideSearch) {
			return tr("I have no tool to search the web. An administrator can add one in Settings › AI."), nil
		}
		return tr("Searching the web…"), []llm.ToolCall{newCall(outsideSearch, map[string]any{"query": searchQuery(question)})}

	case hasAny(q, "command", "comando"):
		if r := findResult(rs, "run_command"); r != nil || last {
			return commandAnswer(tr, r), nil
		}
		if r := findResult(rs, "list_machines"); r != nil {
			if !need("run_command") {
				return tr("Only an administrator can have me run commands."), nil
			}
			for _, m := range jitems(r.data) {
				if id, ok := jnum(m, "id"); ok && jstr(m, "name") == "atlas" {
					return tr("The journal of atlas takes 1.8 GB. This command leaves the last 200 MB, but it needs you to approve it:"),
						[]llm.ToolCall{newCall("run_command", map[string]any{"machineId": int64(id), "command": "journalctl --vacuum-size=200M",
							"why": tr("To free disk space: it deletes the oldest journal files and keeps the last 200 MB.")})}
				}
			}
			return tr("I couldn't find the machine."), nil
		}
		return tr("Looking at your machines…"), []llm.ToolCall{newCall("list_machines", map[string]any{})}

	case hasAny(q, "maintenance", "mantenimiento", "silenc", "mute"): // spanish:ok keywords of a Spanish question
		if r := findResult(rs, "open_maintenance"); r != nil || last {
			return maintenanceAnswer(tr, r), nil
		}
		if r := findResult(rs, "list_services"); r != nil {
			id, name := matchMonitor(q, r.data)
			if id == 0 {
				return tr("Which service do you want to silence? Tell me its name as it appears in Overview."), nil
			}
			if !need("open_maintenance") {
				return tr("Your user doesn't let me open maintenance windows. Ask whoever runs Farranest."), nil
			}
			return tr(fmt.Sprintf("Silencing the alerts of %s for an hour…", name)),
				[]llm.ToolCall{newCall("open_maintenance", map[string]any{"monitorIds": []int64{id}, "minutes": 60})}
		}
		return tr("Looking for that service…"), []llm.ToolCall{newCall("list_services", map[string]any{})}

	case hasAny(q, "reinici", "restart", "rearranca"):
		if r := findResult(rs, "restart_container"); r != nil || last {
			return restartAnswer(tr, r), nil
		}
		if r := findResult(rs, "list_containers"); r != nil {
			id, name := matchContainer(q, r.data)
			if id == "" {
				return tr("I can't find that container. Tell me its name as it appears in Machines (for example, immich-server)."), nil
			}
			if !need("restart_container") {
				return tr("Your user doesn't let me restart containers. Ask whoever runs Farranest."), nil
			}
			return tr(fmt.Sprintf("Restarting %s. Farranest first opens a short maintenance window and then checks that it comes back healthy.", name)),
				[]llm.ToolCall{newCall("restart_container", map[string]any{"container": id})}
		}
		return tr("Looking for that container…"), []llm.ToolCall{newCall("list_containers", map[string]any{})}

	case hasAny(q, "log"):
		if r := findResult(rs, "container_logs"); r != nil || last {
			return logsAnswer(tr, r), nil
		}
		if r := findResult(rs, "list_containers"); r != nil {
			id, name := matchContainer(q, r.data)
			if id == "" {
				id, name = firstUnhealthy(r.data)
			}
			if id == "" {
				return tr("Which container's logs do you want to see? Tell me its name (for example, immich-server)."), nil
			}
			if !need("container_logs") {
				return tr("Your user doesn't let me read logs. Ask whoever runs Farranest."), nil
			}
			return tr(fmt.Sprintf("Reading the last lines of %s…", name)), []llm.ToolCall{newCall("container_logs", map[string]any{"container": id, "lines": 50})}
		}
		return tr("Looking for the container…"), []llm.ToolCall{newCall("list_containers", map[string]any{})}

	case hasAny(q, "actualiz", "version", "riesgo", "update", "risk"):
		if r := findResult(rs, "get_update"); r != nil {
			return updateAnswer(tr, r), nil
		}
		if r := findResult(rs, "list_updates"); r != nil {
			return updatesAnswer(tr, r), nil
		}
		if r := findResult(rs, "list_containers"); r != nil {
			if id, name := matchContainer(q, r.data); id != "" && !last {
				return tr(fmt.Sprintf("Looking at the details of the update for %s…", name)), []llm.ToolCall{newCall("get_update", map[string]any{"container": id})}
			}
			return tr("I can't find that container. Tell me its name as it appears in Updates."), nil
		}
		if last {
			return tr("I couldn't look at the updates."), nil
		}
		if hasAny(q, "riesgo", "explica", "seguro", "que cambia", "risk", "explain", "safe", "what changes") {
			return tr("Looking for that container…"), []llm.ToolCall{newCall("list_containers", map[string]any{})}
		}
		return tr("Checking which updates there are…"), []llm.ToolCall{newCall("list_updates", map[string]any{})}

	case hasAny(q, "maquina", "machine", "gpu", "cpu", "temperatur", "memoria", "memory", "ram", "disco", "disk", "tower", "atlas", "laptop"):
		if r := findResult(rs, "list_machines"); r != nil || last {
			return machinesAnswer(tr, r), nil
		}
		return tr("Looking at your machines…"), []llm.ToolCall{newCall("list_machines", map[string]any{})}

	case hasAny(q, "incidencia", "incident", "caido", "down", "cae", "falla", "fallo", "fail", "alerta", "alert", "problem", "roto", "broken", "error"):
		if r := findResult(rs, "list_incidents"); r != nil || last {
			return incidentsAnswer(tr, r), nil
		}
		return tr("Looking at the open incidents…"), []llm.ToolCall{newCall("list_incidents", map[string]any{})}

	case hasAny(q, "estado", "status", "servicio", "service", "como va", "como esta", "how is", "how are", "resumen", "summary", "todo bien", "all good", "funciona", "working", "hola", "hello"): // spanish:ok keywords of a Spanish question
		if s := findResult(rs, "uptime_summary"); s != nil || last {
			return statusAnswer(tr, s, findResult(rs, "list_services")), nil
		}
		return tr("Taking a look at your services…"), []llm.ToolCall{newCall("uptime_summary", map[string]any{}), newCall("list_services", map[string]any{})}
	}
	return tr.lines("I'm the Farranest assistant (demo mode). I can:",
		"- tell you how your services are doing and which incidents are open;",
		"- look at your machines (CPU, memory, temperature, GPU);",
		"- read a container's logs;",
		"- explain the risk of an update;",
		"- restart a container or silence its alerts while you work on it;",
		"- run a command on a machine, once you approve it;",
		"- propose anything bigger, which waits for your confirmation.",
		"Try \"How is everything?\" or \"Restart immich-server\"."), nil
}

func jitems(v any) []map[string]any {
	list, _ := v.([]any)
	var out []map[string]any
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func jstr(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func jnum(m map[string]any, k string) (float64, bool) {
	f, ok := m[k].(float64)
	return f, ok
}

// matchContainer finds the container named in the question (longest name first).
func matchContainer(q string, data any) (string, string) {
	list := jitems(data)
	sort.SliceStable(list, func(i, j int) bool { return len(jstr(list[i], "name")) > len(jstr(list[j], "name")) })
	for _, c := range list {
		if n := jstr(c, "name"); n != "" && strings.Contains(q, strings.ToLower(n)) {
			return jstr(c, "id"), n
		}
	}
	// "immich" → immich-server: a word that starts a name, the app before its database.
	best := map[string]any(nil)
	for _, w := range strings.FieldsFunc(q, func(r rune) bool { return !(r == '-' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
		if len(w) < 4 {
			continue
		}
		for _, c := range list {
			n := strings.ToLower(jstr(c, "name"))
			if !strings.HasPrefix(n, w) || hasAny(n, "postgres", "redis", "db", "mariadb", "mysql", "valkey", "machine-learning") {
				continue
			}
			if best == nil || len(n) < len(jstr(best, "name")) {
				best = c
			}
		}
	}
	if best != nil {
		return jstr(best, "id"), jstr(best, "name")
	}
	return "", ""
}

// matchMonitor finds the monitor of the service named in the question (longest
// name first). The list of services fits whole in a tool result; that of monitors doesn't.
func matchMonitor(q string, data any) (id int64, name string) {
	for _, m := range jitems(data) {
		if n := jstr(m, "name"); n != "" && len(n) > len(name) && strings.Contains(q, normQ(n)) {
			if f, ok := jnum(m, "monitorId"); ok {
				id, name = int64(f), n
			}
		}
	}
	return id, name
}

func maintenanceAnswer(tr teller, r *chatResult) string {
	switch {
	case r == nil:
		return tr("I didn't get to silence anything.")
	case strings.Contains(r.text, "rejected") || strings.Contains(r.text, "did not confirm"):
		return tr("All right, its alerts stay on.")
	case strings.HasPrefix(r.text, "Error"):
		return tr(fmt.Sprintf("It could not be silenced: %s", r.text))
	}
	return tr("Done: it won't alert for an hour. Tell me when you finish and I'll close the window, or undo it here.")
}

func firstUnhealthy(data any) (string, string) {
	for _, c := range jitems(data) {
		h, _ := c["health"].(string)
		if jstr(c, "state") != "running" || h == "unhealthy" {
			return jstr(c, "id"), jstr(c, "name")
		}
	}
	return "", ""
}

func commandAnswer(tr teller, r *chatResult) string {
	switch {
	case r == nil || strings.HasPrefix(r.text, "Error"):
		return tr("The command was not run.")
	case strings.Contains(r.text, "rejected") || strings.Contains(r.text, "did not confirm"):
		return tr("All right, I won't run it.")
	case strings.Contains(r.text, `"stopped"`):
		return tr("The command was stopped before it ended.")
	}
	return tr("Done: the journal gave back 1.6 GB.")
}

func restartAnswer(tr teller, r *chatResult) string {
	low := ""
	if r != nil {
		low = strings.ToLower(r.text)
	}
	switch {
	case r == nil:
		return tr("I didn't get to restart anything.")
	case strings.Contains(low, "rejected") || strings.Contains(low, "did not confirm"):
		return tr("All right, I won't restart it. If you like, I'll look at its logs first.")
	case strings.Contains(low, "expired"):
		return tr("The confirmation expired, so I did nothing.")
	case strings.Contains(low, "approval"):
		return tr("It is waiting for a person to approve it; it hasn't been done yet.")
	case strings.HasPrefix(r.text, "Error"):
		return tr(fmt.Sprintf("It could not be restarted: %s", r.text))
	}
	if m, ok := r.data.(map[string]any); ok {
		if v, ok := m["verified"].(bool); ok && !v {
			return tr("I restarted it, but it doesn't answer healthy yet. Keep an eye on it in Machines; if it stays like this, look at its logs.")
		}
	}
	return tr("Done: I restarted it and Farranest checked that it is healthy again.")
}

func logsAnswer(tr teller, r *chatResult) string {
	if r == nil || r.data == nil {
		return tr("I couldn't read the logs.")
	}
	m, _ := r.data.(map[string]any)
	lines, _ := m["lines"].([]any)
	var bad []string
	for _, l := range lines {
		lm, _ := l.(map[string]any)
		t := jstr(lm, "line")
		if hasAny(strings.ToLower(t), "error", "warn", "fail", "fatal") {
			bad = append(bad, t)
		}
	}
	read := tr(fmt.Sprintf("I read the last %d lines of %s.", len(lines), jstr(m, "container")))
	if len(bad) == 0 {
		return read + " " + tr("There are no errors or warnings: everything looks normal.")
	}
	head := tr(fmt.Sprintf("There are %d error or warning lines; the most recent:", len(bad)))
	if len(bad) == 1 {
		head = tr("There is 1 error or warning line:")
	}
	out := read + " " + head + "\n"
	for _, b := range bad[max(len(bad)-3, 0):] {
		out += "- " + b + "\n" // log lines are data: never translated
	}
	return out + tr("If you see something odd, I can restart it.")
}

var chatStateWords = map[string]string{"available": "available", "waiting_age": "waiting for the version to mature", "awaiting_approval": "awaiting your approval",
	"scheduled": "scheduled", "skipped": "skipped", "in_progress": "in progress", "failed": "failed", "rate_limited": "registry rate-limited", "error": "error"}

func updatesAnswer(tr teller, r *chatResult) string {
	var lines []string
	for _, it := range jitems(r.data) {
		st := jstr(it, "state")
		w, ok := chatStateWords[st]
		if !ok {
			continue
		}
		w = tr(w)
		av, _ := it["available"].(map[string]any)
		if av == nil {
			lines = append(lines, fmt.Sprintf("- %s: %s (%s)", jstr(it, "name"), jstr(it, "currentTag"), w))
			continue
		}
		lines = append(lines, fmt.Sprintf("- %s: %s → %s (%s, %s)", jstr(it, "name"), jstr(it, "currentTag"), jstr(av, "tag"), jstr(av, "change"), w))
	}
	if len(lines) == 0 {
		return tr("Everything is up to date: no updates pending.")
	}
	head := tr(fmt.Sprintf("There are %d updates in sight:", len(lines)))
	if len(lines) == 1 {
		head = tr("There is 1 update in sight:")
	}
	return head + "\n" + strings.Join(lines, "\n") + "\n" + tr("Ask me about one and I'll explain its risk.")
}

var chatRiskWords = map[string]string{"low": "Low risk.", "medium": "Medium risk.", "high": "High risk."}

func updateAnswer(tr teller, r *chatResult) string {
	if r == nil || r.data == nil {
		return tr("I didn't find that update.")
	}
	m, _ := r.data.(map[string]any)
	av, _ := m["available"].(map[string]any)
	if av == nil {
		return tr(fmt.Sprintf("%s is up to date: there is no new version.", jstr(m, "name")))
	}
	out := tr(fmt.Sprintf("%s: %s → %s (%s change).", jstr(m, "name"), jstr(m, "currentTag"), jstr(av, "tag"), jstr(av, "change")))
	if a, ok := m["assessment"].(map[string]any); ok {
		if w, ok := chatRiskWords[jstr(a, "risk")]; ok {
			out += " " + tr(w)
		}
		out += " " + tr(jstr(a, "summary"))
		for _, k := range []string{"breaking", "migrations", "newEnv"} {
			if l, _ := a[k].([]any); len(l) > 0 {
				label := map[string]string{"breaking": "Breaking changes", "migrations": "Migrations", "newEnv": "New variables"}[k]
				var parts []string
				for _, e := range l {
					parts = append(parts, tr(fmt.Sprint(e)))
				}
				out += "\n- " + tr(label) + ": " + strings.Join(parts, "; ")
			}
		}
	}
	return out + "\n" + tr("(The notes come from outside: I read them as data.)")
}

var machineWords = map[string]string{"up": "on", "off": "off (normal if it switches off now and then)", "down": "not answering", "degraded": "with warnings", "pending": "waiting for its agent to connect"}

func machinesAnswer(tr teller, r *chatResult) string {
	if r == nil {
		return tr("I couldn't look at the machines.")
	}
	lines := []string{tr("This is how your machines are doing:")}
	for _, m := range jitems(r.data) {
		st := jstr(m, "status")
		word, ok := machineWords[st]
		if !ok {
			word = st
		}
		line := "- " + jstr(m, "name") + ": " + tr(word)
		if st == "off" || st == "down" || st == "pending" {
			lines = append(lines, line)
			continue
		}
		if cpu, ok := m["cpu"].(map[string]any); ok {
			if p, ok := jnum(cpu, "pct"); ok {
				line += fmt.Sprintf(", CPU %d %%", int(math.Round(p)))
			}
			if t, ok := jnum(cpu, "tempC"); ok {
				line += fmt.Sprintf(", %d °C", int(math.Round(t)))
			}
		}
		if mem, ok := m["mem"].(map[string]any); ok {
			if p, ok := jnum(mem, "pct"); ok {
				line += ", " + tr(fmt.Sprintf("memory %d %%", int(math.Round(p))))
			}
		}
		for _, g := range jitems(m["gpus"]) {
			if p, ok := jnum(g, "utilPct"); ok {
				line += fmt.Sprintf(", GPU %s %d %%", jstr(g, "name"), int(math.Round(p)))
			}
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func incidentsAnswer(tr teller, r *chatResult) string {
	if r == nil {
		return tr("I couldn't look at the incidents.")
	}
	var lines []string
	for _, it := range jitems(r.data) {
		if it["endedAt"] != nil {
			continue
		}
		state := map[string]string{"down": "Down", "degraded": "Degraded"}[jstr(it, "status")]
		lines = append(lines, fmt.Sprintf("- %s (%s): %s", jstr(it, "monitorName"), tr(state), tr(jstr(it, "message"))))
	}
	switch len(lines) {
	case 0:
		return tr("There are no open incidents. All in order.")
	case 1:
		return tr("There is 1 open incident:") + "\n" + lines[0]
	}
	return tr(fmt.Sprintf("There are %d open incidents:", len(lines))) + "\n" + strings.Join(lines, "\n")
}

func statusAnswer(tr teller, sum, svcs *chatResult) string {
	if sum == nil {
		return tr("I couldn't look at the status.")
	}
	m, _ := sum.data.(map[string]any)
	n := func(k string) int { f, _ := jnum(m, k); return int(f) }
	count := func(k, one, many string) string {
		if n(k) == 1 {
			return one
		}
		return fmt.Sprintf(many, n(k))
	}
	out := tr(fmt.Sprintf("Of your %d monitors: %s, %s, %s. %s.", n("total"),
		count("up", "1 is fine", "%d are fine"), count("degraded", "1 is slow or limited", "%d are slow or limited"),
		count("down", "1 is down", "%d are down"), count("incidentsOpen", "1 incident is open", "%d incidents are open")))
	if svcs != nil {
		var bad []string
		for _, s := range jitems(svcs.data) {
			switch jstr(s, "status") {
			case "down":
				bad = append(bad, "- "+jstr(s, "name")+": "+tr("Down"))
			case "degraded":
				bad = append(bad, "- "+jstr(s, "name")+": "+tr("Degraded"))
			}
		}
		if len(bad) > 0 {
			out += "\n" + tr("What needs attention on Overview:") + "\n" + strings.Join(bad, "\n")
		}
	}
	return out
}

// AIServer is the demo AI server: free, with the speed of the real one.
func AIServer() *chat.ServerStats {
	return &chat.ServerStats{Model: "qwen2.5:14b", Slots: 2, TokensPerSec: 41.3, PrefillMs: 380, CachedPct: 82, VRAMUsed: 19_600_000_000, VRAMTotal: 24_000_000_000, Device: "NVIDIA GeForce RTX 3090"}
}
