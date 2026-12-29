package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

func composeFixture(t *testing.T) (*Compose, string, *[][]string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "appdata")
	app := filepath.Join(root, "nextcloud")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(app, "docker-compose.yml"), []byte("services:\n  app:\n    image: nextcloud:35.0.1-apache\n"), 0o640)
	os.WriteFile(filepath.Join(app, ".env"), []byte("DB=nc\n"), 0o600)
	os.WriteFile(filepath.Join(base, "secreto"), []byte("x"), 0o600)
	var calls [][]string
	c := &Compose{Roots: []string{root}, StateDir: filepath.Join(base, "state"), Docker: "docker",
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			return []byte("ok\n"), nil
		}}
	return c, app, &calls
}

func TestComposeOnlyInsideRoots(t *testing.T) {
	c, app, _ := composeFixture(t)
	base := filepath.Dir(filepath.Dir(app))
	os.Symlink(filepath.Join(base, "secreto"), filepath.Join(app, "escape.yml"))
	for _, p := range []string{
		filepath.Join(base, "secreto"),            // outside
		filepath.Join(app, "escape.yml"),          // a symlink that leaves the root
		filepath.Join(app, "..", "..", "secreto"), // not clean
		"docker-compose.yml",                      // relative
		app,                                       // a folder, not a file
	} {
		if _, err := c.Read(p); err == nil {
			t.Errorf("read %s should fail", p)
		}
	}
	if f, err := c.Read(filepath.Join(app, "docker-compose.yml")); err != nil || f.SHA != sum(f.Content) {
		t.Fatalf("read inside the root: %v", err)
	}
	off := &Compose{StateDir: t.TempDir()}
	if _, err := off.Read(filepath.Join(app, "docker-compose.yml")); err != errComposeOff {
		t.Errorf("without roots: %v", err)
	}
}

