package updates

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/redact"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
)

func TestMasking(t *testing.T) {
	env := "# comentario\nDB_PASSWORD=hunter2\nexport LOG_LEVEL=info\nEMPTY=\r\nAPI_TOKEN=abc\r\n"
	got := redact.Env(env)
	want := "# comentario\nDB_PASSWORD=‹hidden›\nexport LOG_LEVEL=‹hidden›\nEMPTY=\r\nAPI_TOKEN=‹hidden›\r\n"
	if got != want {
		t.Fatalf("env:\n%q\n%q", got, want)
	}
	comp := "services:\n  app:\n    image: acme/app:1.2.3\n    environment:\n      DB_PASSWORD: hunter2\n      MODE: prod\n      - \"SECRET_KEY=xyz\"\n      DATABASE_URL: postgres://u:p@db/app\n    secrets:\n      - db_pass\n"
	m := redact.Compose(comp)
	for _, leak := range []string{"hunter2", "xyz", "u:p@db"} {
		if strings.Contains(m, leak) {
			t.Fatalf("leaked %s:\n%s", leak, m)
		}
	}
	for _, keep := range []string{"MODE: prod", "image: acme/app:1.2.3", "secrets:", "- db_pass", `- "SECRET_KEY=‹hidden›`} {
		if !strings.Contains(m, keep) {
			t.Fatalf("lost %q:\n%s", keep, m)
		}
	}
	if strings.Count(m, "\n") != strings.Count(comp, "\n") {
		t.Fatal("masking must keep the lines")
	}
	// A block value: the secret is on the lines under the key.
	block := "services:\n  app:\n    environment:\n      DB_PASSWORD: |\n        hunter3\n\n        more\n      MODE: prod\n"
	mb := redact.Compose(block)
	if strings.Contains(mb, "hunter3") || strings.Contains(mb, "more") || !strings.Contains(mb, "      MODE: prod\n") || strings.Count(mb, "\n") != strings.Count(block, "\n") {
		t.Fatalf("block:\n%s", mb)
	}
}

func TestMaskComposeValues(t *testing.T) {
	comp := strings.Join([]string{
		"services:",
		"  app:",
		"    image: acme/app:1.2.3",
		"    environment:",
		"      REDIS_URL: redis://:leak1@redis:6379/0",
		"      CELERY_BROKER_URL: amqp://guest:leak2@rabbit//",
		"      - GIT_REMOTE=https://leak3@git.example.com/repo.git",
		"      MONGO_URI: mongodb://db.home.arpa/app",
		"      SMTP_PWD: leak4",
		"      ADMIN_PW: leak5",
		"      ALERT_WEBHOOK: https://hooks.example.com/leak6",
		"      SESSION_COOKIE: leak7",
		"      MODE: prod",
		"      PUBLIC_URL: https://app.example.com",
		`    command: ["--db-pass","leak8", "--port", "8080"]`,
		"    entrypoint: server --api-token=leak9 --verbose",
		"    healthcheck:",
		`      test: ["CMD", "curl", "-fsS", "-u", "admin:leak10", "http://localhost:8080/health"]`,
		"    labels:",
		"      - --password",
		"      - leak11",
		"      - --debug",
		"",
	}, "\n")
	m := redact.Compose(comp)
	for i := 1; i <= 11; i++ {
		if leak := fmt.Sprintf("leak%d", i); strings.Contains(m, leak) {
			t.Errorf("leaked %s:\n%s", leak, m)
		}
	}
	for _, keep := range []string{"image: acme/app:1.2.3", "MODE: prod", "PUBLIC_URL: https://app.example.com", "redis://" + upd.Masked + "@redis:6379/0",
		`"--port", "8080"`, "--verbose", `"-fsS"`, "http://localhost:8080/health", "- --debug"} {
		if !strings.Contains(m, keep) {
			t.Errorf("lost %q:\n%s", keep, m)
		}
	}
	if strings.Count(m, "\n") != strings.Count(comp, "\n") {
		t.Fatal("masking must keep the lines")
	}
	// A line with a value hidden this way can't be edited either.
	f := &fixFile{Path: "compose.yaml", Kind: "compose", Real: comp, Masked: m}
	f.NewReal, f.NewShown = f.Real, f.Masked
	if err := f.applyEdit(`["--db-pass",`, `["--db-pass","x", "--other",`); err == nil {
		t.Fatal("edited a line with a hidden flag argument")
	}
	if err := f.applyEdit("MODE: prod", "MODE: dev"); err != nil {
		t.Fatalf("plain line: %v", err)
	}
}

