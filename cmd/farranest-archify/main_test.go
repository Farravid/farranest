package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/archify"
)

func readReceipt(t *testing.T, name string) receipt {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	rc, err := parseReceipt(output{stdout: b})
	if err != nil {
		t.Fatal(err)
	}
	return rc
}

func TestReceiptPass(t *testing.T) {
	rc := readReceipt(t, "receipt-pass.json")
	if !rc.OK || rc.FailedStage != "" || len(rc.diagnostics()) != 0 || rc.review() != nil {
		t.Fatalf("passing receipt read as %+v", rc)
	}
}

func TestReceiptFailValidate(t *testing.T) {
	rc := readReceipt(t, "receipt-fail-validate.json")
	ds := rc.diagnostics()
	if rc.OK || rc.FailedStage != "validate" || len(ds) != 1 {
		t.Fatalf("got ok=%v gate=%q %d diagnostics", rc.OK, rc.FailedStage, len(ds))
	}
	d := ds[0]
	if d.Code != "architecture/unknown-endpoint" || d.Severity != "error" || d.Path != "/connections/3/to" ||
		d.Identity != "ghost" || len(d.Fixes) != 3 || !strings.Contains(d.Message, `"nas"`) {
		t.Fatalf("diagnostic %+v", d)
	}
}

func TestReceiptFailSchema(t *testing.T) {
	d := readReceipt(t, "receipt-fail-schema.json").diagnostics()[0]
	if d.Code != "schema/enum" || d.Path != "/components/1/type" || d.Identity != "proxy" {
		t.Fatalf("diagnostic %+v", d)
	}
}

func TestReceiptReviewAndCap(t *testing.T) {
	var diags []string
	for i := range 50 {
		diags = append(diags, fmt.Sprintf(`{"code":"c%d","message":"m","subject":{"boundary":{"label":"x"},"nodeId":"n%d"}}`, i, i))
	}
	b := fmt.Sprintf(`{"ok":true,"status":"pass","diagnostics":[%s],"visualReviewRecommendation":{"action":"inspect-route-readability"}}`, strings.Join(diags, ","))
	rc, err := parseReceipt(output{stdout: []byte(b)})
	if err != nil {
		t.Fatal(err)
	}
	ds := rc.diagnostics()
	if len(ds) != maxDiagnostics || ds[3].Identity != "n3" {
		t.Fatalf("%d diagnostics, %+v", len(ds), ds[3])
	}
	if got := string(rc.review()); got != `{"visualReviewRecommendation":{"action":"inspect-route-readability"}}` {
		t.Fatalf("review %s", got)
	}
}

func TestReceiptMissing(t *testing.T) {
	if _, err := parseReceipt(output{stderr: []byte("TypeError: boom")}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err %v", err)
	}
	if _, err := parseReceipt(output{stdout: []byte(`{"ok":false,"error":"no browser"}`)}); err == nil || !strings.Contains(err.Error(), "no browser") {
		t.Fatalf("err %v", err)
	}
}

func TestCheckRequest(t *testing.T) {
	ir := json.RawMessage(`{"diagram_type":"architecture","meta":{"title":"Home","output":"/etc/passwd.html"},"n":1.50}`)
	for _, c := range []struct {
		name, typ, quality string
		ir                 json.RawMessage
		ok                 bool
	}{
		{"overview", "architecture", "", ir, true},
		{"lan-2", "dataflow", "standard", ir, true},
		{"", "architecture", "", ir, false},
		{"-lan", "architecture", "", ir, false},
		{"Lan", "architecture", "", ir, false},
		{"../x", "architecture", "", ir, false},
		{strings.Repeat("a", 42), "architecture", "", ir, false},
		{"lan", "mindmap", "", ir, false},
		{"lan", "architecture", "draft", ir, false},
		{"lan", "architecture", "", json.RawMessage(`[1]`), false},
		{"lan", "architecture", "", json.RawMessage(`{"meta":"x"}`), false},
	} {
		req := archify.FinalizeRequest{Name: c.name, Type: c.typ, Quality: c.quality, IR: c.ir}
		_, err := checkRequest(&req)
		if (err == nil) != c.ok {
			t.Errorf("%q %q %q: err %v", c.name, c.typ, c.quality, err)
		}
	}
}

