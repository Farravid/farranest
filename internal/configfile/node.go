package configfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Problem is one reason the file can't be used. Message never carries a value
// of the file: a password written where it does not belong would end up in
// logs and notices.
type Problem struct {
	Line    int    `json:"line,omitempty"`
	Entry   string `json:"entry,omitempty"` // "monitors.blog"
	Message string `json:"message"`
}

func (p Problem) String() string {
	s := p.Message
	if p.Entry != "" {
		s = p.Entry + ": " + s
	}
	if p.Line > 0 {
		s = fmt.Sprintf("line %d: %s", p.Line, s)
	}
	return s
}

// Lookup returns the value of a secret reference: kind is "env" or "file".
type Lookup func(kind, name string) (string, error)

const maxProblems = 100

// maxWork bounds what is read, counting each use of an alias: a small file
// whose aliases refer to each other multiplies into billions.
const maxWork = 200_000

type parser struct {
	lookup   Lookup // nil: references are checked but not read
	entry    string
	problems []Problem
	secrets  []string // every value read, for the fingerprint
	work     int
}

// spend counts one thing read and the text it carries. It reports false, with
// the problem written once, when the file has used up what it may.
func (p *parser) spend(at *yaml.Node, text string) bool {
	over := p.work > maxWork
	p.work += 1 + len(text)/64
	if p.work <= maxWork {
		return true
	}
	if !over {
		p.fail(at, "Too many nested aliases")
	}
	return false
}

func (p *parser) fail(n *yaml.Node, format string, args ...any) {
	line := 0
	if n != nil {
		line = n.Line
	}
	p.failAt(line, format, args...)
}

func (p *parser) failAt(line int, format string, args ...any) {
	if len(p.problems) < maxProblems {
		p.problems = append(p.problems, Problem{Line: line, Entry: p.entry, Message: fmt.Sprintf(format, args...)})
	}
}

// field is one key of a mapping. val is never an alias.
type field struct {
	name string
	key  *yaml.Node
	val  *yaml.Node
}

func deref(n *yaml.Node) *yaml.Node {
	for i := 0; n.Kind == yaml.AliasNode && i < 10; i++ {
		n = n.Alias
	}
	return n
}

func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" }

// fields reads a mapping, with its "<<" merges below the keys it writes itself.
func (p *parser) fields(n *yaml.Node) ([]field, bool) {
	out, ok := p.mapping(n, 0)
	return out, ok
}

func (p *parser) mapping(n *yaml.Node, depth int) ([]field, bool) {
	at := n
	n = deref(n)
	if n.Kind != yaml.MappingNode {
		p.fail(at, "This needs a list of “key: value” pairs")
		return nil, false
	}
	if depth > 10 {
		p.fail(at, "Too many nested aliases")
		return nil, false
	}
	if !p.spend(at, "") {
		return nil, false
	}
	var own, merged []field
	seen := map[string]bool{}
	ok := true
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if !p.spend(at, k.Value) {
			return nil, false
		}
		if k.Kind != yaml.ScalarNode {
			p.fail(k, "A key must be plain text")
			ok = false
			continue
		}
		if k.Value == "<<" && k.ShortTag() == "!!merge" {
			from := []*yaml.Node{v}
			if d := deref(v); d.Kind == yaml.SequenceNode {
				from = d.Content
			}
			for _, m := range from {
				fs, mok := p.mapping(m, depth+1)
				if !mok {
					return nil, false
				}
				for _, x := range fs {
					if !p.spend(at, "") {
						return nil, false
					}
					merged = append(merged, x)
				}
			}
			continue
		}
		if seen[k.Value] {
			p.fail(k, "“%s” appears twice", k.Value)
			ok = false
			continue
		}
		seen[k.Value] = true
		own = append(own, field{k.Value, k, deref(v)})
	}
	for _, f := range merged {
		if !seen[f.name] {
			seen[f.name] = true
			own = append(own, f)
		}
	}
	return own, ok
}

func (p *parser) text(f field) string {
	if f.val.Kind != yaml.ScalarNode || isNull(f.val) {
		p.fail(f.key, "“%s” needs a text value", f.name)
		return ""
	}
	if !p.spend(f.key, f.val.Value) {
		return ""
	}
	return strings.TrimSpace(f.val.Value)
}

func (p *parser) flag(f field) bool {
	if f.val.Kind == yaml.ScalarNode && f.val.ShortTag() == "!!bool" {
		return strings.EqualFold(f.val.Value, "true")
	}
	p.fail(f.key, "“%s” is true or false", f.name)
	return false
}

func (p *parser) number(f field) int {
	if f.val.Kind == yaml.ScalarNode && f.val.ShortTag() == "!!int" {
		if v, err := strconv.Atoi(f.val.Value); err == nil && v > 0 {
			return v
		}
	}
	p.fail(f.key, "“%s” needs a whole number above 0", f.name)
	return 0
}

