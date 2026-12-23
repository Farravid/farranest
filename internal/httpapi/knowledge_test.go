package httpapi

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/caller"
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
