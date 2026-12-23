package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/farravid/farranest/internal/agentproto"
)

const projectLabel = "com.docker.compose.project."

func write(t *testing.T, p, s string) string {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func realTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func inspected(dir, files string, mounts ...string) map[string]any {
	ms := []any{}
	for _, m := range mounts {
		ms = append(ms, map[string]any{"Type": "bind", "Source": m})
	}
	return map[string]any{"Mounts": ms, "Config": map[string]any{"Labels": map[string]string{projectLabel + "working_dir": dir, projectLabel + "config_files": files}}}
}

// refusesFile checks that a file is neither listed nor read, and gives the reason.
func refusesFile(t *testing.T, a *Agent, p string) string {
	t.Helper()
	var list agentproto.LookFiles
	if err := ask(t, a, "look.files", agentproto.LookFilesArgs{Container: "app"}, &list); err != nil {
		t.Fatal(err)
	}
	for _, f := range list.Files {
		if f.Path == p {
			t.Errorf("%s is listed", p)
		}
	}
	var one agentproto.LookFile
	err := ask(t, a, "look.file", agentproto.LookFilesArgs{Container: "app", Path: p}, &one)
	if err == nil {
		t.Errorf("%s was read: %q", p, one.Content)
		return ""
	}
	return err.Error()
}

func TestDockersOwnFilesAreNeverRead(t *testing.T) {
	id := strings.Repeat("a1", 32)
	for p, refused := range map[string]bool{
		"/var/lib/docker": true, "/var/lib/docker/containers": true, "/var/lib/docker/containers/" + id: true, "/var/lib/docker/volumes": true,
		"/var/lib/docker/volumes/app_data/_data": false, "/mnt/docker/containers/" + id + "/config.json": true,
		"/mnt/docker/x/config.v2.json": true, "/mnt/docker/x/hostconfig.json": true, "/srv/app/config.json": false,
	} {
		if why := (&appFiles{}).veto(p); (why != "") != refused {
			t.Errorf("%s: %q", p, why)
		}
	}
	// Another data-root, mounted by a log collector.
	dir := realTemp(t)
	p := write(t, filepath.Join(dir, "containers", "x", "config.v2.json"), `{"Env":["DB=hunter22"]}`)
	a := lookAgent()
	a.Docker = dockerStub(t, inspected("", "", filepath.Join(dir, "containers")), nil)
	refusesFile(t, a, p)
}

func TestComposePathsAreVetoedToo(t *testing.T) {
	dir := realTemp(t)
	project := filepath.Join(dir, "app")
	compose := write(t, filepath.Join(project, "compose.yml"), "port: 80\n")
	state := filepath.Join(dir, "state")
	inState := write(t, filepath.Join(state, "jobs.yml"), "a: 1\n")
	other := write(t, filepath.Join(dir, "other", "compose.yml"), "a: 1\n")
	a := lookAgent()
	a.Cfg.StateDir = state

	// A label naming a file of the agent.
	a.Docker = dockerStub(t, inspected(state, inState), nil)
	if why := refusesFile(t, a, inState); !strings.Contains(why, "own keys") {
		t.Error(why)
	}
	// A container that mounts its project swaps the compose file for a link.
	a.Docker = dockerStub(t, inspected(project, compose), nil)
	for _, to := range []string{inState, other} {
		os.Remove(compose)
		os.Symlink(to, compose)
		if why := refusesFile(t, a, compose); !strings.Contains(why, "link") {
			t.Error(why)
		}
	}
	// A link that stays in the project is the owner's way to keep versions.
	write(t, filepath.Join(project, "versions", "2.yml"), "port: 80\n")
	os.Remove(compose)
	os.Symlink("versions/2.yml", compose)
	var one agentproto.LookFile
	if err := ask(t, a, "look.file", agentproto.LookFilesArgs{Container: "app", Path: compose}, &one); err != nil || one.Content != "port: 80\n" {
		t.Errorf("%q %v", one.Content, err)
	}
}

// Links that stay in the project are still refused when the app can write
// where they are, or when they lead to a file of another kind.
func TestComposeLinksInsideTheProject(t *testing.T) {
	project := filepath.Join(realTemp(t), "app")
	write(t, filepath.Join(project, "private.yml"), "a: 1\n")
	write(t, filepath.Join(project, "notes.txt"), "a: 1\n")
	inMount := filepath.Join(project, "data", "compose.yml")
	os.MkdirAll(filepath.Dir(inMount), 0o755)
	os.Symlink("../private.yml", inMount)
	toNotes := filepath.Join(project, "compose.yml")
	os.Symlink("notes.txt", toNotes)
	a := lookAgent()
	a.Docker = dockerStub(t, inspected(project, inMount+","+toNotes, filepath.Dir(inMount)), nil)
	if why := refusesFile(t, a, inMount); !strings.Contains(why, "it is a link that leaves") {
		t.Error(why)
	}
	if why := refusesFile(t, a, toNotes); !strings.Contains(why, "not a compose file") {
		t.Error(why)
	}
}

// The folder being listed can become a link too.
func TestEntriesFollowNoLink(t *testing.T) {
	dir := realTemp(t)
	write(t, filepath.Join(dir, "other", "sub", "a.yml"), "a: 1\n")
	os.Symlink("other", filepath.Join(dir, "app"))
	for _, p := range []string{"app", "app/sub"} {
		err := eachEntry("/", filepath.Join(dir, p), func(e os.DirEntry) bool {
			t.Errorf("%s gave %s", p, e.Name())
			return true
		})
		if err == nil {
			t.Errorf("%s was opened", p)
		}
	}
}

// Between looking at a path and opening it, a container swaps it for a link.
func TestTheFileReadIsTheOneChecked(t *testing.T) {
	dir := realTemp(t)
	compose := write(t, filepath.Join(dir, "app", "compose.yml"), "port: 80\n")
	conf := write(t, filepath.Join(dir, "app", "data", "sub", "a.yml"), "port: 80\n")
	out := write(t, filepath.Join(dir, "other", "a.yml"), "hunter22\n")
	a := lookAgent()
	a.Cfg.Compose.Roots = []string{filepath.Join(dir, "app")}
	app, err := a.appFiles(context.Background(), agentproto.LookFilesArgs{Container: "app", Compose: []string{compose}, Mounts: []string{filepath.Join(dir, "app", "data")}})
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(compose)
	os.Symlink(out, compose)
	os.Rename(filepath.Dir(conf), filepath.Join(dir, "gone"))
	os.Symlink(filepath.Dir(out), filepath.Dir(conf))
	for _, p := range []string{compose, conf} {
		if f, err := app.read(p); err == nil {
			t.Errorf("%s was read: %q", p, f.Content)
		}
	}
	for _, f := range app.list(context.Background()).Files {
		t.Errorf("%s is listed", f.Path)
	}
}

func TestFoldersOfKeysAreVetoedWhole(t *testing.T) {
	dir := realTemp(t)
	a := lookAgent()
	for _, name := range []string{".ssh", "secrets", "private", "certs"} {
		p := write(t, filepath.Join(dir, name, "sub", "a.yml"), "a: 1\n")
		for _, m := range []string{filepath.Join(dir, name), filepath.Join(dir, name, "sub"), p} {
			a.Docker = dockerStub(t, inspected("", "", m), nil)
			if why := refusesFile(t, a, p); !strings.Contains(why, name) {
				t.Errorf("mount %s: %s", m, why)
			}
		}
	}
}

// Opening a FIFO or a device already does something to it.
func TestOnlyRegularFilesAreOpened(t *testing.T) {
	dir := realTemp(t)
	p := filepath.Join(dir, "app", "pipe.yml")
	write(t, filepath.Join(dir, "app", "a.yml"), "a: 1\n")
	if err := unix.Mkfifo(p, 0o644); err != nil {
		t.Fatal(err)
	}
	in, err := unix.InotifyInit1(unix.IN_NONBLOCK)
	if err != nil {
		t.Skip(err)
	}
	defer unix.Close(in)
	unix.InotifyAddWatch(in, p, unix.IN_OPEN)
	a := lookAgent()
	a.Docker = dockerStub(t, inspected("", "", filepath.Join(dir, "app")), nil)
	if why := refusesFile(t, a, p); !strings.Contains(why, "not a regular file") {
		t.Error(why)
	}
	if n, _ := unix.Read(in, make([]byte, 4096)); n > 0 {
		t.Error("the FIFO was opened")
	}
}

// A folder with a million files must not be held in memory to look at the first ones.
func TestLargeFoldersAreReadInParts(t *testing.T) {
	dir := realTemp(t)
	for i := range 30_000 {
		if err := os.Link(write(t, filepath.Join(dir, "first"), ""), filepath.Join(dir, fmt.Sprintf("%0100d", i))); err != nil {
			t.Fatal(err)
		}
	}
	a := lookAgent()
	a.look.Proc = procTree(t, map[string]string{"1/mountinfo": "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n"}, nil)
	a.look.sys.statfs = func(string, *unix.Statfs_t) error { return nil }
	a.look.sys.budget = 10
	a.Docker = dockerStub(t, inspected("", "", dir), nil)
	for name, args := range map[string]any{"look.usage": agentproto.LookUsageArgs{Path: dir}, "look.files": agentproto.LookFilesArgs{Container: "app"}} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		var out struct{ Truncated bool }
		if err := ask(t, a, name, args, &out); err != nil || !out.Truncated {
			t.Errorf("%s: %v %+v", name, err, out)
		}
		runtime.ReadMemStats(&after)
		// Both read folders with eachEntry. Under -race regular expressions allocate
		// on every match, and look.files has one for each name: only the other tells.
		if n := after.TotalAlloc - before.TotalAlloc; name == "look.usage" && n > 2<<20 {
			t.Errorf("%s took %d KiB", name, n>>10)
		}
	}
}

func TestAFolderTheUnitClosesIsSaid(t *testing.T) {
	a := lookAgent()
	a.look.Proc = procTree(t, map[string]string{"1/root/home/sam/app/compose.yml": "a: 1\n", "1/mountinfo": "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n"}, nil)
	a.Docker = dockerStub(t, inspected("/home/sam/app", "/home/sam/app/compose.yml", "/home/sam/app/data"), nil)
	if why := refusesFile(t, a, "/home/sam/app/compose.yml"); !strings.Contains(why, "ProtectHome") {
		t.Error(why)
	}
}
