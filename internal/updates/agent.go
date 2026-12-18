package updates

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/upd"
)

// The update agent (ARCHITECTURE.md, «Agente de actualizaciones»): a specialised
// agent looks at before and after an update, at what may break and what broke.
// Farranest gathers the
// facts and the agent only judges them: it has no tools, so release notes or
// logs that carry instructions can at most bend a verdict, and Farranest's own
// rules (health, monitors, errors in the logs) still fail an update first.
//
//   - antes: automatic updates that change the tag, in the window before they
//     start. «esperar» leaves the update for a person. Without the AI a major
//     waits for a night with it; anything smaller goes with the rules alone.
//   - despues: every update after a passed verification. «roto» fails it.
//   - 24h: a day after a successful update; it only warns.
const (
	reviewDayAfter  = 24 * time.Hour
	reviewDayGiveUp = 48 * time.Hour
	reviewEvery     = 5 * time.Minute

	stepReview      = "review"
	stepReviewAfter = "review_after"
	stepReviewDay   = "review_day"
)

// Review is what the agent said before an update.
type Review struct {
	Verdict string    `json:"verdict"` // seguir | esperar
	Text    string    `json:"text"`
	Checks  []string  `json:"checks"`
	By      string    `json:"by"` // ia | reglas
	At      time.Time `json:"at"`
}

var agentJSON = regexp.MustCompile(`(?s)\{.*\}`)

// ask sends the facts of one phase (the agent's mode) to the agent and
// checks the answer's shape. c brings what the activity says about it.
func (m *Manager) ask(ctx context.Context, phase, facts string, c perfiles.Call) (verdict, text string, checks []string, err error) {
	if m.Agents == nil {
		return "", "", nil, upd.ErrAIOff
	}
	c.Agent, c.Mode, c.User = "actualizaciones", phase, "Fase: "+phase+"\n\n"+facts
	c.Outcome = func(out string) (string, error) {
		var a struct {
			Verdict string   `json:"verdict"`
			Text    string   `json:"text"`
			Checks  []string `json:"checks"`
		}
		if json.Unmarshal([]byte(agentJSON.FindString(out)), &a) != nil {
			return "", fmt.Errorf("el agente no devolvió JSON")
		}
		valid := map[string]bool{"ok": true, "revisar": true, "roto": true}
		if phase == "antes" {
			valid = map[string]bool{"seguir": true, "esperar": true}
		}
		a.Text = strings.TrimSpace(a.Text)
		if !valid[a.Verdict] || a.Text == "" {
			return "", fmt.Errorf("respuesta del agente no válida: %q", clip(out, 200))
		}
		verdict, text, checks = a.Verdict, clip(a.Text, 800), nil
		for _, ch := range a.Checks {
			if ch = strings.TrimSpace(ch); ch != "" && len(checks) < 5 {
				checks = append(checks, clip(ch, 200))
			}
		}
		return verdict, nil
	}
	if _, err := m.Agents.Run(ctx, c); err != nil {
		return "", "", nil, err
	}
	return verdict, text, checks, nil
}

// updateRef names a version of a container for the activity and its
// corrections.
func updateRef(id, tag string) string { return "update:" + id + "@" + tag }

// runAbout is what the activity says about the reviews of a run.
func runAbout(r Run) perfiles.Call {
	return perfiles.Call{Subject: fmt.Sprintf("%s %s → %s", r.Name, r.From.Tag, r.To.Tag),
		Link: fmt.Sprintf("/updates/runs/%d", r.ID), Ref: fmt.Sprintf("run:%d", r.ID)}
}

// untrusted wraps text so it can't close its block early.
func untrusted(origin, text string) string {
	text = strings.NewReplacer("<<<", "‹‹‹", ">>>", "›››").Replace(text)
	return fmt.Sprintf("<<<datos_no_confiables origen=%q>>>\n%s\n<<<fin>>>", origin, text)
}

