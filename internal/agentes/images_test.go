package agentes

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

// imageRunner talks to a model that takes images or, with refuse, one
// whose server says it doesn't.
func imageRunner(t *testing.T, refuse bool) (*Runner, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body struct {
			Messages []struct{ Content json.RawMessage }
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		withImages := strings.HasPrefix(string(body.Messages[1].Content), "[")
		if withImages && refuse {
			http.Error(w, `{"error":{"message":"image input is not supported"}}`, http.StatusBadRequest)
			return
		}
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": fmt.Sprintf("images=%v", withImages)}}}})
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
	return &Runner{Store: prof, AI: func() settings.AI { return *base }, Reveal: func(_, s string) string { return s },
		HTTP: func(d time.Duration) *http.Client { return &http.Client{Timeout: d} }}, &hits
}

func TestRunImages(t *testing.T) {
	ctx := context.Background()
	img := []llm.Image{{Mime: "image/png", Data: []byte("png")}, {Mime: "image/png", Data: []byte("png2")}}
	for _, refuse := range []bool{false, true} {
		r, hits := imageRunner(t, refuse)
		rep, err := r.Run(ctx, perfiles.Call{Agent: "updates", Mode: "before", User: "Review it", Images: img})
		wantText, wantHits, wantVerdict := "images=true", int32(1), "Answered"
		if refuse {
			wantText, wantHits, wantVerdict = "images=false", 2, "Answered · images not supported: reviewed without them"
		}
		if err != nil || rep.Text != wantText || hits.Load() != wantHits {
			t.Fatalf("refuse=%v: %+v %v %d", refuse, rep, err, hits.Load())
		}
		es, _ := r.Store.Activity(ctx, "updates", 10)
		if len(es) != 1 || es[0].Verdict != wantVerdict {
			t.Fatalf("refuse=%v: activity %+v", refuse, es)
		}
		c, err := r.Store.Call(ctx, es[0].ID)
		if err != nil || c.Input != "Review it (+2 images)" {
			t.Fatalf("input %+v %v", c, err)
		}
	}
}
