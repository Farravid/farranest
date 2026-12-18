package perfiles

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

// before is a Farranest of before connections: Ajustes › IA as one endpoint and
// the agents' own models (raw JSON, with sealed keys) in their versions.
func before(t *testing.T, ai map[string]any, models map[string]string) (*store.Store, *secrets.Box) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := secrets.New([32]byte{7})
	ctx := context.Background()
	if ai != nil {
		if err := st.PutJSON(ctx, "settings", map[string]any{"ai": ai}); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for agent, m := range models {
		n++
		if _, err := st.DB.Exec(`INSERT INTO agent_versions(agent,version,criterio,model,autonomy,by,at,note,budget) VALUES(?,1,'','`+m+`','propone','alex',?,'',0)`, agent, n); err != nil {
			t.Fatal(err)
		}
	}
	return st, box
}

// migrate starts Farranest as main does: settings, then the agents.
func migrate(t *testing.T, st *store.Store, box *secrets.Box) (*settings.Service, *Store) {
	t.Helper()
	ctx := context.Background()
	set, err := settings.Load(ctx, st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{DB: st.DB}
	if err := s.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateModels(ctx, set); err != nil {
		t.Fatal(err)
	}
	return set, s
}

func seal(box *secrets.Box, v string) string { s, _ := box.Seal(v); return s }

// Ajustes › IA alone becomes the default
// connection, written at once, with its key.
func TestMigrateSettingsOnly(t *testing.T) {
	box, _ := secrets.New([32]byte{7})
	st, _ := before(t, map[string]any{"enabled": true, "provider": "openai", "baseUrl": "http://192.168.1.30:8080/v1", "model": "qwen", "key": seal(box, "k"),
		"source": "person"}, nil)
	set, s := migrate(t, st, box)
	ai := set.Get().AI
	c, ok := ai.Conn(ai.Default)
	if !ok || len(ai.Conns) != 1 || c.Name != "Local" || c.Provider != "openai" || c.BaseURL != "http://192.168.1.30:8080/v1" || c.Model != "qwen" || set.Reveal(c.Key) != "k" || !ai.Enabled {
		t.Fatalf("%+v", ai)
	}
	var raw map[string]map[string]any
	st.GetJSON(context.Background(), "settings", &raw)
	if _, old := raw["ai"]["baseUrl"]; old || raw["ai"]["default"] != c.ID {
		t.Fatalf("stored: %v", raw["ai"])
	}
	if e := s.Endpoint("asistente", ai); !e.Default || e.Model != "qwen" || e.Key != c.Key {
		t.Fatalf("%+v", e)
	}
	// Nothing configured: no connection.
	st2, box2 := before(t, map[string]any{"enabled": false, "provider": "openai"}, nil)
	set2, _ := migrate(t, st2, box2)
	if a := set2.Get().AI; len(a.Conns) != 0 || a.Default != "" {
		t.Fatalf("%+v", a)
	}
}

// An agent's own model on the server and key of Ajustes is that connection
// with its model; one somewhere else is a new connection with its key.
func TestMigrateOwnModels(t *testing.T) {
	box, _ := secrets.New([32]byte{7})
	st, _ := before(t, map[string]any{"enabled": true, "provider": "openai", "baseUrl": "http://ia.lan:8080/v1", "model": "qwen", "key": seal(box, "k")},
		map[string]string{
			// Same server, no key of its own: it used the key of Ajustes.
			"inventario": `{"provider":"openai","baseUrl":"http://ia.lan:8080/v1/","model":"qwen-grande"}`,
			"asistente":  `{"provider":"openai","baseUrl":"http://ia.lan:8080/v1","model":"qwen","key":"` + seal(box, "k") + `"}`,
			"vigilante":  `{"provider":"claude-code","model":"sonnet","key":"` + seal(box, "tok") + `"}`,
			// Anthropic's API never got the key of Ajustes.
			"actualizaciones": `{"provider":"anthropic","model":"claude"}`,
		})
	set, s := migrate(t, st, box)
	ai := set.Get().AI
	if len(ai.Conns) != 3 || ai.Default != "c1" {
		t.Fatalf("%+v", ai.Conns)
	}
	if m := s.Model("inventario"); m == nil || *m != (Model{Conn: "c1", Model: "qwen-grande"}) {
		t.Fatalf("inventario: %+v", m)
	}
	if m := s.Model("asistente"); m == nil || *m != (Model{Conn: "c1"}) {
		t.Fatalf("asistente: %+v", m)
	}
	cc := Resolve(ai, s.Model("vigilante"))
	if cc.ConnName != "Claude" || cc.Provider != ClaudeCode || cc.Model != "sonnet" || set.Reveal(cc.Key) != "tok" {
		t.Fatalf("vigilante: %+v", cc)
	}
	an := Resolve(ai, s.Model("actualizaciones"))
	if an.ConnName != "Anthropic" || an.Default || an.Key != "" || an.Model != "claude" {
		t.Fatalf("actualizaciones: %+v", an)
	}
	// Idempotent: a second start finds nothing to do.
	set2, s2 := migrate(t, st, box)
	if len(set2.Get().AI.Conns) != 3 || *s2.Model("inventario") != (Model{Conn: "c1", Model: "qwen-grande"}) {
		t.Fatalf("%+v", set2.Get().AI.Conns)
	}
	var raw string
	st.DB.QueryRow(`SELECT model FROM agent_versions WHERE agent='vigilante'`).Scan(&raw)
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m); m["key"] != nil || strings.Contains(raw, "provider") {
		t.Fatalf("the version keeps only the choice: %s", raw)
	}
}

// A model of its own with another key on the server of Ajustes is a
// second connection to that server.
func TestMigrateOtherKeySameServer(t *testing.T) {
	box, _ := secrets.New([32]byte{7})
	st, _ := before(t, map[string]any{"enabled": true, "provider": "openai", "baseUrl": "http://ia.lan:8080/v1", "model": "qwen", "key": seal(box, "k")},
		map[string]string{"inventario": `{"provider":"openai","baseUrl":"http://ia.lan:8080/v1","model":"qwen","key":"` + seal(box, "otra") + `"}`})
	set, s := migrate(t, st, box)
	e := Resolve(set.Get().AI, s.Model("inventario"))
	if e.Default || e.ConnName != "Local 2" || set.Reveal(e.Key) != "otra" {
		t.Fatalf("%+v", e)
	}
}