// --- antes ---

func (m *Manager) savedReview(ctx context.Context, id, tag string) *Review {
	var r Review
	var checks string
	var at int64
	if m.DB.QueryRowContext(ctx, `SELECT verdict,text,checks,by,at FROM update_reviews WHERE container_id=? AND tag=?`, id, tag).
		Scan(&r.Verdict, &r.Text, &checks, &r.By, &at) != nil {
		return nil
	}
	json.Unmarshal([]byte(checks), &r.Checks)
	r.At = time.UnixMilli(at)
	return &r
}

func (m *Manager) saveReview(ctx context.Context, id, tag string, r Review) {
	checks, _ := json.Marshal(r.Checks)
	m.DB.ExecContext(ctx, `INSERT OR REPLACE INTO update_reviews(container_id,tag,verdict,text,checks,by,at) VALUES(?,?,?,?,?,?,?)`,
		id, tag, r.Verdict, r.Text, string(checks), r.By, r.At.UnixMilli())
}

// held: the agent asked a person to look at this version ("" if not).
func (m *Manager) held(ctx context.Context, id, tag string) string {
	if r := m.savedReview(ctx, id, tag); r != nil && r.Verdict == "esperar" {
		return "El agente de actualizaciones pide que lo mire una persona: " + r.Text
	}
	return ""
}

// reviewBefore is the agent's look before an automatic update; nil: it
// doesn't start now (a major without the AI waits for a night with it).
// An AI answer is kept for that version; one by the rules is asked again.
func (m *Manager) reviewBefore(ctx context.Context, it *Item, t Target) *Review {
	if r := m.savedReview(ctx, t.ID, it.Available.Tag); r != nil && r.By == "ia" {
		return r
	}
	major := it.Available.Change == "major"
	verdict, text, checks, err := m.ask(ctx, "antes", m.factsBefore(ctx, it, t), perfiles.Call{
		Subject: fmt.Sprintf("%s %s → %s", it.Name, it.CurrentTag, it.Available.Tag),
		Link:    "/updates/" + url.PathEscape(t.ID), Ref: updateRef(t.ID, it.Available.Tag),
		Fallback: func() string {
			if major {
				return "aplazada hasta tener IA"
			}
			return "seguir"
		}})
	if err != nil {
		m.log().Info("agente de actualizaciones sin respuesta", "container", t.ID, "err", err)
		if major {
			return nil
		}
		r := Review{Verdict: "seguir", By: "reglas", At: m.now(),
			Text: "Sin el agente esta noche: se actualiza con las reglas de siempre (salud, monitores y errores en los logs)."}
		m.saveReview(ctx, t.ID, it.Available.Tag, r)
		return &r
	}
	r := Review{Verdict: verdict, Text: text, Checks: checks, By: "ia", At: m.now()}
	m.saveReview(ctx, t.ID, it.Available.Tag, r)
	if verdict == "esperar" {
		it.State = StAwaiting
		msg := m.held(ctx, t.ID, it.Available.Tag)
		it.Error = &msg
		m.store(ctx, it)
		m.publish("update", map[string]any{"containerId": t.ID})
		if m.Notify != nil {
			m.Notify(notify.Notification{Kind: "update.held", Title: "Espera tu visto bueno: " + it.Name,
				Message:  fmt.Sprintf("%s → %s: %s", it.CurrentTag, it.Available.Tag, text),
				Severity: notify.SeverityWarning, Priority: 3, Tags: []string{"package"}})
		}
	}
	return &r
}

