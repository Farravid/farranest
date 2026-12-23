package containers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/dockerapi"
)

// logServer answers with the last lines of a log, as Docker does.
func logServer(t *testing.T, lines []string) *dockerapi.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
		for i := max(0, len(lines)-tail); i < len(lines); i++ {
			fmt.Fprintf(w, "2026-01-02T03:04:05.%06dZ %s\n", i, lines[i])
		}
	}))
	t.Cleanup(srv.Close)
	return dockerapi.New(srv.URL)
}

func limitBytes(t *testing.T, n int64) {
	old := searchBytes
	searchBytes = n
	t.Cleanup(func() { searchBytes = old })
}

func TestALogTooLargeGivesItsNewestLines(t *testing.T) {
	limitBytes(t, 20_000)
	var lines []string
	for i := range 2000 {
		lines = append(lines, fmt.Sprintf("line %04d %s", i, strings.Repeat("x ", 30)))
	}
	c := logServer(t, lines)
	out, err := Search(context.Background(), c, agentproto.LookLogsArgs{Container: "app", Text: "line", Lines: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Lines) != 5 || !strings.HasPrefix(out.Lines[4].Line, "line 1999") || !out.Truncated || !strings.Contains(out.Note, "last ") {
		t.Errorf("%+v", out)
	}
	// One line alone does not fit: it must not pass for the end of the log.
	c = logServer(t, append(lines, strings.Repeat("y ", 20_000)))
	if out, err = Search(context.Background(), c, agentproto.LookLogsArgs{Container: "app", Text: "line", Lines: 5}); err != nil || !out.Truncated || !strings.Contains(out.Note, "newest lines are missing") {
		t.Errorf("%v %+v", err, out)
	}
}

func TestAKeyOverSeveralLogLines(t *testing.T) {
	body := strings.Repeat("QUJDREVG", 8)
	begin, end := "-----BEGIN PRIVATE "+"KEY-----", "-----END PRIVATE "+"KEY-----"
	c := logServer(t, []string{"before", begin, body, body, "c2hvcnQ=", end, "after"})
	for _, text := range []string{"", "qujd", "c2hv"} {
		out, err := Search(context.Background(), c, agentproto.LookLogsArgs{Container: "app", Text: text, Lines: 50})
		if err != nil {
			t.Fatal(err)
		}
		if s := fmt.Sprint(out.Lines); strings.Contains(s, body) || strings.Contains(s, "c2hv") || text == "" && (!strings.Contains(s, "before") || !strings.Contains(s, "after")) {
			t.Errorf("%q: %s", text, s)
		}
	}
}

func TestOnlyARefusalBlamesTheProxy(t *testing.T) {
	for code, want := range map[int]string{403: "EVENTS=1", 500: "500"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/events" {
				w.WriteHeader(code)
				io.WriteString(w, "no")
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"Id": strings.Repeat("a", 64)})
		}))
		out, err := Detail(context.Background(), dockerapi.New(srv.URL), "app")
		srv.Close()
		if err != nil || !strings.Contains(out.Note, want) || code != 403 && strings.Contains(out.Note, "EVENTS=1") {
			t.Errorf("%d: %v %+v", code, err, out)
		}
	}
}
