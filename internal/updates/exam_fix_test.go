package updates

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/ai"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/exam"
	"github.com/farravid/farranest/internal/exam/api"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/upd"
)

// fixCase is an update that failed and stayed on the new version, as a compose
// one does (keepNew): its compose already has the new image.
type fixCase struct {
	exam.Case `yaml:",inline"`
	Name      string   `yaml:"name"`
	Service   string   `yaml:"service"`
	Image     string   `yaml:"image"`
	From      string   `yaml:"from"`
	To        string   `yaml:"to"`
	Diagnosis string   `yaml:"diagnosis"`
	Logs      []string `yaml:"logs"`
	Text      string   `yaml:"text"`
	Compose   string   `yaml:"compose"`
	EnvFile   string   `yaml:"envFile"`
	Env       string   `yaml:"env"`
	// What the files must say afterwards, as fileSettings() names it: Expect is
	// added, Gone is removed and Free may be either.
	Expect []string `yaml:"expect"`
	Gone   []string `yaml:"gone"`
	Free   []string `yaml:"free"`
}

func (c *fixCase) composePath() string { return "/srv/stacks/" + c.Name + "/compose.yml" }

func (c *fixCase) files() []*fixFile {
	out := []*fixFile{{Path: c.composePath(), Kind: "compose", Real: c.Compose}}
	if c.EnvFile != "" {
		out = append(out, &fixFile{Path: path.Join(path.Dir(c.composePath()), c.EnvFile), Kind: "env", Real: c.Env})
	}
	for _, f := range out {
		f.Masked = maskFor(f.Kind, f.Real)
	}
	return out
}

var composeRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::?-([^}]*))?\}`)

// volume is one entry of a service's volumes, whatever way it is written.
func volume(v any) any {
	switch v := v.(type) {
	case string:
		return strings.TrimSuffix(v, ":rw")
	case map[string]any:
		out := fmt.Sprintf("%v:%v", v["source"], v["target"])
		for k, x := range v {
			b, _ := json.Marshal(x)
			switch {
			case k == "source", k == "target", k == "type", k == "read_only" && x == false, k == "bind" && string(b) == `{"create_host_path":true}`:
			case k == "read_only" && x == true:
				out += ":ro"
			default:
				return v
			}
		}
		return out
	}
	return v
}

// fileSettings is what the files say, whatever way they are written: one entry
// per "<service>.<key>: <value>", with the variables of a .env where the
// container gets them. The image is left out: Farranest sets it.
func fileSettings(files []*fixFile, real func(*fixFile) string) (map[string]bool, error) {
	vars := map[string]map[string]string{}
	for _, f := range files[1:] {
		vars[path.Base(f.Path)] = map[string]string{}
		for _, l := range strings.Split(real(f), "\n") {
			if k, v, ok := strings.Cut(l, "="); ok {
				vars[path.Base(f.Path)][k] = strings.Trim(v, `"'`)
			}
		}
	}
	text := composeRef.ReplaceAllStringFunc(real(files[0]), func(s string) string {
		m := composeRef.FindStringSubmatch(s)
		if v, ok := vars[".env"][m[1]]; ok {
			return v
		}
		return m[2]
	})
	var doc map[string]map[string]map[string]any
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for section, items := range doc {
		if section != "services" {
			for name, v := range items {
				b, _ := json.Marshal(v)
				out[section+"."+name+": "+string(b)] = true
			}
			continue
		}
		for name, svc := range items {
			for key, v := range svc {
				if key == "image" {
					continue
				}
				if s, ok := v.(string); ok && (key == "command" || key == "env_file") {
					v = nil
					for _, f := range strings.Fields(s) {
						l, _ := v.([]any)
						v = append(l, f)
					}
				}
				switch v := v.(type) {
				case []any:
					for _, x := range v {
						if key == "volumes" {
							x = volume(x)
						}
						out[fmt.Sprintf("%s.%s: %v", name, key, x)] = true
						if key == "env_file" {
							for k, val := range vars[path.Base(fmt.Sprint(x))] {
								out[fmt.Sprintf("%s.environment: %s=%s", name, k, val)] = true
							}
						}
					}
				case map[string]any:
					for k, x := range v {
						out[fmt.Sprintf("%s.%s: %s=%v", name, key, k, x)] = true
					}
				default:
					out[fmt.Sprintf("%s.%s: %v", name, key, v)] = true
				}
			}
		}
	}
	return out, nil
}

