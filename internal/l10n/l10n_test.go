package l10n

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func testCatalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := NewCatalog(map[string]string{
		"Certificate expires in %d days":    "El certificado caduca en %d días",
		"Certificate expires in 1 day":      "El certificado caduca en 1 día",
		"Update of %s failed: %v":           "Falló la actualización de %s: %v",
		"%s moved from %s to %s":            "%[1]s pasó de %[3]s a %[2]s",
		"No monitors to silence":            "Sin monitores que silenciar",
		"Merged":                            "Fusionado",
		"Docker no longer has container %q": "Docker ya no tiene el contenedor %q",
		"Restarted %s":                      "Reiniciado %s",
		"Restarted %s twice":                "Reiniciado %s dos veces",
		"Disk at %.1f%%":                    "Disco al %.1f %%",
		"Check \"%s\" edited":               "Comprobación «%s» editada",
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTranslate(t *testing.T) {
	c := testCatalog(t)
	cases := []struct{ lang, in, want string }{
		{"es", "Certificate expires in 14 days", "El certificado caduca en 14 días"},
		{"es", "Certificate expires in 1 day", "El certificado caduca en 1 día"},
		{"en", "Certificate expires in 14 days", "Certificate expires in 14 days"},
		// Rows written before the server spoke English come back in the asked language.
		{"en", "El certificado caduca en 3 días", "Certificate expires in 3 days"},
		{"es", "El certificado caduca en 3 días", "El certificado caduca en 3 días"},
		// Captured arguments are translated too: wrapped errors.
		{"es", "Update of grafana failed: No monitors to silence", "Falló la actualización de grafana: Sin monitores que silenciar"},
		// Spanish word order through explicit argument indexes, both ways.
		{"es", "nas moved from up to down", "nas pasó de down a up"},
		{"en", "nas pasó de down a up", "nas moved from up to down"},
		{"es", "Merged", "Fusionado"},
		{"es", `Docker no longer has container "web"`, `Docker ya no tiene el contenedor "web"`},
		// The entry with more literal text wins.
		{"es", "Restarted web twice", "Reiniciado web dos veces"},
		{"es", "Restarted web", "Reiniciado web"},
		// Numbers take the language's decimal mark, both ways.
		{"es", "Disk at 91.5%", "Disco al 91,5 %"},
		{"en", "Disco al 91,5 %", "Disk at 91.5%"},
		{"es", "Merged; Restarted web · Disk at 3%", "Fusionado; Reiniciado web · Disco al 3 %"},
		// A quoted argument is a name: copied, not translated.
		{"es", `Docker no longer has container "Merged"`, `Docker ya no tiene el contenedor "Merged"`},
		{"es", `Check "Merged" edited`, `Comprobación «Merged» editada`},
		// Data that is not a message stays as it is.
		{"es", "merged", "merged"},
		{"es", "grafana", "grafana"},
		{"es", "", ""},
		{"fr", "Merged", "Merged"},
	}
	for _, tc := range cases {
		if got := c.Translate(tc.lang, tc.in); got != tc.want {
			t.Errorf("Translate(%q, %q) = %q, want %q", tc.lang, tc.in, got, tc.want)
		}
	}
}

func TestNewCatalogRejectsBadEntries(t *testing.T) {
	for _, m := range []map[string]string{
		{"%s: %s": "%s: %s"},             // no literal text: would match anything
		{"%s running on %s": "%s en %s"}, // the same, in Spanish
		{"down": "caído"},                // a lowercase word looks like an enum value
		{"Up %s": "Arriba %s %s"},        // argument count differs
		{"Moved %s to %s": "%[3]s a %s"}, // index out of range
	} {
		if _, err := NewCatalog(m); err == nil {
			t.Errorf("NewCatalog(%v) accepted a bad entry", m)
		}
	}
}

func TestMiddlewareJSON(t *testing.T) {
	c := testCatalog(t)
	h := c.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Length", "999")
		w.Write([]byte(`{"message":"Merged","status":"merged","n":12345678901234567890,"items":[{"summary":"Certificate expires in 2 days"}]}` + "\n"))
	}))
	req := httptest.NewRequest("GET", "/api/v1/x", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: "es"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{`"message":"Fusionado"`, `"status":"merged"`, `12345678901234567890`, `"summary":"El certificado caduca en 2 días"`} {
		if !strings.Contains(body, want) {
			t.Errorf("body %s lacks %s", body, want)
		}
	}
	if cl := rec.Header().Get("Content-Length"); cl == "999" {
		t.Errorf("stale Content-Length kept")
	}
}

