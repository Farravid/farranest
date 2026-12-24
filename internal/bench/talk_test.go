package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/chat"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/store"
)

// quiet is a homelab where everything answers nothing.
type quiet struct{}

func (quiet) Do(context.Context, caller.Caller, string, string, any, map[string]string) (int, json.RawMessage, error) {
	return 200, json.RawMessage(`{}`), nil
}

// page is a talk with the real routes and events of the chat, whose model is at
// url. cut says which connections to the events break after their first event.
func page(t *testing.T, url string, cut func(n int32) bool) *talk {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	model, err := llm.New(llm.Conn{Provider: llm.OpenAI, BaseURL: url + "/v1", Model: "script"}, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	ctx, quit := context.WithCancel(context.Background())
	hub := events.NewHub()
	svc := &chat.Service{DB: st.DB, Tools: &mcp.Server{Doer: quiet{}}, Publish: hub.Publish, PublishTo: hub.PublishTo, Ctx: ctx, Agents: &perfiles.Store{DB: st.DB},
		Provider: func() (llm.Provider, chat.Info) {
			return model, chat.Info{Enabled: true, Provider: llm.OpenAI, Model: "script"}
		}}
	alex := caller.Caller{Kind: "user", Name: "alex", Actor: "alex", UserID: 1, Scopes: []string{"read", "logs", "restart"}}
	mux := http.NewServeMux()
	for _, r := range svc.Routes() {
		mux.HandleFunc(r.Method+" "+r.Path, func(w http.ResponseWriter, q *http.Request) { r.Handler(w, q, alex) })
	}
	var opened atomic.Int32
	mux.HandleFunc("GET /api/v1/events", func(w http.ResponseWriter, r *http.Request) {
		if n := opened.Add(1); cut != nil && cut(n) {
			ctx, stop := context.WithCancel(r.Context())
			defer stop()
			w, r = &broken{ResponseWriter: w, stop: stop}, r.WithContext(ctx)
		}
		hub.Serve(w, r, alex.UserID, nil)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		quit()
		wait, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		svc.Wait(wait)
		srv.CloseClientConnections()
		srv.Close()
		st.Close()
	})
	return &talk{limit: 20 * time.Second, send: func(method, path string, in any) (*http.Response, error) {
		b, _ := json.Marshal(in)
		req, _ := http.NewRequest(method, srv.URL+"/api/v1/"+path, bytes.NewReader(b))
		r, err := http.DefaultClient.Do(req)
		if err == nil && r.StatusCode >= 300 {
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			return nil, fmt.Errorf("%s %s: HTTP %d: %s", method, path, r.StatusCode, b)
		}
		return r, err
	}}
}

// broken loses every event and ends the connection at the first.
type broken struct {
	http.ResponseWriter
	stop func()
}

func (b *broken) Flush() { b.ResponseWriter.(http.Flusher).Flush() }

func (b *broken) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("event:")) {
		b.stop()
		return len(p), nil
	}
	return b.ResponseWriter.Write(p)
}

// The bench uses the chat through its API, which can change without it: here it
// sends, follows and answers cards as in an attempt, without a homelab.
func TestTalk(t *testing.T) {
	restart := func(name string) call {
		return call{"restart_container", map[string]any{"container": "atlas:" + name}}
	}
	for name, cut := range map[string]func(int32) bool{"followed": nil, "cut": func(n int32) bool { return n%2 == 1 }} {
		t.Run(name, func(t *testing.T) {
			model := pretend(lines{Calls: []call{{"list_monitors", map[string]any{}}, restart("library"), restart("library-db"), restart("clock")}, Text: "It is done."})
			defer model.Close()
			p := page(t, model.URL, cut)
			var asked []string
			p.accepts = func(tool string, args json.RawMessage) bool {
				asked = append(asked, tool+" "+string(args))
				return strings.Contains(string(args), `library"`)
			}
			c, left, err := p.ask("Something is wrong", 10)
			if err != nil || left != 0 || p.failure != "" {
				t.Fatalf("%d cards left, failure %q, %v", left, p.failure, err)
			}
			var did []string
			answer := ""
			for _, m := range c.Messages {
				if m.Role == "assistant" {
					answer += m.Text
				}
				for _, call := range m.Tools {
					did = append(did, call.Name+" "+call.State)
				}
			}
			if want := []string{"list_monitors ran", "restart_container confirmed", "restart_container rejected", "restart_container rejected"}; !slices.Equal(did, want) || answer != "It is done." || len(asked) != 3 {
				t.Errorf("did %q, asked %q, said %q", did, asked, answer)
			}
		})
	}
	t.Run("without end", func(t *testing.T) {
		model := pretend(lines{Calls: []call{restart("library"), restart("library-db"), restart("clock")}, Text: "It is done.", Together: true})
		defer model.Close()
		p, asked := page(t, model.URL, nil), 0
		p.accepts = func(string, json.RawMessage) bool { asked++; return false }
		if _, left, err := p.ask("Something is wrong", 2); err != nil || left != 1 || asked != 3 {
			t.Errorf("%d cards left of %d, %v", left, asked, err)
		}
	})
	t.Run("error", func(t *testing.T) {
		for _, cut := range []func(int32) bool{nil, func(n int32) bool { return n == 1 }} {
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "teapot", http.StatusTeapot) }))
			defer model.Close()
			p := page(t, model.URL, cut)
			if _, _, err := p.ask("Something is wrong", 10); err != nil || !strings.Contains(p.failure, "418") {
				t.Errorf("failure %q, %v", p.failure, err)
			}
		}
	})
	t.Run("too long", func(t *testing.T) {
		stopped := make(chan bool, 1)
		model := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			stopped <- true
		}))
		defer model.Close()
		p := page(t, model.URL, nil)
		p.limit = 300 * time.Millisecond
		if _, _, err := p.ask("Something is wrong", 10); err == nil || !strings.Contains(err.Error(), "does not finish") {
			t.Errorf("%v", err)
		}
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Error("the turn goes on after its time")
		}
	})
}