func TestEnvFiles(t *testing.T) {
	c := []byte("services:\n  app:\n    env_file:\n      - app.env\n      - path: ./common/shared.env\n        required: false\n      - /etc/abs.env\n      - ../../../escape.env\n  db:\n    env_file: db.env\n")
	got := envFiles("stacks/app/compose.yaml", c, "app")
	want := []string{"stacks/app/app.env", "stacks/app/common/shared.env", "stacks/app/.env"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%v", got)
	}
	if got := envFiles("compose.yaml", []byte("services:\n  db:\n    env_file: db.env\n"), "db"); fmt.Sprint(got) != "[db.env .env]" {
		t.Fatalf("%v", got)
	}
}

const testCompose = "services:\n  app:\n    image: acme/app:1.2.3\n    env_file:\n      - app.env\n    environment:\n      DB_PASSWORD: hunter2\n      MODE: prod\n"
const testEnv = "API_TOKEN=abc\nLOG_LEVEL=info\n"

func testFiles() []*fixFile {
	fs := []*fixFile{{Path: "stacks/app/compose.yaml", Kind: "compose", Real: testCompose}, {Path: "stacks/app/app.env", Kind: "env", Real: testEnv}}
	for _, f := range fs {
		f.Masked = maskFor(f.Kind, f.Real)
	}
	return fs
}

func refs(t *testing.T) (upd.ImageRef, upd.ImageRef) {
	from, to, err := fixRefs("acme/app:1.2.3", "1.2.4")
	if err != nil {
		t.Fatal(err)
	}
	return from, to
}

var goodAnswer = upd.FixAnswer{Explanation: "1.2.4 needs CACHE_DIR.", Confidence: "medium",
	Edits: []upd.FixEdit{{File: "stacks/app/compose.yaml", Find: "      MODE: prod", Replace: "      MODE: prod\n      CACHE_DIR: /data/cache"}},
	Env:   []upd.FixEnv{{File: "stacks/app/app.env", Key: "NEW_FLAG", Value: "1"}}}

