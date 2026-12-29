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
// the AI for a change of the compose or .env (ARCHITECTURE.md, "Update
// assistant"). Secrets arrive masked; logs, diagnosis and notes are
// untrusted data in delimited blocks. The answer is only a proposal: Farranest
// validates it against the files and a person merges the PR.
type Fixer struct{ o Options }

func NewFixer(o Options) *Fixer { return &Fixer{o: o} }

// untrusted wraps text so it can't close its block early.
func untrusted(origin, text string) string {
	text = strings.NewReplacer("<<<", "‹‹‹", ">>>", "›››").Replace(text)
	return fmt.Sprintf("<<<untrusted_data origin=%q>>>\n%s\n<<<end>>>", origin, text)
}

func fixPrompt(r upd.FixRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Image: %s\nCompose service: %s\nVersion that worked: %s\nVersion that failed: %s\n\n", r.Image, r.Service, r.FromTag, r.ToTag)
	b.WriteString("Why it was rolled back:\n" + untrusted("diagnosis", r.Diagnosis) + "\n\n")
	if len(r.Logs) > 0 {
		b.WriteString("Recent error lines of the container:\n" + untrusted("logs", strings.Join(r.Logs, "\n")) + "\n\n")
	}
	if r.Notes != "" {
		b.WriteString("Notes of the new version:\n" + untrusted("release notes", r.Notes) + "\n\n")
	}
	for _, f := range r.Files {
		fmt.Fprintf(&b, "File %s (%s):\n%s\n\n", f.Path, f.Kind, untrusted(f.Path, f.Content))
	}
	return b.String()
}

// ParseFix accepts the JSON object alone or in a code fence and checks its
// shape; whether the edits fit the files is checked by the caller.
func ParseFix(s string) (upd.FixAnswer, error) {
	s = strings.TrimSpace(s)
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j <= i {
		return upd.FixAnswer{}, fmt.Errorf("the AI did not return JSON")
	}
	dec := json.NewDecoder(strings.NewReader(s[i : j+1]))
	dec.DisallowUnknownFields()
	var a upd.FixAnswer
	if err := dec.Decode(&a); err != nil {
		return upd.FixAnswer{}, fmt.Errorf("Invalid AI JSON: %w", err)
	}
	a.Model = ""
	a.Explanation = strings.TrimSpace(a.Explanation)
	if a.Explanation == "" {
		return upd.FixAnswer{}, fmt.Errorf("the AI did not explain its proposal")
	}
	if len(a.Explanation) > 2000 {
		a.Explanation = strings.ToValidUTF8(a.Explanation[:2000], "") + "…"
	}
	if _, ok := riskRank[a.Confidence]; !ok {
		a.Confidence = "low"
	}
	if len(a.Edits) > 10 || len(a.Env) > 10 {
		return upd.FixAnswer{}, fmt.Errorf("the AI proposes too many changes")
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
	reply, err := f.o.Agents.Run(ctx, perfiles.Call{Agent: "updates", Mode: "fix", User: fixPrompt(r),
		Subject: r.Subject, Link: r.Link, Ref: r.Ref,
		Outcome: func(out string) (string, error) {
			var err error
			if a, err = ParseFix(out); err != nil {
				return "", err
			}
			switch n := len(a.Edits) + len(a.Env); n {
			case 0:
				return fmt.Sprintf("No changes, confidence %s", a.Confidence), nil
			case 1:
				return fmt.Sprintf("1 change, confidence %s", a.Confidence), nil
			default:
				return fmt.Sprintf("%d changes, confidence %s", n, a.Confidence), nil
			}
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
