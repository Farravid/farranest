package httpapi

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/knowledge"
	"github.com/farravid/farranest/internal/l10n"
)

const boiler = "---\nname: boiler\ndescription: The boiler does not start.\n---\n\nLook at the pressure.\n"

func (c *client) skill(name string) map[string]any {
	c.t.Helper()
	_, list := c.doList("GET", "/api/v1/skills")
	for _, k := range list {
		if k["name"] == name {
			return k
		}
	}
	return nil
}

func TestSkillsInSettings(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	want := func(status int, method, path string, body any) map[string]any {
		t.Helper()
		resp, out := c.do(method, "/api/v1"+path, body, true)
		if resp.StatusCode != status {
			t.Fatalf("%s %s: %d %v", method, path, resp.StatusCode, out)
		}
		return out
	}
	undo := func() {
		t.Helper()
		last := a.list("list_audit", nil)[0]
		want(204, "POST", fmt.Sprintf("/audit/%v/undo", last["id"]), nil)
	}
	text := func(s string) map[string]string { return map[string]string{"text": s} }

	want(200, "POST", "/skills", text(boiler))
	want(409, "POST", "/skills", text(boiler))
	want(409, "POST", "/skills", text(strings.Replace(boiler, "boiler", "app-down", 1)))
	if out := want(400, "POST", "/skills", text("no header")); out["error"] != "invalid_skill" {
		t.Fatalf("%v", out)
	}
	want(400, "PUT", "/skills/other", text(boiler))
	if got := a.raw("read_knowledge", map[string]any{"ref": "boiler"}); got.Text != "Look at the pressure." {
		t.Fatalf("read %q", got.Text)
	}

	want(200, "PUT", "/skills/boiler", text(boiler+"\nThen the valve.\n"))
	undo()
	if got := c.skill("boiler")["text"]; got != boiler {
		t.Fatalf("undone to %q", got)
	}
	want(200, "DELETE", "/skills/boiler", nil)
	if c.skill("boiler") != nil {
		t.Fatal("still there")
	}
	undo()
	if c.skill("boiler") == nil {
		t.Fatal("the deleted one is not back")
	}
	want(200, "PUT", "/skills/boiler/enabled", map[string]bool{"enabled": false})
	if c.skill("boiler")["enabled"] != false || !a.raw("read_knowledge", map[string]any{"ref": "boiler"}).IsError {
		t.Fatal("turned off and in use")
	}
	undo()
	if c.skill("boiler")["enabled"] != true {
		t.Fatal("still off")
	}
	want(404, "PUT", "/skills/nope/enabled", map[string]bool{"enabled": false})
	want(400, "PUT", "/skills/boiler/enabled", map[string]any{})
	want(404, "DELETE", "/skills/app-down", nil)

	// Yours in the place of a built-in, and back.
	want(200, "PUT", "/skills/proxy", text(strings.Replace(boiler, "boiler", "proxy", 1)))
	if k := c.skill("proxy"); k["origin"] != "own" || k["replaces"] != true {
		t.Fatalf("%v", k)
	}
	undo()
	if k := c.skill("proxy"); k["origin"] != "builtin" {
		t.Fatalf("%v", k)
	}
	if hits := a.list("search_knowledge", map[string]any{"query": "archivado"}); !slices.ContainsFunc(hits, func(h map[string]any) bool {
		return h["ref"] == "docs/monitors#removed-archived-and-ignored" && h["origin"] == "docs"
	}) {
		t.Fatalf("the archived monitor: %v", hits)
	}
}

// Skills are read as guidance, so no assistant and no key may write one.
func TestOnlyAPersonWritesSkills(t *testing.T) {
	c := newServer(t)
	c.setup()
	scopes := newAssistant(c).who.Scopes
	c.newKey("bot", scopes, true)
	for _, who := range []caller.Caller{{Kind: "apikey", KeyID: c.keyID("bot")}, caller.Agent("watchdog", scopes...)} {
		for _, x := range [][2]string{{"POST", "/skills"}, {"PUT", "/skills/app-down"}, {"DELETE", "/skills/app-down"}, {"PUT", "/skills/app-down/enabled"}} {
			st, _, err := c.srv.Do(t.Context(), who, x[0], "/api/v1"+x[1], map[string]any{"text": boiler, "enabled": false}, nil)
			if err != nil || st != http.StatusForbidden {
				t.Errorf("%s %s as %s: %d %v", x[0], x[1], who.Kind, st, err)
			}
		}
	}
}

type skillsEnv struct {
	*client
	a assistant
}

func newSkillsEnv(t *testing.T) skillsEnv {
	c := newServer(t)
	c.setup()
	return skillsEnv{c, newAssistant(c)}
}

func (e skillsEnv) send(method, path string, body any) (int, map[string]any) {
	r, out := e.do(method, "/api/v1"+path, body, true)
	return r.StatusCode, out
}

func (e skillsEnv) last() map[string]any { return e.a.list("list_audit", nil)[0] }

func (e skillsEnv) undo() (int, map[string]any) {
	return e.send("POST", fmt.Sprintf("/audit/%v/undo", e.last()["id"]), nil)
}

func (e skillsEnv) file(name, text string) string {
	e.t.Helper()
	p := filepath.Join(e.srv.Knowledge.Dir, name, "SKILL.md")
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return p
}