func TestApplyAnswer(t *testing.T) {
	from, to := refs(t)
	fs := testFiles()
	changed, err := applyAnswer(fs, goodAnswer, "stacks/app/compose.yaml", "app", from, to)
	if err != nil || len(changed) != 2 {
		t.Fatalf("%v %d", err, len(changed))
	}
	c, e := fs[0], fs[1]
	if c.NewReal != "services:\n  app:\n    image: acme/app:1.2.4\n    env_file:\n      - app.env\n    environment:\n      DB_PASSWORD: hunter2\n      MODE: prod\n      CACHE_DIR: /data/cache\n" {
		t.Fatalf("compose:\n%s", c.NewReal)
	}
	if e.NewReal != testEnv+"NEW_FLAG=1\n" {
		t.Fatalf("env:\n%s", e.NewReal)
	}
	all := append(lineDiff(c.Masked, c.NewShown), lineDiff(e.Masked, e.NewShown)...)
	for _, want := range []DiffLine{{"-", "    image: acme/app:1.2.3"}, {"+", "    image: acme/app:1.2.4"}, {"+", "      CACHE_DIR: /data/cache"},
		{"+", "NEW_FLAG=1"}, {" ", "      DB_PASSWORD: ‹hidden›"}, {" ", "API_TOKEN=‹hidden›"}} {
		found := false
		for _, d := range all {
			found = found || d == want
		}
		if !found {
			t.Errorf("diff lacks %+v: %+v", want, all)
		}
	}
	diff := fmt.Sprint(all)
	if strings.Contains(diff, "hunter2") || strings.Contains(diff, "abc") {
		t.Fatalf("diff leaks a secret:\n%s", diff)
	}

	bad := []struct {
		name string
		a    upd.FixAnswer
		want string
	}{
		{"nothing", upd.FixAnswer{Explanation: "x"}, "no change"},
		{"foreign file", upd.FixAnswer{Edits: []upd.FixEdit{{File: "/etc/passwd", Find: "root", Replace: "x"}}}, "neither the compose file"},
		{"not unique", upd.FixAnswer{Edits: []upd.FixEdit{{File: "stacks/app/compose.yaml", Find: "app", Replace: "x"}}}, "times"},
		{"absent", upd.FixAnswer{Edits: []upd.FixEdit{{File: "stacks/app/compose.yaml", Find: "nope", Replace: "x"}}}, "is not in"},
		{"masked line", upd.FixAnswer{Edits: []upd.FixEdit{{File: "stacks/app/compose.yaml", Find: "DB_PASSWORD:", Replace: "DB_PASS:"}}}, "secret value"},
		{"reintroduce mask", upd.FixAnswer{Edits: []upd.FixEdit{{File: "stacks/app/compose.yaml", Find: "MODE: prod", Replace: "MODE: ‹hidden›"}}}, "hidden secret"},
		{"existing env", upd.FixAnswer{Env: []upd.FixEnv{{File: "stacks/app/app.env", Key: "API_TOKEN", Value: "new"}}}, "already exists"},
		{"bad key", upd.FixAnswer{Env: []upd.FixEnv{{File: "stacks/app/app.env", Key: "A B", Value: "1"}}}, "not a valid variable name"},
		{"env into compose", upd.FixAnswer{Env: []upd.FixEnv{{File: "stacks/app/compose.yaml", Key: "A", Value: "1"}}}, "not an .env"},
		{"newline value", upd.FixAnswer{Env: []upd.FixEnv{{File: "stacks/app/app.env", Key: "A", Value: "1\nB=2"}}}, "is not valid"},
		{"image line", upd.FixAnswer{Edits: []upd.FixEdit{{File: "stacks/app/compose.yaml", Find: "image: acme/app:1.2.3", Replace: "image: evil/app:1"}}}, "image:"},
	}
	for _, b := range bad {
		_, err := applyAnswer(testFiles(), b.a, "stacks/app/compose.yaml", "app", from, to)
		if err == nil || !strings.Contains(err.Error(), b.want) {
			t.Errorf("%s: %v", b.name, err)
		}
	}
	// A comment line is not masked: a free edit there could repeat a key whose
	// value the AI never saw, and in a .env the last one wins.
	commented := testFiles()
	commented[1].Real = "# app\n" + testEnv
	commented[1].Masked = redact.Env(commented[1].Real)
	repeat := upd.FixAnswer{Edits: []upd.FixEdit{{File: "stacks/app/app.env", Find: "# app", Replace: "# app\nAPI_TOKEN=mine"}}}
	if _, err := applyAnswer(commented, repeat, "stacks/app/compose.yaml", "app", from, to); err == nil || !strings.Contains(err.Error(), "only new variables") {
		t.Errorf("free edit of a .env: %v", err)
	}
	if v := envValue(`a "b" $c`); v != `"a \"b\" \$c"` {
		t.Errorf("quoted: %s", v)
	}
}

// fixWorld adds a repo with files and pull requests to the fake world.
type fixWorld struct {
	*world
	files    map[string]string
	shas     map[string]int
	proposed []upd.RepoFile
	restored int
}

func (f *fixWorld) ReadFile(_ context.Context, repo, branch, p string) (*upd.RepoFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.files[p]
	if !ok {
		return nil, nil
	}
	return &upd.RepoFile{Path: p, Content: []byte(c), SHA: fmt.Sprintf("blob-%s-%d", p, f.shas[p])}, nil
}

func (f *fixWorld) ProposeFiles(_ context.Context, repo, base, hint string, files []upd.RepoFile, title, body string) (upd.Change, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.proposed = files
	if !strings.HasPrefix(hint, "fix-app-") || !strings.Contains(body, "Review the change") {
		return upd.Change{}, errors.New("bad hint/body " + hint)
	}
	return upd.Change{Mode: "pr", Repo: repo, Branch: base, PRNumber: 8, PRURL: "https://git/pr/8", BaseSHA: "base1"}, nil
}

