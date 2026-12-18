package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/upd"
)

// Fixer implements upd.Fixer: after an update fails and is reverted, it asks
// the AI for a change of the compose or .env (ARCHITECTURE.md, «Asistente de
// actualizaciones»). Secrets arrive masked; logs, diagnosis and notes are
// untrusted data in delimited blocks. The answer is only a proposal: Farranest
// validates it against the files and a person merges the PR.
type Fixer struct{ o Options }

func NewFixer(o Options) *Fixer { return &Fixer{o: o} }

// untrusted wraps text so it can't close its block early.
func untrusted(origin, text string) string {
	text = strings.NewReplacer("<<<", "‹‹‹", ">>>", "›››").Replace(text)
	return fmt.Sprintf("<<<datos_no_confiables origen=%q>>>\n%s\n<<<fin>>>", origin, text)
}

func fixPrompt(r upd.FixRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Imagen: %s\nServicio del compose: %s\nVersión que funcionaba: %s\nVersión que falló: %s\n\n", r.Image, r.Service, r.FromTag, r.ToTag)
	b.WriteString("Por qué se revirtió:\n" + untrusted("diagnóstico", r.Diagnosis) + "\n\n")
	if len(r.Logs) > 0 {
		b.WriteString("Líneas de error recientes del contenedor:\n" + untrusted("logs", strings.Join(r.Logs, "\n")) + "\n\n")
	}
	if r.Notes != "" {
		b.WriteString("Notas de la versión nueva:\n" + untrusted("notas de versión", r.Notes) + "\n\n")
	}
	for _, f := range r.Files {
		fmt.Fprintf(&b, "Fichero %s (%s):\n%s\n\n", f.Path, f.Kind, untrusted(f.Path, f.Content))
	}
	return b.String()
}

// ParseFix accepts the JSON object alone or in a code fence and checks its
// shape; whether the edits fit the files is checked by the caller.
func ParseFix(s string) (upd.FixAnswer, error) {
	s = strings.TrimSpace(s)
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j <= i {
		return upd.FixAnswer{}, fmt.Errorf("la IA no devolvió JSON")
	}
	dec := json.NewDecoder(strings.NewReader(s[i : j+1]))
	dec.DisallowUnknownFields()
	var a upd.FixAnswer
	if err := dec.Decode(&a); err != nil {
		return upd.FixAnswer{}, fmt.Errorf("JSON de IA no válido: %w", err)
	}
	a.Model = ""
	a.Explanation = strings.TrimSpace(a.Explanation)
	if a.Explanation == "" {
		return upd.FixAnswer{}, fmt.Errorf("la IA no explicó su propuesta")
	}
	if len(a.Explanation) > 2000 {
		a.Explanation = a.Explanation[:2000] + "…"
	}
	if _, ok := riskRank[a.Confidence]; !ok {
		a.Confidence = "low"
	}
	if len(a.Edits) > 10 || len(a.Env) > 10 {
		return upd.FixAnswer{}, fmt.Errorf("la IA propone demasiados cambios")
	}
	if a.Edits == nil {
		a.Edits = []upd.FixEdit{}
	}
	if a.Env == nil {
		a.Env = []upd.FixEnv{}
	}
	return a, nil
}

// ProposeFix implements upd.Fixer.
func (f *Fixer) ProposeFix(ctx context.Context, r upd.FixRequest) (upd.FixAnswer, error) {
	if f.o.Agents == nil {
		return upd.FixAnswer{}, upd.ErrAIOff
	}
	var a upd.FixAnswer
	reply, err := f.o.Agents.Run(ctx, perfiles.Call{Agent: "actualizaciones", Mode: "arreglo", User: fixPrompt(r),
		Subject: r.Subject, Link: r.Link, Ref: r.Ref,
		Outcome: func(out string) (string, error) {
			var err error
			if a, err = ParseFix(out); err != nil {
				return "", err
			}
			if len(a.Edits)+len(a.Env) == 0 {
				return "sin cambios, confianza " + a.Confidence, nil
			}
			return fmt.Sprintf("%d cambios, confianza %s", len(a.Edits)+len(a.Env), a.Confidence), nil
		}})
	if errors.Is(err, perfiles.ErrOff) {
		return upd.FixAnswer{}, upd.ErrAIOff
	}
	if err != nil {
		return upd.FixAnswer{}, err
	}
	a.Model = reply.Model
	return a, nil
}
