// Package knowledge is what the assistants can look up: Farranest's own
// documentation, the skills that come with it and the ones a person writes
// (docs/architecture/knowledge.md). A skill guides and grants nothing: what an
// assistant may do is decided by internal/mcp/class.go.
package knowledge

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Where a piece of knowledge comes from.
const (
	Docs    = "docs"
	BuiltIn = "builtin"
	Own     = "own"
)

const (
	file = "SKILL.md"
	// MaxText is the longest skill, in bytes: a model at home reads it whole.
	MaxText        = 16 << 10
	maxDescription = 1024
	// maxOwn is how many skills of the person's are used.
	maxOwn = 100
)

//go:embed skills/*/SKILL.md
var builtin embed.FS

// Skill is one SKILL.md.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Origin      string `json:"origin"`
	// Text is the whole file, header included.
	Text string `json:"text"`
	// Whole: Text is all the file holds. False, it could not be read or shown, and
	// deleting or replacing it can't be undone.
	Whole   bool `json:"whole"`
	Enabled bool `json:"enabled"`
	// Replaces: it is the person's and stands in for the built-in of the same name.
	Replaces bool `json:"replaces"`
	// Error says why it is not used, "" when it is right.
	Error string `json:"error"`
	body  string
}

// Store reads the three origins.
type Store struct {
	Docs fs.FS
	// Dir is the person's folder: <Dir>/<name>/SKILL.md. It may not exist.
	Dir string
	// Off are the names a person turned off.
	Off func() []string

	// writing: one change of the person's files at a time.
	writing sync.Mutex
	mu      sync.Mutex
	db      *sql.DB
	indexed string
}

// ErrInvalid is a skill that can't be saved, in words for the person.
type ErrInvalid struct{ Msg string }

func (e ErrInvalid) Error() string { return e.Msg }

// ErrNotFound: there is no such skill of the person's.
var ErrNotFound = errors.New("no such skill")

var nameRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ValidName: a skill, and so its folder, can be called that.
func ValidName(name string) bool { return len(name) <= 64 && nameRE.MatchString(name) }

// BadFolder is for a folder no header can match: its name isn't valid.
const BadFolder = "The folder's name is not valid: rename it with lowercase letters, digits and single hyphens, up to 64"

const (
	isLink     = "It is a link: put the folder and its SKILL.md themselves here"
	unreadable = "SKILL.md can't be read: check its permissions"
)

// Parse reads a SKILL.md. It returns what it could read along with the error.
func Parse(text string) (Skill, error) {
	s := Skill{Text: text, Whole: true}
	if len(text) > MaxText {
		s.Text, s.Whole = "", false
		return s, ErrInvalid{"The file is longer than 16 KB"}
	}
	if !utf8.ValidString(text) {
		s.Text, s.Whole = "", false
		return s, ErrInvalid{"The file is not UTF-8 text"}
	}
	header, body, ok := cutHeader(text)
	if !ok {
		return s, ErrInvalid{"The header is missing: the file starts with a line ---, name and description, and another line ---"}
	}
	var h struct{ Name, Description string }
	if err := yaml.Unmarshal([]byte(header), &h); err != nil {
		return s, ErrInvalid{"The header can't be read: " + strings.TrimPrefix(err.Error(), "yaml: ")}
	}
	s.Name, s.Description, s.body = h.Name, strings.Join(strings.Fields(h.Description), " "), strings.TrimSpace(body)
	switch {
	case s.Name == "":
		return s, ErrInvalid{"The header has no name"}
	case !ValidName(s.Name):
		return s, ErrInvalid{"The name takes lowercase letters, digits and single hyphens, up to 64"}
	case s.Description == "":
		return s, ErrInvalid{"The header has no description: it tells the assistant when to read the skill"}
	case utf8.RuneCountInString(s.Description) > maxDescription:
		return s, ErrInvalid{"The description is longer than 1024 characters"}
	case s.body == "":
		return s, ErrInvalid{"There is nothing below the header"}
	}
	return s, nil
}

// cutHeader separates what is between the two --- lines from the rest.
func cutHeader(text string) (header, body string, ok bool) {
	text = strings.ReplaceAll(strings.TrimPrefix(text, "\ufeff"), "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return "", text, false
	}
	header, body, ok = strings.Cut("\n"+rest, "\n---\n")
	if !ok {
		return "", text, false
	}
	return header, body, true
}

func builtins() []Skill {
	dirs, _ := builtin.ReadDir("skills")
	var out []Skill
	for _, d := range dirs {
		b, _ := builtin.ReadFile("skills/" + d.Name() + "/" + file)
		s, err := Parse(string(b))
		if err != nil || s.Name != d.Name() {
			panic(fmt.Sprintf("built-in skill %s: %v", d.Name(), err)) // the tests read them all
		}
		s.Origin = BuiltIn
		out = append(out, s)
	}
	return out
}

// own reads the person's folder. A file that is wrong comes with its Error.
func (s *Store) own() []Skill {
	root, err := os.OpenRoot(s.Dir)
	if err != nil {
		return nil
	}
	defer root.Close()
	dirs, _ := fs.ReadDir(root.FS(), ".")
	var out []Skill
	for _, d := range dirs {
		link := d.Type()&fs.ModeSymlink != 0
		if !link && !d.IsDir() {
			continue
		}
		var text string
		err := error(ErrInvalid{isLink})
		if !link {
			text, err = readFile(root, path.Join(d.Name(), file))
		}
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var k Skill
		if err == nil {
			k, err = Parse(text)
		}
		switch {
		case !link && !ValidName(d.Name()):
			err = ErrInvalid{BadFolder}
		case err == nil && len(out) >= maxOwn:
			err = ErrInvalid{"Only 100 skills of yours are used, in order of name: delete another one"}
		case err == nil && k.Name != d.Name():
			err = ErrInvalid{fmt.Sprintf("The header says “%s” and the folder “%s”: they must be the same", k.Name, d.Name())}
		}
		if err != nil {
			k.Error = err.Error()
		}
		k.Name, k.Origin = d.Name(), Own
		out = append(out, k)
	}
	return out
}

