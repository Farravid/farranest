package agentes

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/perfiles"
)

// How much a person lets an agent reason reaches its next call, with images or
// without, and gives it more time.
func TestThePersonsReasoningReachesTheModel(t *testing.T) {
	r, base, _, _ := setup(t, "ok")
	var effort any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body map[string]any
		b, _ := io.ReadAll(req.Body)
		json.Unmarshal(b, &body)
		effort = body["reasoning_effort"]
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	base.Conns[0].BaseURL = srv.URL + "/v1"
	var took time.Duration
	r.HTTP = func(d time.Duration) *http.Client { took = d; return &http.Client{Timeout: d} }
	ctx := context.Background()
	call := func(images ...llm.Image) (any, time.Duration) {
		t.Helper()
		if _, err := r.Run(ctx, perfiles.Call{Agent: "updates", Mode: "after", User: "u", Images: images}); err != nil {
			t.Fatal(err)
		}
		return effort, took
	}
	img := llm.Image{Mime: "image/png", Data: []byte("png")}
	_, before := call()
	for _, level := range []string{llm.ReasoningHigh, llm.ReasoningLow} {
		if _, _, err := r.Store.ChangeSettings(ctx, "updates", perfiles.SettingsChange{Reasoning: &level}); err != nil {
			t.Fatal(err)
		}
		if got, _ := call(); got != level {
			t.Errorf("%s: sent %v", level, got)
		}
		got, d := call(img)
		if got != level {
			t.Errorf("%s with images: sent %v", level, got)
		}
		if longer := d > before; longer != (level == llm.ReasoningHigh) {
			t.Errorf("%s: %v, before %v", level, d, before)
		}
	}
}