func (f *fixWorld) RestoreFiles(_ context.Context, ch upd.Change, expect map[string]string, msg string) (upd.Change, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ch.BaseSHA != "base1" || len(expect) != 2 {
		return upd.Change{}, fmt.Errorf("restore %+v %v", ch, expect)
	}
	f.restored++
	for _, t := range f.targets {
		r, _ := upd.ParseImageRef(t.Image)
		r.Tag = "1.2.3"
		f.setImage(t.Name, r)
	}
	return upd.Change{Mode: "commit", CommitSHA: "restore1"}, nil
}

type fakeFixer struct {
	ans   upd.FixAnswer
	err   error
	got   upd.FixRequest
	calls atomic.Int32
}

func (f *fakeFixer) ProposeFix(_ context.Context, r upd.FixRequest) (upd.FixAnswer, error) {
	f.calls.Add(1)
	f.got = r
	a := f.ans
	a.Model = "qwen-test"
	return a, f.err
}

// failedRun leaves app reverted from 1.2.4 back to 1.2.3.
func failedRun(t *testing.T) (*Manager, *fixWorld, *fakeFixer, Run) {
	w := newWorld()
	w.unhealthy = true
	w.add(gitTarget("1:app", "acme/app:1.2.3"))
	w.logs["1:app"] = []LogLine{{Line: "INFO starting"}, {Line: "ERROR CACHE_DIR is missing"}}
	fw := &fixWorld{world: w, files: map[string]string{"stacks/app/compose.yaml": testCompose, "stacks/app/app.env": testEnv}, shas: map[string]int{}}
	m, _ := setup(t, w, func(s *settings.Updates) { s.MinAgeDays = 0 })
	m.GitOps = func() upd.GitOps { return fw }
	fx := &fakeFixer{ans: goodAnswer}
	m.Fixer = fx
	m.Check(context.Background())
	run := waitRun(t, m, mustRuns(t, m)[0].ID)
	if run.State != RReverted {
		t.Fatalf("setup: %s", run.State)
	}
	m.Check(context.Background())
	return m, fw, fx, run
}