// Undoing the undo of a skill's change would write it or delete it.
func TestAssistantCannotUndoSkills(t *testing.T) {
	e := newSkillsEnv(t)
	try := func(there bool) {
		t.Helper()
		if res := e.a.raw("undo_change", map[string]any{"auditId": e.last()["id"]}); !res.IsError {
			t.Errorf("undone: %+v", res)
		}
		if (e.skill("boiler") != nil) != there {
			t.Errorf("the assistant changed it; there: %v", !there)
		}
	}
	e.send("POST", "/skills", map[string]string{"text": boiler})
	try(true)
	e.undo()
	try(false)
	e.undo()
	e.send("DELETE", "/skills/boiler", nil)
	try(false)
	e.undo()
	try(true)
}

func TestSkillThatCannotBePutBack(t *testing.T) {
	for what, text := range map[string]string{"17 KB": boiler + strings.Repeat("x", 17<<10), "latin1": boiler + "calefacci\xf3n\n"} {
		e := newSkillsEnv(t)
		p := e.file("boiler", text)
		if k := e.skill("boiler"); k["whole"] != false {
			t.Errorf("%s: %v", what, k["whole"])
		}
		for _, change := range []func() (int, map[string]any){
			func() (int, map[string]any) {
				return e.send("PUT", "/skills/boiler", map[string]string{"text": boiler})
			},
			func() (int, map[string]any) { return e.send("DELETE", "/skills/boiler", nil) },
		} {
			e.file("boiler", text)
			if st, out := change(); st != 200 {
				t.Fatalf("%s: %d %v", what, st, out)
			}
			if e.last()["undoable"] != false {
				t.Errorf("%s: %v can be undone", what, e.last()["action"])
			}
			if st, _ := e.undo(); st != 409 {
				t.Errorf("%s: undone with %d", what, st)
			}
		}
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s: an empty file is back", what)
		}

		// Put there after a change that can be undone, it is not lost either.
		e.send("POST", "/skills", map[string]string{"text": boiler})
		e.file("boiler", text)
		st, out := e.undo()
		if b, _ := os.ReadFile(p); st != 400 || string(b) != text {
			t.Errorf("%s: %d %v, %d bytes left", what, st, out, len(b))
		}
	}
}

func TestSwitchGoesWithTheSkill(t *testing.T) {
	e := newSkillsEnv(t)
	on := func(name string, want bool) {
		t.Helper()
		if k := e.skill(name); k == nil || k["enabled"] != want {
			t.Fatalf("%s: %v, want enabled %v", name, k, want)
		}
	}
	turn := func(name string, v bool) {
		t.Helper()
		if st, out := e.send("PUT", "/skills/"+name+"/enabled", map[string]bool{"enabled": v}); st != 200 {
			t.Fatal(st, out)
		}
	}
	add := map[string]string{"text": boiler}
	e.send("POST", "/skills", add)
	turn("boiler", false)
	e.send("DELETE", "/skills/boiler", nil)
	if off := e.srv.Settings.Get().Skills.Off; len(off) != 0 {
		t.Fatalf("still off: %v", off)
	}
	e.undo()
	on("boiler", false)
	e.undo() // deleted again
	e.send("POST", "/skills", add)
	on("boiler", true)

	// Deleted by hand while it was off.
	turn("boiler", false)
	os.RemoveAll(filepath.Join(e.srv.Knowledge.Dir, "boiler"))
	e.send("POST", "/skills", add)
	on("boiler", true)

	// Undoing an edit leaves the switch where it is now.
	turn("boiler", false)
	e.send("PUT", "/skills/boiler", map[string]string{"text": boiler + "more"})
	id := e.last()["id"]
	turn("boiler", true)
	e.send("POST", fmt.Sprintf("/audit/%v/undo", id), nil)
	on("boiler", true)

	// Yours in the place of a built-in that was off, undone: still off. Deleted: on.
	proxy := map[string]string{"text": strings.Replace(boiler, "boiler", "proxy", 1)}
	turn("proxy", false)
	e.send("PUT", "/skills/proxy", proxy)
	e.undo()
	on("proxy", false)
	e.send("PUT", "/skills/proxy", proxy)
	e.send("DELETE", "/skills/proxy", nil)
	on("proxy", true)
}

func TestFolderNoHeaderCanMatch(t *testing.T) {
	e := newSkillsEnv(t)
	e.file("My Skill", strings.Replace(boiler, "boiler", "my-skill", 1))
	if k := e.skill("My Skill"); k["error"] != knowledge.BadFolder {
		t.Errorf("%v", k["error"])
	}
	if st, out := e.send("PUT", "/skills/My%20Skill", map[string]string{"text": boiler}); st != 400 || out["message"] != knowledge.BadFolder {
		t.Errorf("%d %v", st, out)
	}
	if st, _ := e.send("DELETE", "/skills/My%20Skill", nil); st != 200 {
		t.Errorf("delete: %d", st)
	}
}

// What Farranest says about a file is its own text, so it is translated.
func TestSkillErrorsInSpanish(t *testing.T) {
	e := newSkillsEnv(t)
	e.file("My Skill", boiler)
	if err := os.Symlink(t.TempDir(), filepath.Join(e.srv.Knowledge.Dir, "linked")); err != nil {
		t.Skip(err)
	}
	for _, n := range []string{"My Skill", "linked"} {
		msg := e.skill(n)["error"].(string)
		if es := l10n.Default().Translate("es", msg); msg == "" || es == msg {
			t.Errorf("%s: %q", n, msg)
		}
	}
}