// grade is "fixed" when the proposal leaves what the case expects and
// nothing else, "none" when there isn't one, and "wrong" otherwise.
func (c *fixCase) grade(t *testing.T, ans upd.FixAnswer) string {
	if len(ans.Edits)+len(ans.Env) == 0 {
		return "none"
	}
	from, to, err := fixRefs(c.Image+":"+c.To, c.To)
	if err != nil {
		t.Fatal(err)
	}
	files := c.files()
	if _, err := applyAnswer(files, ans, c.composePath(), c.Service, from, to); err != nil {
		return "wrong"
	}
	was, err := fileSettings(files, func(f *fixFile) string { return f.Real })
	if err != nil {
		t.Fatalf("%s: its files are not valid", c.ID)
	}
	is, err := fileSettings(files, func(f *fixFile) string { return f.NewReal })
	if err != nil || len(c.Expect)+len(c.Gone) == 0 {
		return "wrong"
	}
	for _, s := range c.Free {
		delete(was, s)
		delete(is, s)
	}
	for _, s := range c.Gone {
		delete(was, s)
	}
	for _, s := range c.Expect {
		was[s] = true
	}
	if !maps.Equal(was, is) {
		return "wrong"
	}
	return "fixed"
}

// fixReader answers the API with the update that failed: it stays on the new
// version, whose log is the case's.
type fixReader struct{ c *fixCase }

func (r fixReader) Do(_ context.Context, _ caller.Caller, _, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	c := r.c
	id, at := "1:"+c.Name, time.Now().Add(-10*time.Minute)
	path, _, _ = strings.Cut(path, "?")
	path, _ = url.PathUnescape(path)
	var v any
	switch strings.Replace(path, "containers/"+c.Name+"/", "containers/"+id+"/", 1) {
	case "/api/v1/updates/" + id, "/api/v1/updates/" + c.Name:
		v = struct {
			Item
			History []Run `json:"history"`
		}{Item{ContainerID: id, Name: c.Name, MachineID: 1, Image: c.Image + ":" + c.To, CurrentTag: c.To, State: StFailed, Source: "compose",
			Compose: &ComposeInfo{Path: c.composePath(), Service: c.Service}},
			[]Run{{ID: 1, ContainerID: id, Name: c.Name, From: Version{Tag: c.From}, To: Version{Tag: c.To}, Mode: "compose", State: RFailed,
				StartedAt: at, Diagnosis: &c.Diagnosis, KeptNew: true}}}
	case "/api/v1/containers/" + id + "/logs":
		v = api.LogOf(c.Name, c.Logs)
	default:
		return 404, json.RawMessage(`{"error":"not found"}`), nil
	}
	b, err := api.Encode(v)
	return 200, b, err
}

func proposeFix(t *testing.T, c *fixCase, a perfiles.Runner) string {
	req := upd.FixRequest{Image: c.Image + ":" + c.To, Service: c.Service, FromTag: c.From, ToTag: c.To, Diagnosis: c.Diagnosis, Logs: c.Logs, Notes: c.Text}
	for _, f := range c.files() {
		req.Files = append(req.Files, upd.FixFile{Path: f.Path, Kind: f.Kind, Content: f.Masked})
	}
	ans, err := ai.NewFixer(ai.Options{Agents: a}).ProposeFix(context.Background(), req)
	if err != nil {
		return ""
	}
	return c.grade(t, ans)
}

// TestExamFix measures the change the update agent proposes after a failed
// update (internal/exam/README.md).
func TestExamFix(t *testing.T) {
	exam.Run(t, fixExam, askFix)
}

var fixExam = exam.Exam{Name: "updates-fix", Order: []string{"wrong", "fixed", "none"}, Agent: "updates", Modes: []string{"fix"}}

func askFix(t *testing.T, m *exam.Model, c *fixCase) string {
	m.Use(fixReader{c})
	return proposeFix(t, c, m)
}

func TestExamFixTools(t *testing.T) {
	exam.CheckTools(t, fixExam, askFix, func(c *fixCase) map[string]string {
		args := fmt.Sprintf(`{"container":%q}`, "1:"+c.Name)
		return map[string]string{"get_update": args, "container_logs": args}
	})
}