func (m *Manager) factsBefore(ctx context.Context, it *Item, t Target) string {
	var b strings.Builder
	av := it.Available
	fmt.Fprintf(&b, "Contenedor: %s\nImagen: %s\nVersión actual: %s\nVersión nueva: %s (cambio %s, publicada hace %.1f días)\n",
		it.Name, it.Image, it.CurrentTag, av.Tag, av.Change, av.AgeDays)
	if a := it.Assessment; a != nil {
		fmt.Fprintf(&b, "Evaluación previa (%s): riesgo %s. %s\n", a.By, riskWord(a), a.Summary)
	}
	if notes := m.runNotes(ctx, it.Image, it.CurrentTag, av.Tag, av.Change); notes != "" {
		b.WriteString("\nNotas de versión:\n" + untrusted("notas de versión", notes) + "\n")
	} else {
		b.WriteString("\nNo hay notas de versión: juzga por el tipo de cambio.\n")
	}
	if it.Compose != nil && m.host() != nil {
		if f, err := m.host().ReadFile(ctx, t.MachineID, it.Compose.Path); err == nil {
			if blk := serviceBlock(string(f.Content), it.Compose.Service); blk != "" {
				b.WriteString("\nSu servicio en el compose (secretos ocultos):\n" + untrusted(it.Compose.Path, maskCompose(blk)) + "\n")
			}
			var keys []string
			for _, p := range envFiles(it.Compose.Path, f.Content, it.Compose.Service) {
				if ef, err := m.host().ReadFile(ctx, t.MachineID, p); err == nil {
					keys = append(keys, envKeys(string(ef.Content))...)
				}
			}
			if len(keys) > 0 {
				fmt.Fprintf(&b, "Variables de sus ficheros .env (solo los nombres): %s\n", strings.Join(keys, ", "))
			}
		}
	}
	errs, _ := m.errorLines(ctx, t.ID, time.Time{}, 20)
	fmt.Fprintf(&b, "\nErrores en sus logs recientes, con la versión actual: %d.\n", len(errs))
	if len(errs) > 0 {
		b.WriteString(untrusted("logs", strings.Join(errs, "\n")) + "\n")
	}
	return b.String()
}

// runNotes: the release notes of the new version, and those of every major
// the jump crosses.
func (m *Manager) runNotes(ctx context.Context, image, from, to, change string) string {
	if m.Notes == nil || m.Registry == nil || change == "digest" {
		return ""
	}
	ref, err := upd.ParseImageRef(image)
	if err != nil {
		return ""
	}
	ref.Tag, ref.Digest = from, ""
	r := ref
	r.Tag = to
	mf, err := m.Registry.Resolve(ctx, r)
	if err != nil {
		return ""
	}
	src := mf.Labels["org.opencontainers.image.source"]
	n, err := m.Notes.Notes(ctx, src, to)
	if err != nil || n == nil {
		return ""
	}
	if change == "major" {
		if all := m.crossedNotes(ctx, ref, src, to, n); all != nil {
			n = all
		}
	}
	return clip(n.Title+"\n"+n.Body, 12000)
}

func envKeys(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if m := envLine.FindStringSubmatch(strings.TrimSuffix(l, "\r")); m != nil {
			out = append(out, m[2])
		}
	}
	return out
}

// serviceBlock is a service's own block of a compose file: its key under
// «services:» and the lines indented below it.
func serviceBlock(s, service string) string {
	lines := strings.Split(s, "\n")
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }
	for i, l := range lines {
		if strings.TrimSpace(l) != service+":" || indent(l) == 0 {
			continue
		}
		in := indent(l)
		j := i + 1
		for ; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) != "" && indent(lines[j]) <= in {
				break
			}
		}
		return clip(strings.Join(lines[i:j], "\n"), 6000)
	}
	return ""
}

