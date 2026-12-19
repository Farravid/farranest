package overview

import (
	"context"
	"reflect"
	"testing"

	"github.com/farravid/farranest/internal/store"
)

func open(t *testing.T) *Prefs {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, u := range []string{"sam", "robin"} {
		if _, err := st.DB.Exec(`INSERT INTO users(username, role, created_at) VALUES (?, 'admin', 0)`, u); err != nil {
			t.Fatal(err)
		}
	}
	return &Prefs{DB: st.DB}
}

func ids(l Layout) []string {
	var out []string
	for _, s := range l.Sections {
		if s.Visible {
			out = append(out, s.ID)
		}
	}
	return out
}

func TestDefaultLayout(t *testing.T) {
	p := open(t)
	l, err := p.Get(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if l.Custom {
		t.Fatal("a person who never saved has the default layout")
	}
	if len(l.Sections) != len(Catalog) {
		t.Fatalf("every catalog section is listed: %d", len(l.Sections))
	}
	for _, s := range l.Sections {
		if s.ID == "weather" && s.Visible {
			t.Fatal("the weather is off by default")
		}
	}
	if got := ids(l); got[0] != "status" {
		t.Fatalf("status strip first: %v", got)
	}
}

func TestSaveKeepsOrderAndAppendsMissing(t *testing.T) {
	p := open(t)
	ctx := context.Background()
	l, err := p.Save(ctx, 1, []Section{{"map", true}, {"status", false}, {"services", true}})
	if err != nil {
		t.Fatal(err)
	}
	if !l.Custom || l.Sections[0] != (Section{"map", true}) || l.Sections[1] != (Section{"status", false}) || len(l.Sections) != len(Catalog) {
		t.Fatalf("saved: %+v", l)
	}
	again, _ := p.Get(ctx, 1)
	if !reflect.DeepEqual(again, l) {
		t.Fatalf("read back %+v, want %+v", again, l)
	}
}

func TestSaveRefusesUnknownAndDuplicates(t *testing.T) {
	p := open(t)
	for _, in := range [][]Section{{{"weather-radar", true}}, {{"status", true}, {"status", false}}} {
		if _, err := p.Save(context.Background(), 1, in); err == nil {
			t.Fatalf("accepted %v", in)
		}
	}
}

func TestResetAndOtherUser(t *testing.T) {
	p := open(t)
	ctx := context.Background()
	if _, err := p.Save(ctx, 1, []Section{{"status", false}}); err != nil {
		t.Fatal(err)
	}
	other, _ := p.Get(ctx, 2)
	if other.Custom || !reflect.DeepEqual(other, Default()) {
		t.Fatalf("robin sees sam's layout: %+v", other)
	}
	if err := p.Reset(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if l, _ := p.Get(ctx, 1); !reflect.DeepEqual(l, Default()) {
		t.Fatalf("after reset: %+v", l)
	}
}

// A section removed from the catalog in a later version disappears from a saved layout instead of breaking it.
func TestStoredUnknownSectionIsDropped(t *testing.T) {
	p := open(t)
	if _, err := p.DB.Exec(`INSERT INTO overview_layouts(user_id, sections, updated_at) VALUES (1, '[{"id":"gone","visible":true},{"id":"jobs","visible":false}]', 0)`); err != nil {
		t.Fatal(err)
	}
	l, err := p.Get(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if l.Sections[0] != (Section{"jobs", false}) || len(l.Sections) != len(Catalog) {
		t.Fatalf("%+v", l)
	}
}

// A layout saved before 0.1.0 names «Where things live» tree: it becomes the
// map summary in the same place, with the same visibility.
func TestOldTreeBecomesMap(t *testing.T) {
	p := open(t)
	ctx := context.Background()
	if _, err := p.DB.Exec(`INSERT INTO overview_layouts(user_id, sections, updated_at) VALUES (1, ?, 0)`,
		`[{"id":"status","visible":true},{"id":"tree","visible":true},{"id":"services","visible":false}]`); err != nil {
		t.Fatal(err)
	}
	l, err := p.Get(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if l.Sections[1] != (Section{"map", true}) || len(l.Sections) != len(Catalog) {
		t.Fatalf("read: %+v", l.Sections)
	}
	for _, s := range l.Sections {
		if s.ID == "tree" {
			t.Fatal("tree is still listed")
		}
	}
	// A page loaded before the update may still send tree.
	saved, err := p.Save(ctx, 1, []Section{{"tree", false}, {"status", true}})
	if err != nil || saved.Sections[0] != (Section{"map", false}) {
		t.Fatalf("save: %+v, %v", saved.Sections, err)
	}
}
