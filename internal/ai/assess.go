package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"

	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/upd"
)

// Options: Agents makes the calls (internal/agentes): the update agent's
// prompt and model, the AI gate and the activity. Nil: no AI.
type Options struct {
	Agents perfiles.Runner
	Log    *slog.Logger
}

// Assessor implements upd.Assessor: heuristic always, AI on top when enabled.
type Assessor struct{ o Options }

func NewAssessor(o Options) *Assessor { return &Assessor{o: o} }

var riskRank = map[string]int{"low": 0, "medium": 1, "high": 2}

func maxRisk(a, b string) string {
	if riskRank[b] > riskRank[a] {
		return b
	}
	return a
}

var (
	reBreaking  = regexp.MustCompile(`(?i)\bbreaking\b|incompatib|no longer (supported|compatible)|removed support|ya no es compatible|cambio incompatible`) // spanish:ok matches Spanish release notes
	reMigration = regexp.MustCompile(`(?i)\bmigrat|\bschema\b|database (upgrade|change)|db upgrade|alembic|migraci[oó]n`)                                    // spanish:ok matches Spanish release notes
	reDeprecat  = regexp.MustCompile(`(?i)deprecat|obsolet`)                                                                                                 // spanish:ok matches Spanish release notes
	reEnvHint   = regexp.MustCompile(`(?i)\b(new|added|introduc|require|nueva|nuevo|añad|env|variable)`)                                                     // spanish:ok matches Spanish release notes
	reEnvName   = regexp.MustCompile(`\b[A-Z][A-Z0-9]*_[A-Z0-9_]*[A-Z0-9]\b`)
)

// matchingLines returns up to n trimmed lines that match re.
func matchingLines(text string, re *regexp.Regexp, n int) []string {
	out := []string{}
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "-*#> "))
		if l == "" || !re.MatchString(l) {
			continue
		}
		if len(l) > 160 {
			l = strings.ToValidUTF8(l[:160], "") + "…"
		}
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
		if len(out) == n {
			break
		}
	}
	return out
}

// Heuristic judges an update without AI: the kind of change and keywords in
// the release notes. It is the floor the AI cannot lower.
func Heuristic(image string, from, to upd.Candidate, notes *upd.ReleaseNotes) upd.Assessment {
	a := upd.Assessment{Risk: "low", Breaking: []string{}, Migrations: []string{}, NewEnv: []string{}, By: "heuristic"}
	if to.Change == "major" || to.Change == "other" {
		a.Risk = "medium"
	}
	label := to.Tag
	if from.Tag != "" && to.Tag != "" && from.Tag != to.Tag {
		label = from.Tag + " → " + to.Tag
	}
	// One full sentence per case, so the summary can be translated whole.
	var head string
	switch to.Change {
	case "digest":
		head = fmt.Sprintf("Same tag %s with a new image.", to.Tag)
	case "patch":
		head = fmt.Sprintf("Patch: %s.", label)
	case "minor":
		head = fmt.Sprintf("Minor version: %s.", label)
	case "major":
		head = fmt.Sprintf("Major version: %s.", label)
	default:
		head = fmt.Sprintf("Tag change: %s.", label)
	}
	if notes == nil {
		a.Summary = head + " No release notes: it is judged by the type of change only."
		return a
	}
	text := notes.Title + "\n" + notes.Body
	a.Breaking = matchingLines(text, reBreaking, 5)
	a.Migrations = matchingLines(text, reMigration, 5)
	deprecated := reDeprecat.MatchString(text)
	if len(a.Breaking) > 0 {
		a.Risk = "high"
	}
	if len(a.Migrations) > 0 || deprecated {
		a.Risk = maxRisk(a.Risk, "medium")
	}
	for _, l := range strings.Split(text, "\n") {
		if !reEnvHint.MatchString(l) {
			continue
		}
		for _, v := range reEnvName.FindAllString(l, -1) {
			if !slices.Contains(a.NewEnv, v) && len(a.NewEnv) < 10 {
				a.NewEnv = append(a.NewEnv, v)
			}
		}
	}
	if len(a.NewEnv) > 0 {
		a.Risk = maxRisk(a.Risk, "medium")
	}
	switch {
	case len(a.Breaking) > 0:
		a.Summary = head + " The notes announce breaking changes."
	case len(a.Migrations) > 0:
		a.Summary = head + " Includes data migrations."
	case deprecated:
		a.Summary = head + " Removes or deprecates features."
	case len(a.NewEnv) > 0:
		a.Summary = head + " Mentions environment variables: " + strings.Join(a.NewEnv, ", ") + "."
	default:
		a.Summary = head + " The notes mention no breaking changes or migrations."
	}
	return a
}