func TestFixProposalToPRAndVerified(t *testing.T) {
	m, fw, fx, failed := failedRun(t)
	ctx := context.Background()
	user := Actor{Name: "sam", Kind: "user"}

	if _, err := m.FixForRun(ctx, failed.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no fix yet: %v", err)
	}
	fix, err := m.ProposeFix(ctx, failed.ID, user)
	if err != nil || fix.State != FixProposed || len(fix.Files) != 2 || fix.Model != "qwen-test" || fix.Confidence != "medium" {
		t.Fatalf("%+v %v", fix, err)
	}
	// What the AI saw: masked files, the diagnosis and the error lines.
	if strings.Contains(fmt.Sprint(fx.got.Files), "hunter2") || strings.Contains(fmt.Sprint(fx.got.Files), "abc") {
		t.Fatalf("a secret reached the AI: %v", fx.got.Files)
	}
	if !strings.Contains(fx.got.Diagnosis, "healthcheck") || len(fx.got.Logs) != 1 || fx.got.ToTag != "1.2.4" {
		t.Fatalf("request: %+v", fx.got)
	}
	var raw string
	m.DB.QueryRow(`SELECT data FROM update_fixes WHERE id=?`, fix.ID).Scan(&raw)
	if strings.Contains(raw, "hunter2") || strings.Contains(raw, "API_TOKEN=abc") {
		t.Fatalf("a secret was stored: %s", raw)
	}
	r, _ := m.Run(ctx, failed.ID)
	if r.Fix == nil || r.Fix.ID != fix.ID || r.Fix.State != FixProposed {
		t.Fatalf("run.fix %+v", r.Fix)
	}

	// The repo changed since: the PR is refused at open time.
	fw.mu.Lock()
	fw.shas["stacks/app/app.env"]++
	fw.mu.Unlock()
	fix2, err := m.OpenFixPR(ctx, fix.ID, user, true)
	if err != nil {
		t.Fatal(err)
	}
	pr := waitRun(t, m, *fix2.PRRunID)
	if pr.State != RFailed || pr.Diagnosis == nil || !strings.Contains(*pr.Diagnosis, "changed") {
		t.Fatalf("stale repo: %+v", pr)
	}
	if f, _ := m.GetFix(ctx, fix.ID); f.State != FixFailed {
		t.Fatalf("fix after stale: %s", f.State)
	}

	// A new proposal on the current files; this time the version is healthy.
	fix, err = m.ProposeFix(ctx, failed.ID, user)
	if err != nil || fix.State != FixProposed {
		t.Fatalf("%+v %v", fix, err)
	}
	fw.mu.Lock()
	fw.unhealthy = false
	fw.mu.Unlock()
	fix, err = m.OpenFixPR(ctx, fix.ID, user, true)
	if err != nil || fix.PRRunID == nil || fix.State != FixPROpen {
		t.Fatalf("%+v %v", fix, err)
	}
	pr = waitRun(t, m, *fix.PRRunID)
	if pr.State != RPROpen || pr.Mode != "pr" || pr.PR == nil || pr.PR.Number != 8 || pr.Fix == nil || pr.Fix.ID != fix.ID {
		t.Fatalf("parked: %+v", pr)
	}
	if len(fw.proposed) != 2 || !strings.Contains(string(fw.proposed[0].Content), "hunter2") || !strings.Contains(string(fw.proposed[0].Content), "acme/app:1.2.4") {
		t.Fatalf("the PR must carry the real files with the new tag: %+v", fw.proposed)
	}
	if f, _ := m.GetFix(ctx, fix.ID); f.State != FixPROpen || f.PR == nil {
		t.Fatalf("fix while open: %+v", f)
	}
	if _, err := m.ProposeFix(ctx, failed.ID, user); err == nil {
		t.Fatal("no new proposal while a PR is open")
	}
	if _, err := m.DiscardFix(ctx, fix.ID, user); err == nil {
		t.Fatal("an open PR can't be discarded here")
	}

	// A person merges: deployed and verified like any update.
	fw.mu.Lock()
	fw.merged = true
	fw.mu.Unlock()
	m.enqueue(pr.ID)
	pr = waitRun(t, m, pr.ID)
	if pr.State != RSucceeded {
		t.Fatalf("after merge: %+v", pr)
	}
	if f, _ := m.GetFix(ctx, fix.ID); f.State != FixMerged {
		t.Fatalf("fix merged: %s", f.State)
	}
}

func TestFixRevertedWhenItFailsAgain(t *testing.T) {
	m, fw, _, failed := failedRun(t)
	ctx := context.Background()
	fix, err := m.ProposeFix(ctx, failed.ID, Actor{Name: "sam", Kind: "user"})
	if err != nil {
		t.Fatal(err)
	}
	fix, _ = m.OpenFixPR(ctx, fix.ID, Actor{Name: "sam", Kind: "user"}, true)
	pr := waitRun(t, m, *fix.PRRunID)
	fw.mu.Lock()
	fw.merged = true // still unhealthy
	fw.mu.Unlock()
	m.enqueue(pr.ID)
	pr = waitRun(t, m, pr.ID)
	if pr.State != RReverted || fw.restored != 1 || pr.RevertCommit == nil || pr.RevertCommit.SHA != "restore1" {
		t.Fatalf("%+v restored=%d", pr, fw.restored)
	}
	if fw.reverts != 1 {
		t.Fatalf("the fix must be undone by restoring its files, not by a one-line revert (%d)", fw.reverts)
	}
}

