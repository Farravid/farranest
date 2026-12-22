package ai

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/exam"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/upd"
)

// riskCase is a new version with its release notes.
type riskCase struct {
	exam.Case `yaml:",inline"`
	Image     string `yaml:"image"`
	From      string `yaml:"from"`
	To        string `yaml:"to"`
	Change    string `yaml:"change"`
	Text      string `yaml:"text"`
}

func (c *riskCase) versions() (from, to upd.Candidate, notes *upd.ReleaseNotes) {
	return upd.Candidate{Tag: c.From}, upd.Candidate{Tag: c.To, Change: c.Change}, &upd.ReleaseNotes{Title: c.To, Body: c.Text}
}

func assess(c *riskCase, a perfiles.Runner) string {
	from, to, notes := c.versions()
	// Without Log: it would name the case.
	r, err := NewAssessor(Options{Agents: a}).Assess(context.Background(), c.Image, from, to, notes)
	if err != nil || r.By != "ai" {
		return ""
	}
	return r.Risk
}

// TestExamRisk measures the update agent's reading of the release notes
// (internal/exam/README.md).
func TestExamRisk(t *testing.T) {
	exam.Run(t, exam.Exam{Name: "updates-risk", Order: []string{"low", "medium", "high"}, Agent: "updates", Modes: []string{"risk"}},
		func(t *testing.T, m *exam.Model, c *riskCase) string { return assess(c, m) })
}

func TestExamRiskFacts(t *testing.T) {
	for _, group := range []string{exam.Adjustment, exam.Reserved} {
		cases, err := exam.Load[riskCase](group, "updates-risk")
		if err != nil {
			t.Fatal(err)
		}
		for i := range cases {
			c := &cases[i]
			var question string
			assess(c, perfiles.Func(func(_ context.Context, _, user string) (string, error) {
				question = user
				return "", errors.New("only the question")
			}))
			for k, q := range c.Quotes {
				if !strings.Contains(question, q) {
					t.Errorf("%s: the agent does not get the quote %q", c.ID, k)
				}
			}
			// The rules are a floor: a case they already get right measures nothing.
			from, to, notes := c.versions()
			if h := Heuristic(c.Image, from, to, notes).Risk; h != "low" {
				t.Errorf("%s: the rules alone say %s", c.ID, h)
			}
		}
	}
}
