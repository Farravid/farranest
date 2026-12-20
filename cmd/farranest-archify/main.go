// Command farranest-archify serves archify (third_party/archify) to the hub
// over a Unix socket: it validates and renders the diagrams the hub sends,
// takes their captures and builds story pages. The contract is
// internal/archify. It holds no model and decides nothing.
//
//	farranest-archify               serve on FARRANEST_ARCHIFY_SOCKET
//	farranest-archify healthcheck   for the image's HEALTHCHECK
//	farranest-archify version
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/farravid/farranest/internal/archify"
)

var version = "0.1.0-dev"

const (
	maxBody        = 4 << 20
	maxDiagnostics = 40
	// The files of one finalize, inside its own temporary directory. Fixed
	// names keep request text out of paths and command arguments.
	baseName   = "diagram"
	queueWait  = 2 * time.Minute
	runTimeout = 3 * time.Minute
)

var (
	nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	// The Type router of archify's SKILL.md: each type and its showcase example.
	examples = map[string]string{
		"architecture": "examples/deployment-auto.architecture.json",
		"workflow":     "examples/agent-tool-call.workflow.json",
		"sequence":     "examples/cache-miss-request.sequence.json",
		"dataflow":     "examples/product-analytics.dataflow.json",
		"lifecycle":    "examples/deployment-release.lifecycle.json",
		"erd":          "examples/orders.erd.json",
		"tree":         "examples/payment-platform.tree.json",
		"class":        "examples/payments.class.json",
		"timeline":     "examples/payment-incident.timeline.json",
		"waterfall":    "examples/checkout-request.waterfall.json",
	}
	// What the archify child process may see of this one's environment.
	passEnv = []string{"PATH", "TZ", "ARCHIFY_CHROME", "ARCHIFY_CHROME_NO_SANDBOX", "ARCHIFY_UPDATE_CHECK_DISABLED", "ARCHIFY_UPDATE_NOTICE_DISABLED"}
)

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	socket := os.Getenv("FARRANEST_ARCHIFY_SOCKET")
	if socket == "" {
		socket = archify.DefaultSocket
	}
	switch cmd {
	case "serve":
		if err := serve(socket); err != nil {
			fmt.Fprintln(os.Stderr, "farranest-archify:", err)
			os.Exit(1)
		}
	case "healthcheck":
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := archify.New(socket).Health(ctx); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q: serve, healthcheck or version\n", cmd)
		os.Exit(2)
	}
}

func serve(socket string) error {
	dir := os.Getenv("ARCHIFY_DIR")
	if dir == "" {
		dir = "/opt/archify"
	}
	s, err := newServer(dir)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	s.log = log
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	// The hub runs as the same uid (65532); nobody else should connect.
	if err := os.Chmod(socket, 0o660); err != nil {
		return err
	}
	srv := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shut)
	}()
	log.Info("farranest-archify", "version", version, "archify", s.version, "socket", socket)
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type server struct {
	dir     string
	version string
	log     *slog.Logger
	// One finalize at a time: each one may start a Chromium.
	turn chan struct{}
	wait time.Duration

	refMu sync.Mutex
	refs  map[string]archify.Reference
}

func newServer(dir string) (*server, error) {
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return nil, fmt.Errorf("archify not found in %s: %w", dir, err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &pkg); err != nil || pkg.Version == "" {
		return nil, fmt.Errorf("%s/package.json has no version", dir)
	}
	return &server{
		dir: dir, version: pkg.Version, log: slog.New(slog.DiscardHandler),
		turn: make(chan struct{}, 1), wait: queueWait,
		refs: map[string]archify.Reference{},
	}, nil
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, archify.Health{Version: s.version})
	})
	mux.HandleFunc("GET /reference", s.reference)
	mux.HandleFunc("POST /finalize", s.finalize)
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (s *server) reference(w http.ResponseWriter, r *http.Request) {
	t, ok := diagramType(r.URL.Query().Get("type"))
	if !ok {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown diagram type %q", r.URL.Query().Get("type")))
		return
	}
	s.refMu.Lock()
	defer s.refMu.Unlock()
	ref, ok := s.refs[t]
	if !ok {
		var err error
		if ref, err = s.loadReference(t); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.refs[t] = ref
	}
	writeJSON(w, http.StatusOK, ref)
}

