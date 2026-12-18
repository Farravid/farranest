package agentes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/ai"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/upd"
)

// oneConn is Settings › AI with one connection, the default.
func oneConn(provider, url, model, key string) *settings.AI {
	return &settings.AI{Enabled: true, Default: "c1", Conns: []settings.AIConn{{ID: "c1", Name: "Local", Provider: provider, BaseURL: url, Model: model, Key: key}}}
}

func setup(t *testing.T, answer string) (*Runner, *settings.AI, *atomic.Value, *atomic.Int32) {
	t.Helper()
	var system atomic.Value
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body struct {
			Messages []struct{ Content string }
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		system.Store(body.Messages[0].Content)
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": answer}}}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
	}))
	t.Cleanup(srv.Close)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	prof := &perfiles.Store{DB: st.DB}
	prof.Load(context.Background())
	base := oneConn("openai", srv.URL+"/v1", "qwen", "")
	r := &Runner{Store: prof, AI: func() settings.AI { return *base }, Reveal: func(s string) string { return s },
		HTTP: func(d time.Duration) *http.Client { return &http.Client{Timeout: d} }}
	return r, base, &system, &hits
}

// One call: the agent's criterio and the mode's contract, its model, and a
// line in its activity with what it decided.
func TestRunRecordsTheCall(t *testing.T) {
	r, _, system, _ := setup(t, `{"verdict":"esperar","text":"Migración a mano."}`)
	ctx := context.Background()
	r.Store.Save(ctx, "actualizaciones", "Sé prudente.", nil, "", 0, "alex", "")
	rep, err := r.Run(ctx, perfiles.Call{Agent: "actualizaciones", Mode: "antes", User: "Fase: antes", Subject: "immich 2.3 → 2.4", Link: "/updates/1:immich", Ref: "update:1:immich@2.4",
		Outcome: func(out string) (string, error) { return "esperar", nil }})
	if err != nil || rep.Model != "qwen" || !strings.Contains(rep.Text, "esperar") {
		t.Fatalf("%+v %v", rep, err)
	}
	p, _ := perfiles.Get("actualizaciones")
	m, _ := p.Mode("antes")
	if got := system.Load().(string); !strings.HasPrefix(got, "Sé prudente.") || !strings.HasSuffix(got, m.Contract) {
		t.Fatalf("system: %q", got)
	}
	es, _ := r.Store.Activity(ctx, "actualizaciones", 10)
	if len(es) != 1 || es[0].Mode != "antes" || es[0].Verdict != "esperar" || es[0].Model != "qwen" || es[0].Subject != "immich 2.3 → 2.4" || es[0].Link != "/updates/1:immich" {
		t.Fatalf("activity: %+v", es)
	}
	// A correction finds it by its ref.
	r.Correct(ctx, perfiles.Correction{Agent: "actualizaciones", Mode: "antes", Ref: "update:1:immich@2.4", By: "alex", Kind: "aplicada_en_espera", Summary: "x"})
	if es, _ := r.Store.Activity(ctx, "actualizaciones", 10); len(es) != 2 || es[0].Type != "correction" || es[0].ActivityID == nil || !es[1].Corrected {
		t.Fatalf("correction: %+v", es)
	}
}

// With the AI off nobody is asked; the rules' verdict is written down only
// when there is one.
func TestRunWithTheAIOff(t *testing.T) {
	r, base, _, hits := setup(t, `{}`)
	ctx := context.Background()
	base.Enabled = false
	_, err := r.Run(ctx, perfiles.Call{Agent: "actualizaciones", Mode: "despues", Subject: "a", Fallback: func() string { return "ok" }})
	if !errors.Is(err, perfiles.ErrOff) || hits.Load() != 0 {
		t.Fatalf("%v %d", err, hits.Load())
	}
	r.Run(ctx, perfiles.Call{Agent: "actualizaciones", Mode: "24h", Subject: "b"})
	es, _ := r.Store.Activity(ctx, "actualizaciones", 10)
	if len(es) != 1 || es[0].Model != perfiles.ByRules || es[0].Verdict != "ok" {
		t.Fatalf("activity: %+v", es)
	}
}

// An answer the caller can't use is an error of the call, and the rules
// decide.
func TestRunBadAnswer(t *testing.T) {
	r, _, _, _ := setup(t, `no sé`)
	ctx := context.Background()
	_, err := r.Run(ctx, perfiles.Call{Agent: "actualizaciones", Mode: "sistema-despues", Subject: "upgrade-host",
		Outcome:  func(string) (string, error) { return "", errors.New("respuesta no válida") },
		Fallback: func() string { return "problema" }})
	if err == nil {
		t.Fatal("bad answer")
	}
	es, _ := r.Store.Activity(ctx, "actualizaciones", 10)
	if len(es) != 1 || es[0].Error != "respuesta no válida" || es[0].Verdict != "problema" || es[0].Model != "qwen" {
		t.Fatalf("activity: %+v", es)
	}
	if _, err := r.Run(ctx, perfiles.Call{Agent: "riesgo", Mode: "riesgo"}); err == nil {
		t.Fatal("old id")
	}
}

// A reused answer asks nobody and shows in the activity as reused.
func TestRunReused(t *testing.T) {
	r, _, _, hits := setup(t, `{}`)
	ctx := context.Background()
	rep, err := r.Run(ctx, perfiles.Call{Agent: "vigilante", Mode: "diagnostico", Subject: "swap", Reused: "respuesta de antes",
		Outcome: func(out string) (string, error) { return "causa: " + out, nil }})
	if err != nil || rep.Text != "respuesta de antes" || rep.Model != perfiles.Reused || hits.Load() != 0 {
		t.Fatalf("%+v %v %d", rep, err, hits.Load())
	}
	es, _ := r.Store.Activity(ctx, "vigilante", 10)
	if len(es) != 1 || es[0].Model != perfiles.Reused || es[0].Verdict != "reutilizado: causa: respuesta de antes" {
		t.Fatalf("activity: %+v", es)
	}
}

// The update assessor decides whether an update is safe: it asks for
// temperature 0 so the same notes get the same verdict, with or without
// tools.
func TestAssessorAsksTemperatureZero(t *testing.T) {
	for _, withTools := range []bool{false, true} {
		t.Run(fmt.Sprint("tools=", withTools), func(t *testing.T) {
			var temp atomic.Value
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				json.NewDecoder(r.Body).Decode(&body)
				temp.Store(body["temperature"])
				chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": `{"summary":"Parche.","risk":"low","breaking":[],"migrations":[],"newEnv":[]}`}}}})
				fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
			}))
			t.Cleanup(srv.Close)
			r, base, _, _ := setup(t, "")
			base.Conns[0].BaseURL = srv.URL + "/v1"
			if withTools {
				r.Tools = &fakeTools{}
			}
			a, _ := ai.NewAssessor(ai.Options{Agents: r}).Assess(context.Background(), "immich",
				upd.Candidate{Tag: "v1"}, upd.Candidate{Tag: "v1.0.1", Change: "patch"}, &upd.ReleaseNotes{Body: "fixes"})
			if a.By != "ai" || temp.Load() != float64(0) {
				t.Fatalf("by %q, temperature %v", a.By, temp.Load())
			}
		})
	}
}