func readFile(root *os.Root, name string) (string, error) {
	// Asked first: opening a pipe would wait forever.
	if st, err := root.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		return "", err
	} else if err != nil {
		return "", ErrInvalid{unreadable}
	} else if st.Mode()&fs.ModeSymlink != 0 {
		return "", ErrInvalid{isLink}
	} else if !st.Mode().IsRegular() {
		return "", ErrInvalid{"SKILL.md is not a file"}
	}
	f, err := root.Open(name)
	if err != nil {
		return "", ErrInvalid{unreadable}
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxText+1))
	if err != nil {
		return "", ErrInvalid{unreadable}
	}
	return string(b), nil
}

// Skills are all of them, the person's first. A built-in replaced by one of the
// person's is left out; one replaced by a broken file stays in use.
func (s *Store) Skills() []Skill {
	out := s.own()
	for _, b := range builtins() {
		if i := slices.IndexFunc(out, func(o Skill) bool { return o.Name == b.Name && o.Error == "" }); i >= 0 {
			out[i].Replaces = true
			continue
		}
		out = append(out, b)
	}
	var off []string
	if s.Off != nil {
		off = s.Off()
	}
	for i := range out {
		out[i].Enabled = !slices.Contains(off, out[i].Name)
	}
	return out
}

func (s *Store) active() []Skill {
	return slices.DeleteFunc(s.Skills(), func(k Skill) bool { return k.Error != "" || !k.Enabled })
}

// Own is the person's skill of that name, whatever is wrong with it.
func (s *Store) Own(name string) (Skill, bool) {
	list := s.own()
	if i := slices.IndexFunc(list, func(k Skill) bool { return k.Name == name }); i >= 0 {
		return list[i], true
	}
	return Skill{}, false
}

// Save writes one of the person's skills; its header says its name.
func (s *Store) Save(text string) (Skill, error) {
	k, err := Parse(text)
	if err != nil {
		return k, err
	}
	s.writing.Lock()
	defer s.writing.Unlock()
	if _, there := s.Own(k.Name); !there && len(s.own()) >= maxOwn {
		return k, ErrInvalid{"There are already 100 skills of yours"}
	}
	if err := s.write(k.Name, text); err != nil {
		return k, err
	}
	for _, x := range s.Skills() {
		if x.Name == k.Name && x.Origin == Own {
			return x, nil
		}
	}
	return k, fmt.Errorf("the skill %s was not found after writing it", k.Name)
}

func (s *Store) write(name, text string) error {
	if err := os.MkdirAll(s.Dir, 0o750); err != nil {
		return err
	}
	root, err := os.OpenRoot(s.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if st, err := root.Lstat(name); err == nil && st.Mode()&fs.ModeSymlink != 0 {
		return ErrInvalid{isLink}
	}
	if err := root.Mkdir(name, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	// Whole or not at all: an assistant may be reading it.
	tmp := path.Join(name, "."+file+".new")
	if err := root.WriteFile(tmp, []byte(text), 0o640); err != nil {
		return err
	}
	return root.Rename(tmp, path.Join(name, file))
}

// Restore puts one of the person's files back as it was, broken or not.
func (s *Store) Restore(name, text string) error {
	if !fs.ValidPath(name) || strings.Contains(name, "/") || name == "." {
		return ErrNotFound
	}
	s.writing.Lock()
	defer s.writing.Unlock()
	return s.write(name, text)
}

// Delete removes one of the person's skills. Other files in its folder stay, and
// so does what a link points to.
func (s *Store) Delete(name string) error {
	s.writing.Lock()
	defer s.writing.Unlock()
	if _, ok := s.Own(name); !ok {
		return ErrNotFound
	}
	root, err := os.OpenRoot(s.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if st, err := root.Lstat(name); err == nil && st.Mode()&fs.ModeSymlink != 0 {
		return root.Remove(name)
	}
	if err := root.Remove(path.Join(name, file)); err != nil {
		return err
	}
	root.Remove(name) // fails if it holds something else
	return nil
}

// maxCatalog is the room of the catalog in every message, in characters.
const maxCatalog = 1400

// Catalog is the name and description of each skill in use, which the
// assistants always have in front. Long descriptions are cut before any skill
// is left out.
func (s *Store) Catalog() string {
	list := s.active()
	if len(list) == 0 {
		return ""
	}
	for _, room := range []int{1024, 200, 140, 100, 70, 40, 0} {
		var b strings.Builder
		b.WriteString("Skills:")
		for _, k := range list {
			b.WriteString("\n- " + k.Name)
			if room > 0 {
				b.WriteString(": " + cut(k.Description, room))
			}
		}
		if utf8.RuneCountInString(b.String()) <= maxCatalog {
			return b.String()
		}
	}
	out := "Skills:"
	for i, k := range list {
		more := fmt.Sprintf("\n- and %d more: search_knowledge finds them", len(list)-i)
		if utf8.RuneCountInString(out)+len(k.Name)+3+len(more) > maxCatalog {
			return out + more
		}
		out += "\n- " + k.Name
	}
	return out
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return s
}
