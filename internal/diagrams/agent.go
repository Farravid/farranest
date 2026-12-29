package diagrams

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/farravid/farranest/internal/archify"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/perfiles"
)

// The diagrams agent's pass. The hub runs archify's whole workflow around
// the model, with any provider: the model writes the candidate; archify's
// finalize validates and renders it; its diagnostics go back to the model
// to repair (twice at most); the screenshots of a passing diagram go to the
// model for a visual review and one placement round, kept only if archify
// passes it again and it does not add crossings. Then the coverage: every
// app of the facts visible in some diagram, or one more pass with the exact
// list, and if it still fails nothing is kept. A diagram that archify still
// refuses does not take the others with it: those that pass are kept, it stays
// as it was (or is not added), and the page says so and what the coverage
// misses. With no diagram passing, nothing is kept.

type delivery struct {
	Diagrams []struct {
		Name  string          `json:"name"`
		Type  string          `json:"type"`
		IR    json.RawMessage `json:"ir"`
		Story json.RawMessage `json:"story"`
	} `json:"diagrams"`
	Deleted []string `json:"deleted"`
	Summary string   `json:"summary"`
}

// jsonObject finds the JSON object in a model's answer (some wrap it in a
// code fence or say a word first), with a misplaced bracket mended.
func jsonObject(s string) string {
	i, j := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}')
	if i < 0 || j < i {
		return ""
	}
	return fixBrackets(s[i : j+1])
}

// errAnswer: the model answered, but not with the JSON its mode's contract
// asks for (a paragraph saying nothing needs to change, say). ask gives it
// one more call to say the same as that JSON.
var errAnswer = errors.New("the answer is not the JSON the contract asks for")

func parseDelivery(a string) (delivery, error) {
	var d delivery
	if err := json.Unmarshal([]byte(jsonObject(a)), &d); err != nil {
		return d, fmt.Errorf("%w: %v", errAnswer, err)
	}
	return d, nil
}

var (
	errRefused = errors.New("archify refuses the diagram")
	errRepair  = errors.New("repair")
)

// refusal marks a diagram archify refuses without adding to its message,
// which the page translates by its shape.
type refusal struct{ error }

func (refusal) Is(target error) bool { return target == errRefused }

// call makes one call and adds it to the run. A local model reports no
// tokens, so an answer is what says that it worked.
func (s *Service) call(ctx context.Context, c perfiles.Call, run *Run) (perfiles.Reply, error) {
	rep, err := s.Agents.Run(ctx, c)
	run.Tokens += rep.Tokens
	run.answered = run.answered || err == nil || rep.Text != "" || rep.Tokens > 0
	return rep, err
}

// ask makes one call of the diagrams agent and counts its tokens. When the
// answer is not the contract's JSON, it asks once more with the same message
// and the answer it gave, for that answer as the JSON alone.
func (s *Service) ask(ctx context.Context, c perfiles.Call, run *Run) (perfiles.Reply, error) {
	c.Once = true // asked again here, with the whole of the mode's time
	rep, err := s.call(ctx, c, run)
	if !errors.Is(err, errAnswer) {
		return rep, err
	}
	again := c
	again.Subject = c.Subject + " (JSON again)"
	again.User = c.User + "\n\nYOUR PREVIOUS ANSWER to this message was not kept: " + err.Error() +
		". Give the same decision again as exactly the JSON object your contract asks for, with no text around it" +
		" (if you decided that nothing needs to change, that is the JSON with nothing delivered and the reason in it). Your previous answer:\n" +
		llm.WrapWhole("your previous answer", rep.Text)
	return s.call(ctx, again, run)
}

