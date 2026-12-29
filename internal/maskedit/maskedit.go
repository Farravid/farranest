// Package maskedit changes a file through its redacted text: whoever asks for
// the change has never seen the secrets, and the change can neither alter one,
// nor move it, nor copy it, nor show it.
package maskedit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/redact"
)

// Mask is the text of a file as it leaves the machine. kind is that of
// agentproto.LookFile.
func Mask(kind, text string) string {
	if kind == "env" {
		return redact.Env(text)
	}
	return redact.Config(text)
}

// Edit is a change worked out and not written.
type Edit struct {
	Raw    string // the whole new file, with its secrets
	Before string // the file as it was, masked
	After  string // and as it will be, masked
}

var errHidden = errors.New("the change touches a hidden value (" + redact.Masked + "): a line with one has to stay exactly as it is, in its place and under the same name. Farranest never shows, moves, copies or replaces a secret: a person has to do it")

// Apply replaces old, which must be in the masked text exactly once, with new.
func Apply(kind, path, raw, old, new string) (Edit, error) {
	var none Edit
	switch {
	case old == "":
		return none, errors.New("old is empty: give the text to replace, exactly as the file has it")
	case old == new:
		return none, errors.New("old and new are the same: nothing would change")
	case !utf8.ValidString(raw):
		return none, errors.New("the file is not UTF-8 text")
	case !utf8.ValidString(old+new) || strings.ContainsRune(new, 0):
		return none, errors.New("old and new have to be UTF-8 text")
	case strings.Contains(raw, redact.Masked):
		return none, errors.New("the file itself has the text " + redact.Masked + ", so its hidden values can't be told apart")
	}
	before := Mask(kind, raw)
	switch strings.Count(before, old) {
	case 0:
		return none, errors.New("old is not in the file: copy it exactly as read_app_file shows it, with its spaces")
	case 1:
	default:
		return none, errors.New("old is in the file more than once: add the lines around it")
	}
	m, r := strings.Split(before, "\n"), strings.Split(raw, "\n")
	if len(m) != len(r) {
		return none, errHidden
	}
	for i := range m {
		if m[i] != r[i] && !strings.Contains(m[i], redact.Masked) {
			return none, errHidden
		}
	}
	pos := strings.Index(before, old)
	after := before[:pos] + new + before[pos+len(old):]
	if rest := before[pos+len(old):]; unseen(new, rest) || strings.HasSuffix(before[:pos], "\r") && !strings.HasPrefix(new+rest, "\n") {
		return none, errors.New("new has a character that is not seen as it is, or that some programs take for the end of a line: only spaces, tabs and normal line ends")
	}
	first := strings.Count(before[:pos], "\n")
	last := first + strings.Count(old, "\n")
	zone := strings.Split(after, "\n")
	zone = zone[first : len(zone)-(len(m)-1-last)]

	var hidden []int // the lines with a hidden value in what is replaced
	for i := first; i <= last; i++ {
		if strings.Contains(m[i], redact.Masked) {
			hidden = append(hidden, i)
		}
	}
	out := slices.Clone(r[:first])
	for _, l := range zone {
		if strings.Contains(l, redact.Masked) {
			if len(hidden) == 0 || m[hidden[0]] != l {
				return none, errHidden
			}
			l, hidden = r[hidden[0]], hidden[1:]
		}
		out = append(out, l)
	}
	if len(hidden) > 0 {
		return none, errHidden
	}
	e := Edit{Raw: strings.Join(append(out, r[last+1:]...), "\n"), Before: before, After: after}

	want := after
	if kind == "env" {
		// The new variables, which hide their value once written.
		want = redact.Env(after)
		if err := newVars(before, zone, m[first:last+1]); err != nil {
			return none, err
		}
	}
	// What was hidden would show, or the change brings a secret of its own.
	if Mask(kind, e.Raw) != want {
		return none, fmt.Errorf("the change would show a hidden value, or it writes one: Farranest does not write secrets, a person has to put them. %w", errHidden)
	}
	if !slices.Equal(places(before), places(after)) || !slices.Equal(aliases(before), aliases(after)) {
		return none, errHidden
	}
	for _, name := range append(newRefs(before, after), newUses(path, raw, e.Raw)...) {
		if redact.SecretName(name) {
			return none, fmt.Errorf("the change would copy the secret %s to another place: %w", name, errHidden)
		}
	}
	return e, valid(path, raw, e.Raw)
}

