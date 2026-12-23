package bench

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"

	"github.com/farravid/farranest/internal/llm"
)

// count puts a server between Farranest and its model that asks for the usage
// of every answer and adds it up. Farranest doesn't keep it: nothing of the
// chat, and only the sum of the two of the other agents. The other providers
// go straight, uncounted.
func count(c llm.Conn) (through llm.Conn, tokens func() (in, out int), stop func(), err error) {
	if c.Provider != llm.OpenAI {
		return c, func() (int, int) { return 0, 0 }, func() {}, nil
	}
	to, err := url.Parse(strings.TrimRight(c.BaseURL, "/"))
	if err != nil {
		return c, nil, nil, err
	}
	var mu sync.Mutex
	var in, out int
	p := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(to)
			// What comes compressed can't be read here.
			r.Out.Header.Del("Accept-Encoding")
			askUsage(r.Out)
		},
		FlushInterval: -1,
		ModifyResponse: func(r *http.Response) error {
			r.Body = &tap{ReadCloser: r.Body, done: func(b []byte) {
				i, o := usage(b)
				mu.Lock()
				defer mu.Unlock()
				in, out = in+i, out+o
			}}
			return nil
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	srv := httptest.NewServer(p)
	c.BaseURL = srv.URL
	return c, func() (int, int) {
		mu.Lock()
		defer mu.Unlock()
		return in, out
	}, srv.Close, nil
}

func askUsage(r *http.Request) {
	if r.Method != http.MethodPost {
		return
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		// Half a request: the model's server refuses it.
		b = nil
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(b, &body) == nil && string(body["stream"]) == "true" {
		body["stream_options"] = json.RawMessage(`{"include_usage":true}`)
		b, _ = json.Marshal(body)
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
}

// tap keeps a copy of what is read, and hands it over at the end.
type tap struct {
	io.ReadCloser
	read bytes.Buffer
	once sync.Once
	done func([]byte)
}

func (t *tap) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	t.read.Write(p[:n])
	if err != nil {
		t.end()
	}
	return n, err
}

func (t *tap) end() { t.once.Do(func() { t.done(t.read.Bytes()) }) }

func (t *tap) Close() error {
	t.end()
	return t.ReadCloser.Close()
}

// usage is what an answer says it took; some servers say it more than once,
// and the last one is the whole.
func usage(answer []byte) (in, out int) {
	for line := range bytes.Lines(answer) {
		data, ok := bytes.CutPrefix(line, []byte("data:"))
		var ev struct {
			Usage *struct {
				Prompt     int `json:"prompt_tokens"`
				Completion int `json:"completion_tokens"`
			} `json:"usage"`
		}
		if ok && json.Unmarshal(data, &ev) == nil && ev.Usage != nil {
			in, out = ev.Usage.Prompt, ev.Usage.Completion
		}
	}
	return in, out
}