func (s *server) loadReference(t string) (archify.Reference, error) {
	var firstErr error
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(s.dir, rel))
		if err != nil && firstErr == nil {
			firstErr = err
		}
		return string(b)
	}
	ref := archify.Reference{
		Version:           s.version,
		AuthoringDefaults: read("references/authoring-defaults.md"),
		StoryAuthoring:    read("references/story-authoring.md"),
		Schema:            read("schemas/" + t + ".schema.json"),
		CommonSchema:      read("schemas/common.schema.json"),
		Example:           read(examples[t]),
	}
	if t == "architecture" {
		ref.LayoutRepair = read("references/architecture-layout-repair.md")
	}
	var catalog struct {
		Marks []struct {
			ID string `json:"id"`
		} `json:"marks"`
	}
	if err := json.Unmarshal([]byte(read("brand-marks/catalog.json")), &catalog); err != nil && firstErr == nil {
		firstErr = fmt.Errorf("brand-marks/catalog.json: %w", err)
	}
	for _, m := range catalog.Marks {
		ref.Brands = append(ref.Brands, m.ID)
	}
	return ref, firstErr
}

// diagramType returns the examples key equal to t, so callers build paths
// and arguments from this program's own strings rather than the request's.
func diagramType(t string) (string, bool) {
	for k := range examples {
		if k == t {
			return k, true
		}
	}
	return "", false
}

// qualityArg is the --quality value for a quality checkRequest accepted.
func qualityArg(q string) string {
	if q == "standard" {
		return "standard"
	}
	return "showcase"
}

// checkRequest validates what the hub sent and returns the IR to write, with
// meta.output forced to the page name run uses.
func checkRequest(req *archify.FinalizeRequest) ([]byte, error) {
	if !nameRe.MatchString(req.Name) {
		return nil, fmt.Errorf("invalid name %q", req.Name)
	}
	if _, ok := diagramType(req.Type); !ok {
		return nil, fmt.Errorf("unknown diagram type %q", req.Type)
	}
	switch req.Quality {
	case "":
		req.Quality = "showcase"
	case "showcase", "standard":
	default:
		return nil, fmt.Errorf("unknown quality %q", req.Quality)
	}
	if len(req.Story) > 0 && !bytes.HasPrefix(bytes.TrimSpace(req.Story), []byte("{")) {
		return nil, errors.New("story is not a JSON object")
	}
	return setOutput(req.IR, baseName+".html")
}