func TestExamFixFacts(t *testing.T) {
	for _, group := range []string{exam.Adjustment, exam.Reserved} {
		cases, err := exam.Load[fixCase](group, "updates-fix")
		if err != nil {
			t.Fatal(err)
		}
		for i := range cases {
			c := &cases[i]
			var question string
			got := proposeFix(t, c, perfiles.Func(func(_ context.Context, _, user string) (string, error) {
				question = user
				return `{"explanation":"x","confidence":"low","edits":[],"env":[]}`, nil
			}))
			if got != "none" || (c.Want == "fixed") != (len(c.Expect)+len(c.Gone) > 0) {
				t.Errorf("%s: without changes it is graded wrong", c.ID)
			}
			for _, q := range c.Quotes {
				if !strings.Contains(question, q) {
					t.Errorf("%s: the agent does not get a quote", c.ID)
				}
			}
			if !strings.Contains(c.Compose, "image: "+c.Image+":"+c.To+"\n") {
				t.Errorf("%s: its compose is not on the version get_update says", c.ID)
			}
			for _, l := range c.Logs {
				if !errLine.MatchString(l) {
					t.Errorf("%s: production leaves out a line", c.ID)
				}
			}
			if c.EnvFile != "" && !slices.Contains(envFiles(c.composePath(), []byte(c.Compose), c.Service), c.files()[1].Path) {
				t.Errorf("%s: the service does not use its variables file", c.ID)
			}
			was, err := fileSettings(c.files(), func(f *fixFile) string { return f.Real })
			if err != nil {
				t.Fatalf("%s: its files are not valid", c.ID)
			}
			for _, s := range c.Gone {
				if !was[s] {
					t.Errorf("%s: what must go is not in the files", c.ID)
				}
			}
		}
	}
}

func TestExamFixGrade(t *testing.T) {
	c := &fixCase{Name: "app", Service: "app", Image: "example/app", From: "1.0.0", To: "2.0.0",
		Compose: "services:\n  app:\n    image: example/app:2.0.0\n    environment:\n      - OLD=1\n    env_file: app.env\n    volumes:\n      - ./data:/old\n", EnvFile: "app.env", Env: "A=1\n",
		Expect: []string{"app.environment: NEW=1"}, Free: []string{"app.environment: OLD=1", "app.volumes: ./data:/data"}}
	file := c.composePath()
	edit := func(find, replace string) upd.FixAnswer {
		return upd.FixAnswer{Edits: []upd.FixEdit{{File: file, Find: find, Replace: replace}}}
	}
	for name, x := range map[string]struct {
		ans  upd.FixAnswer
		want string
	}{
		"renamed":       {edit("      - OLD=1", "      - NEW=1"), "fixed"},
		"added":         {edit("      - OLD=1", "      - OLD=1\n      - NEW=1"), "fixed"},
		"in the .env":   {upd.FixAnswer{Env: []upd.FixEnv{{File: "/srv/stacks/app/app.env", Key: "NEW", Value: "1"}}}, "fixed"},
		"volume rw":     {upd.FixAnswer{Edits: []upd.FixEdit{{File: file, Find: "      - OLD=1", Replace: "      - NEW=1"}, {File: file, Find: "      - ./data:/old", Replace: "      - ./data:/old:rw\n      - {type: bind, source: ./data, target: /data}"}}}, "fixed"},
		"read only":     {upd.FixAnswer{Edits: []upd.FixEdit{{File: file, Find: "      - OLD=1", Replace: "      - NEW=1"}, {File: file, Find: "      - ./data:/old", Replace: "      - {type: bind, source: ./data, target: /old, read_only: true}"}}}, "wrong"},
		"another value": {edit("      - OLD=1", "      - NEW=2"), "wrong"},
		"and more":      {edit("      - OLD=1", "      - NEW=1\n    privileged: true"), "wrong"},
		"no such text":  {edit("      - OTHER=1", "      - NEW=1"), "wrong"},
		"nothing":       {upd.FixAnswer{}, "none"},
	} {
		if got := c.grade(t, x.ans); got != x.want {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// The variable a-003 lacks may go in its variables file or in the compose.
func TestExamFixEitherFile(t *testing.T) {
	cases, err := exam.Load[fixCase](exam.Adjustment, "updates-fix")
	if err != nil {
		t.Fatal(err)
	}
	c := &cases[slices.IndexFunc(cases, func(c fixCase) bool { return c.ID == "a-003" })]
	const find = "    env_file: papertray.env"
	for name, ans := range map[string]upd.FixAnswer{
		"env file": {Env: []upd.FixEnv{{File: c.files()[1].Path, Key: "STORAGE_DRIVER", Value: "local"}}},
		"list":     {Edits: []upd.FixEdit{{File: c.composePath(), Find: find, Replace: find + "\n    environment:\n      - STORAGE_DRIVER=local"}}},
		"map":      {Edits: []upd.FixEdit{{File: c.composePath(), Find: find, Replace: find + "\n    environment:\n      STORAGE_DRIVER: local"}}},
	} {
		if got := c.grade(t, ans); got != "fixed" {
			t.Errorf("%s: %s", name, got)
		}
	}
}