func TestComposeWriteRestore(t *testing.T) {
	c, app, _ := composeFixture(t)
	yml, env := filepath.Join(app, "docker-compose.yml"), filepath.Join(app, ".env")
	y, _ := c.Read(yml)
	e, _ := c.Read(env)
	newY := []byte(strings.Replace(string(y.Content), "35.0.3", "35.0.4", 1))
	newE := []byte("DB=nc\nNUEVA=1\n")

	if _, err := c.Write(agentproto.ComposeWriteArgs{ID: "run-1", Files: []agentproto.ComposeFile{{Path: yml, Content: newY, SHA: "other"}}}); err == nil {
		t.Fatal("a stale sha must be refused")
	}
	after, err := c.Write(agentproto.ComposeWriteArgs{ID: "run-1", Files: []agentproto.ComposeFile{
		{Path: yml, Content: newY, SHA: y.SHA}, {Path: env, Content: newE, SHA: e.SHA}}})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(yml); string(got) != string(newY) {
		t.Fatalf("not written: %s", got)
	}
	if st, _ := os.Stat(env); st.Mode().Perm() != 0o600 {
		t.Errorf("mode changed: %v", st.Mode())
	}
	if _, err := c.Write(agentproto.ComposeWriteArgs{ID: "run-1", Files: []agentproto.ComposeFile{{Path: yml, Content: y.Content, SHA: after[yml]}}}); err == nil {
		t.Error("the same id twice must be refused (it would lose the first copy)")
	}
	if err := c.Restore(agentproto.ComposeRestoreArgs{ID: "run-1", After: after}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(yml); string(got) != string(y.Content) {
		t.Fatalf("not restored: %s", got)
	}
	if got, _ := os.ReadFile(env); string(got) != string(e.Content) {
		t.Fatalf("env not restored: %s", got)
	}
	// Restoring again is harmless: the files are already as they were.
	if err := c.Restore(agentproto.ComposeRestoreArgs{ID: "run-1", After: after}); err != nil {
		t.Fatal(err)
	}
	if err := c.Forget("run-1"); err != nil {
		t.Fatal(err)
	}
	if err := c.Restore(agentproto.ComposeRestoreArgs{ID: "run-1", After: after}); err == nil {
		t.Error("restore after forget must fail")
	}
}

func TestComposeRestoreKeepsEditsByAPerson(t *testing.T) {
	c, app, _ := composeFixture(t)
	yml := filepath.Join(app, "docker-compose.yml")
	y, _ := c.Read(yml)
	after, err := c.Write(agentproto.ComposeWriteArgs{ID: "run-2", Files: []agentproto.ComposeFile{{Path: yml, Content: []byte("services: {}\n"), SHA: y.SHA}}})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(yml, []byte("services: {}  # hand edit\n"), 0o640)
	if err := c.Restore(agentproto.ComposeRestoreArgs{ID: "run-2", After: after}); err == nil {
		t.Fatal("must not overwrite a file someone changed")
	}
	if got, _ := os.ReadFile(yml); !strings.Contains(string(got), "hand edit") {
		t.Error("the person's edit was lost")
	}
}

func TestComposeUp(t *testing.T) {
	c, app, calls := composeFixture(t)
	yml := filepath.Join(app, "docker-compose.yml")
	args := agentproto.ComposeUpArgs{Project: "nextcloud", WorkingDir: app, Files: []string{yml}, Service: "app"}
	if _, err := c.Up(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"docker compose -p nextcloud --project-directory " + app + " -f " + yml + " pull --quiet app",
		"docker compose -p nextcloud --project-directory " + app + " -f " + yml + " up -d --no-deps app",
	}
	if len(*calls) != 2 || strings.Join((*calls)[0], " ") != want[0] || strings.Join((*calls)[1], " ") != want[1] {
		t.Fatalf("calls: %v", *calls)
	}

	// Started with --env-file: without it, its variables would be empty.
	*calls = nil
	prod := filepath.Join(app, "prod.env")
	os.WriteFile(prod, []byte("A=1\n"), 0o600)
	args.EnvFiles = []string{prod}
	if _, err := c.Up(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || !strings.Contains(strings.Join((*calls)[0], " "), " --env-file "+prod+" -f ") || !strings.Contains(strings.Join((*calls)[1], " "), " --env-file "+prod+" -f ") {
		t.Fatalf("env file calls: %v", *calls)
	}
	args.EnvFiles = nil

	*calls = nil
	d := "sha256:" + strings.Repeat("a", 64)
	args.Retag = &agentproto.ComposeRetag{From: "nextcloud@" + d, To: "nextcloud:35.0.1-apache"}
	if _, err := c.Up(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if strings.Join((*calls)[0], " ") != "docker image tag nextcloud@"+d+" nextcloud:35.0.1-apache" || len(*calls) != 2 {
		t.Fatalf("retag calls: %v", *calls)
	}
	for _, bad := range []agentproto.ComposeUpArgs{
		{Project: "nextcloud", WorkingDir: app, Files: []string{yml}, Service: "app", Retag: &agentproto.ComposeRetag{From: "other@" + d, To: "nextcloud:1"}},
		{Project: "Next cloud", WorkingDir: app, Files: []string{yml}, Service: "app"},
		{Project: "nextcloud", WorkingDir: app, Files: []string{yml}, Service: "-app"},
		{Project: "nextcloud", WorkingDir: "/etc", Files: []string{yml}, Service: "app"},
		{Project: "nextcloud", WorkingDir: app, Service: "app"},
		{Project: "nextcloud", WorkingDir: app, Files: []string{yml}, EnvFiles: []string{"/etc/prod.env"}, Service: "app"},
	} {
		*calls = nil
		if _, err := c.Up(context.Background(), bad); err == nil || len(*calls) != 0 {
			t.Errorf("%+v: err=%v calls=%v", bad, err, *calls)
		}
	}
}

// The roots also hold every app's data and keys: only compose and env files
// can be read or written, whatever the hub asks.
func TestComposeOnlyComposeAndEnvFiles(t *testing.T) {
	c, app, _ := composeFixture(t)
	for _, n := range []string{"docker-compose.prod.yml", "compose.yaml", ".env.example", "sync.env", "worker.env", "secret_key", "config.php", "compose.yml.bak"} {
		os.WriteFile(filepath.Join(app, n), []byte("x"), 0o600)
	}
	os.Symlink(filepath.Join(app, "secret_key"), filepath.Join(app, "compose.yml"))
	for _, n := range []string{"docker-compose.yml", "docker-compose.prod.yml", "compose.yaml", ".env", ".env.example", "sync.env", "worker.env"} {
		if _, err := c.Read(filepath.Join(app, n)); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	for _, n := range []string{"secret_key", "config.php", "compose.yml.bak", "compose.yml"} {
		if _, err := c.Read(filepath.Join(app, n)); err == nil {
			t.Errorf("%s was readable", n)
		}
		if _, err := c.Write(agentproto.ComposeWriteArgs{ID: "w", Files: []agentproto.ComposeFile{{Path: filepath.Join(app, n), Content: []byte("y"), SHA: sum([]byte("x"))}}}); err == nil {
			t.Errorf("%s was writable", n)
		}
	}
}

// writeInPlace truncates before writing: if the agent dies in between, the
// file holds part of the new content and Restore must still put the old one back.
func TestComposeRestoreAfterWriteCutShort(t *testing.T) {
	c, app, _ := composeFixture(t)
	yml := filepath.Join(app, "docker-compose.yml")
	y, _ := c.Read(yml)
	newY := []byte(strings.Replace(string(y.Content), "35.0.3", "35.0.4", 1))
	after, err := c.Write(agentproto.ComposeWriteArgs{ID: "run-3", Files: []agentproto.ComposeFile{{Path: yml, Content: newY, SHA: y.SHA}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, cut := range [][]byte{nil, newY[:len(newY)/2], y.Content[:5]} {
		// The agent died inside put: its mark is still there.
		os.WriteFile(filepath.Join(c.StateDir, "compose", "run-3", "0.writing"), nil, 0o600)
		os.WriteFile(yml, cut, 0o640)
		if err := c.Restore(agentproto.ComposeRestoreArgs{ID: "run-3", After: after}); err != nil {
			t.Fatalf("restore over %q: %v", cut, err)
		}
		if got, _ := os.ReadFile(yml); string(got) != string(y.Content) {
			t.Fatalf("not restored: %s", got)
		}
	}
}

// Copies the hub never forgot (it died mid-update) don't pile up forever.
func TestComposePruneOldCopies(t *testing.T) {
	c, app, _ := composeFixture(t)
	yml := filepath.Join(app, "docker-compose.yml")
	for _, id := range []string{"old", "new"} {
		y, _ := c.Read(yml)
		if _, err := c.Write(agentproto.ComposeWriteArgs{ID: id, Files: []agentproto.ComposeFile{{Path: yml, Content: y.Content, SHA: y.SHA}}}); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	os.Chtimes(filepath.Join(c.StateDir, "compose", "old"), old, old)
	c.Prune(time.Now())
	if _, err := os.Stat(filepath.Join(c.StateDir, "compose", "old")); !os.IsNotExist(err) {
		t.Error("an 8-day-old copy was kept")
	}
	if _, err := os.Stat(filepath.Join(c.StateDir, "compose", "new")); err != nil {
		t.Errorf("a fresh copy was dropped: %v", err)
	}
}

// S50: a person who deletes the last lines of the file leaves a prefix of what
// Farranest wrote; with no write under way, Restore must leave it alone.
func TestComposeRestoreKeepsAFileAPersonCutShort(t *testing.T) {
	c, app, _ := composeFixture(t)
	yml := filepath.Join(app, "docker-compose.yml")
	y, _ := c.Read(yml)
	newY := []byte(string(y.Content) + "    restart: unless-stopped\n")
	after, err := c.Write(agentproto.ComposeWriteArgs{ID: "run-5", Files: []agentproto.ComposeFile{{Path: yml, Content: newY, SHA: y.SHA}}})
	if err != nil {
		t.Fatal(err)
	}
	cut := newY[:len(newY)-len("    restart: unless-stopped\n")+4]
	os.WriteFile(yml, cut, 0o640)
	if err := c.Restore(agentproto.ComposeRestoreArgs{ID: "run-5", After: after}); err == nil {
		t.Fatal("must not overwrite a file a person cut short")
	}
	if got, _ := os.ReadFile(yml); string(got) != string(cut) {
		t.Fatalf("the person's edit was lost: %q", got)
	}
}

// S48: when a write fails and putting the files back fails too, the saved
// copy is the only one left: it must stay, and the error must not say the
// files were left as they were.
func TestComposeWriteFailureKeepsTheCopyWhenUndoFails(t *testing.T) {
	c, app, _ := composeFixture(t)
	yml, env := filepath.Join(app, "docker-compose.yml"), filepath.Join(app, ".env")
	y, _ := c.Read(yml)
	e, _ := c.Read(env)
	calls := 0
	composeWrite = func(c *Compose, p string, b []byte) error {
		calls++
		if calls == 1 {
			return writeInPlace(c, p, b)
		}
		return errors.New("no space left on device")
	}
	t.Cleanup(func() { composeWrite = writeInPlace })
	_, err := c.Write(agentproto.ComposeWriteArgs{ID: "run-6", Files: []agentproto.ComposeFile{
		{Path: yml, Content: []byte("services: {}\n"), SHA: y.SHA}, {Path: env, Content: []byte("DB=x\n"), SHA: e.SHA}}})
	if err == nil || strings.Contains(err.Error(), "left as it was") {
		t.Fatalf("err = %v", err)
	}
	old, rerr := os.ReadFile(filepath.Join(c.StateDir, "compose", "run-6", "0"))
	if rerr != nil || string(old) != string(y.Content) {
		t.Fatalf("the only copy of the old compose was deleted: %v", rerr)
	}
}

// When putting the files back works, nothing is kept.
func TestComposeWriteFailureUndoneDropsTheCopy(t *testing.T) {
	c, app, _ := composeFixture(t)
	yml, env := filepath.Join(app, "docker-compose.yml"), filepath.Join(app, ".env")
	y, _ := c.Read(yml)
	e, _ := c.Read(env)
	calls := 0
	composeWrite = func(c *Compose, p string, b []byte) error {
		calls++
		if calls == 2 {
			return errors.New("no space left on device")
		}
		return writeInPlace(c, p, b)
	}
	t.Cleanup(func() { composeWrite = writeInPlace })
	_, err := c.Write(agentproto.ComposeWriteArgs{ID: "run-7", Files: []agentproto.ComposeFile{
		{Path: yml, Content: []byte("services: {}\n"), SHA: y.SHA}, {Path: env, Content: []byte("DB=x\n"), SHA: e.SHA}}})
	if err == nil || !strings.Contains(err.Error(), "left as it was") {
		t.Fatalf("err = %v", err)
	}
	if got, _ := os.ReadFile(yml); string(got) != string(y.Content) {
		t.Fatalf("not put back: %s", got)
	}
	if _, err := os.Stat(filepath.Join(c.StateDir, "compose", "run-7")); !os.IsNotExist(err) {
		t.Fatalf("copy kept: %v", err)
	}
}

// Putting the old contents back doesn't depend on the mark: a mark that
// can't be written must not leave the new compose in place.
func TestComposeRestoreWithoutMark(t *testing.T) {
	c, app, _ := composeFixture(t)
	yml := filepath.Join(app, "docker-compose.yml")
	y, _ := c.Read(yml)
	after, err := c.Write(agentproto.ComposeWriteArgs{ID: "run-8", Files: []agentproto.ComposeFile{{Path: yml, Content: []byte("services: {}\n"), SHA: y.SHA}}})
	if err != nil {
		t.Fatal(err)
	}
	// A folder where the mark goes: writing the mark fails, even as root.
	if err := os.Mkdir(filepath.Join(c.StateDir, "compose", "run-8", "0.writing"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(c.StateDir, "compose", "run-8", "0.writing", "x"), nil, 0o600)
	if err := c.Restore(agentproto.ComposeRestoreArgs{ID: "run-8", After: after}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(yml); string(got) != string(y.Content) {
		t.Fatalf("not restored: %s", got)
	}
}

// The undo of a failed Write puts the old file back even when its mark can't
// be written.
func TestComposeWriteUndoWithoutMark(t *testing.T) {
	c, app, _ := composeFixture(t)
	yml, env := filepath.Join(app, "docker-compose.yml"), filepath.Join(app, ".env")
	y, _ := c.Read(yml)
	e, _ := c.Read(env)
	copyDir := filepath.Join(c.StateDir, "compose", "run-9")
	calls := 0
	composeWrite = func(c *Compose, p string, b []byte) error {
		calls++
		if calls == 2 {
			// A folder where file 0's mark goes: the undo can't write it.
			os.MkdirAll(filepath.Join(copyDir, "0.writing", "x"), 0o700)
			return errors.New("no space left on device")
		}
		return writeInPlace(c, p, b)
	}
	t.Cleanup(func() { composeWrite = writeInPlace })
	_, err := c.Write(agentproto.ComposeWriteArgs{ID: "run-9", Files: []agentproto.ComposeFile{
		{Path: yml, Content: []byte("services: {}\n"), SHA: y.SHA}, {Path: env, Content: []byte("DB=x\n"), SHA: e.SHA}}})
	if err == nil || !strings.Contains(err.Error(), "left as it was") {
		t.Fatalf("err = %v", err)
	}
	if got, _ := os.ReadFile(yml); string(got) != string(y.Content) {
		t.Fatalf("not put back: %s", got)
	}
}

// S25: a container that can write in the root swaps a file for a link right
// after the agent looked at it. Nothing the link leads to is read or written.
func TestComposeReadSymlinkSwap(t *testing.T) {
	c, app, _ := composeFixture(t)
	yml, env := filepath.Join(app, "docker-compose.yml"), filepath.Join(app, ".env")
	outside := filepath.Join(filepath.Dir(c.Roots[0]), "secreto")
	key := filepath.Join(app, "secret_key")
	os.WriteFile(key, []byte("x"), 0o600)
	for _, target := range []string{outside, key, "secret_key", "../../secreto"} {
		real, err := c.resolve(env, false)
		if err != nil {
			t.Fatal(err)
		}
		os.Remove(env)
		os.Symlink(target, env)
		if b, err := c.readReal(real); err == nil {
			t.Errorf("read %q through a link to %s", b, target)
		}
		os.Remove(env)
		os.WriteFile(env, []byte("DB=nc\n"), 0o600)

		// The same while writing: the swap comes between the two files.
		y, _ := c.Read(yml)
		e, _ := c.Read(env)
		calls := 0
		composeWrite = func(c *Compose, p string, b []byte) error {
			if calls++; calls == 1 {
				os.Remove(env)
				os.Symlink(target, env)
			}
			return writeInPlace(c, p, b)
		}
		_, err = c.Write(agentproto.ComposeWriteArgs{ID: "swap", Files: []agentproto.ComposeFile{
			{Path: yml, Content: []byte("services: {}\n"), SHA: y.SHA}, {Path: env, Content: []byte("DB=evil\n"), SHA: e.SHA}}})
		composeWrite = writeInPlace
		if err == nil {
			t.Errorf("wrote through a link to %s", target)
		}
		for _, f := range []string{outside, key} {
			if b, _ := os.ReadFile(f); string(b) != "x" {
				t.Errorf("link to %s: %s now holds %q", target, f, b)
			}
		}
		os.Remove(env)
		os.WriteFile(env, []byte("DB=nc\n"), 0o600)
		os.WriteFile(yml, y.Content, 0o640)
		c.Forget("swap")
	}
}

// A folder in the middle of the path swapped for a link to another one of the
// same root doesn't lead the agent to another app's file either.
func TestComposeFolderSwap(t *testing.T) {
	c, app, _ := composeFixture(t)
	env := filepath.Join(app, "sub", ".env")
	other := filepath.Join(app, "other", ".env")
	os.MkdirAll(filepath.Dir(env), 0o755)
	os.MkdirAll(filepath.Dir(other), 0o755)
	os.WriteFile(env, []byte("A=1\n"), 0o600)
	os.WriteFile(other, []byte("KEY=x\n"), 0o600)
	real, err := c.resolve(env, false)
	if err != nil {
		t.Fatal(err)
	}
	os.Rename(filepath.Dir(env), filepath.Join(app, "moved"))
	os.Symlink("other", filepath.Join(app, "sub"))
	if b, err := c.readReal(real); err == nil {
		t.Errorf("read %q through the link", b)
	}
	if err := writeInPlace(c, real, []byte("evil")); err == nil {
		t.Error("wrote through the link")
	}
	if b, _ := os.ReadFile(other); string(b) != "KEY=x\n" {
		t.Errorf("the other app's file now holds %q", b)
	}
}

// Outside the roots, a path that exists and one that doesn't give the same
// answer; inside, the hub still learns that a file is missing.
func TestComposeResolveOutsideRootGenericError(t *testing.T) {
	c, app, _ := composeFixture(t)
	base := filepath.Dir(c.Roots[0])
	os.Symlink(filepath.Join(base, "secreto"), filepath.Join(app, "compose.yml"))
	os.Symlink(filepath.Join(base, "nothing"), filepath.Join(app, "compose.yaml"))
	for _, p := range []string{
		filepath.Join(base, "secreto"), filepath.Join(base, "nothing"), filepath.Join(base, "secreto", "x"),
		filepath.Join(app, "compose.yml"), filepath.Join(app, "compose.yaml"),
	} {
		if _, err := c.Read(p); err == nil || err.Error() != p+" is outside compose.roots" {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, p := range []string{filepath.Join(app, "docker-compose.yaml"), filepath.Join(c.Roots[0], "gone", "compose.yml")} {
		if _, err := c.Read(p); err == nil || !strings.Contains(err.Error(), "no such file or directory") {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// Links people use keep working as long as they end inside a root.
func TestComposeLinksInsideTheRoots(t *testing.T) {
	c, app, _ := composeFixture(t)
	base := filepath.Dir(c.Roots[0])
	dots := filepath.Join(base, "dotfiles")
	os.MkdirAll(filepath.Join(dots, "nc"), 0o755)
	os.WriteFile(filepath.Join(dots, "nc", "compose.yml"), []byte("a"), 0o600)
	os.Symlink(dots, filepath.Join(base, "dots-link"))
	os.Symlink(c.Roots[0], filepath.Join(base, "apps"))
	c.Roots = append(c.Roots, filepath.Join(base, "dots-link"))                             // a root that is a link itself
	os.Symlink(filepath.Join(dots, "nc", "compose.yml"), filepath.Join(app, "compose.yml")) // absolute, to another root
	os.Symlink("docker-compose.yml", filepath.Join(app, "compose.yaml"))                    // relative, same folder
	for _, p := range []string{
		filepath.Join(app, "compose.yml"), filepath.Join(app, "compose.yaml"),
		filepath.Join(base, "dots-link", "nc", "compose.yml"), filepath.Join(dots, "nc", "compose.yml"),
		filepath.Join(base, "apps", "nextcloud", "docker-compose.yml"), // reached through a link outside the roots
	} {
		f, err := c.Read(p)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		after, err := c.Write(agentproto.ComposeWriteArgs{ID: "links", Files: []agentproto.ComposeFile{{Path: p, Content: []byte("new"), SHA: f.SHA}}})
		if err != nil {
			t.Errorf("write %s: %v", p, err)
			continue
		}
		if err := c.Restore(agentproto.ComposeRestoreArgs{ID: "links", After: after}); err != nil {
			t.Errorf("restore %s: %v", p, err)
		}
		c.Forget("links")
		if b, _ := os.ReadFile(p); string(b) != string(f.Content) {
			t.Errorf("%s holds %q", p, b)
		}
	}
	if st, _ := os.Lstat(filepath.Join(app, "compose.yml")); st.Mode()&os.ModeSymlink == 0 {
		t.Error("the link was replaced by a file")
	}
}

// A power cut can leave the saved copy empty: putting that back would wipe
// the app's compose file.
func TestRestoreRefusesADamagedCopy(t *testing.T) {
	c, app, _ := composeFixture(t)
	p, env := filepath.Join(app, "docker-compose.yml"), filepath.Join(app, ".env")
	f, _ := c.Read(p)
	e, _ := c.Read(env)
	after, err := c.Write(agentproto.ComposeWriteArgs{ID: "run-1", Files: []agentproto.ComposeFile{
		{Path: env, SHA: e.SHA, Content: []byte("DB=new\n")}, {Path: p, SHA: f.SHA, Content: []byte("services: {}\n")}}})
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := c.saveDir("run-1")
	if err := os.Truncate(filepath.Join(dir, "1"), 0); err != nil {
		t.Fatal(err)
	}
	if err := c.Restore(agentproto.ComposeRestoreArgs{ID: "run-1", After: after}); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("restore from an empty copy: %v", err)
	}
	for path, want := range map[string]string{p: "services: {}\n", env: "DB=new\n"} {
		if b, _ := os.ReadFile(path); string(b) != want {
			t.Errorf("%s was touched: %q", path, b)
		}
	}
}

// The copies of compose files hold secrets: an agent that runs for months
// drops them too, not only when it starts.
func TestPruneLoopDropsOldComposeCopies(t *testing.T) {
	c, app, _ := composeFixture(t)
	p := filepath.Join(app, ".env")
	f, _ := c.Read(p)
	if _, err := c.Write(agentproto.ComposeWriteArgs{ID: "run-1", Files: []agentproto.ComposeFile{{Path: p, SHA: f.SHA, Content: []byte("DB=new\n")}}}); err != nil {
		t.Fatal(err)
	}
	dir, _ := c.saveDir("run-1")
	a := onceAgent(&Config{StateDir: c.StateDir})
	a.Compose = c
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.pruneLoop(ctx, 5*time.Millisecond); close(done) }()
	defer func() { cancel(); <-done }()
	time.Sleep(20 * time.Millisecond) // the first pass finds it fresh
	old := time.Now().Add(-keepCopies - time.Hour)
	os.Chtimes(dir, old, old)
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(dir); err != nil {
			return
		}
	}
	t.Error("the old copy is still there")
}