// The request's name never reaches a path or an archify argument (CodeQL
// go/path-injection and go/command-injection): the page has a fixed name and
// type and quality are this program's own strings.
func TestRequestTextStaysOutOfPaths(t *testing.T) {
	req := archify.FinalizeRequest{Name: "lan-2", Type: "dataflow", IR: json.RawMessage(`{"meta":{"output":"x.html"}}`)}
	b, err := checkRequest(&req)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"output": "diagram.html"`)) {
		t.Fatalf("output not fixed: %s", b)
	}
	if k, ok := diagramType("dataflow"); !ok || k != "dataflow" {
		t.Fatalf("diagramType %q %v", k, ok)
	}
	if _, ok := diagramType("../dataflow"); ok {
		t.Fatal("unknown type accepted")
	}
	for in, want := range map[string]string{"": "showcase", "showcase": "showcase", "standard": "standard"} {
		if got := qualityArg(in); got != want {
			t.Errorf("qualityArg(%q) = %q", in, got)
		}
	}
}

func TestSetOutput(t *testing.T) {
	b, err := setOutput(json.RawMessage(`{"meta":{"title":"Home","output":"../../x.html"},"n":1.50}`), "lan.html")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Meta struct{ Title, Output string }
		N    json.Number
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Meta.Output != "lan.html" || doc.Meta.Title != "Home" || doc.N != "1.50" {
		t.Fatalf("%s", b)
	}
	b, err = setOutput(json.RawMessage(`{"components":[]}`), "lan.html")
	if err != nil || !bytes.Contains(b, []byte(`"output": "lan.html"`)) {
		t.Fatalf("%s %v", b, err)
	}
}

func fakeArchify(t *testing.T) string {
	dir := t.TempDir()
	files := map[string]string{
		"package.json":                               `{"version":"9.9.9"}`,
		"references/authoring-defaults.md":           "defaults",
		"references/architecture-layout-repair.md":   "repair",
		"references/story-authoring.md":              "story",
		"schemas/architecture.schema.json":           "{}",
		"schemas/erd.schema.json":                    "{}",
		"schemas/common.schema.json":                 "{}",
		"examples/deployment-auto.architecture.json": "{}",
		"examples/orders.erd.json":                   "{}",
		"brand-marks/catalog.json":                   `{"marks":[{"id":"postgresql"},{"id":"redis"}]}`,
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Over a real Unix socket, through the hub's client.
func TestSocketHealthAndReference(t *testing.T) {
	s, err := newServer(fakeArchify(t))
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "a.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: s.routes()}
	go srv.Serve(ln)
	defer srv.Close()
	c := archify.New(sock)
	ctx := context.Background()
	if h, err := c.Health(ctx); err != nil || h.Version != "9.9.9" {
		t.Fatalf("health %+v %v", h, err)
	}
	ref, err := c.Reference(ctx, "architecture")
	if err != nil || ref.LayoutRepair != "repair" || ref.Version != "9.9.9" || strings.Join(ref.Brands, ",") != "postgresql,redis" {
		t.Fatalf("reference %+v %v", ref, err)
	}
	if ref, err := c.Reference(ctx, "erd"); err != nil || ref.LayoutRepair != "" {
		t.Fatalf("erd reference %+v %v", ref, err)
	}
	if _, err := c.Reference(ctx, "mindmap"); err == nil {
		t.Fatal("unknown type accepted")
	}
	if _, err := archify.New(filepath.Join(t.TempDir(), "none.sock")).Health(ctx); err != archify.ErrUnavailable {
		t.Fatalf("no socket: %v", err)
	}
}

func TestFinalizeRejectsBadRequest(t *testing.T) {
	s, err := newServer(fakeArchify(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{`, `{"name":"x","type":"nope","ir":{}}`} {
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, httptest.NewRequest("POST", "/finalize", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"error"`) {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	big := `{"name":"x","type":"tree","ir":{"pad":"` + strings.Repeat("a", maxBody) + `"}}`
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("POST", "/finalize", strings.NewReader(big)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("4 MB body: %d", rec.Code)
	}
}

func TestFinalizeBusy(t *testing.T) {
	s, err := newServer(fakeArchify(t))
	if err != nil {
		t.Fatal(err)
	}
	s.wait = 0
	s.turn <- struct{}{}
	rec := httptest.NewRecorder()
	body := `{"name":"x","type":"tree","ir":{}}`
	s.routes().ServeHTTP(rec, httptest.NewRequest("POST", "/finalize", strings.NewReader(body)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("busy: %d %s", rec.Code, rec.Body)
	}
}

const homeIR = `{
  "schema_version": 1,
  "diagram_type": "architecture",
  "meta": { "title": "Example homelab", "locale": "en", "quality_profile": "showcase" },
  "layout": { "mode": "auto" },
  "components": [
    { "id": "laptop", "type": "external", "label": "Laptop", "sublabel": "192.0.2.20" },
    { "id": "proxy", "type": "security", "label": "Reverse proxy", "sublabel": "proxy.home.arpa" },
    { "id": "app", "type": "backend", "label": "Photo app", "sublabel": "photos.home.arpa" },
    { "id": "db", "type": "database", "label": "PostgreSQL", "sublabel": "192.0.2.10:5432" }
  ],
  "boundaries": [ { "kind": "region", "label": "Server 192.0.2.10", "wraps": ["proxy", "app", "db"] } ],
  "connections": [
    { "id": "browse", "from": "laptop", "to": "proxy", "label": "HTTPS 443", "variant": "emphasis" },
    { "id": "forward", "from": "proxy", "to": "app", "label": "HTTP 3000" },
    { "id": "query", "from": "app", "to": "db", "label": "SQL 5432" }
  ],
  "cards": [ { "dot": "cyan", "title": "Access", "items": ["Only the proxy is reachable from the LAN."] } ]
}`

const homeStory = `{"version":2,"title":"How a request reaches the photo app","intro":"Follow one request.","outro":"The proxy is the only way in.",
"scenes":[{"title":"Into the server","points":[{"anchor":"proxy","via":"browse","title":"The proxy answers","text":"TLS ends here.","caption":"The laptop opens the photo site."}]}]}`

// Runs the real archify with node and Chromium. Set ARCHIFY_DIR to an
// extracted archify folder to run it.
func TestFinalizeIntegration(t *testing.T) {
	dir := os.Getenv("ARCHIFY_DIR")
	if testing.Short() || dir == "" {
		t.Skip("needs ARCHIFY_DIR and not -short")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no node")
	}
	chrome := os.Getenv("ARCHIFY_CHROME")
	if chrome == "" {
		chrome = "/usr/bin/chromium"
	}
	if _, err := os.Stat(chrome); err != nil {
		t.Skip("no chromium")
	}
	t.Setenv("ARCHIFY_CHROME", chrome)
	t.Setenv("ARCHIFY_CHROME_NO_SANDBOX", "1")
	t.Setenv("ARCHIFY_UPDATE_CHECK_DISABLED", "1")
	t.Setenv("ARCHIFY_UPDATE_NOTICE_DISABLED", "1")
	s, err := newServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	post := func(req archify.FinalizeRequest) archify.FinalizeResult {
		t.Helper()
		b, _ := json.Marshal(req)
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, httptest.NewRequest("POST", "/finalize", bytes.NewReader(b)))
		if rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		var res archify.FinalizeResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		return res
	}

	res := post(archify.FinalizeRequest{Name: "home", Type: "architecture", IR: json.RawMessage(homeIR), Captures: true, Story: json.RawMessage(homeStory)})
	if !res.OK || !strings.Contains(res.HTML, "Reverse proxy") {
		t.Fatalf("not ok: gate %q %+v", res.FailedGate, res.Diagnostics)
	}
	if len(res.Captures) != 2 || !bytes.HasPrefix(res.Captures[0].PNG, []byte("\x89PNG")) || len(res.Visual) != 0 {
		t.Fatalf("captures %d, visual %+v", len(res.Captures), res.Visual)
	}
	if res.Stage == "" || res.StageError != "" {
		t.Fatalf("stage error %q", res.StageError)
	}

	bad := strings.Replace(homeIR, `"to": "db"`, `"to": "nas"`, 1)
	res = post(archify.FinalizeRequest{Name: "home", Type: "architecture", IR: json.RawMessage(bad), Captures: true})
	if res.OK || res.FailedGate != "validate" || len(res.Diagnostics) == 0 || res.Diagnostics[0].Code != "architecture/unknown-endpoint" || res.HTML != "" {
		t.Fatalf("bad IR: %+v", res)
	}

	story := strings.Replace(homeStory, `"anchor":"proxy"`, `"anchor":"nas"`, 1)
	res = post(archify.FinalizeRequest{Name: "home", Type: "architecture", IR: json.RawMessage(homeIR), Story: json.RawMessage(story)})
	if !res.OK || res.Stage != "" || !strings.Contains(res.StageError, "nas") {
		t.Fatalf("bad story: ok %v stageError %q", res.OK, res.StageError)
	}
}
