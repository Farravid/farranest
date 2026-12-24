package agent

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/maskedit"
	"github.com/farravid/farranest/internal/redact"
)

// Docker Compose follows what a file names, web addresses included, before it
// says what the project would be: reading a proposed text is already doing
// something. So it is only given one whose references the agent has looked at.

// fileRef is what a compose file has another file read for.
type fileRef struct {
	id    string // the whole of it: the same id in the file as it is now, the same reference
	paths []string
	reads bool   // they are compose files as well
	dir   string // project_directory of an include
	envs  []string
}

const maxRefs = 100 // files a proposed text may lead to

var (
	errRefShape  = errors.New("the change names another file in a way that Farranest does not understand")
	errRefNested = errors.New("a file that the change brings in names others that are not normal files inside compose.roots, or does it with a variable or an address")
)

// refsOf are the files each document of a compose file names.
func refsOf(text string) ([]fileRef, error) {
	docs, err := maskedit.YAML(text)
	if err != nil {
		return nil, errors.New("the file would no longer be valid YAML")
	}
	var out []fileRef
	add := func(kind string, raw any, r fileRef) {
		b, err2 := json.Marshal([]any{kind, raw})
		err = cmp.Or(err, err2)
		r.id = string(b)
		out = append(out, r)
	}
	texts := func(v any) []string {
		if s, ok := v.(string); ok {
			return []string{s}
		}
		l, ok := v.([]any)
		if !ok && v != nil {
			err = errRefShape
		}
		var out []string
		for _, x := range l {
			s, ok := x.(string)
			if !ok {
				err = errRefShape
			}
			out = append(out, s)
		}
		return out
	}
	for _, d := range docs {
		m, _ := plain(d).(map[string]any)
		includes, ok := m["include"].([]any)
		if !ok && m["include"] != nil {
			return nil, errRefShape
		}
		for _, x := range includes {
			r := fileRef{reads: true}
			if e, ok := x.(map[string]any); ok {
				r.paths, r.envs = texts(e["path"]), texts(e["env_file"])
				if e["project_directory"] != nil {
					r.dir, ok = e["project_directory"].(string)
					if !ok || r.dir == "" {
						return nil, errRefShape
					}
				}
			} else {
				r.paths = texts(x)
			}
			if len(r.paths) == 0 {
				return nil, errRefShape
			}
			add("include", x, r)
		}
		services, _ := m["services"].(map[string]any)
		for _, x := range services {
			s, _ := x.(map[string]any)
			switch e := s["extends"].(type) {
			case nil, string: // another service of this file
			case map[string]any:
				if e["file"] != nil {
					add("extends", e, fileRef{paths: texts(e["file"]), reads: true})
				}
			default:
				return nil, errRefShape
			}
			for _, k := range []string{"env_file", "label_file"} {
				l, ok := s[k].([]any)
				if !ok && s[k] != nil {
					l = []any{s[k]}
				}
				for _, x := range l {
					if e, ok := x.(map[string]any); ok {
						x = e["path"]
					}
					p, ok := x.(string)
					if !ok {
						return nil, errRefShape
					}
					add(k, p, fileRef{paths: []string{p}})
				}
			}
		}
		for _, k := range []string{"configs", "secrets"} {
			all, _ := m[k].(map[string]any)
			for _, x := range all {
				if e, _ := x.(map[string]any); e["file"] != nil {
					add(k, e["file"], fileRef{paths: texts(e["file"])})
				}
			}
		}
	}
	return out, err
}

// variableRef: a file to read is named with a variable, which Compose does not
// find when it reads the project without them.
func variableRef(text string) bool {
	refs, _ := refsOf(text)
	return slices.ContainsFunc(refs, func(r fileRef) bool {
		return r.reads && strings.Contains(strings.Join(slices.Concat(r.paths, r.envs, []string{r.dir}), " "), "$")
	})
}

// maxRanged is for Compose, which writes out the ports of a range one by one
// and can fill the memory of the machine with them.
const maxRanged = 1000

var portRange = regexp.MustCompile(`(\d+)\s*-\s*(\d+)`)

// rangedPorts are how many ports a compose file has in ranges.
func rangedPorts(docs []any) int {
	n := 0
	for _, d := range docs {
		services, _ := child(plain(d), "services").(map[string]any)
		for _, s := range services {
			for _, k := range []string{"ports", "expose"} {
				l, _ := child(s, k).([]any)
				for _, p := range l {
					if m, ok := p.(map[string]any); ok {
						p = m["published"]
					}
					most := 0
					for _, r := range portRange.FindAllStringSubmatch(fmt.Sprint(p), -1) {
						from, _ := strconv.Atoi(r[1])
						to, _ := strconv.Atoi(r[2])
						most = max(most, min(to, 65535)-from+1)
					}
					n += most
				}
			}
		}
	}
	return n
}