// shortImage is the last part of an image name: "immich-server".
func shortImage(image string) string {
	return image[strings.LastIndex(image, "/")+1:]
}

func userPrompt(image string, from, to upd.Candidate, notes *upd.ReleaseNotes) string {
	// The notes can't close the data block early.
	text := strings.NewReplacer("</notes>", "</ notes>", "<notes>", "< notes>").Replace(notes.Title + "\n" + notes.Body)
	return fmt.Sprintf("Image: %s\nCurrent version: %s\nNew version: %s\nType of change: %s\n\n<notes>\n%s\n</notes>",
		image, from.Tag, to.Tag, to.Change, text)
}

type aiAnswer struct {
	Summary    string   `json:"summary"`
	Risk       string   `json:"risk"`
	Breaking   []string `json:"breaking"`
	Migrations []string `json:"migrations"`
	NewEnv     []string `json:"newEnv"`
}

// parseAnswer accepts the JSON object alone or wrapped in a code fence, and
// validates every field.
func parseAnswer(s string) (aiAnswer, error) {
	s = strings.TrimSpace(s)
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j <= i {
		return aiAnswer{}, fmt.Errorf("the AI did not return JSON")
	}
	dec := json.NewDecoder(strings.NewReader(s[i : j+1]))
	dec.DisallowUnknownFields()
	var a aiAnswer
	if err := dec.Decode(&a); err != nil {
		return aiAnswer{}, fmt.Errorf("Invalid AI JSON: %w", err)
	}
	if _, ok := riskRank[a.Risk]; !ok {
		return aiAnswer{}, fmt.Errorf("Invalid AI risk: %q", a.Risk)
	}
	a.Summary = strings.TrimSpace(a.Summary)
	if a.Summary == "" {
		return aiAnswer{}, fmt.Errorf("the AI gave no summary")
	}
	if len(a.Summary) > 800 {
		a.Summary = strings.ToValidUTF8(a.Summary[:800], "") + "…"
	}
	clip := func(l []string) []string {
		out := []string{}
		for _, x := range l {
			x = strings.TrimSpace(x)
			if x == "" {
				continue
			}
			if len(x) > 200 {
				x = strings.ToValidUTF8(x[:200], "") + "…"
			}
			out = append(out, x)
			if len(out) == 10 {
				break
			}
		}
		return out
	}
	a.Breaking, a.Migrations, a.NewEnv = clip(a.Breaking), clip(a.Migrations), clip(a.NewEnv)
	return a, nil
}

func union(a, b []string) []string {
	out := append([]string{}, a...)
	for _, x := range b {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// Assess implements upd.Assessor. AI errors never fail the assessment: the
// heuristic stands alone.
func (s *Assessor) Assess(ctx context.Context, image string, from, to upd.Candidate, notes *upd.ReleaseNotes) (upd.Assessment, error) {
	h := Heuristic(image, from, to, notes)
	if s.o.Agents == nil || notes == nil {
		return h, nil
	}
	var a aiAnswer
	_, err := s.o.Agents.Run(ctx, perfiles.Call{Agent: "updates", Mode: "risk", User: userPrompt(image, from, to, notes),
		Subject: shortImage(image) + " " + from.Tag + " → " + to.Tag, Link: "/updates",
		Outcome: func(out string) (string, error) {
			var err error
			a, err = parseAnswer(out)
			return "Risk " + maxRisk(h.Risk, a.Risk), err
		},
		Fallback: func() string { return "Risk " + h.Risk }})
	if err == nil {
		return upd.Assessment{
			Summary:    a.Summary,
			Risk:       maxRisk(h.Risk, a.Risk),
			Breaking:   union(h.Breaking, a.Breaking),
			Migrations: union(h.Migrations, a.Migrations),
			NewEnv:     union(h.NewEnv, a.NewEnv),
			By:         "ai",
		}, nil
	}
	if errors.Is(err, perfiles.ErrOff) {
		return h, nil
	}
	if s.o.Log != nil {
		s.o.Log.Warn("AI assessment failed; the heuristic stands", "image", image, "tag", to.Tag, "err", err)
	}
	return h, nil
}