// unseen: what a person reads in the diff has to be what the program that reads
// the file will see. rest is what comes after s.
func unseen(s, rest string) bool {
	all := s + rest
	for i, c := range s {
		switch {
		case c == '\n', c == '\t', c == '\r' && strings.HasPrefix(all[i+1:], "\n"):
		case c != ' ' && unicode.In(c, unicode.Cc, unicode.Cf, unicode.Z, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector), c == '\u2800':
			return true
		}
	}
	return false
}

// newVars: a second assignment of a name wins over the first, whose value is
// hidden, and ${NAME} would copy it.
func newVars(before string, zone, old []string) error {
	had := map[string]bool{}
	for l := range strings.SplitSeq(before, "\n") {
		if m := redact.EnvLine.FindStringSubmatch(l); m != nil {
			had[m[2]] = true
		}
	}
	for _, l := range zone {
		if slices.Contains(old, l) || strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		m := redact.EnvLine.FindStringSubmatch(l)
		if m == nil {
			if strings.TrimSpace(l) == "" {
				continue
			}
			return errors.New("a new line of a .env file has to be NAME=value")
		}
		if had[m[2]] {
			return fmt.Errorf("the file already sets %s, and its value is hidden: %w", m[2], errHidden)
		}
		had[m[2]] = true
		if strings.Contains(m[4], "$") {
			return errors.New("a new variable can't take its value from another one (" + "$" + "): that could copy a hidden value")
		}
	}
	return nil
}

var section = regexp.MustCompile(`^\s*\[.*\]\s*(?:[#;].*)?$`)

// places says, for each line with a hidden value, under what names it is: the
// section, the lines above it with less indentation and, for the value of a
// pair or an item of a list, the line before.
func places(masked string) []string {
	var out []string
	lines := strings.Split(masked, "\n")
	type parent struct {
		indent int
		name   string
	}
	var above []parent
	sect, prev := "", ""
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if section.MatchString(l) && !strings.HasSuffix(t, ",") {
			sect = t
		}
		n := len(l) - len(strings.TrimLeft(l, " \t"))
		for len(above) > 0 && above[len(above)-1].indent >= n {
			above = above[:len(above)-1]
		}
		if strings.Contains(l, redact.Masked) {
			p := []string{sect}
			for _, a := range above {
				p = append(p, a.name)
			}
			name := label(t)
			if name == "" || strings.EqualFold(name, "value") || strings.EqualFold(name, "default") {
				next := ""
				for _, x := range lines[i+1:] {
					if next = strings.TrimSpace(x); next != "" {
						break
					}
				}
				p = append(p, prev, next)
			}
			out = append(out, strings.Join(append(p, t), "\n"))
		}
		if !comment(t) {
			if name := label(t); name != "" {
				above = append(above, parent{n, name})
			} else {
				above = append(above, parent{n, t})
			}
			// In a list, what comes after the dash is below it.
			if strings.HasPrefix(t, "- ") {
				above = append(above, parent{n + 1, "-"})
			}
			prev = t
		}
	}
	return out
}

func comment(t string) bool {
	return strings.HasPrefix(t, "#") || strings.HasPrefix(t, "//") || strings.HasPrefix(t, ";")
}

var labelled = regexp.MustCompile(`^(?:-\s+)*["']?([A-Za-z0-9_][A-Za-z0-9_./ -]*?)["']?\s*[:=]`)

func label(t string) string {
	if m := labelled.FindStringSubmatch(t); m != nil {
		return m[1]
	}
	return ""
}

var (
	anchor = regexp.MustCompile(`(?:^|[\s\[{,:-])&([^\s\[\]{},]+)`)
	alias  = regexp.MustCompile(`(?:^|[\s\[{,:-])\*([^\s\[\]{},]+)`)
)

// aliases are the lines of a YAML file that repeat, through an alias, a part
// of it with a hidden value.
func aliases(masked string) []string {
	lines := strings.Split(masked, "\n")
	secret := map[string]bool{}
	for i, l := range lines {
		for _, m := range anchor.FindAllStringSubmatch(l, -1) {
			secret[m[1]] = strings.Contains(l, redact.Masked)
			n := len(l) - len(strings.TrimLeft(l, " \t"))
			for _, below := range lines[i+1:] {
				if strings.TrimSpace(below) == "" {
					continue
				}
				if len(below)-len(strings.TrimLeft(below, " \t")) < n || len(below)-len(strings.TrimLeft(below, " \t")) == n && !strings.HasPrefix(strings.TrimSpace(below), "-") {
					break
				}
				// Another alias below may lead to one.
				if strings.Contains(below, redact.Masked) || alias.MatchString(below) {
					secret[m[1]] = true
				}
			}
		}
	}
	var out []string
	for _, l := range lines {
		for _, m := range alias.FindAllStringSubmatch(l, -1) {
			if secret[m[1]] {
				out = append(out, l)
			}
		}
	}
	return out
}

