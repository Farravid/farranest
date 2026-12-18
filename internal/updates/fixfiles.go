package updates

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/gitops"
	"github.com/farravid/farranest/internal/upd"
)

// Files of a fix proposal: what the AI sees (secrets masked), how its answer
// is checked and applied to the real files, and the diff the person reviews
// (ARCHITECTURE.md, "Update assistant").

var (
	secretKey = regexp.MustCompile(`(?i)PASS|PWD|(?:^|_)PW(?:_|$)|SECRET|TOKEN|KEY|CREDENTIAL|AUTH|SALT|PRIVATE|DSN|DATABASE_URL|URI|WEBHOOK|COOKIE|SESSION`)
	// Values that are secret whatever the variable is called: the userinfo of
	// a URL (redis://:pw@host, https://token@host) …
	urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^\s/'"\[\]]+@`)
	// … and the argument after a secret-looking flag or curl's -u, inline
	// (--db-pass=x, --db-pass x, "--db-pass","x", -u admin:pw).
	secretFlag    = `(?i)(?:--?[A-Za-z0-9_-]*(?:pass|pwd|token|secret|key|auth|credential)[A-Za-z0-9_-]*|-u)`
	secretFlagArg = regexp.MustCompile(`((?:^|[\s"'\[,])` + secretFlag + `)(=|\s+|["']\s*,\s*["']?)([^\s"',\]]+)`)
	// A list item that is only the flag: its value is the next item.
	secretFlagItem = regexp.MustCompile(`^\s*-\s*["']?` + secretFlag + `["']?\s*$`)
	envLine        = regexp.MustCompile(`^(\s*(?:export\s+)?)([A-Za-z_][A-Za-z0-9_]*)(\s*=\s*)(.*)$`)
	// A compose variable: "KEY: value", "- KEY=value", quoted or not.
	composeVar = regexp.MustCompile(`^(\s*(?:-\s*)?["']?)([A-Za-z_][A-Za-z0-9_.-]*)(["']?\s*[:=]\s*)(.*)$`)
	envKey     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	plainValue = regexp.MustCompile(`^[A-Za-z0-9_./:@,+-]*$`)
)

// splitKeep splits into lines, keeping a trailing "\r" out of the text.
func splitKeep(s string) []string { return strings.Split(s, "\n") }

func maskLines(s string, mask func(line string) string) string {
	ls := splitKeep(s)
	for i, l := range ls {
		cr := strings.HasSuffix(l, "\r")
		l = strings.TrimSuffix(l, "\r")
		l = mask(l)
		if cr {
			l += "\r"
		}
		ls[i] = l
	}
	return strings.Join(ls, "\n")
}

// maskEnv hides every value of a .env file.
func maskEnv(s string) string {
	return maskLines(s, func(l string) string {
		m := envLine.FindStringSubmatch(l)
		if m == nil || strings.TrimSpace(m[4]) == "" {
			return l
		}
		return m[1] + m[2] + m[3] + upd.Masked
	})
}

// maskCompose hides the values of variables whose name looks secret, also
// a YAML block value: after "DB_PASSWORD: |" the secret is on the lines below.
// It also hides URL credentials and flag arguments on any line. A line with a
// hidden value can't be edited by the AI (applyEdit).
func maskCompose(s string) string {
	block := -1 // indent of the key whose block value is being hidden
	flagItem := false
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }
	return maskLines(s, func(l string) string {
		if block >= 0 {
			if strings.TrimSpace(l) == "" {
				return l
			}
			if n := indent(l); n > block {
				return l[:n] + upd.Masked
			}
			block = -1
		}
		if flagItem && strings.TrimSpace(l) != "" {
			flagItem = false
			if t := strings.TrimLeft(l, " \t"); strings.HasPrefix(t, "-") {
				return l[:indent(l)] + "- " + upd.Masked
			}
		}
		m := composeVar.FindStringSubmatch(l)
		if m == nil || !secretKey.MatchString(m[2]) || strings.TrimSpace(m[4]) == "" {
			flagItem = secretFlagItem.MatchString(l)
			l = urlUserinfo.ReplaceAllString(l, "${1}"+upd.Masked+"@")
			return secretFlagArg.ReplaceAllString(l, "${1}${2}"+upd.Masked)
		}
		if v := strings.TrimSpace(m[4]); v[0] == '|' || v[0] == '>' {
			block = indent(l)
		}
		return m[1] + m[2] + m[3] + upd.Masked
	})
}

func maskFor(kind, s string) string {
	if kind == "env" {
		return maskEnv(s)
	}
	return maskCompose(s)
}

// envFiles lists the env files a service of a compose uses: its env_file
// entries and the .env next to the compose (variable substitution), as repo
// paths that stay inside the repo.
func envFiles(composePath string, content []byte, service string) []string {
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
	add(".env")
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