func (s *Service) aiPass(ctx context.Context, p *plan, run *Run) ([]Diagram, []string, error) {
	var editable []string
	for n := range p.affected {
		editable = append(editable, n)
	}
	sort.Strings(editable)
	if len(editable) == 0 {
		return nil, p.gone, nil
	}
	refs := map[string]archify.Reference{}
	for _, t := range s.typesOf(p, editable) {
		ref, err := s.Renderer.Reference(ctx, t)
		if err != nil {
			return nil, nil, err
		}
		refs[t] = ref
	}
	put := map[string]Diagram{}
	failed := map[string]Failure{}
	why := map[string]string{} // the same failures, for the run's error
	var deleted []string
	var problems []string
	summary := ""
	// Asked for one diagram, what no diagram showed before is not its to fix.
	var owed []string
	if p.opts.Scope == "one" {
		owed = Missing(p.facts, Visible(irFiles(p.current)))
	}
	for pass := 1; pass <= 2; pass++ {
		msg := s.message(p, editable, refs, problems, put)
		rep, err := s.ask(ctx, perfiles.Call{Agent: "diagrams", Mode: "regenerate", User: msg, Link: "/infrastructure/map",
			Subject: "Map: " + strings.Join(clipList(editable, 4), ", "),
			Outcome: func(a string) (string, error) {
				d, err := parseDelivery(a)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("%d diagrams, %d deleted", len(d.Diagrams), len(d.Deleted)), nil
			}}, run)
		if rep.Model != "" {
			run.Model = rep.Model
		}
		if err != nil {
			// A second pass that cannot be made does not lose the first one's.
			if len(failed) > 0 && drawn(put) && !errors.Is(ctx.Err(), context.Canceled) {
				break
			}
			return nil, nil, err
		}
		d, _ := parseDelivery(rep.Text)
		summary = clean(d.Summary, 600)
		problems = nil
		if err := s.checkDelivery(p, editable, d, put); err != nil {
			problems = append(problems, err.Error())
		} else {
			for _, c := range d.Diagrams {
				dd, err := s.finish(ctx, Spec{Name: c.Name, Type: c.Type, IR: c.IR, Story: story(c.Story, p.current[c.Name])}, run)
				if err != nil {
					// The version the first pass drew stands: nothing to tell.
					if _, ok := put[c.Name]; !ok {
						problems = append(problems, err.Error())
						cur, kept := p.current[c.Name]
						failed[c.Name] = Failure{Name: c.Name, Title: cmp.Or(cur.Title, clean(title(c.IR), 120)), Reason: reason(err), Kept: kept}
						why[c.Name] = err.Error()
					}
					continue
				}
				dd.By, dd.Model, dd.Position = "ai", run.Model, s.position(p, c.Name)
				put[c.Name] = dd
				delete(failed, c.Name)
			}
			deleted = union(d.Deleted, p.gone)
			for _, n := range deleted {
				delete(put, n)
				delete(failed, n)
			}
		}
		// A diagram of the rules that is new and the agent did not draw
		// still has to exist: the rules draw it.
		for _, n := range editable {
			_, inForce := p.current[n]
			sp, rules := p.specs[n]
			if _, done := put[n]; !done && !inForce && rules && !slicesContains(deleted, n) {
				dd, res, err := s.render(ctx, sp, false)
				if err == nil && res.OK {
					dd.By, dd.Position = "rules", s.position(p, n)
					put[n] = dd
				}
			}
		}
		final := finalSet(p.current, values(put), deleted)
		if len(final) == 0 {
			problems = append(problems, "no diagram would be left")
		} else if len(final) > MaxDiagrams {
			problems = append(problems, fmt.Sprintf("there would be %d diagrams and the most is %d", len(final), MaxDiagrams))
		}
		for _, m := range Missing(p.facts, Visible(irFiles(final))) {
			if !slicesContains(owed, m) {
				problems = append(problems, m)
			}
		}
		problems = append(problems, Dangling(final)...)
		sort.Strings(problems)
		if len(problems) == 0 {
			break
		}
	}
	n := len(finalSet(p.current, values(put), deleted))
	partial := len(failed) > 0 && drawn(put) && n > 0 && n <= MaxDiagrams
	if len(failed) > 0 && !drawn(put) {
		for _, name := range slices.Sorted(maps.Keys(failed)) {
			if !slicesContains(problems, why[name]) {
				problems = append(problems, why[name])
			}
		}
	}
	if len(problems) > 0 && !partial {
		return nil, nil, fmt.Errorf("The diagrams agent's result was not kept: %s", strings.Join(clipList(problems, 6), "; "))
	}
	if partial {
		s.unlinkMissing(ctx, finalSet(p.current, values(put), deleted), put)
		for _, name := range slices.Sorted(maps.Keys(failed)) {
			s.log().Warn("homelab map: a diagram was not redrawn", "diagram", name, "err", why[name])
			run.failed = append(run.failed, failed[name])
		}
	}
	run.Summary = summary
	return values(put), deleted, nil
}

// drawn says whether any diagram of the agent's passed.
func drawn(put map[string]Diagram) bool {
	for _, d := range put {
		if d.By == "ai" {
			return true
		}
	}
	return false
}

// reason is why a diagram failed, as the page words it.
func reason(err error) string {
	switch {
	case errors.Is(err, errRefused):
		return "refused"
	case errors.Is(err, errRepair):
		return "model"
	}
	return "renderer"
}