// setOutput rewrites meta.output so archify writes the page into the work
// directory under a known name, whatever path the model put there.
func setOutput(ir json.RawMessage, output string) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(ir, &doc); err != nil || doc == nil {
		return nil, errors.New("ir is not a JSON object")
	}
	meta := map[string]json.RawMessage{}
	if m, ok := doc["meta"]; ok {
		if err := json.Unmarshal(m, &meta); err != nil || meta == nil {
			return nil, errors.New("ir.meta is not a JSON object")
		}
	}
	meta["output"], _ = json.Marshal(output)
	doc["meta"], _ = json.Marshal(meta)
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func (s *server) finalize(w http.ResponseWriter, r *http.Request) {
	var req archify.FinalizeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "request larger than 4 MB")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid request: "+err.Error())
		return
	}
	ir, err := checkRequest(&req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	timer := time.NewTimer(s.wait)
	defer timer.Stop()
	select {
	case s.turn <- struct{}{}:
		defer func() { <-s.turn }()
	case <-timer.C:
		writeError(w, http.StatusConflict, "another diagram is being rendered; try again later")
		return
	case <-r.Context().Done():
		return
	}
	start := time.Now()
	res, err := s.run(r.Context(), req, ir)
	if err != nil {
		s.log.Error("finalize", "name", req.Name, "type", req.Type, "err", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	res.DurationMs = time.Since(start).Milliseconds()
	s.log.Info("finalize", "name", req.Name, "type", req.Type, "ok", res.OK, "failedGate", res.FailedGate,
		"diagnostics", len(res.Diagnostics), "captures", len(res.Captures), "stage", res.Stage != "", "ms", res.DurationMs)
	writeJSON(w, http.StatusOK, res)
}

func (s *server) run(ctx context.Context, req archify.FinalizeRequest, ir []byte) (archify.FinalizeResult, error) {
	var res archify.FinalizeResult
	work, err := os.MkdirTemp("", "finalize-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(work)
	for _, d := range []string{"home", "tmp"} {
		if err := os.Mkdir(filepath.Join(work, d), 0o700); err != nil {
			return res, err
		}
	}
	typ, ok := diagramType(req.Type)
	if !ok {
		return res, fmt.Errorf("unknown diagram type %q", req.Type)
	}
	irFile := baseName + "." + typ + ".json"
	html := baseName + ".html"
	if err := os.WriteFile(filepath.Join(work, irFile), ir, 0o600); err != nil {
		return res, err
	}

	out, err := s.archify(ctx, work, "finalize", typ, irFile, html, "--quality", qualityArg(req.Quality), "--json")
	if err != nil {
		return res, fmt.Errorf("finalize: %w", err)
	}
	rc, err := parseReceipt(out)
	if err != nil {
		return res, fmt.Errorf("finalize: %w", err)
	}
	res.OK, res.FailedGate, res.Diagnostics, res.Review = rc.OK, rc.FailedStage, rc.diagnostics(), rc.review()
	if !res.OK {
		return res, nil
	}
	page, err := os.ReadFile(filepath.Join(work, html))
	if err != nil {
		return res, err
	}
	res.HTML = string(page)

	if req.Captures {
		s.captures(ctx, work, html, &res)
	}
	if len(req.Story) > 0 {
		s.stage(ctx, work, req.Story, html, &res)
	}
	return res, nil
}

func (s *server) captures(ctx context.Context, work, html string, res *archify.FinalizeResult) {
	out, err := s.archify(ctx, work, "visual-check", html, "--summary", "--require-provenance", "--out-dir", "vc")
	var vc struct {
		receipt
		Evidence struct {
			Screenshots []struct {
				Path   string `json:"path"`
				Width  int    `json:"width"`
				Height int    `json:"height"`
				Theme  string `json:"theme"`
			} `json:"screenshots"`
		} `json:"evidence"`
	}
	if err == nil {
		err = json.Unmarshal(out.stdout, &vc)
	}
	if err != nil {
		res.Visual = []archify.Diagnostic{{Code: "farranest/visual-check", Severity: "error", Message: "visual-check gave no receipt: " + out.reason(err)}}
		return
	}
	res.Visual = vc.diagnostics()
	vcDir := filepath.Join(work, "vc")
	for _, sh := range vc.Evidence.Screenshots {
		if sh.Width != 1440 || sh.Height != 900 || filepath.Dir(sh.Path) != vcDir {
			continue
		}
		png, err := os.ReadFile(sh.Path)
		if err != nil {
			continue
		}
		res.Captures = append(res.Captures, archify.Capture{Theme: sh.Theme, Width: sh.Width, Height: sh.Height, PNG: png})
	}
}

func (s *server) stage(ctx context.Context, work string, story json.RawMessage, html string, res *archify.FinalizeResult) {
	brief := baseName + ".story.json"
	page := baseName + "-story.html"
	if err := os.WriteFile(filepath.Join(work, brief), story, 0o600); err != nil {
		res.StageError = err.Error()
		return
	}
	out, err := s.archify(ctx, work, "story", "stage", html, brief, page, "--json")
	var rc receipt
	if err == nil {
		err = json.Unmarshal(out.stdout, &rc)
	}
	switch {
	case err != nil:
		res.StageError = "story stage gave no receipt: " + out.reason(err)
	case !rc.OK:
		var msgs []string
		for _, d := range rc.diagnostics() {
			msgs = append(msgs, d.Message)
		}
		if rc.Error != "" {
			msgs = append(msgs, rc.Error)
		}
		res.StageError = strings.Join(msgs, "; ")
		if res.StageError == "" {
			res.StageError = "story stage failed: " + out.reason(nil)
		}
	default:
		b, err := os.ReadFile(filepath.Join(work, page))
		if err != nil {
			res.StageError = err.Error()
			return
		}
		res.Stage = string(b)
	}
}

// receipt is the part of archify's JSON receipts (finalize, visual-check,
// story) the hub needs.
type receipt struct {
	OK                         bool            `json:"ok"`
	Status                     string          `json:"status"`
	FailedStage                string          `json:"failedStage"`
	Error                      string          `json:"error"`
	Diagnostics                []rawDiagnostic `json:"diagnostics"`
	VisualReviewRecommendation json.RawMessage `json:"visualReviewRecommendation"`
	LayoutReviewRecommendation json.RawMessage `json:"layoutReviewRecommendation"`
}

type rawDiagnostic struct {
	Code           string                     `json:"code"`
	Severity       string                     `json:"severity"`
	Message        string                     `json:"message"`
	Subject        map[string]json.RawMessage `json:"subject"`
	SupportedFixes []string                   `json:"supportedFixes"`
}

func parseReceipt(out output) (receipt, error) {
	var rc receipt
	if err := json.Unmarshal(out.stdout, &rc); err != nil {
		return rc, errors.New("no JSON receipt: " + out.reason(err))
	}
	if !rc.OK && rc.FailedStage == "" && len(rc.Diagnostics) == 0 {
		msg := rc.Error
		if msg == "" {
			msg = out.reason(nil)
		}
		return rc, errors.New("archify failed without diagnostics: " + msg)
	}
	return rc, nil
}

func (rc receipt) diagnostics() []archify.Diagnostic {
	var ds []archify.Diagnostic
	for _, d := range rc.Diagnostics[:min(len(rc.Diagnostics), maxDiagnostics)] {
		ds = append(ds, archify.Diagnostic{
			Code: d.Code, Severity: d.Severity, Message: d.Message,
			Path:     subjectString(d.Subject, "path"),
			Identity: subjectString(d.Subject, "identity", "id", "nodeId", "connection"),
			Fixes:    d.SupportedFixes,
		})
	}
	return ds
}

// subjectString returns the first of keys whose value is a string. Schema
// errors carry "identity"; geometry ones name their node or connection.
func subjectString(subject map[string]json.RawMessage, keys ...string) string {
	for _, k := range keys {
		var v string
		if json.Unmarshal(subject[k], &v) == nil && v != "" {
			return v
		}
	}
	return ""
}

func (rc receipt) review() json.RawMessage {
	m := map[string]json.RawMessage{}
	if len(rc.VisualReviewRecommendation) > 0 && string(rc.VisualReviewRecommendation) != "null" {
		m["visualReviewRecommendation"] = rc.VisualReviewRecommendation
	}
	if len(rc.LayoutReviewRecommendation) > 0 && string(rc.LayoutReviewRecommendation) != "null" {
		m["layoutReviewRecommendation"] = rc.LayoutReviewRecommendation
	}
	if len(m) == 0 {
		return nil
	}
	b, _ := json.Marshal(m)
	return b
}

type output struct {
	stdout []byte
	stderr []byte
}

// reason is what to tell the hub when archify printed no usable receipt.
func (o output) reason(err error) string {
	msg := strings.TrimSpace(string(o.stderr))
	if len(msg) > 2000 {
		msg = "…" + msg[len(msg)-2000:]
	}
	if msg == "" && err != nil {
		msg = err.Error()
	}
	if msg == "" {
		msg = "no output"
	}
	return msg
}

// capped keeps the first n bytes written and drops the rest.
type capped struct {
	buf bytes.Buffer
	n   int
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.n - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// archify runs one archify command in the work directory. A non-zero exit is
// not an error (a failed gate exits 1 with its receipt on stdout); a timeout,
// a cancel or a failure to start is.
func (s *server) archify(ctx context.Context, work string, args ...string) (output, error) {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", append([]string{filepath.Join(s.dir, "bin", "archify.mjs")}, args...)...)
	cmd.Dir = work
	cmd.Env = []string{"HOME=" + filepath.Join(work, "home"), "TMPDIR=" + filepath.Join(work, "tmp")}
	for _, k := range passEnv {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	stdout, stderr := &capped{n: 16 << 20}, &capped{n: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// Its own process group, so Chromium dies with node.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if cmd.Process != nil {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	reapOrphans()
	out := output{stdout: stdout.buf.Bytes(), stderr: stderr.buf.Bytes()}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return out, fmt.Errorf("archify %s took longer than %s", args[0], runTimeout)
		}
		return out, ctx.Err()
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return out, err
	}
	return out, nil
}

// reapOrphans collects the Chromium helpers that leave node's process group
// (crashpad starts its own session) and end up as zombies of PID 1, which in
// the container is this server. Only one archify runs at a time and it has
// already been waited for, so nothing here can steal exec.Cmd's own wait.
func reapOrphans() {
	if os.Getpid() != 1 {
		return
	}
	for {
		var ws syscall.WaitStatus
		if pid, _ := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil); pid <= 0 {
			return
		}
	}
}
