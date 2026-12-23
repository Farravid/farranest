package knowledge

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
		"container killed over and over":    "app-down",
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

func TestConcurrentSaves(t *testing.T) {
	s := newStore(t)
	a, b := skill("boiler", "A.", strings.Repeat("a", 15000)), skill("boiler", "B.", "short")
	s.put(t, "boiler", a)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			var err error
			if text := []string{a, b}[i%2]; i%4 < 2 {
				_, err = s.Save(text)
			} else {
				err = s.Restore("boiler", text)
			}
			if err != nil {
				t.Error(err)
			}
			if k, _ := s.Own("boiler"); k.Text != a && k.Text != b {
				t.Errorf("neither of the two: %d bytes, %s", len(k.Text), k.Error)
			}
		})
	}
	wg.Wait()
}

func TestOnly100AreUsedAndTheRestAreShown(t *testing.T) {
	s := newStore(t)
	for i := range maxOwn + 1 {
		n := fmt.Sprintf("s-%03d", i)
		s.put(t, n, skill(n, "x.", "y"))
	}
	if k := get(t, s, "s-099"); k.Error != "" {
		t.Errorf("the hundredth: %s", k.Error)
	}
	if k := get(t, s, "s-100"); !strings.Contains(k.Error, "100 skills") || !k.Whole {
		t.Errorf("%+v", k)
	}
	if _, ok := s.Read("s-100"); ok {
		t.Error("shown as not used, and used")
	}
	if _, err := s.Save(skill("another", "x", "y")); err == nil {
		t.Error("one more was saved")
	}
}

// Whatever is in the folder is listed with an error in Farranest's own words, and
// no link is read, written through or followed to delete.
func TestOddFilesAreShown(t *testing.T) {
	s := newStore(t)
	mk := func(n string) string {
		d := filepath.Join(s.Dir, n)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		return d
	}
	s.put(t, "real", skill("real", "x.", "y"))
	out := t.TempDir()
	away := filepath.Join(out, file)
	os.WriteFile(away, []byte(skill("away", "x.", "y")), 0o600)
	os.WriteFile(filepath.Join(s.Dir, "notes.txt"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(mk("closed"), file), []byte(skill("closed", "x.", "y")), 0o000)
	mk("empty")
	for link, to := range map[string]string{
		"away": out, "inside": "real", "nowhere": "gone",
		filepath.Join(mk("file-away"), file): away, filepath.Join(mk("file-gone"), file): "gone",
	} {
		if !filepath.IsAbs(link) {
			link = filepath.Join(s.Dir, link)
		}
		if err := os.Symlink(to, link); err != nil {
			t.Skip(err)
		}
	}
	want := map[string]string{"away": isLink, "inside": isLink, "nowhere": isLink, "file-away": isLink, "file-gone": isLink, "closed": unreadable, "real": ""}
	if os.Geteuid() == 0 {
		want["closed"] = "" // root reads it all the same
	}
	for _, k := range s.own() {
		if e, ok := want[k.Name]; !ok || k.Error != e || k.Whole != (e == "") {
			t.Errorf("%s: whole %v, %q", k.Name, k.Whole, k.Error)
		}
		delete(want, k.Name)
	}
	if len(want) > 0 {
		t.Errorf("not listed: %v", want)
	}
	for _, n := range []string{"away", "inside"} {
		if _, err := s.Save(skill(n, "x.", "written")); err == nil {
			t.Errorf("written through the link %s", n)
		}
		if err := s.Delete(n); err != nil {
			t.Errorf("%s: %v", n, err)
		}
		if _, there := s.Own(n); there {
			t.Errorf("%s is still there", n)
		}
	}
	if b, _ := os.ReadFile(away); string(b) != skill("away", "x.", "y") || get(t, s, "real").Error != "" {
		t.Error("what a link pointed to was touched")
	}
}