// unlinkMissing redraws the diagrams of put that link to one that is not in
// final (the new one that failed): inside the map the link would be a 404.
// One that archify then refuses stays as it was.
func (s *Service) unlinkMissing(ctx context.Context, final, put map[string]Diagram) {
	for name, d := range put {
		ir := unlink(d.IR, final)
		if ir == nil {
			continue
		}
		sp := Spec{Name: name, Type: d.Type, IR: ir}
		if d.Story != "" {
			sp.Story = json.RawMessage(d.Story)
		}
		if nd, res, err := s.render(ctx, sp, false); err == nil && res.OK {
			nd.By, nd.Model, nd.Position = d.By, d.Model, d.Position
			put[name] = nd
		}
	}
}

// room is how many diagrams may be added: the most, less those in force
// that stay and the rules' diagrams that are new.
func room(p *plan) int {
	n := 0
	for name := range p.current {
		if !slicesContains(p.gone, name) {
			n++
		}
	}
	for name := range p.specs {
		if _, ok := p.current[name]; !ok {
			n++
		}
	}
	return max(MaxDiagrams-n, 0)
}

// story is the brief to render with a diagram: the one delivered or the one
// the diagram had.
func story(delivered json.RawMessage, cur Diagram) json.RawMessage {
	if len(delivered) > 0 && string(delivered) != "null" {
		return delivered
	}
	if cur.Story != "" {
		return json.RawMessage(cur.Story)
	}
	return nil
}

