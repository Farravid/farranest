package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/upd"
)

// The update agent (ARCHITECTURE.md, "Update agent"): a specialised
// agent looks at before and after an update, at what may break and what broke.
// Farranest gathers the
// facts and the agent only judges them: it has no tools, so release notes or
// logs that carry instructions can at most bend a verdict, and Farranest's own
// rules (health, monitors, errors in the logs) still fail an update first.
//
//   - antes: automatic updates that change the tag, in the window before they
//     start. "wait" leaves the update for a person. Without the AI a major
//     waits for a night with it; anything smaller goes with the rules alone.
//   - despues: every update after a passed verification. "broken" fails it.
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
	c.Agent, c.Mode, c.User = "updates", phase, "Phase: "+phase+"\n\n"+facts
	c.Outcome = func(out string) (string, error) {
		var a struct {
			Verdict string   `json:"verdict"`
			Text    string   `json:"text"`
			Checks  []string `json:"checks"`
		}
		if json.Unmarshal([]byte(agentJSON.FindString(out)), &a) != nil {
			return "", errors.New("the agent did not return JSON")
		}
		valid := []string{"ok", "review", "broken"}
		if phase == "before" {
			valid = []string{"proceed", "wait"}
		}
		a.Text = strings.TrimSpace(a.Text)
		if !slices.Contains(valid, a.Verdict) {
			return "", fmt.Errorf("invalid agent answer: the verdict is %q, and it must be one of %s", clip(a.Verdict, 60), strings.Join(valid, ", "))
		}
		if a.Text == "" {
			return "", errors.New("invalid agent answer: it has no text")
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
	return fmt.Sprintf("<<<untrusted_data origin=%q>>>\n%s\n<<<end>>>", origin, text)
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
	if r := m.savedReview(ctx, id, tag); r != nil && r.Verdict == "wait" {
		return fmt.Sprintf("The update agent asks for a person to look at it: %s", r.Text)
	}
	return ""
}

// reviewBefore is the agent's look before an automatic update; nil: it
// doesn't start now (a major without the AI waits for a night with it).
// An AI answer is kept for that version; one by the rules is asked again.
func (m *Manager) reviewBefore(ctx context.Context, it *Item, t Target) *Review {
	if r := m.savedReview(ctx, t.ID, it.Available.Tag); r != nil && r.By == "ai" {
		return r
	}
	major := it.Available.Change == "major"
	verdict, text, checks, err := m.ask(ctx, "before", m.factsBefore(ctx, it, t), perfiles.Call{
		Subject: fmt.Sprintf("%s %s → %s", it.Name, it.CurrentTag, it.Available.Tag),
		Link:    "/updates/" + url.PathEscape(t.ID), Ref: updateRef(t.ID, it.Available.Tag),
		Fallback: func() string {
			if major {
				return "postponed until there is an AI"
			}
			return "proceed"
		}})
	if err != nil {
		m.log().Info("update agent gave no answer", "container", t.ID, "err", err)
		if major {
			return nil
		}
		r := Review{Verdict: "proceed", By: "rules", At: m.now(),
			Text: "Without the agent tonight: it updates with the usual rules (health, monitors and errors in the logs)."}
		m.saveReview(ctx, t.ID, it.Available.Tag, r)
		return &r
	}
	r := Review{Verdict: verdict, Text: text, Checks: checks, By: "ai", At: m.now()}
	m.saveReview(ctx, t.ID, it.Available.Tag, r)
	if verdict == "wait" {
		it.State = StAwaiting
		msg := m.held(ctx, t.ID, it.Available.Tag)
		it.Error = &msg
		m.store(ctx, it)
		m.publish("update", map[string]any{"containerId": t.ID})
		if m.Notify != nil {
			m.Notify(notify.Notification{Kind: "update.held", Title: fmt.Sprintf("Waiting for your approval: %s", it.Name),
				Message:  fmt.Sprintf("%s → %s: %s", it.CurrentTag, it.Available.Tag, text),
				Severity: notify.SeverityWarning, Priority: 3, Tags: []string{"package"}})
		}
	}
	return &r
}

func (m *Manager) factsBefore(ctx context.Context, it *Item, t Target) string {
	var b strings.Builder
	av := it.Available
	fmt.Fprintf(&b, "Container: %s\nImage: %s\nCurrent version: %s\nNew version: %s (%s change, published %.1f days ago)\n",
		it.Name, it.Image, it.CurrentTag, av.Tag, av.Change, av.AgeDays)
	if s := it.Stop; s != nil {
		fmt.Fprintf(&b, "Mandatory stop: %s\n", s.Text)
		if it.StopRule != nil {
			fmt.Fprintf(&b, "Its documentation says it: %s\n", it.StopRule.Doc)
		} else {
			b.WriteString("The user asked for one major version at a time for this container.\n")
		}
	}
	b.WriteString(m.copyFacts(ctx, it))
	if a := it.Assessment; a != nil {
		fmt.Fprintf(&b, "Earlier assessment (%s): %s. %s\n", a.By, riskWord(a), a.Summary)
	}
	notes, gaps := m.runNotes(ctx, it.Image, it.CurrentTag, av.Tag, av.Change)
	if gaps != "" {
		b.WriteString("\n" + gaps)
	}
	if notes != "" {
		b.WriteString("\nRelease notes:\n" + untrusted("release notes", notes) + "\n")
	} else if gaps == "" {
		b.WriteString("\nThere are no release notes: judge by the kind of change.\n")
	}
	if it.Compose != nil && m.host() != nil {
		if f, err := m.host().ReadFile(ctx, t.MachineID, it.Compose.Path); err == nil {
			if blk := serviceBlock(string(f.Content), it.Compose.Service); blk != "" {
				b.WriteString("\nIts service in the compose file (secrets hidden):\n" + untrusted(it.Compose.Path, maskBlock(blk)) + "\n")
			}
			var keys []string
			for _, p := range envFiles(it.Compose.Path, f.Content, it.Compose.Service) {
				if ef, err := m.host().ReadFile(ctx, t.MachineID, p); err == nil {
					keys = append(keys, envKeys(string(ef.Content))...)
				}
			}
			if len(keys) > 0 {
				fmt.Fprintf(&b, "Variables of its .env files (names only): %s\n", strings.Join(keys, ", "))
			}
		}
	}
	errs, _ := m.errorLines(ctx, t.ID, time.Time{}, 20)
	fmt.Fprintf(&b, "\nErrors in its recent logs, with the current version: %d.\n", len(errs))
	if len(errs) > 0 {
		b.WriteString(untrusted("logs", strings.Join(errs, "\n")) + "\n")
	}
	return b.String()
}

// maxNotes is what the release notes may take in the facts of a review.
const maxNotes = 12000

// runNotes: the release notes of the new version, and those of every major
// the jump crosses. gaps says what is not in them.
func (m *Manager) runNotes(ctx context.Context, image, from, to, change string) (notes, gaps string) {
	if m.Notes == nil || m.Registry == nil || change == "digest" {
		return "", ""
	}
	ref, err := upd.ParseImageRef(image)
	if err != nil {
		return "", ""
	}
	ref.Tag, ref.Digest = from, ""
	r := ref
	r.Tag = to
	mf, err := m.Registry.Resolve(ctx, r)
	if err != nil {
		return "", notesUnread(to)
	}
	src := mf.Labels["org.opencontainers.image.source"]
	n, err := m.Notes.Notes(ctx, src, to)
	if err != nil {
		return "", notesUnread(to)
	}
	if n == nil {
		return "", ""
	}
	all := []versionNotes{{to, n.Title + "\n" + n.Body}}
	if change == "major" {
		var missing []string
		if all, missing, _ = m.crossedNotes(ctx, ref, src, to, n); len(missing) > 0 {
			gaps = notesUnread(missing...)
		}
	}
	if cut := shareNotes(all, maxNotes); len(cut) > 0 {
		gaps += fmt.Sprintf("Release notes cut because they are too long: %s. The rest of them was not read.\n", strings.Join(cut, ", "))
	}
	if len(all) == 1 {
		return all[0].text, gaps
	}
	return joinNotes(all), gaps
}

func notesUnread(tags ...string) string {
	return fmt.Sprintf("Release notes that could not be read: %s. What breaks there is not known.\n", strings.Join(tags, ", "))
}

// shareNotes cuts the longest notes so that all of them take up to n: one
// version's never push out another's. It returns the versions it cut.
func shareNotes(all []versionNotes, n int) (cut []string) {
	sizes := make([]int, len(all))
	for i, v := range all {
		sizes[i] = len(v.text)
	}
	slices.Sort(sizes)
	each := n
	for i, size := range sizes {
		if each = n / (len(sizes) - i); size > each {
			break
		}
		n -= size
	}
	for i, v := range all {
		if len(v.text) > each {
			all[i].text = clip(v.text, each)
			cut = append(cut, v.tag)
		}
	}
	return cut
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

// maskBlock hides the secrets of a serviceBlock. It goes under «services:», or
// a service called «keycloak» or «auth» would be taken for a secret.
func maskBlock(blk string) string {
	_, out, _ := strings.Cut(maskFor("compose", "services:\n"+blk), "\n")
	return out
}

// serviceBlock is a service's own block of a compose file: its key under
// "services:" and the lines indented below it.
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
	about.Fallback = func() string { return "ok (the usual verification)" }
	verdict, text, _, err := x.m.ask(ctx, "after", x.factsAfter(ctx, x.deployed, "during verification"), about)
	if ctx.Err() != nil {
		return false // Farranest is stopping: the next start verifies and asks again
	}
	switch {
	case err != nil:
		x.step(stepReviewAfter, "skipped", "Without the agent: the usual verification applies")
	case verdict == "broken":
		x.step(stepReviewAfter, "failed", text)
		x.rollback(ctx, fmt.Sprintf("The update agent considers it broken: %s", text))
		return false
	default:
		x.step(stepReviewAfter, "ok", verdictText(verdict, text))
		if verdict == "review" {
			x.afterNote = text
		}
	}
	return true
}

// verdictText is the agent's text under its verdict, as the run shows it.
func verdictText(verdict, text string) string {
	switch verdict {
	case "ok":
		return fmt.Sprintf("Good: %s", text)
	case "review":
		return fmt.Sprintf("To review: %s", text)
	case "broken":
		return fmt.Sprintf("Broken: %s", text)
	}
	return fmt.Sprintf(": %s", text)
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
	fmt.Fprintf(&b, "Container: %s\nImage: %s\nFrom %s to %s (%s), updated on %s.\n", x.it.Name, x.it.Image, r.From.Tag, r.To.Tag, modeWord(r.Mode), since.Format("2006-01-02 15:04"))
	if pre := x.m.savedReview(ctx, r.ContainerID, r.To.Tag); pre != nil {
		fmt.Fprintf(&b, "What was said before (%s): %s\n", pre.By, pre.Text)
		if len(pre.Checks) > 0 {
			b.WriteString("What to check:\n")
			for _, c := range pre.Checks {
				fmt.Fprintf(&b, "- %s\n", c)
			}
		}
	}
	if t, err := x.m.target(ctx, r.ContainerID); err == nil {
		fmt.Fprintf(&b, "State now: %s", t.State)
		if t.Health != "" {
			fmt.Fprintf(&b, ", healthcheck %s", t.Health)
		}
		b.WriteString(".\n")
	} else {
		b.WriteString("The container no longer exists.\n")
	}
	if x.m.MonitorStatus != nil {
		for _, id := range x.monitors() {
			if st, ok := x.m.MonitorStatus(id); ok {
				fmt.Fprintf(&b, "Its monitor: %s.\n", st)
			}
		}
	}
	now := x.m.now()
	if rate, err := x.m.errorRate(ctx, r.ContainerID, since, now); err != nil {
		fmt.Fprintf(&b, "Its logs cannot be read (%s): there is no error count.\n", err)
	} else {
		fmt.Fprintf(&b, "Errors per minute in its logs: %.1f before updating, %.1f %s.\n", r.ErrorBaseline, rate, when)
	}
	if errs, _ := x.m.errorLines(ctx, r.ContainerID, since, 30); len(errs) > 0 {
		b.WriteString("Error lines since it was updated:\n" + untrusted("logs", strings.Join(errs, "\n")) + "\n")
	}
	if x.m.Inventory != nil {
		if lines, err := x.m.Inventory.Logs(ctx, r.ContainerID, 40); err == nil && len(lines) > 0 {
			var last []string
			for _, l := range lines {
				last = append(last, clip(l.Line, 300))
			}
			b.WriteString("Last lines of its logs:\n" + untrusted("logs", strings.Join(last, "\n")) + "\n")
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
			x.step(stepReviewDay, "skipped", "There was another update of this container afterwards")
			continue
		case age > time.Duration(float64(reviewDayGiveUp)*m.scale()):
			x.step(stepReviewDay, "skipped", "The agent did not answer within 48 hours")
			continue
		}
		it := m.cached(run.ContainerID)
		if it == nil {
			x.step(stepReviewDay, "skipped", "The container no longer exists")
			continue
		}
		x.it = *it
		verdict, text, _, err := m.ask(ctx, "24h", x.factsAfter(ctx, *run.EndedAt, "in the last 24 hours"), runAbout(run))
		if err != nil {
			continue
		}
		// Asking takes a while: another update may have dropped its copy.
		if run, err = m.Run(ctx, run.ID); err != nil {
			continue
		}
		x.step(stepReviewDay, map[bool]string{true: "failed", false: "ok"}[verdict == "broken"], verdictText(verdict, text))
		// Undone meanwhile, from here or by hand: that copy may be the only
		// one the running version can read.
		var cur upd.ImageRef
		if t, err := m.target(ctx, run.ContainerID); err == nil {
			cur, _ = upd.ParseImageRef(t.Image)
		}
		if verdict == "ok" && !m.newerRun(ctx, run) && cur.Tag == run.To.Tag {
			x.forgetSnapshot(ctx)
		}
		m.audit(ctx, "system", "update.review", fmt.Sprintf("update_run:%d", run.ID), fmt.Sprintf("24 h review of “%s” on %s: %s", run.Name, run.To.Tag, verdict))
		if verdict != "ok" && m.Notify != nil {
			sev, prio, title := notify.SeverityInfo, 3, fmt.Sprintf("To review: %s", run.Name)
			if verdict == "broken" {
				sev, prio, title = notify.SeverityWarning, 4, fmt.Sprintf("Broken after updating: %s", run.Name)
			}
			m.Notify(notify.Notification{Kind: "update.review", Title: title,
				Message:  x.dayAfterMessage(verdict, text),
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

func (x *exec) copyUntil() string {
	return x.run.StartedAt.Add(keepSnapshot).Local().Format("2006-01-02")
}

// dayAfterMessage is the notice of the 24 h review; it says where the backup
// of the app's data still is, when there is one.
func (x *exec) dayAfterMessage(verdict, text string) string {
	from, to := x.run.From.Tag, x.run.To.Tag
	if x.run.Snapshot == nil {
		return fmt.Sprintf("A day after going from %s to %s: %s", from, to, text)
	}
	if verdict != "broken" {
		return fmt.Sprintf("A day after going from %s to %s: %s The backup of its data from before updating (%s) stays on the machine until %s, or until a later update with its own backup goes well.", from, to, text, x.run.Snapshot.ID, x.copyUntil())
	}
	return fmt.Sprintf("A day after going from %s to %s: %s The backup of its data from before updating (%s) stays on the machine until %s.", from, to, text, x.run.Snapshot.ID, x.copyUntil())
}