func TestMiddlewareSSE(t *testing.T) {
	c := testCatalog(t)
	h := c.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("event: update\ndata: {\"message\":\"Merged\",\"name\":\"Merged\"}\n\n"))
		w.(http.Flusher).Flush()
	}))
	req := httptest.NewRequest("GET", "/api/v1/events", nil)
	req.Header.Set("Accept-Language", "es-ES,es;q=0.9")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Body.String(); got != "event: update\ndata: {\"message\":\"Fusionado\",\"name\":\"Merged\"}\n\n" {
		t.Errorf("SSE body = %q", got)
	}
	if !rec.Flushed {
		t.Error("Flush did not reach the client")
	}
}

// serveES runs h behind the middleware for a Spanish reader and decodes the answer.
func serveES(t *testing.T, c *Catalog, h http.HandlerFunc) map[string]any {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/v1/x", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: "es"})
	rec := httptest.NewRecorder()
	c.Middleware(h).ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	return out
}

// What a person typed or a machine reported is never translated, even when
// it equals a catalog message; the server's own messages still are.
func TestMiddlewareLeavesDataAlone(t *testing.T) {
	c := testCatalog(t)
	out := serveES(t, c, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, map[string]any{
			"name": "Merged", "description": "Merged", "title": "Merged", "notes": "Merged",
			"tags":        []string{"Merged"},
			"lastMessage": "Certificate expires in 2 days",
			"reasons":     map[string]any{"reason": "Merged"},
		})
	})
	for k, want := range map[string]any{
		"name": "Merged", "description": "Merged", "title": "Merged", "notes": "Merged",
		"lastMessage": "El certificado caduca en 2 días",
	} {
		if out[k] != want {
			t.Errorf("%s = %v, want %v", k, out[k], want)
		}
	}
	if tags := out["tags"].([]any); tags[0] != "Merged" {
		t.Errorf("tags = %v", tags)
	}
	if r := out["reasons"].(map[string]any)["reason"]; r != "Merged" {
		t.Errorf("reason without Keys = %v", r)
	}
}

func TestMiddlewareKeys(t *testing.T) {
	c := testCatalog(t)
	out := serveES(t, c, func(w http.ResponseWriter, r *http.Request) {
		Keys(r, "title", "edges.label")
		writeTestJSON(w, map[string]any{
			"title": "Merged",
			"edges": []any{map[string]any{"label": "Merged"}},
			"nodes": []any{map[string]any{"label": "Merged"}},
		})
	})
	if out["title"] != "Fusionado" {
		t.Errorf("title = %v", out["title"])
	}
	if l := out["edges"].([]any)[0].(map[string]any)["label"]; l != "Fusionado" {
		t.Errorf("edges.label = %v", l)
	}
	if l := out["nodes"].([]any)[0].(map[string]any)["label"]; l != "Merged" {
		t.Errorf("nodes.label = %v, a path the handler did not ask for", l)
	}
}

// Names the server builds as "<machine> · <what>" translate after the
// machine; any other name stays.
func TestMiddlewareGeneratedNames(t *testing.T) {
	c := testCatalog(t)
	out := serveES(t, c, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, map[string]any{"name": "Merged · Merged", "monitorName": "Merged"})
	})
	if out["name"] != "Merged · Fusionado" || out["monitorName"] != "Merged" {
		t.Errorf("names = %v", out)
	}
}

func writeTestJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func TestMiddlewareLeavesOtherContent(t *testing.T) {
	c := testCatalog(t)
	h := c.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("Merged"))
	}))
	req := httptest.NewRequest("GET", "/install.sh", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: "es"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Body.String() != "Merged" {
		t.Errorf("plain text was rewritten: %q", rec.Body.String())
	}
}

