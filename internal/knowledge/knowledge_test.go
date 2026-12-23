package knowledge

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func newStore(t *testing.T, off ...string) *Store {
	return &Store{Docs: os.DirFS("../../website/src/content/docs"), Dir: filepath.Join(t.TempDir(), "skills"), Off: func() []string { return off }}
}

func skill(name, description, body string) string {
	return "---\nname: " + name + "\ndescription: " + description + "\n---\n\n" + body + "\n"
}

func (s *Store) put(t *testing.T, name, text string) {
	t.Helper()
	if err := s.write(name, text); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, s *Store, name string) Skill {
	t.Helper()
	list := s.Skills()
	i := slices.IndexFunc(list, func(k Skill) bool { return k.Name == name })
	if i < 0 {
		t.Fatalf("%s is not listed", name)
	}
	return list[i]
}

func refs(t *testing.T, s *Store, q string) (out []string) {
	t.Helper()
	hits, err := s.Search(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hits {
		if h.Fragment == "" || h.Title == "" || h.Origin == "" {
			t.Errorf("%q: incomplete %+v", q, h)
		}
		if d, ok := s.Read(h.Ref); !ok || d.Text == "" {
			t.Errorf("%q: %s can't be read", q, h.Ref)
		}
		out = append(out, h.Ref)
	}
	return out
}

func TestSearch(t *testing.T) {
	s := newStore(t)
	for q, want := range map[string]string{
		"archivado":                         "docs/monitors#removed-archived-and-ignored",
		"ARCHIVED monitor":                  "docs/monitors#removed-archived-and-ignored",
		"árchived":                          "docs/monitors#removed-archived-and-ignored", // spanish:ok
		"PVEAuditor":                        "docs/proxmox#create-a-read-only-token",
		"container killed out of memory":    "memory-limits",
		`"unbalanced AND ( restic* OR NEAR`: "docs/backups#restic-plans",
	} {
		if got := refs(t, s, q); !slices.Contains(got, want) {
			t.Errorf("%q: %v, want %s", q, got, want)
		}
	}
	for _, q := range []string{"", " ? ", "zzzzqqqq"} {
		if got := refs(t, s, q); len(got) != 0 {
			t.Errorf("%q: %v", q, got)
		}
	}
	// What the person writes is found at once, without its accents.
	if _, err := s.Save(skill("boiler", "The boiler.", "La calefacción está en el sótano.")); err != nil { // spanish:ok
		t.Fatal(err)
	}
	if got := refs(t, s, "sotano"); !slices.Equal(got, []string{"boiler"}) {
		t.Fatalf("own skill: %v", got)
	}
	if err := s.Delete("boiler"); err != nil {
		t.Fatal(err)
	}
	if got := refs(t, s, "sotano"); len(got) != 0 {
		t.Fatalf("deleted and still found: %v", got)
	}
}

func TestReadLongPageGivesItsSections(t *testing.T) {
	s := newStore(t)
	d, ok := s.Read("docs/backups")
	if !ok || len(d.Text) > maxPage || !strings.Contains(d.Text, "docs/backups#create-a-repository") {
		t.Fatalf("%v %d: %s", ok, len(d.Text), d.Text)
	}
	d, ok = s.Read("docs/backups#create-a-repository")
	if !ok || d.Origin != Docs || !strings.Contains(d.Text, "restic init") {
		t.Fatalf("section: %+v", d)
	}
	for _, ref := range []string{"", "docs/", "docs/nope", "docs/backups#nope", "docs/../../../package", "../app-down"} {
		if _, ok := s.Read(ref); ok {
			t.Errorf("%q was read", ref)
		}
	}
}

func TestBrokenSkillIsShownAndBreaksNothing(t *testing.T) {
	s := newStore(t)
	for name, c := range map[string]struct{ text, want string }{
		"no-header":      {"Just text", "header is missing"},
		"no-description": {"---\nname: no-description\n---\nBody", "no description"},
		"bad-yaml":       {"---\nname: [\n---\nBody", "can't be read"},
		"no-body":        {skill("no-body", "x", ""), "nothing below"},
		"other-name":     {skill("another", "x", "Body"), "must be the same"},
		"too-long":       {skill("too-long", "x", strings.Repeat("a", MaxText)), "16 KB"},
		"not-text":       {"\xff\xfe", "UTF-8"},
		"app-down":       {"Broken replacement", "header is missing"},
	} {
		s.put(t, name, c.text)
		k := get(t, s, name)
		if k.Origin != Own || !strings.Contains(k.Error, c.want) {
			t.Errorf("%s: %q, want %q", name, k.Error, c.want)
		}
	}
	if err := os.MkdirAll(filepath.Join(s.Dir, "folder", file), 0o750); err != nil {
		t.Fatal(err)
	}
	if k := get(t, s, "folder"); k.Error == "" {
		t.Error("a folder called SKILL.md is not an error")
	}
	cat := s.Catalog()
	if strings.Contains(cat, "no-description") || !strings.Contains(cat, "- app-down: ") {
		t.Fatalf("catalog: %s", cat)
	}
	if d, ok := s.Read("app-down"); !ok || d.Origin != BuiltIn {
		t.Fatalf("a broken file took the place of the built-in: %+v", d)
	}
}

func TestOwnSkills(t *testing.T) {
	s := newStore(t, "proxmox")
	if get(t, s, "proxmox").Enabled || strings.Contains(s.Catalog(), "- proxmox") {
		t.Fatal("turned off and in use")
	}
	if _, ok := s.Read("proxmox"); ok {
		t.Fatal("a skill turned off is read")
	}
	if k, err := s.Save(skill("app-down", "Mine.", "My way.")); err != nil || !k.Replaces {
		t.Fatalf("%+v %v", k, err)
	}
	if d, _ := s.Read("app-down"); d.Text != "My way." || d.Origin != Own {
		t.Fatalf("read %+v", d)
	}
	if n := strings.Count(s.Catalog(), "- app-down"); n != 1 {
		t.Fatalf("%d times in the catalog", n)
	}
	note := filepath.Join(s.Dir, "app-down", "notes.txt")
	os.WriteFile(note, []byte("x"), 0o600)
	if err := s.Delete("app-down"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(note); err != nil {
		t.Fatal("another file of the person's was deleted")
	}
	if get(t, s, "app-down").Origin != BuiltIn {
		t.Fatal("the built-in is not back")
	}
	if err := s.Delete("proxy"); err != ErrNotFound {
		t.Fatalf("a built-in deleted: %v", err)
	}
	for _, name := range []string{"../x", "a/b", ".", "..", "/etc"} {
		if _, err := s.Save(skill(name, "x", "y")); err == nil {
			t.Errorf("saved as %q", name)
		}
		if err := s.Restore(name, "x"); err == nil {
			t.Errorf("restored as %q", name)
		}
		if err := s.Delete(name); err != ErrNotFound {
			t.Errorf("delete %q: %v", name, err)
		}
	}
}

// A link inside the folder does not take the reader out of it.
func TestSkillFolderIsNotLeft(t *testing.T) {
	s := newStore(t)
	out := t.TempDir()
	os.WriteFile(filepath.Join(out, file), []byte(skill("away", "Outside.", "secret text")), 0o600)
	os.MkdirAll(s.Dir, 0o750)
	if err := os.Symlink(out, filepath.Join(s.Dir, "away")); err != nil {
		t.Skip(err)
	}
	if _, ok := s.Read("away"); ok {
		t.Fatal("read outside the folder")
	}
}

func TestCatalogFits(t *testing.T) {
	s := newStore(t)
	full := s.Catalog()
	if len(builtins()) == 0 || utf8.RuneCountInString(full) > maxCatalog || strings.Contains(full, "…") {
		t.Fatalf("the built-in ones alone: %d characters\n%s", utf8.RuneCountInString(full), full)
	}
	for i := range 60 {
		name := fmt.Sprintf("own-%02d-%s", i, strings.Repeat("z", 40))
		s.put(t, name, skill(name, strings.Repeat("ñ", 1000), "Body")) // spanish:ok
	}
	got := s.Catalog()
	if utf8.RuneCountInString(got) > maxCatalog || !strings.Contains(got, "more: search_knowledge finds them") {
		t.Fatalf("%d characters\n%s", utf8.RuneCountInString(got), got)
	}
}
