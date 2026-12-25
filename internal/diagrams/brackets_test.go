package diagrams

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/perfiles"
)

func TestFixBrackets(t *testing.T) {
	const good = `{"diagrams":[{"name":"a","ir":{"cards":[{"items":["x, \"y\": [1}"]}]}},{"name":"b","ir":{}}],"deleted":[],"summary":"s"}`
	for name, c := range map[string]struct{ in, want string }{
		"valid":                                  {good, good},
		"the list left open before the next key": {strings.Replace(good, `}],"deleted"`, `},"deleted"`, 1), good},
		"one brace too many between two items":   {strings.Replace(good, `}]}},{`, `}]}}},{`, 1), good},
		"a list left open before a brace":        {strings.Replace(good, `[1}"]}]`, `[1}"]}`, 1), good},
		"an object left open before a bracket":   {strings.Replace(good, `"ir":{}}]`, `"ir":{}]`, 1), good},
		"two slips":                              {strings.NewReplacer(`}]}},{`, `}]}}},{`, `}],"deleted"`, `},"deleted"`).Replace(good), good},
		"cut short":                              {`{"diagrams":[{"name":"a","ir":{"cards":[]}`, `{"diagrams":[{"name":"a","ir":{"cards":[]}`},
		"not JSON":                               {`{nothing to change}`, `{nothing to change}`},
		"empty":                                  {"", ""},
	} {
		if got := fixBrackets(c.in); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, c.want)
		}
	}
}

// An answer whose only fault is a bracket is used as it is, without a second
// call.
func TestAIPassMendsABracket(t *testing.T) {
	model := &fakeModel{}
	model.reply = func(perfiles.Call, int) string {
		return `{"diagrams": [], "deleted": []], "summary": "Nothing changes."}`
	}
	s, _ := newService(t, demoGraph(t), model)
	ctx := context.Background()
	if err := s.Regenerate(ctx, Options{Scope: "changed"}); err != nil {
		t.Fatal(err)
	}
	if got := model.modes(); fmt.Sprint(got) != "[regenerate]" {
		t.Fatalf("calls %v", got)
	}
	if st := s.Store.State(ctx); st.Last.Error != "" || st.Last.Summary != "Nothing changes." {
		t.Fatalf("run %+v", st.Last)
	}
}