func TestLang(t *testing.T) {
	for _, tc := range []struct{ cookie, accept, want string }{
		{"", "", "en"},
		{"es", "", "es"},
		{"en", "es-ES", "en"},
		{"", "es-ES,es;q=0.9", "es"},
		{"", "fr-FR,es;q=0.5", "en"},
		{"xx", "", "en"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		if tc.cookie != "" {
			r.AddCookie(&http.Cookie{Name: CookieName, Value: tc.cookie})
		}
		if tc.accept != "" {
			r.Header.Set("Accept-Language", tc.accept)
		}
		if got := Lang(r); got != tc.want {
			t.Errorf("Lang(cookie=%q, accept=%q) = %q, want %q", tc.cookie, tc.accept, got, tc.want)
		}
	}
}

func TestDefaultCatalog(t *testing.T) {
	Default()
}

// What an AI model wrote is not a catalog message, in any language: the reader
// gets its words. The texts of the hub in the same places are translated.
func TestMiddlewareLeavesAITextAlone(t *testing.T) {
	const es, en = "El contenedor db no arranca: depende de la copia, que falló en la máquina atlas", "The db container does not start: it depends on the backup, which failed: disk full"
	for lang, text := range map[string]string{EN: es, ES: en} {
		h := Default().Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeTestJSON(w, map[string]any{
				"run":       map[string]any{"by": "ai", "model": "m", "summary": text, "error": "Answered"},
				"assessed":  map[string]any{"by": "ai", "summary": text, "breaking": []string{text}, "migrations": []string{text}},
				"diagnosis": map[string]any{"model": "m", "summary": text},
				"reused":    map[string]any{"model": "reused", "summary": "Same as at 15:04: " + text},
				"rules":     map[string]any{"by": "rules", "summary": "Answered"},
				// The demo's AI says catalog messages.
				"demo": map[string]any{"by": "ai", "summary": "Answered", "breaking": []string{"Answered"}},
			})
		}))
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(&http.Cookie{Name: CookieName, Value: lang})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out map[string]map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"run", "assessed", "diagnosis"} {
			if got := out[k]["summary"]; got != text {
				t.Errorf("%s, %s: %v", lang, k, got)
			}
		}
		for _, k := range []string{"breaking", "migrations"} {
			if got := out["assessed"][k].([]any)[0]; got != text {
				t.Errorf("%s, %s: %v", lang, k, got)
			}
		}
		same, answered := "Same as at 15:04: "+text, "Answered"
		if lang == ES {
			same, answered = "igual que a las 15:04: "+text, "Respondió"
		}
		if got := out["reused"]["summary"]; got != same {
			t.Errorf("%s, reused: %v", lang, got)
		}
		if d := out["demo"]; d["summary"] != answered || d["breaking"].([]any)[0] != answered {
			t.Errorf("%s, demo: %v", lang, d)
		}
		if out["rules"]["summary"] != answered || out["run"]["error"] != answered {
			t.Errorf("%s: the hub's own texts: %v, %v", lang, out["rules"]["summary"], out["run"]["error"])
		}
	}
}

func TestMonitorNames(t *testing.T) {
	for in, want := range map[string]string{
		"atlas · disk /srv > 90 %":                "atlas · disco /srv > 90 %",
		"atlas · disk WDC WD80EFZZ-68BTXN0 (sda)": "atlas · disco WDC WD80EFZZ-68BTXN0 (sda)",
		"atlas · systemd units":                   "atlas · unidades de systemd",
	} {
		if got := Translate(ES, in); got != want {
			t.Errorf("Translate(es, %q) = %q, want %q", in, got, want)
		}
	}
}

func TestPilotTitles(t *testing.T) {
	for in, want := range map[string]string{
		"Name device 192.0.2.187 “Esp32c3 7f21”":              "Nombrar 192.0.2.187 como «Esp32c3 7f21»",
		"Name device 192.0.2.187 'Esp32c3 7f21'":              "Nombrar 192.0.2.187 como «Esp32c3 7f21»",
		"New errors in the logs: 3.8 per minute (before 0.1)": "Errores nuevos en los logs: 3,8 por minuto (antes 0,1)",
		// English titles quote with “ ”; rows stored with straight quotes still translate.
		"Give Ollama the icon “ollama” and the group “Local AI”": "Poner a Ollama icono «ollama» y grupo «Local AI»",
		"Give Ollama the icon 'ollama' and the group 'Local AI'": "Poner a Ollama icono «ollama» y grupo «Local AI»",
		// What a person did, inside a note of the memory.
		"A person did: Restarted app.service":                    "Lo hizo una persona: Reinició app.service",
		"A person did: Launched runbook 'Restart app'":           "Lo hizo una persona: Lanzó el runbook «Restart app»",
		"A person did: Monitor “App” edited":                     "Lo hizo una persona: Comprobación «App» editada",
		"A person did: Proxmox guest “nas” started":              "Lo hizo una persona: Máquina de Proxmox «nas» encendida",
		"A person did: Updates “app” from 1.2 to 1.3 (in place)": "Lo hizo una persona: Actualiza «app» de 1.2 a 1.3 (en el sitio)",
		"Maintenance window “Library migration” scheduled":       "Ventana de mantenimiento «Library migration» programada",
	} {
		if got := Translate(ES, in); got != want {
			t.Errorf("Translate(es, %q) = %q, want %q", in, got, want)
		}
	}
}

