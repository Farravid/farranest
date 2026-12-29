package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/config"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

// oneService answers GET /services with an Ollama at that address.
type oneService string

func (u oneService) Do(context.Context, caller.Caller, string, string, any, map[string]string) (int, json.RawMessage, error) {
	b, _ := json.Marshal([]map[string]string{{"name": "Ollama", "url": string(u)}})
	return 200, b, nil
}

// syncBuffer is a log that is read while it is written.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type foundAI struct {
	deps
	url    string
	logged *syncBuffer
}

// newFoundAI has an Ollama on the network, that runs hit when it is asked.
func newFoundAI(t *testing.T, hit func(*settings.Service)) *foundAI {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	set, err := settings.Load(ctx, st, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hit != nil {
			hit(set)
		}
		io.WriteString(w, `{"data":[{"id":"qwen3:8b"}]}`)
	}))
	t.Cleanup(srv.Close)
	hub, logged := events.NewHub(), &syncBuffer{}
	return &foundAI{url: srv.URL, logged: logged, deps: deps{cfg: &config.Config{}, st: st, set: set, hub: hub,
		log: slog.New(slog.NewTextHandler(logged, nil)), rev: review.New(st.DB, hub), audit: audit.New(st.DB, hub), out: outbound.New(),
		agents: &agentes.Runner{Store: &perfiles.Store{DB: st.DB}}, doer: oneService(srv.URL),
		fl: &fleet.Fleet{DB: st.DB, Hub: hub, Engine: &uptime.Engine{DB: st.DB}}}}
}

// look runs the search for an AI until done.
func (f *foundAI) look(t *testing.T, done func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, start := newChat(ctx, f.deps)
	start(ctx)
	for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the search did not end; log: %s", f.logged)
		}
	}
}

// card is the open one that asks about the AI that was found; 0 if none.
func (f *foundAI) card() (id int64) {
	f.st.DB.QueryRow(`SELECT id FROM review_items WHERE resource='ai' AND state='open'`).Scan(&id)
	return id
}

func (f *foundAI) find(t *testing.T) int64 {
	t.Helper()
	f.look(t, func() bool { return f.card() != 0 })
	return f.card()
}

func addMine(set *settings.Service) {
	set.Update(context.Background(), func(a *settings.All) error {
		c := settings.AIConn{ID: a.AI.NewConnID(), Name: "Mine", Provider: "openai", BaseURL: "https://ai.example.com/v1", Model: "big", Key: "sealed"}
		a.AI.Conns = append(a.AI.Conns, c)
		a.AI.Default = c.ID
		return nil
	})
}

func (f *foundAI) refused(t *testing.T, id int64) {
	t.Helper()
	_, err := f.rev.Decide(context.Background(), id, "approve", "sam")
	var not pilot.NotNow
	if !errors.As(err, &not) || !strings.Contains(not.Msg, "Reject it") {
		t.Errorf("approve: %v", err)
	}
	if l10n.Translate(l10n.ES, not.Msg) == not.Msg {
		t.Errorf("not translated: %q", not.Msg)
	}
	if f.set.Get().AI.Enabled {
		t.Error("the AI is on")
	}
}

func (f *foundAI) reject(t *testing.T, id int64) {
	t.Helper()
	if it, err := f.rev.Decide(context.Background(), id, "reject", "sam"); err != nil || it.State != "rejected" {
		t.Fatalf("reject: %v %v", it.State, err)
	}
	if !review.Ignored(context.Background(), f.st.DB, "ai", "auto") {
		t.Error("it would be asked again")
	}
}

func TestFoundAICard(t *testing.T) {
	f := newFoundAI(t, nil)
	id := f.find(t)
	if ai := f.set.Get().AI; ai.Enabled || len(ai.Conns) != 1 || ai.Conns[0].BaseURL != f.url+"/v1" {
		t.Fatalf("found: %+v", ai)
	}
	if _, err := f.rev.Decide(context.Background(), id, "approve", "sam"); err != nil || !f.set.Get().AI.Enabled {
		t.Fatalf("approve: %v %+v", err, f.set.Get().AI)
	}

	f = newFoundAI(t, nil)
	f.reject(t, f.find(t))
	if ai := f.set.Get().AI; len(ai.Conns) != 0 || ai.Default != "" {
		t.Errorf("rejected, but it stays: %+v", ai)
	}
}

// The card decides on the connection it showed, not on the ones that came later.
func TestFoundAICardLeavesTheOthersAlone(t *testing.T) {
	f := newFoundAI(t, nil)
	id := f.find(t)
	addMine(f.set)
	f.refused(t, id)
	f.reject(t, id)
	if ai := f.set.Get().AI; len(ai.Conns) != 2 || ai.Conns[1].Key != "sealed" {
		t.Errorf("a person's connection is gone: %+v", ai)
	}
}

// Cards from before they kept their connection.
func TestFoundAIOldCard(t *testing.T) {
	f := newFoundAI(t, nil)
	id := f.find(t)
	f.st.DB.Exec(`UPDATE review_items SET undo='{"kind":"ai.auto","data":null}' WHERE id=?`, id)
	f.refused(t, id)
	f.reject(t, id)
	if len(f.set.Get().AI.Conns) != 1 {
		t.Error("rejecting an old card deleted the connection")
	}
}

// A person sets the AI up while the search waits for a server to answer.
func TestFoundAIDoesNotReplaceTheOneJustSaved(t *testing.T) {
	f := newFoundAI(t, func(set *settings.Service) {
		addMine(set)
		set.Update(context.Background(), func(a *settings.All) error { a.AI.Enabled = true; return nil })
	})
	f.look(t, func() bool {
		return f.card() != 0 || strings.Contains(f.logged.String(), "the AI was set up meanwhile")
	})
	if ai := f.set.Get().AI; !ai.Enabled || ai.Conns[0].Name != "Mine" {
		t.Errorf("replaced by the one found: %+v", ai)
	}
}

func TestAirgapAsksNoServiceOutside(t *testing.T) {
	f := newFoundAI(t, nil)
	f.doer = oneService("http://203.0.113.5:11434")
	if c := aiCandidates(context.Background(), f.deps); len(c) != 1 {
		t.Fatalf("without airgap: %+v", c)
	}
	f.out.SetAirgap(true)
	if c := aiCandidates(context.Background(), f.deps); len(c) != 0 {
		t.Errorf("asks outside in airgap mode: %+v", c)
	}
	f.doer = oneService("http://10.0.0.5:11434")
	if c := aiCandidates(context.Background(), f.deps); len(c) != 1 {
		t.Errorf("a server at home: %+v", c)
	}
}
