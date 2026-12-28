package httpapi

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/farravid/farranest/internal/caller"
)

func (e skillsEnv) note(id any) map[string]any {
	e.t.Helper()
	_, list := e.doList("GET", "/api/v1/notes")
	for _, n := range list {
		if fmt.Sprint(n["id"]) == fmt.Sprint(id) {
			return n
		}
	}
	return nil
}

func (e skillsEnv) seed(q string, args ...any) {
	e.t.Helper()
	if _, err := e.srv.Store.DB.Exec(q, args...); err != nil {
		e.t.Fatal(err)
	}
}

func TestNotes(t *testing.T) {
	e := newSkillsEnv(t)
	e.seed(`INSERT INTO monitors(id,config,created_at) VALUES(70,'{"name":"Photos"}',0)`)
	want := func(status int, method, path string, body any) map[string]any {
		t.Helper()
		st, out := e.send(method, path, body)
		if st != status {
			t.Fatalf("%s %s: %d %v", method, path, st, out)
		}
		return out
	}
	want(400, "POST", "/notes", map[string]any{"monitorId": 70, "text": " "})
	want(400, "POST", "/notes", map[string]any{"monitorId": 71, "text": "x"})
	n := want(200, "POST", "/notes", map[string]any{"monitorId": 70, "text": "It takes 3 minutes to start"})
	if n["origin"] != "person" || n["state"] != "active" || n["monitorName"] != "Photos" || e.last()["summary"] != "Note about “Photos” added" {
		t.Fatalf("%v %v", n, e.last())
	}
	id := n["id"]
	path := fmt.Sprintf("/notes/%v", id)
	if _, hints := e.doList("GET", "/api/v1/notes/brief?monitor=70&symptom=x"); len(hints) != 1 || hints[0]["text"] != "It takes 3 minutes to start" {
		t.Fatalf("%v", hints)
	}
	want(400, "GET", "/notes/brief", nil)

	want(200, "PUT", path, map[string]any{"text": "It takes 5"})
	e.undo()
	if got := e.note(id)["text"]; got != "It takes 3 minutes to start" {
		t.Fatalf("undone to %q", got)
	}
	want(200, "DELETE", path, nil)
	if e.note(id) != nil {
		t.Fatal("still there")
	}
	want(404, "DELETE", path, nil)
	e.undo()
	if e.note(id) == nil {
		t.Fatal("the deleted one is not back")
	}
	want(409, "POST", path+"/accept", nil)
	e.seed(`UPDATE notes SET state='proposed'`)
	want(200, "POST", path+"/accept", nil)
	e.undo()
	if got := e.note(id)["state"]; got != "proposed" {
		t.Fatalf("%v", got)
	}
}

func TestLearnedSkills(t *testing.T) {
	e := newSkillsEnv(t)
	for i := range 6 {
		e.seed(`INSERT INTO monitors(id,config,created_at) VALUES(?,?,0)`, 70+i, fmt.Sprintf(`{"name":"App %d"}`, i))
		e.seed(`INSERT INTO notes(monitor_id,symptom_key,fix_key,origin,state,created_at,updated_at) VALUES(?,?,'restart app','agent','active',0,0)`, 70+i, []string{"stopped", "oom"}[i%2])
	}
	if _, l := e.doList("GET", "/api/v1/learned-skills"); len(l) != 2 {
		t.Fatalf("%v", l)
	}
	if st, out := e.send("POST", "/learned-skills/learned-stopped-restart", map[string]bool{"approve": true}); st != 200 {
		t.Fatal(st, out)
	}
	if e.skill("learned-stopped-restart") == nil {
		t.Fatal("approved and not a skill")
	}
	if st, _ := e.send("POST", "/learned-skills/learned-oom-restart", map[string]bool{"approve": false}); st != 200 {
		t.Fatal(st)
	}
	if st, _ := e.send("POST", "/learned-skills/learned-oom-restart", map[string]bool{"approve": true}); st != 404 {
		t.Fatal(st)
	}
	if _, l := e.doList("GET", "/api/v1/learned-skills"); len(l) != 0 || e.skill("learned-oom-restart") != nil {
		t.Fatalf("%v", l)
	}
}

// An assistant that wrote a note would write its own next briefing.
func TestOnlyAPersonWritesNotes(t *testing.T) {
	c := newServer(t)
	c.setup()
	scopes := newAssistant(c).who.Scopes
	c.newKey("bot", scopes, true)
	for _, who := range []caller.Caller{{Kind: "apikey", KeyID: c.keyID("bot")}, caller.Agent("watchdog", scopes...)} {
		for _, x := range [][2]string{{"POST", "/notes"}, {"PUT", "/notes/1"}, {"POST", "/notes/1/accept"}, {"DELETE", "/notes/1"}, {"POST", "/learned-skills/learned-oom-restart"}} {
			st, _, err := c.srv.Do(t.Context(), who, x[0], "/api/v1"+x[1], map[string]any{"text": "x"}, nil)
			if err != nil || st != http.StatusForbidden {
				t.Errorf("%s %s as %s: %d %v", x[0], x[1], who.Kind, st, err)
			}
		}
	}
}