var ref = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)

// newRefs are the variables after uses more times than before.
func newRefs(before, after string) []string {
	n := map[string]int{}
	for _, m := range ref.FindAllStringSubmatch(before, -1) {
		n[m[1]]++
	}
	var out []string
	for _, m := range ref.FindAllStringSubmatch(after, -1) {
		if n[m[1]]--; n[m[1]] < 0 {
			out = append(out, m[1])
		}
	}
	return out
}

// Uses calls fn for each variable that the values of a YAML file, already read,
// take: path is the setting that has it. A list has no places, only the names
// of its «NAME=value».
func Uses(v any, fn func(path []string, name string)) { uses(v, nil, fn) }

func uses(v any, path []string, fn func([]string, string)) {
	under := func(name string) []string { return append(slices.Clone(path), name) }
	// Here a name with nothing else takes the value of the variable.
	byName := len(path) > 0 && slices.Contains([]string{"environment", "args"}, path[len(path)-1])
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if x == nil && byName {
				fn(under(k), k)
			}
			uses(x, under(k), fn)
		}
	case map[any]any:
		for k, x := range v {
			uses(map[string]any{fmt.Sprint(k): x}, path, fn)
		}
	case []any:
		for _, x := range v {
			at := path
			if s, ok := x.(string); ok {
				name, _, has := strings.Cut(s, "=")
				if has && !strings.Contains(name, "$") {
					at = under(name)
				} else if byName && !has {
					fn(under(s), s)
				}
			}
			uses(x, at, fn)
		}
	case string:
		for _, m := range ref.FindAllStringSubmatch(v, -1) {
			fn(path, m[1])
		}
		if len(path) == 3 && (path[0] == "configs" || path[0] == "secrets") && path[2] == "environment" {
			fn(path, v)
		}
	}
}

// newUses are the variables that a YAML file takes where it did not, however
// they are written: Compose reads "\x24{NAME}" as it reads "${NAME}".
func newUses(path, before, after string) []string {
	if !yamlFile(path) {
		return nil
	}
	count := func(text string, whole bool) (map[string]int, map[string]string) {
		n, names := map[string]int{}, map[string]string{}
		docs, _ := YAML(text)
		for _, d := range docs {
			Uses(d, func(p []string, name string) {
				k := name
				if whole {
					k = strings.Join(append(slices.Clone(p), name), "\x00")
				}
				n[k]++
				names[k] = name
			})
		}
		return n, names
	}
	_, err := YAML(before)
	was, _ := count(before, true)
	if err != nil { // a file being repaired: at least as many as it had
		for _, m := range ref.FindAllStringSubmatch(before, -1) {
			was[m[1]]++
		}
	}
	now, names := count(after, err == nil)
	var out []string
	for k, n := range now {
		if n > was[k] {
			out = append(out, names[k])
		}
	}
	slices.Sort(out)
	return out
}

func yamlFile(path string) bool {
	return slices.Contains([]string{".yml", ".yaml"}, strings.ToLower(filepath.Ext(path)))
}

// valid: a file whose format is known must be readable once changed.
func valid(path, before, after string) error {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yml", ".yaml":
		if _, err := YAML(after); err != nil {
			return fmt.Errorf("the file would no longer be valid YAML: %s", scrub(err.Error(), after))
		}
	case ".json":
		if json.Valid([]byte(before)) && !json.Valid([]byte(after)) {
			return errors.New("the file would no longer be valid JSON")
		}
	}
	return nil
}

var yamlLine = regexp.MustCompile(`line \d+`)

// scrub leaves of an error only where it is if the text is not all visible.
func scrub(msg, text string) string {
	if redact.Config(text) == text {
		return msg
	}
	if l := yamlLine.FindString(msg); l != "" {
		return "look at " + l
	}
	return "it can't be read"
}