func values(m map[string]Diagram) []Diagram {
	var out []Diagram
	for _, d := range m {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func union(a, b []string) []string {
	var out []string
	for _, v := range append(append([]string{}, a...), b...) {
		if !slicesContains(out, v) {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// topicTypes are the types of the diagrams of flows across machines that an
// analysis may add (access as a sequence, app chains and copies as data
// flows): their reference goes with it.
var topicTypes = []string{"sequence", "dataflow"}

func (s *Service) typesOf(p *plan, names []string) []string {
	ts := []string{"architecture"}
	if p.analysis {
		ts = append(ts, topicTypes...)
	}
	for _, n := range names {
		if d, ok := p.current[n]; ok && !slicesContains(ts, d.Type) {
			ts = append(ts, d.Type)
		}
	}
	return ts
}

// checkDelivery refuses what the model may not do: touch a diagram that was
// not editable, change a diagram's type, a bad name or IR.
func (s *Service) checkDelivery(p *plan, editable []string, d delivery, done map[string]Diagram) error {
	seen := map[string]bool{}
	for _, c := range d.Diagrams {
		_, exists := p.current[c.Name]
		switch {
		case !ValidName(c.Name):
			return fmt.Errorf("%q is not a valid diagram name", clean(c.Name, 60))
		case seen[c.Name]:
			return fmt.Errorf("%s is delivered twice", c.Name)
		case !types[c.Type]:
			return fmt.Errorf("%s: %q is not an archify type", c.Name, clean(c.Type, 40))
		case exists && !slicesContains(editable, c.Name):
			return fmt.Errorf("%s was not editable in this call", c.Name)
		case exists && p.current[c.Name].Type != c.Type:
			return fmt.Errorf("%s is a %s diagram and cannot change type", c.Name, p.current[c.Name].Type)
		}
		seen[c.Name] = true
		if err := validIR(c.IR, c.Type); err != nil {
			return fmt.Errorf("%s: %v", c.Name, err)
		}
	}
	for _, n := range d.Deleted {
		_, exists := p.current[n]
		_, delivered := done[n]
		switch {
		case !exists && !delivered:
			return fmt.Errorf("%q cannot be deleted: it is not a diagram", clean(n, 60))
		case !delivered && !slicesContains(editable, n):
			return fmt.Errorf("%s was not editable in this call: it cannot be deleted", n)
		case seen[n]:
			return fmt.Errorf("%s is both delivered and deleted", n)
		}
	}
	return nil
}

// finish takes a candidate through finalize, the repairs and the visual
// review.
func (s *Service) finish(ctx context.Context, sp Spec, run *Run) (Diagram, error) {
	var d Diagram
	var res archify.FinalizeResult
	for attempt := 0; ; attempt++ {
		var err error
		d, res, err = s.render(ctx, sp, true)
		if err != nil {
			return d, err
		}
		if res.OK {
			break
		}
		if attempt == 2 {
			return d, refusal{fmt.Errorf("archify still refuses %s after two repairs (%s): %s", sp.Name, res.FailedGate, diagSummary(res.Diagnostics, 3))}
		}
		diags, _ := json.Marshal(res.Diagnostics)
		rep, err := s.ask(ctx, perfiles.Call{Agent: "diagrams", Mode: "repair", Link: "/infrastructure/map", Subject: "Map: " + sp.Name,
			User: fmt.Sprintf("Diagram %s (%s) failed archify's %s gate.\n\nIts IR:\n%s\n\narchify's diagnostics:\n%s",
				sp.Name, sp.Type, res.FailedGate, llm.WrapWhole("diagram "+sp.Name, string(sp.IR)), llm.WrapWhole("archify diagnostics", string(diags))),
			Outcome: irOutcome(sp.Type)}, run)
		if err != nil {
			return d, fmt.Errorf("%w of %s: %w", errRepair, sp.Name, err)
		}
		sp.IR = answerIR(rep.Text)
	}
	if len(res.Captures) == 0 {
		return d, nil
	}
	var imgs []llm.Image
	for _, c := range res.Captures {
		imgs = append(imgs, llm.Image{Mime: "image/png", Data: c.PNG})
	}
	visual, _ := json.Marshal(res.Visual)
	rep, err := s.ask(ctx, perfiles.Call{Agent: "diagrams", Mode: "review", Link: "/infrastructure/map", Subject: "Map: " + sp.Name, Images: imgs,
		User: fmt.Sprintf("Diagram %s (%s) passed archify. The images are its screenshots at 1440×900, light theme first, then dark.\n\nIts IR:\n%s\n\narchify's review signals:\n%s\n\nThe browser check's findings:\n%s",
			sp.Name, sp.Type, llm.WrapWhole("diagram "+sp.Name, string(sp.IR)), llm.WrapWhole("archify review", string(orEmpty(res.Review))), llm.WrapWhole("archify visual check", string(visual))),
		Outcome: func(a string) (string, error) {
			var v struct {
				OK bool            `json:"ok"`
				IR json.RawMessage `json:"ir"`
			}
			if err := json.Unmarshal([]byte(jsonObject(a)), &v); err != nil {
				return "", fmt.Errorf("%w: %v", errAnswer, err)
			}
			if len(v.IR) > 0 {
				if err := validIR(v.IR, sp.Type); err != nil {
					return "", err
				}
				return "moved", nil
			}
			return "ok", nil
		}}, run)
	if err != nil {
		// The review is advice: the diagram already passed.
		return d, nil
	}
	ir := answerIR(rep.Text)
	if len(ir) == 0 {
		return d, nil
	}
	moved := sp
	moved.IR = ir
	d2, res2, err := s.render(ctx, moved, false)
	if err != nil || !res2.OK || crossings(res2.Review) > crossings(res.Review) {
		return d, nil // the placement round made it worse: keep the one that passed
	}
	return d2, nil
}

func irOutcome(typ string) func(string) (string, error) {
	return func(a string) (string, error) {
		ir := answerIR(a)
		if len(ir) == 0 {
			return "", fmt.Errorf("%w: it has no ir", errAnswer)
		}
		if err := validIR(ir, typ); err != nil {
			return "", err
		}
		return "repaired", nil
	}
}

func answerIR(a string) json.RawMessage {
	var v struct {
		IR json.RawMessage `json:"ir"`
	}
	json.Unmarshal([]byte(jsonObject(a)), &v)
	return v.IR
}

func orEmpty(b json.RawMessage) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage("{}")
	}
	return b
}

// crossings is archify's count of routes that still cross (its review
// signals), to tell whether a placement round made things worse.
func crossings(review json.RawMessage) int {
	var v struct {
		Visual struct {
			Signals struct {
				Crossovers int `json:"resolvedCrossovers"`
				Bends      int `json:"routesOverSuggestedBends"`
			} `json:"signals"`
		} `json:"visualReviewRecommendation"`
	}
	json.Unmarshal(review, &v)
	return v.Visual.Signals.Crossovers*10 + v.Visual.Signals.Bends
}

func langName(lang string) string {
	if lang == "es" {
		return `Spanish (meta.locale "es")`
	}
	return `English (meta.locale "en")`
}

// message is the user part of a regenerate call: what is editable and why,
// the person's request, the changes, the facts, the diagrams and archify's
// reference. Everything that comes from the homelab goes as untrusted data.
func (s *Service) message(p *plan, editable []string, refs map[string]archify.Reference, problems []string, done map[string]Diagram) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Language of the diagrams' text: %s.\n\n", langName(p.lang))
	b.WriteString("Editable diagrams in this call (and why):\n")
	for _, n := range editable {
		fmt.Fprintf(&b, "- %s: %s\n", n, p.affected[n])
	}
	var ro []string
	for n, d := range p.current {
		if !slicesContains(editable, n) {
			ro = append(ro, fmt.Sprintf("- %s (%s): %s", n, d.Type, d.Title))
		}
	}
	sort.Strings(ro)
	if len(ro) > 0 {
		b.WriteString("\nRead-only diagrams (do not deliver or delete them; link to them by name.html if useful):\n")
		b.WriteString(llm.WrapWhole("read-only diagrams", strings.Join(ro, "\n")) + "\n")
	}
	if len(p.gone) > 0 {
		fmt.Fprintf(&b, "\nThese diagrams drew a machine that is gone and will be deleted: %s.\n", strings.Join(p.gone, ", "))
	}
	if p.analysis {
		fmt.Fprintf(&b, "\nANALYSIS: this call looks at the whole homelab. Keep the diagrams true and, as your instructions say under \"Topic diagrams\", add, update or delete the topic diagrams the facts support. Room for new diagrams: %d (at most %d in all).\n",
			room(p), MaxDiagrams)
	}
	if ins := strings.TrimSpace(p.opts.Instructions); ins != "" {
		b.WriteString("\nPERSON'S REQUEST (from the person who runs Farranest; follow it within your rules):\n")
		b.WriteString(clean(ins, MaxInstructions) + "\n")
	}
	if p.prev != nil {
		added, removed := p.facts.Diff(*p.prev)
		if len(added)+len(removed) > 0 {
			ch, _ := json.Marshal(map[string][]string{"added": added, "removed": removed})
			b.WriteString("\nWhat changed in the facts since the last good generation (lines: scope|kind|…):\n")
			b.WriteString(llm.WrapWhole("fact changes", string(ch)) + "\n")
		}
	}
	var apps []string
	for _, a := range Apps(p.facts) {
		apps = append(apps, a.Key+" ("+strings.Join(a.Machines, ", ")+")")
	}
	facts, _ := json.Marshal(map[string]any{"facts": p.facts, "apps": apps})
	b.WriteString("\nThe homelab's facts, and the apps that must each be visible in some diagram:\n")
	b.WriteString(llm.WrapWhole("homelab facts", string(facts)) + "\n")
	for _, n := range editable {
		if d, ok := p.current[n]; ok {
			fmt.Fprintf(&b, "\nDiagram %s in force (%s, drawn by %s):\n%s\n", n, d.Type, d.By, llm.WrapWhole("diagram "+n, d.IR))
			if d.Story != "" {
				fmt.Fprintf(&b, "Its story brief:\n%s\n", llm.WrapWhole("story "+n, d.Story))
			}
		}
		if sp, ok := p.specs[n]; ok {
			fmt.Fprintf(&b, "\nDiagram %s as the rules draw it from today's facts (%s):\n%s\n", n, sp.Type, llm.WrapWhole("rules diagram "+n, string(sp.IR)))
		}
	}
	if len(problems) > 0 {
		b.WriteString("\nYour previous answer was not kept. Fix exactly this and deliver again (diagrams you delivered that passed are listed after):\n")
		b.WriteString(llm.WrapWhole("problems", strings.Join(problems, "\n")) + "\n")
		for _, d := range values(done) {
			fmt.Fprintf(&b, "Delivered and passed: %s:\n%s\n", d.Name, llm.WrapWhole("diagram "+d.Name, d.IR))
		}
	}
	types := make([]string, 0, len(refs))
	for t := range refs {
		types = append(types, t)
	}
	sort.Strings(types)
	for i, t := range types {
		r := refs[t]
		if i == 0 {
			fmt.Fprintf(&b, "\n# archify %s reference\n\n## Authoring defaults\n%s\n\n## Common schema\n%s\n", r.Version, r.AuthoringDefaults, r.CommonSchema)
			fmt.Fprintf(&b, "\n## Built-in brand marks (the only values `brand` may take)\n%s\n", strings.Join(r.Brands, ", "))
			if p.analysis && r.StoryAuthoring != "" {
				fmt.Fprintf(&b, "\n## Story authoring (the `story` brief)\n%s\n", r.StoryAuthoring)
			}
		}
		fmt.Fprintf(&b, "\n## %s schema\n%s\n\n## %s example (shape only, not facts)\n%s\n", t, r.Schema, t, r.Example)
		if r.LayoutRepair != "" {
			fmt.Fprintf(&b, "\n## Architecture layout repair\n%s\n", r.LayoutRepair)
		}
	}
	return b.String()
}