// list accepts one value for a list of one.
func (p *parser) list(f field) []*yaml.Node {
	if isNull(f.val) {
		p.fail(f.key, "“%s” is empty: remove it or write []", f.name)
		return nil
	}
	if f.val.Kind == yaml.ScalarNode {
		return []*yaml.Node{f.val}
	}
	if f.val.Kind != yaml.SequenceNode {
		p.fail(f.key, "“%s” needs a list", f.name)
		return nil
	}
	if len(f.val.Content) > maxItems {
		p.fail(f.key, "“%s” has more than %d values", f.name, maxItems)
		return nil
	}
	return f.val.Content
}

func (p *parser) texts(f field) []string {
	out := []string{}
	for _, n := range p.list(f) {
		out = append(out, p.text(field{f.name, n, deref(n)}))
	}
	return out
}

func (p *parser) oneOf(f field, options ...string) string {
	v := p.text(f)
	for _, o := range options {
		if v == o {
			return v
		}
	}
	p.fail(f.key, "“%s” is one of: %s", f.name, strings.Join(options, ", "))
	return ""
}

// checked is what a secret is while the file is only being checked.
const checked = "x"

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// secret reads {env: NAME} or {file: /path}. A value written in the file is
// refused: the file lives in a repository.
func (p *parser) secret(f field) string {
	if f.val.Kind != yaml.MappingNode {
		p.fail(f.key, "Do not write “%s” here: use {env: VARIABLE} or {file: /path}", f.name)
		return ""
	}
	fs, ok := p.fields(f.val)
	if !ok {
		return ""
	}
	if len(fs) != 1 || fs[0].name != "env" && fs[0].name != "file" {
		p.fail(f.key, "“%s” needs {env: VARIABLE} or {file: /path}", f.name)
		return ""
	}
	kind, name := fs[0].name, p.text(fs[0])
	if name == "" {
		p.fail(f.key, "“%s” needs {env: VARIABLE} or {file: /path}", f.name)
		return ""
	}
	switch {
	case kind == "env" && !envName.MatchString(name):
		p.fail(f.key, "“%s” names an environment variable that is not valid", f.name)
		return ""
	case kind == "file" && !filepath.IsAbs(name):
		p.fail(f.key, "The secret file of “%s” needs an absolute path", f.name)
		return ""
	case ownSecret(kind, name):
		p.fail(f.key, "“%s” can't use Farranest's own variables or secret files", f.name)
		return ""
	}
	if p.lookup == nil {
		return checked
	}
	v, err := p.lookup(kind, name)
	if errors.Is(err, errOwn) {
		p.fail(f.key, "“%s” can't use Farranest's own variables or secret files", f.name)
		return ""
	}
	if v = strings.TrimSpace(v); err != nil || v == "" {
		// Its name is not quoted, since it may be the credential itself.
		if kind == "env" {
			p.fail(f.key, "The environment variable of “%s” is not set or is empty", f.name)
		} else {
			p.fail(f.key, "The secret file of “%s” can't be read or is empty", f.name)
		}
		return ""
	}
	if !p.spend(f.key, v) {
		return ""
	}
	p.secrets = append(p.secrets, v)
	return v
}

// ownSecret: FARRANEST_SECRET_KEY opens every stored secret; a line in the
// file must not be able to send it to an address of its choice.
func ownSecret(kind, name string) bool {
	if kind == "env" {
		return strings.HasPrefix(strings.ToUpper(name), "FARRANEST_")
	}
	return systemPath(name) || slices.Contains(ownFiles(), filepath.Clean(name))
}

// systemPath reports whether path is in a directory that shows the environment
// and the open files of Farranest itself.
func systemPath(path string) bool {
	path = filepath.Clean(path) + "/"
	return strings.HasPrefix(path, "/proc/") || strings.HasPrefix(path, "/sys/") || strings.HasPrefix(path, "/dev/")
}

// ownFiles are the files Farranest reads its own settings from.
func ownFiles() (out []string) {
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "FARRANEST_") && strings.HasSuffix(k, "_FILE") && v != "" {
			out = append(out, filepath.Clean(v))
		}
	}
	return out
}

var errOwn = errors.New("a file of Farranest itself")

// readSecret is the Lookup of a running Farranest.
func readSecret(kind, name string) (string, error) {
	if kind == "env" {
		return os.Getenv(name), nil
	}
	path, err := filepath.EvalSymlinks(name)
	if err != nil {
		return "", err
	}
	if systemPath(path) {
		return "", errOwn
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("not a regular file") // a pipe would block
	}
	for _, own := range ownFiles() {
		if o, err := os.Stat(own); err == nil && os.SameFile(o, st) {
			return "", errOwn
		}
	}
	b, err := readLimited(path, 64<<10)
	return string(b), err
}
