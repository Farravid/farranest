package updates

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/gitops"
	"github.com/farravid/farranest/internal/redact"
	"github.com/farravid/farranest/internal/upd"
)

// Files of a fix proposal: what the AI sees (secrets masked), how its answer
// is checked and applied to the real files, and the diff the person reviews
// (ARCHITECTURE.md, "Update assistant").

var (
	envKey     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	plainValue = regexp.MustCompile(`^[A-Za-z0-9_./:@,+-]*$`)
	// envLine is an assignment of a .env file.
	envLine = redact.EnvLine
)

// splitKeep splits into lines, keeping a trailing "\r" out of the text.
func splitKeep(s string) []string { return strings.Split(s, "\n") }

func maskFor(kind, s string) string {
	if kind == "env" {
		return redact.Env(s)
	}
	// Compose goes by the name a line starts with; Config also finds the ones
	// further in («environment: [A_PASSWORD=x]», a health check).
	return redact.Config(redact.Compose(s))
}

// envFiles lists the env files a service of a compose uses: its env_file
// entries and the .env next to the compose (variable substitution), as repo
// paths that stay inside the repo. given: the --env-file files the app was
// started with, which Compose reads instead of that .env.
func envFiles(composePath string, content []byte, service string, given ...string) []string {
	dir := path.Dir(composePath)
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || path.IsAbs(p) {
			return
		}
		full := path.Clean(path.Join(dir, p))
		if full == "." || strings.HasPrefix(full, "../") || full == ".." || seen[full] {
			return
		}
		seen[full] = true
		out = append(out, full)
	}
	var doc struct {
		Services map[string]struct {
			EnvFile any `yaml:"env_file"`
		} `yaml:"services"`
	}
	if yaml.Unmarshal(content, &doc) == nil {
		switch v := doc.Services[service].EnvFile.(type) {
		case string:
			add(v)
		case []any:
			for _, e := range v {
				switch x := e.(type) {
				case string:
					add(x)
				case map[string]any:
					if p, ok := x["path"].(string); ok {
						add(p)
					}
				}
			}
		}
	}
	if len(given) == 0 {
		add(".env")
	}
	for _, p := range given {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// fixFile is one file of a proposal: the real content (never leaves Farranest
// except to the git host) and what the person and the AI see.
type fixFile struct {
	Path, Kind string
	SHA        string
	Real       string
	Masked     string // before, masked
	NewReal    string
	NewShown   string // after, masked like before; added values visible
}

// lineSpan is the 0-based first and last line of s[from:to].
func lineSpan(s string, from, to int) (int, int, int) {
	l0 := strings.Count(s[:from], "\n")
	l1 := strings.Count(s[:to], "\n")
	col := from - (strings.LastIndex(s[:from], "\n") + 1)
	return l0, l1, col
}

// offsetOf is the byte offset of (line, col) in s.
func offsetOf(s string, line, col int) int {
	off := 0
	for i := 0; i < line; i++ {
		off += strings.Index(s[off:], "\n") + 1
	}
	return off + col
}

// applyEdit replaces find (unique in the shown text, on lines without a
// masked value) in both the shown and the real text. The lines it spans are
// identical in both, so positions carry over.
func (f *fixFile) applyEdit(find, replace string) error {
	if find == "" {
		return fmt.Errorf("an edit of %s does not say which text to change", f.Path)
	}
	if strings.Contains(find, upd.Masked) || strings.Contains(replace, upd.Masked) {
		return fmt.Errorf("the proposal touches a hidden secret value in %s", f.Path)
	}
	switch n := strings.Count(f.NewShown, find); {
	case n == 0:
		return fmt.Errorf("the text to change is not in %s", f.Path)
	case n > 1:
		return fmt.Errorf("the text to change appears %d times in %s: it is not known which one", n, f.Path)
	}
	from := strings.Index(f.NewShown, find)
	to := from + len(find)
	l0, l1, col := lineSpan(f.NewShown, from, to)
	shown := splitKeep(f.NewShown)
	for i := l0; i <= l1 && i < len(shown); i++ {
		if strings.Contains(shown[i], upd.Masked) {
			return fmt.Errorf("the proposal changes a line with a secret value in %s", f.Path)
		}
	}
	endCol := to - (strings.LastIndex(f.NewShown[:to], "\n") + 1)
	rFrom, rTo := offsetOf(f.NewReal, l0, col), offsetOf(f.NewReal, l1, endCol)
	if f.NewReal[rFrom:rTo] != find {
		return fmt.Errorf("%s does not match what the AI saw", f.Path)
	}
	f.NewReal = f.NewReal[:rFrom] + replace + f.NewReal[rTo:]
	f.NewShown = f.NewShown[:from] + replace + f.NewShown[to:]
	return nil
}

func envValue(v string) string {
	if plainValue.MatchString(v) {
		return v
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`).Replace(v) + `"`
}

// addEnv appends a new variable; changing an existing one (whose value the
// AI never saw) is refused.
func (f *fixFile) addEnv(key, value string) error {
	if !envKey.MatchString(key) {
		return fmt.Errorf("%q is not a valid variable name", key)
	}
	if strings.Contains(value, upd.Masked) || strings.ContainsAny(value, "\r\n") || len(value) > 1024 {
		return fmt.Errorf("the value of %s is not valid", key)
	}
	for _, l := range splitKeep(f.NewReal) {
		if m := envLine.FindStringSubmatch(strings.TrimSuffix(l, "\r")); m != nil && m[2] == key {
			return fmt.Errorf("%s already exists in %s: Farranest does not change values the AI has not seen", key, f.Path)
		}
	}
	line := key + "=" + envValue(value)
	for _, p := range []*string{&f.NewReal, &f.NewShown} {
		if *p != "" && !strings.HasSuffix(*p, "\n") {
			*p += "\n"
		}
		*p += line + "\n"
	}
	return nil
}

// applyAnswer checks a proposal against the files and applies it, plus the
// tag change to the version that failed. It returns the files that change.
func applyAnswer(files []*fixFile, a upd.FixAnswer, compose, service string, from, to upd.ImageRef) ([]*fixFile, error) {
	byPath := map[string]*fixFile{}
	for _, f := range files {
		f.NewReal, f.NewShown = f.Real, f.Masked
		byPath[f.Path] = f
	}
	if len(a.Edits) == 0 && len(a.Env) == 0 {
		return nil, fmt.Errorf("the AI proposes no change to the compose file or the .env")
	}
	for _, e := range a.Edits {
		f := byPath[e.File]
		if f == nil {
			return nil, fmt.Errorf("the proposal changes %q, which is neither the compose file nor an .env of this service", e.File)
		}
		if f.Kind == "env" {
			// A free edit could repeat a key whose value the AI never saw,
			// and the last one wins: in a .env only new variables are added.
			return nil, fmt.Errorf("the proposal edits %s by hand: in an .env only new variables are added", e.File)
		}
		if err := f.applyEdit(e.Find, e.Replace); err != nil {
			return nil, err
		}
	}
	for _, e := range a.Env {
		f := byPath[e.File]
		if f == nil || f.Kind != "env" {
			return nil, fmt.Errorf("the proposal adds %s to %q, which is not an .env of this service", e.Key, e.File)
		}
		if err := f.addEnv(e.Key, e.Value); err != nil {
			return nil, err
		}
	}
	c := byPath[compose]
	if c == nil {
		return nil, fmt.Errorf("the compose file %s is missing", compose)
	}
	for _, p := range []*string{&c.NewReal, &c.NewShown} {
		out, _, err := gitops.EditImageLine([]byte(*p), service, from, to)
		if err != nil {
			return nil, fmt.Errorf("could not set version %s in the compose file (does the proposal change the image: line?): %w", to.Tag, err)
		}
		*p = string(out)
	}
	var changed []*fixFile
	for _, f := range files {
		if f.NewReal != f.Real {
			changed = append(changed, f)
		}
	}
	return changed, nil
}

// DiffLine is one line of a file diff: " " context, "-" removed, "+" added.
// A context line "⋯" separates hunks.
type DiffLine struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

// lineDiff is a unified-style diff with 3 lines of context.
func lineDiff(a, b string) []DiffLine {
	x, y := strings.Split(strings.TrimSuffix(a, "\n"), "\n"), strings.Split(strings.TrimSuffix(b, "\n"), "\n")
	n, m := len(x), len(y)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var all []DiffLine
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && x[i] == y[j]:
			all = append(all, DiffLine{" ", x[i]})
			i, j = i+1, j+1
		case i < n && (j == m || lcs[i+1][j] >= lcs[i][j+1]):
			all = append(all, DiffLine{"-", x[i]})
			i++
		default:
			all = append(all, DiffLine{"+", y[j]})
			j++
		}
	}
	keep := make([]bool, len(all))
	for k, d := range all {
		if d.Op != " " {
			for c := max(0, k-3); c <= min(len(all)-1, k+3); c++ {
				keep[c] = true
			}
		}
	}
	out := []DiffLine{}
	gap := false
	for k, d := range all {
		if !keep[k] {
			gap = true
			continue
		}
		if gap && len(out) > 0 {
			out = append(out, DiffLine{" ", "⋯"})
		}
		gap = false
		out = append(out, d)
	}
	return out
}