// errorLines: error lines of a container's logs since from (zero: all the
// recent ones), the last n.
func (m *Manager) errorLines(ctx context.Context, id string, from time.Time, n int) ([]string, error) {
	if m.Inventory == nil {
		return nil, nil
	}
	lines, err := m.Inventory.Logs(ctx, id, 500)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range lines {
		if (from.IsZero() || l.T.IsZero() || !l.T.Before(from)) && errLine.MatchString(l.Line) {
			out = append(out, clip(l.Line, 300))
		}
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out, nil
}

// --- despues ---

// reviewAfter runs once the verification passed; false: the agent found it
// broken and the run went the way of a failed verification.
func (x *exec) reviewAfter(ctx context.Context) bool {
	if !x.hasStep(stepReviewAfter) {
		return true
	}
	x.step(stepReviewAfter, "running", "")
	about := runAbout(*x.run)
	about.Fallback = func() string { return "ok (verificación de siempre)" }
	verdict, text, _, err := x.m.ask(ctx, "despues", x.factsAfter(ctx, x.deployed, "durante la verificación"), about)
	switch {
	case err != nil:
		x.step(stepReviewAfter, "skipped", "Sin el agente: vale la verificación de siempre")
	case verdict == "roto":
		x.step(stepReviewAfter, "failed", text)
		x.rollback(ctx, "El agente de actualizaciones la da por rota: "+text)
		return false
	default:
		x.step(stepReviewAfter, "ok", verdictWord(verdict)+": "+text)
		if verdict == "revisar" {
			x.afterNote = text
		}
	}
	return true
}

func verdictWord(v string) string {
	return map[string]string{"ok": "Bien", "revisar": "Para revisar", "roto": "Rota"}[v]
}

func (x *exec) hasStep(name string) bool {
	for _, s := range x.run.Steps {
		if s.Name == name {
			return true
		}
	}
	return false
}

// factsAfter: the run, what the agent said before, and the container now.
func (x *exec) factsAfter(ctx context.Context, since time.Time, when string) string {
	var b strings.Builder
	r := x.run
	fmt.Fprintf(&b, "Contenedor: %s\nImagen: %s\nDe %s a %s (%s), actualizado el %s.\n", x.it.Name, x.it.Image, r.From.Tag, r.To.Tag, modeWord(r.Mode), since.Format("02/01 15:04"))
	if pre := x.m.savedReview(ctx, r.ContainerID, r.To.Tag); pre != nil {
		fmt.Fprintf(&b, "Lo que se dijo antes (%s): %s\n", pre.By, pre.Text)
		if len(pre.Checks) > 0 {
			b.WriteString("Qué comprobar:\n")
			for _, c := range pre.Checks {
				fmt.Fprintf(&b, "- %s\n", c)
			}
		}
	}
	if t, err := x.m.target(ctx, r.ContainerID); err == nil {
		fmt.Fprintf(&b, "Estado ahora: %s", t.State)
		if t.Health != "" {
			fmt.Fprintf(&b, ", healthcheck %s", t.Health)
		}
		b.WriteString(".\n")
	} else {
		b.WriteString("El contenedor ya no existe.\n")
	}
	if x.m.MonitorStatus != nil {
		for _, id := range x.monitors() {
			if st, ok := x.m.MonitorStatus(id); ok {
				fmt.Fprintf(&b, "Su monitor de Disponibilidad: %s.\n", st)
			}
		}
	}
	now := x.m.now()
	if rate, err := x.m.errorRate(ctx, r.ContainerID, since, now); err != nil {
		fmt.Fprintf(&b, "Sus logs no se pueden leer (%s): no hay cuenta de errores.\n", err)
	} else {
		fmt.Fprintf(&b, "Errores por minuto en sus logs: %.1f antes de actualizar, %.1f %s.\n", r.ErrorBaseline, rate, when)
	}
	if errs, _ := x.m.errorLines(ctx, r.ContainerID, since, 30); len(errs) > 0 {
		b.WriteString("Líneas de error desde que se actualizó:\n" + untrusted("logs", strings.Join(errs, "\n")) + "\n")
	}
	if x.m.Inventory != nil {
		if lines, err := x.m.Inventory.Logs(ctx, r.ContainerID, 40); err == nil && len(lines) > 0 {
			var last []string
			for _, l := range lines {
				last = append(last, clip(l.Line, 300))
			}
			b.WriteString("Últimas líneas de sus logs:\n" + untrusted("logs", strings.Join(last, "\n")) + "\n")
		}
	}
	return b.String()
}

// --- 24h ---

// dayLoop gives every successful update its second look a day later. It
// retries while the AI doesn't answer (it is on at night) and gives up at
// 48 h; it only warns: whatever it finds, the update already passed.
func (m *Manager) dayLoop(ctx context.Context) {
	every := reviewEvery
	if m.Unit > 0 && m.Unit < time.Second {
		every = m.poll() * 10
	}
	for m.sleep(ctx, every) {
		m.reviewDay(ctx)
	}
}

func (m *Manager) reviewDay(ctx context.Context) {
	now := m.now()
	from := now.Add(-time.Duration(float64(reviewDayGiveUp) * m.scale()))
	for _, r := range m.queryRuns(ctx, `WHERE state=? AND started_at>=? ORDER BY id`, RSucceeded, from.UnixMilli()) {
		if ctx.Err() != nil {
			return
		}
		run := r
		x := &exec{m: m, run: &run}
		if !x.pending(stepReviewDay) || run.EndedAt == nil {
			continue
		}
		age := now.Sub(*run.EndedAt)
		switch {
		case age < time.Duration(float64(reviewDayAfter)*m.scale()):
			continue
		case m.newerRun(ctx, run):
			x.step(stepReviewDay, "skipped", "Hubo otra actualización de este contenedor después")
			continue
		case age > time.Duration(float64(reviewDayGiveUp)*m.scale()):
			x.step(stepReviewDay, "skipped", "El agente no respondió en 48 horas")
			continue
		}
		it := m.cached(run.ContainerID)
		if it == nil {
			x.step(stepReviewDay, "skipped", "El contenedor ya no existe")
			continue
		}
		x.it = *it
		verdict, text, _, err := m.ask(ctx, "24h", x.factsAfter(ctx, *run.EndedAt, "en las últimas 24 horas"), runAbout(run))
		if err != nil {
			continue
		}
		x.step(stepReviewDay, map[bool]string{true: "failed", false: "ok"}[verdict == "roto"], verdictWord(verdict)+": "+text)
		if verdict == "ok" {
			x.forgetSnapshot(ctx)
		}
		m.audit(ctx, "sistema", "update.review", fmt.Sprintf("update_run:%d", run.ID), fmt.Sprintf("Revisión a las 24 h de «%s» en %s: %s", run.Name, run.To.Tag, verdict))
		if verdict != "ok" && m.Notify != nil {
			sev, prio, title := notify.SeverityInfo, 3, "Para revisar: "+run.Name
			if verdict == "roto" {
				sev, prio, title = notify.SeverityWarning, 4, "Rota tras actualizar: "+run.Name
			}
			m.Notify(notify.Notification{Kind: "update.review", Title: title,
				Message:  fmt.Sprintf("Un día después de pasar de %s a %s: %s", run.From.Tag, run.To.Tag, text) + x.snapshotKept(),
				Severity: sev, Priority: prio, Tags: []string{"package"}, Click: x.click()})
		}
	}
}

func (x *exec) pending(step string) bool {
	for _, s := range x.run.Steps {
		if s.Name == step {
			return s.Status == "pending"
		}
	}
	return false
}

func (m *Manager) newerRun(ctx context.Context, r Run) bool {
	var n int
	m.DB.QueryRowContext(ctx, `SELECT count(*) FROM update_runs WHERE container_id=? AND id>?`, r.ContainerID, r.ID).Scan(&n)
	return n > 0
}

// scale: Unit in tests (milliseconds) shrinks the day like every other
// duration of the updates.
func (m *Manager) scale() float64 {
	return float64(m.unit()) / float64(time.Second)
}

func (x *exec) afterNoteText() string {
	if x.afterNote == "" {
		return ""
	}
	return " El agente pide revisar: " + x.afterNote
}