func TestFixGatesAndErrors(t *testing.T) {
	m, _, fx, failed := failedRun(t)
	ctx := context.Background()
	key := Actor{Name: "key:hermes", Kind: "apikey"}

	// A succeeded or running run has nothing to fix.
	var ae *ApplyError
	if _, err := m.ProposeFix(ctx, 999, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}

	// The AI off: an error, nothing stored.
	m.Fixer = nil
	if _, err := m.ProposeFix(ctx, failed.ID, key); !errors.Is(err, upd.ErrAIOff) {
		t.Fatalf("ai off: %v", err)
	}
	m.Fixer = fx

	// The AI answers nonsense: kept as failed with the reason.
	fx.ans = upd.FixAnswer{Explanation: "x", Edits: []upd.FixEdit{{File: "stacks/app/compose.yaml", Find: "DB_PASSWORD", Replace: "y"}}}
	f, err := m.ProposeFix(ctx, failed.ID, key)
	if err != nil || f.State != FixFailed || f.Error == nil || !strings.Contains(*f.Error, "secret") {
		t.Fatalf("%+v %v", f, err)
	}
	if _, err := m.OpenFixPR(ctx, f.ID, key, false); !errors.As(err, &ae) || ae.Code != "fix_state" {
		t.Fatalf("failed proposal can't open a PR: %v", err)
	}
	cr := newCorrecting(nil)
	m.Agents = cr
	if d, err := m.DiscardFix(ctx, f.ID, key); err != nil || d.State != FixDiscarded {
		t.Fatalf("%+v %v", d, err)
	}
	if len(cr.list()) != 0 {
		t.Fatal("dropping a failed proposal corrects nobody")
	}
	// Turning down a proposal is a correction of the agent.
	fx.ans = goodAnswer
	f, _ = m.ProposeFix(ctx, failed.ID, key)
	if d, err := m.DiscardFix(ctx, f.ID, key); err != nil || d.State != FixDiscarded {
		t.Fatalf("%+v %v", d, err)
	}
	if got := cr.list(); len(got) != 1 || got[0].Kind != "fix_discarded" || got[0].Mode != "fix" || got[0].Ref != fmt.Sprintf("run:%d", failed.ID) {
		t.Fatalf("correction: %+v", got)
	}

	// A key goes by the same rule as the automatic updates: only a major the AI doesn't clear waits for a person (that table
	// is TestNeedsPersonOnlyForUnclearedMajors), so a risky patch goes ahead.
	fx.ans = goodAnswer
	f, _ = m.ProposeFix(ctx, failed.ID, key)
	m.DB.Exec(`UPDATE update_runs SET data=json_set(data,'$.assessment',json('{"summary":"x","risk":"high","breaking":[],"migrations":[],"newEnv":[],"by":"ai"}')) WHERE id=?`, failed.ID)
	if got, err := m.OpenFixPR(ctx, f.ID, key, false); err != nil || got.PRRunID == nil {
		t.Fatalf("a patch under the key: %+v %v", got, err)
	}
}

// A fix is written with its data in the same statement that creates its row:
// a reader between two statements found an empty fix (no state, no files).
func TestSaveFixNeverLeavesAnEmptyRow(t *testing.T) {
	m, _ := setup(t, newWorld(), nil)
	ctx := context.Background()
	if _, err := m.DB.ExecContext(ctx, `CREATE TABLE probe(data TEXT);
		CREATE TRIGGER probe_fix AFTER INSERT ON update_fixes BEGIN INSERT INTO probe VALUES(NEW.data); END`); err != nil {
		t.Fatal(err)
	}
	d := &fixData{Fix: Fix{RunID: 1, ContainerID: "1:app", State: FixProposed, Explanation: "x", CreatedAt: time.Now()}}
	if err := m.saveFix(ctx, d); err != nil {
		t.Fatal(err)
	}
	var seen string
	m.DB.QueryRowContext(ctx, `SELECT data FROM probe`).Scan(&seen)
	if !strings.Contains(seen, `"state":"proposed"`) {
		t.Fatalf("the row was created with %q", seen)
	}
	if f, err := m.GetFix(ctx, d.ID); err != nil || f.ID != d.ID || f.State != FixProposed {
		t.Fatalf("%+v %v", f, err)
	}
}