// The AI rows of Settings › Outgoing connections (cmd/farranest/agents.go).
func TestAIDestinations(t *testing.T) {
	for in, want := range map[string]string{
		`AI: connection “Local” (the default one)`: "IA: conexión «Local» (la predeterminada)",
		`AI: connection “Cloud”`:                   "IA: conexión «Cloud»",
		// What the audit says of a change to them (httpapi/h_aiconns.go).
		`AI: new connection “Local” (ollama · qwen3)`:     "IA: conexión nueva «Local» (ollama · qwen3)",
		`AI: connection “Local” changed (ollama · qwen3)`: "IA: conexión «Local» cambiada (ollama · qwen3)",
		`AI: connection “Local” deleted`:                  "IA: conexión «Local» borrada",
		// The AI that Farranest found (cmd/farranest/chat.go).
		"Ollama running on atlas":                "Ollama que corre en atlas",
		"Use Ollama running on atlas as the AI?": "¿Usar Ollama que corre en atlas como IA?",
	} {
		if got := Translate(ES, in); got != want {
			t.Errorf("Translate(es, %q) = %q, want %q", in, got, want)
		}
	}
}

// These entries were once written the wrong way round and stayed in English.
func TestUpdatesTexts(t *testing.T) {
	for in, want := range map[string]string{
		"Check for updates?":                                          "¿Buscar actualizaciones?",
		"2 MB backed up from /srv/app":                                "2 MB copiados de /srv/app",
		"2 MB backed up from /srv/app. Not included: /mnt/pool/media": "2 MB copiados de /srv/app. No incluye: /mnt/pool/media",
		"The new version does not start. Went back to 1.2.3 with the compose file as it was. The copy of its data is back in /srv/app, but it did not include /mnt/pool/media, which stays as the new version left it.":                                                                                                                                                                 "The new version does not start. Se ha vuelto a 1.2.3 con el compose como estaba. La copia de sus datos vuelve a estar en /srv/app, pero no incluía /mnt/pool/media, que se queda como lo dejó la versión nueva.",
		"Going back to 17 takes PostgreSQL from 18 to 17, another major version, and its data are already converted: that version cannot use them. Nothing was changed. The copy of its data from before is on its machine, in /var/lib/farranest-agent/copias/run-1, until 2027-01-04. To go back, stop it, put a copy or a dump from before in place and change the version by hand.": "Volver a 17 lleva PostgreSQL de 18 a 17, otra versión mayor, y sus datos ya están convertidos: esa versión no puede usarlos. No se ha cambiado nada. La copia de sus datos de antes está en su máquina, en /var/lib/farranest-agent/copias/run-1, hasta el 2027-01-04. Para volver, páralo, pon en su sitio una copia o un volcado de antes y cambia la versión a mano.",
		"It mounts no data folders: there is nothing to back up": "No monta carpetas con datos: no hay nada que copiar",
	} {
		if got := Translate(ES, in); got != want {
			t.Errorf("Translate(es, %q) = %q, want %q", in, got, want)
		}
	}
}

func TestMemoryPressureTexts(t *testing.T) {
	for in, want := range map[string]string{
		"Memory pressure":              "Presión de memoria",
		"nas · memory pressure > 10 %": "nas · presión de memoria > 10 %",
		"“nas” now reports its memory pressure: a threshold on it replaces the one on swap":       "«nas» ya informa de su presión de memoria: un umbral sobre ella sustituye al de swap",
		"“nas” no longer reports its memory pressure: the threshold on swap is back in its place": "«nas» ya no informa de su presión de memoria: vuelve en su lugar el umbral de swap",
	} {
		if got := Translate("es", in); got != want {
			t.Errorf("Translate(%q) = %q, want %q", in, got, want)
		}
	}
}