// plain gives every mapping text keys, as Compose reads them.
func plain(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			v[k] = plain(x)
		}
	case map[any]any:
		out := map[string]any{}
		for k, x := range v {
			out[fmt.Sprint(k)] = plain(x)
		}
		return out
	case []any:
		for i, x := range v {
			v[i] = plain(x)
		}
	}
	return v
}

// refGuard follows what a proposed text names.
type refGuard struct {
	a    *Agent
	app  *appFiles
	seen map[string]bool
	deep bool // in a file the text brings in, which nobody has been shown
}

func (g *refGuard) refuse(p string) error {
	if g.deep {
		return errRefNested
	}
	return fmt.Errorf("the change names “%s”: it has to be a local path, without variables, to a normal file that exists inside compose.roots", redact.Text(p))
}

// checkRefs refuses a text that has Docker Compose read anything but normal
// files inside compose.roots. What the file already names, and stays as it
// is, is the owner's word.
func (a *Agent) checkRefs(app *appFiles, project, now, text string) error {
	known := map[string]bool{}
	if old, err := refsOf(now); err == nil {
		for _, r := range old {
			known[r.id] = true
		}
	}
	g := &refGuard{a: a, app: app, seen: map[string]bool{}}
	return g.check(text, known, []string{project})
}

// check looks at every reference of text. dirs are the folders a relative path
// can start from: Compose's rules differ between include and extends, and a
// path has to be right from all of them where there is something.
func (g *refGuard) check(text string, known map[string]bool, dirs []string) error {
	refs, err := refsOf(text)
	if err != nil {
		return err
	}
	for _, r := range refs {
		if known[r.id] {
			continue
		}
		var files []string
		for _, p := range r.paths {
			real, err := g.local(p, dirs, false)
			if err != nil {
				return err
			}
			files = append(files, real...)
		}
		if !r.reads {
			continue
		}
		from := []string{}
		if r.dir != "" {
			real, err := g.local(r.dir, dirs, true)
			if err != nil {
				return err
			}
			from = append(from, real...)
		}
		for _, f := range files {
			from = append(from, filepath.Dir(f))
		}
		for _, d := range from {
			if _, err := os.Lstat(filepath.Join(d, ".env")); err == nil {
				r.envs = append(r.envs, filepath.Join(d, ".env"))
			}
		}
		for _, p := range r.envs {
			if _, err := g.local(p, slices.Concat(from, dirs), false); err != nil {
				return err
			}
		}
		for _, d := range dirs {
			if !slices.Contains(from, d) {
				from = append(from, d)
			}
		}
		for _, f := range files {
			at := f + "\x00" + strings.Join(from, "\x00")
			if g.seen[at] {
				continue
			}
			if g.seen[at] = true; len(g.seen) > maxRefs {
				return errors.New("the change leads to too many files")
			}
			b, _, err := readConf(f, f, "compose")
			if err != nil {
				return errRefNested
			}
			was := g.deep
			g.deep = true
			if err := g.check(string(b), nil, from); err != nil {
				return err
			}
			g.deep = was
		}
	}
	return nil
}

// remote is an address, for git, OCI or the web.
var remote = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:|^[^/]*@`)

// local gives what p is from each folder. What is wrong with it is not told:
// that would say what there is outside compose.roots.
func (g *refGuard) local(p string, dirs []string, folder bool) ([]string, error) {
	if p == "" || strings.ContainsAny(p, "$\x00") || p[0] == '~' || remote.MatchString(p) {
		return nil, g.refuse(p)
	}
	var out []string
	for _, d := range dirs {
		full := p
		if !filepath.IsAbs(p) {
			full = filepath.Join(d, p)
		}
		if g.app.onNetwork(full) {
			return nil, g.refuse(p)
		}
		real, err := filepath.EvalSymlinks(full)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, g.refuse(p)
		}
		_, _, ok := g.a.Compose.rootOf(real)
		st, err := os.Lstat(real)
		if !ok || err != nil || g.app.vetoMachine(real) != "" {
			return nil, g.refuse(p)
		}
		if folder && !st.IsDir() || !folder && (!st.Mode().IsRegular() || st.Size() > agentproto.MaxLookFile) {
			return nil, g.refuse(p)
		}
		if !slices.Contains(out, real) {
			out = append(out, real)
		}
	}
	if len(out) == 0 {
		return nil, g.refuse(p)
	}
	return out, nil
}
