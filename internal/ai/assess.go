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
	reBreaking  = regexp.MustCompile(`(?i)\bbreaking\b|incompatib|no longer (supported|compatible)|removed support|ya no es compatible|cambio incompatible`)
	reMigration = regexp.MustCompile(`(?i)\bmigrat|\bschema\b|database (upgrade|change)|db upgrade|alembic|migraci[oó]n`)
	reDeprecat  = regexp.MustCompile(`(?i)deprecat|obsolet`)
	reEnvHint   = regexp.MustCompile(`(?i)\b(new|added|introduc|require|nueva|nuevo|añad|env|variable)`)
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
			l = l[:160] + "…"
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
	var parts []string
	label := to.Tag
	if from.Tag != "" && to.Tag != "" && from.Tag != to.Tag {
		label = from.Tag + " → " + to.Tag
	}
	switch to.Change {
	case "digest":
		parts = append(parts, fmt.Sprintf("Misma etiqueta %s con una imagen nueva.", to.Tag))
	case "patch", "minor", "major":
		names := map[string]string{"patch": "Parche", "minor": "Versión menor", "major": "Versión mayor"}
		parts = append(parts, fmt.Sprintf("%s: %s.", names[to.Change], label))
	default:
		parts = append(parts, fmt.Sprintf("Cambio de etiqueta: %s.", label))
	}
	if notes == nil {
		parts = append(parts, "Sin notas de versión: se evalúa solo por el tipo de cambio.")
		a.Summary = strings.Join(parts, " ")
		return a
	}
	text := notes.Title + "\n" + notes.Body
	if a.Breaking = matchingLines(text, reBreaking, 5); len(a.Breaking) > 0 {
		a.Risk = "high"
		parts = append(parts, "Las notas anuncian cambios incompatibles.")
	}
	if a.Migrations = matchingLines(text, reMigration, 5); len(a.Migrations) > 0 {
		a.Risk = maxRisk(a.Risk, "medium")
		parts = append(parts, "Incluye migraciones de datos.")
	}
	if reDeprecat.MatchString(text) {
		a.Risk = maxRisk(a.Risk, "medium")
		parts = append(parts, "Retira o desaconseja funciones.")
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
		parts = append(parts, "Menciona variables de entorno: "+strings.Join(a.NewEnv, ", ")+".")
	}
	if len(parts) == 1 {
		parts = append(parts, "Las notas no mencionan cambios incompatibles ni migraciones.")
	}
	a.Summary = strings.Join(parts, " ")
	return a
}

// shortImage is the last part of an image name: «immich-server».
func shortImage(image string) string {
	return image[strings.LastIndex(image, "/")+1:]
}

func userPrompt(image string, from, to upd.Candidate, notes *upd.ReleaseNotes) string {
	body := notes.Body
	// The notes can't close the data block early.
	body = strings.NewReplacer("</notas>", "</ notas>", "<notas>", "< notas>").Replace(body)
	return fmt.Sprintf("Imagen: %s\nVersión actual: %s\nVersión nueva: %s\nTipo de cambio: %s\n\n<notas>\n%s\n%s\n</notas>",
		image, from.Tag, to.Tag, to.Change, notes.Title, body)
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
		return aiAnswer{}, fmt.Errorf("la IA no devolvió JSON")
	}
	dec := json.NewDecoder(strings.NewReader(s[i : j+1]))
	dec.DisallowUnknownFields()
	var a aiAnswer
	if err := dec.Decode(&a); err != nil {
		return aiAnswer{}, fmt.Errorf("JSON de IA no válido: %w", err)
	}
	if _, ok := riskRank[a.Risk]; !ok {
		return aiAnswer{}, fmt.Errorf("riesgo de IA no válido: %q", a.Risk)
	}
	a.Summary = strings.TrimSpace(a.Summary)
	if a.Summary == "" {
		return aiAnswer{}, fmt.Errorf("la IA no dio resumen")
	}
	if len(a.Summary) > 800 {
		a.Summary = a.Summary[:800] + "…"
	}
	clip := func(l []string) []string {
		out := []string{}
		for _, x := range l {
			x = strings.TrimSpace(x)
			if x == "" {
				continue
			}
			if len(x) > 200 {
				x = x[:200] + "…"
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
	_, err := s.o.Agents.Run(ctx, perfiles.Call{Agent: "actualizaciones", Mode: "riesgo", User: userPrompt(image, from, to, notes),
		Subject: shortImage(image) + " " + from.Tag + " → " + to.Tag, Link: "/updates",
		Outcome: func(out string) (string, error) {
			var err error
			a, err = parseAnswer(out)
			return "riesgo " + maxRisk(h.Risk, a.Risk), err
		},
		Fallback: func() string { return "riesgo " + h.Risk }})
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
		s.o.Log.Warn("evaluación por IA fallida; queda la heurística", "image", image, "tag", to.Tag, "err", err)
	}
	return h, nil
}
