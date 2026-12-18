package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/caller"
)

var (
	errKeyGone  = errors.New("la clave de API ya no existe o ha caducado")
	errUserGone = errors.New("el usuario ya no existe")
	errStream   = errors.New("esta ruta es un flujo en vivo; no se puede llamar desde dentro")
	timeNow     = time.Now
)

// Do runs one API route in-process as c (caller.Doer). It goes through the
// same guard as HTTP: scopes, the approval gate, remediation tracking,
// idempotency and the audit actor. MCP and runbooks act only through it.
func (s *Server) Do(ctx context.Context, c caller.Caller, method, path string, body any, headers map[string]string) (int, json.RawMessage, error) {
	rq, err := s.reqFor(ctx, c)
	if err != nil {
		return 0, nil, err
	}
	return s.do(ctx, rq, method, path, body, headers)
}

func (s *Server) do(ctx context.Context, rq *req, method, path string, body any, headers map[string]string) (int, json.RawMessage, error) {
	s.Handler() // builds the mux on first use
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case json.RawMessage:
		rd = bytes.NewReader(b)
	case []byte:
		rd = bytes.NewReader(b)
	default:
		buf, err := json.Marshal(b)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(buf)
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	hr, err := http.NewRequestWithContext(context.WithValue(ctx, doKey{}, rq), method, path, rd)
	if err != nil {
		return 0, nil, err
	}
	hr.RemoteAddr = "127.0.0.1:0"
	hr.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		hr.Header.Set(k, v)
	}
	if _, pat := s.mux.Handler(hr); pat != "" {
		for _, rt := range s.mounted {
			if rt.pattern() == pat && rt.Stream {
				return 0, nil, errStream
			}
		}
	}
	rec := &recorder{header: http.Header{}, status: 200}
	s.mux.ServeHTTP(rec, hr)
	out := rec.body.Bytes()
	if len(out) == 0 {
		out = []byte("null")
	}
	return rec.status, json.RawMessage(bytes.TrimSpace(out)), nil
}

// recorder is a minimal ResponseWriter for in-process calls.
type recorder struct {
	header http.Header
	status int
	wrote  bool
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
	}
}
func (r *recorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.body.Write(b)
}