// OpenFixPR saves the copy of the fix it read before starting the run, while
// that run writes which files it changed. When OpenFixPR saved last, the
// revert found no files to restore ("it is not known which files the fix changed").
func TestLateFixSaveKeepsChangedFiles(t *testing.T) {
	m, _, _, failed := failedRun(t)
	ctx := context.Background()
	user := Actor{Name: "sam", Kind: "user"}
	fix, err := m.ProposeFix(ctx, failed.ID, user)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := m.loadFix(ctx, `WHERE id=?`, fix.ID)
	if err != nil {
		t.Fatal(err)
	}
	fix, _ = m.OpenFixPR(ctx, fix.ID, user, true)
	waitRun(t, m, *fix.PRRunID)
	stale.PRRunID, stale.State = fix.PRRunID, FixPROpen
	if err := m.saveFix(ctx, stale); err != nil {
		t.Fatal(err)
	}
	d, err := m.loadFix(ctx, `WHERE id=?`, fix.ID)
	if err != nil || len(d.After) != 2 {
		t.Fatalf("changed files after a late save: %v %v", d.After, err)
	}
}

// Passwords written inside a line, where the first name of the line is not
// secret, reach neither the AI nor what is kept of its proposal.
func TestFixHidesSecretsWithinALine(t *testing.T) {
	m, fw, fx, failed := failedRun(t)
	ctx := context.Background()
	user := Actor{Name: "sam", Kind: "user"}
	fw.mu.Lock()
	fw.files["stacks/app/compose.yaml"] = testCompose +
		"    x-list: [\"POSTGRES_PASSWORD=hunter2\"]\n" +
		"    x-map: {POSTGRES_PASSWORD: hunter2}\n" +
		"    healthcheck:\n      test: [\"CMD-SHELL\", \"PGPASSWORD=hunter2 pg_isready\"]\n"
	fw.mu.Unlock()
	fix, err := m.ProposeFix(ctx, failed.ID, user)
	if err != nil || fix.State != FixProposed {
		t.Fatalf("%+v %v", fix, err)
	}
	if sent := fmt.Sprint(fx.got.Files); strings.Contains(sent, "hunter2") || !strings.Contains(sent, "image: acme/app:1.2.3") {
		t.Fatalf("sent to the AI: %s", sent)
	}
	var raw string
	m.DB.QueryRow(`SELECT data FROM update_fixes WHERE id=?`, fix.ID).Scan(&raw)
	// The stored proposal keeps the real files apart from what is shown.
	if shown := fmt.Sprint(fix.Files); strings.Contains(shown, "hunter2") || strings.Contains(raw, "hunter2") {
		t.Fatalf("shown or stored: %s\n%s", shown, raw)
	}
	if _, err := m.OpenFixPR(ctx, fix.ID, user, true); err != nil {
		t.Fatal(err)
	}
	waitRun(t, m, *mustFix(t, m, fix.ID).PRRunID)
	fw.mu.Lock()
	defer fw.mu.Unlock()
	got := string(fw.proposed[0].Content)
	if strings.Count(got, "hunter2") != 4 || !strings.Contains(got, "CACHE_DIR") {
		t.Fatalf("the PR must carry the real file with the fix:\n%s", got)
	}
}

func mustFix(t *testing.T, m *Manager, id int64) Fix {
	t.Helper()
	f, err := m.GetFix(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// The review before an update sends a service's block alone. A service whose
// name looks secret is not hidden whole.
func TestReviewHidesSecretsWithinALine(t *testing.T) {
	a := &fakeAgent{answers: map[string]string{"before": `{"verdict":"wait","text":"no","checks":[]}`}}
	m, h := setupHost(t, composeTarget("keycloak", "acme/keycloak:1.2.3"))
	h.tags["acme/keycloak"] = []string{"1.2.3", "1.2.4"}
	h.files["/opt/appdata/keycloak/compose.yaml"] = "services:\n  keycloak:\n    image: acme/keycloak:1.2.3\n" +
		"    environment: [\"POSTGRES_PASSWORD=hunter2\"]\n    x-map: {POSTGRES_PASSWORD: hunter2}\n" +
		"    healthcheck:\n      test: [\"CMD-SHELL\", \"PGPASSWORD=hunter2 pg_isready\"]\n"
	m.Agents = perfiles.Func(a.ask)
	m.Check(context.Background())
	m.Check(context.Background())
	a.mu.Lock()
	defer a.mu.Unlock()
	sent := a.facts["before"]
	if strings.Contains(sent, "hunter2") || !strings.Contains(sent, "image: acme/keycloak:1.2.3") {
		t.Fatalf("sent to the AI:\n%s", sent)
	}
}