// YAML reads every document of a file.
func YAML(text string) ([]any, error) {
	var out []any
	d := yaml.NewDecoder(strings.NewReader(text))
	for {
		var v any
		if err := d.Decode(&v); err == io.EOF {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
}

// SameChange says whether two edits, of two versions of a file, change the same
// lines in the same place. Diff can't tell: it has no line numbers, and two apps
// can have the same lines around. What the lines are under has to be the same,
// and there only once. What differs further away does not count.
func SameChange(a, b Edit) bool {
	if a.Before == b.Before {
		return a.After == b.After
	}
	aOld, aNew := under(a.Before, a.After)
	bOld, bNew := under(b.Before, b.After)
	return aOld.once && aNew.once && aOld == bOld && aNew == bNew
}

type spot struct {
	path string
	once bool   // nothing else in the file has that path
	text string // the lines, what is below them and those next to them
}

// under says what the lines that change are under, before and after.
func under(before, after string) (was, is spot) {
	a, b := strings.Split(before, "\n"), strings.Split(after, "\n")
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	n := 0
	for n < len(a)-i && n < len(b)-i && a[len(a)-1-n] == b[len(b)-1-n] {
		n++
	}
	return spotOf(a, i, len(a)-n), spotOf(b, i, len(b)-n)
}

// spotOf is where the first of the lines from i to end that is not blank or a
// comment is: the section and the lines above it with less indentation.
func spotOf(lines []string, i, end int) spot {
	type parent struct {
		indent        int
		dash, section bool
		path          string
	}
	var above []parent
	times := map[string]int{"": 1}
	at, found := "", false
	for j, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" || comment(t) {
			continue
		}
		p := parent{indent: len(l) - len(strings.TrimLeft(l, " \t")), dash: t == "-" || strings.HasPrefix(t, "- "), section: section.MatchString(t)}
		for len(above) > 0 {
			up := above[len(above)-1]
			// A list may be as indented as its name, and a section as what is in it.
			if up.indent < p.indent || up.indent == p.indent && (p.dash && !up.dash || up.section && !p.section) {
				break
			}
			above = above[:len(above)-1]
		}
		in := ""
		if len(above) > 0 {
			in = above[len(above)-1].path
		}
		if !found && j >= i && j < end {
			at, found = in, true
		}
		p.path = in + "\n" + t
		times[p.path]++
		above = append(above, p)
	}
	return spot{at, times[at] == 1, beside(lines, i, end)}
}

// beside has the lines from i to end, all that is below them and, on each side,
// up to three of those that share their place.
func beside(lines []string, i, end int) string {
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }
	least := -1
	for _, l := range lines[i:end] {
		if n := indent(l); strings.TrimSpace(l) != "" && (least < 0 || n < least) {
			least = n
		}
	}
	if least < 0 {
		return ""
	}
	var out []string
	add := func(l string) { out = append(out, strings.TrimSuffix(l, "\r")) }
	n := 0
	for j := i - 1; j >= 0 && n < around; j-- {
		if strings.TrimSpace(lines[j]) == "" {
			continue
		}
		if indent(lines[j]) < least {
			break
		}
		add(lines[j])
		n++
	}
	out = append(out, "")
	for _, l := range lines[i:end] {
		add(l)
	}
	out = append(out, "")
	n = 0
	for _, l := range lines[end:] {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if indent(l) < least || n >= around && indent(l) == least {
			break
		}
		add(l)
		n++
	}
	return strings.Join(out, "\n")
}

const around = 3

// Diff has the lines that change, with some context. The change is one: what
// is before and after it is the same.
func Diff(before, after string) []agentproto.DiffLine {
	a, b := strings.Split(strings.TrimSuffix(before, "\n"), "\n"), strings.Split(strings.TrimSuffix(after, "\n"), "\n")
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	n := 0
	for n < len(a)-i && n < len(b)-i && a[len(a)-1-n] == b[len(b)-1-n] {
		n++
	}
	out := []agentproto.DiffLine{}
	add := func(op string, lines []string) {
		for _, l := range lines {
			out = append(out, agentproto.DiffLine{Op: op, Text: strings.TrimSuffix(l, "\r")})
		}
	}
	add(" ", a[max(0, i-around):i])
	add("-", a[i:len(a)-n])
	add("+", b[i:len(b)-n])
	add(" ", a[len(a)-n:min(len(a), len(a)-n+around)])
	return out
}
