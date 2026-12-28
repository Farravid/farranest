package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// snapFixture: a project «nc» with an app and a db; the db and a config file
// are in the root, the media outside it. Root runs AppData in the test itself.
func snapFixture(t *testing.T) (*Compose, string, *[]string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "appdata")
	db := filepath.Join(root, "nc", "db")
	os.MkdirAll(filepath.Join(db, "base"), 0o755)
	os.MkdirAll(filepath.Join(base, "media"), 0o755)
	os.WriteFile(filepath.Join(db, "base", "1"), []byte("v1"), 0o600)
	os.WriteFile(filepath.Join(root, "nc", "config.php"), []byte("<?php v1"), 0o644)
	mounts := fmt.Sprintf(`[{"Type":"bind","Source":%q,"RW":true},{"Type":"bind","Source":%q,"RW":true},{"Type":"bind","Source":%q,"RW":true},{"Type":"bind","Source":"/dev/null","RW":true}]`,
		db, filepath.Join(db, "base"), filepath.Join(base, "media"))
	appMounts := fmt.Sprintf(`[{"Type":"bind","Source":%q,"RW":true},{"Type":"bind","Source":%q,"RW":true}]`, filepath.Join(root, "nc", "config.php"), root)
	var docker []string
	c := &Compose{Roots: []string{root}, StateDir: filepath.Join(base, "state"), Docker: "docker",
		Free: func(string) (int64, error) { return 100 << 30, nil },
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			docker = append(docker, strings.Join(args, " "))
			switch args[0] {
			case "ps":
				return []byte("aaa running app nc-app-1 db:service_started:false\nbbb running db nc-db-1\nccc exited cron nc-cron-1\n"), nil
			case "inspect":
				return []byte("aaa bridge " + appMounts + "\nbbb bridge " + mounts + "\nccc bridge []\n"), nil
			}
			return nil, nil
		},
		Root: func(_ context.Context, r resticRun) (bool, error) {
			var stdout, stderr bytes.Buffer
			var err error
			if r.Argv[1] == "app-data" {
				if err = AppData(r.Argv[2:], &stdout); err != nil {
					fmt.Fprintln(&stderr, err)
				}
			} else {
				cmd := exec.Command(r.Argv[0], r.Argv[1:]...)
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				err = cmd.Run()
			}
			os.WriteFile(r.Out, stdout.Bytes(), 0o644)
			os.WriteFile(r.Err, stderr.Bytes(), 0o644)
			return err == nil, nil
		}}
	return c, root, &docker
}

func TestSnapshotCopiesAndRestores(t *testing.T) {
	c, root, docker := snapFixture(t)
	ctx := context.Background()
	s, err := c.Snapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-7", Project: "nc", MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(root, "nc", "config.php"), filepath.Join(root, "nc", "db")}
	if strings.Join(s.Paths, ",") != strings.Join(want, ",") || s.Bytes != int64(len("v1")+len("<?php v1")) {
		t.Fatalf("copied %+v", s)
	}
	if left := []string{root, filepath.Join(filepath.Dir(root), "media")}; !slices.Equal(s.LeftOut, left) || s.Dir != filepath.Join(c.snapDir(), "run-7") {
		t.Errorf("left out %v, want %v; in %s", s.LeftOut, left, s.Dir)
	}
	if _, err := os.Stat(s.Dir); err != nil {
		t.Error(err)
	}
	if got := strings.Join(*docker, "|"); !strings.Contains(got, "stop -t 120 aaa bbb|") || !strings.HasSuffix(got, "|start aaa bbb") {
		t.Errorf("only what ran is stopped and started again: %s", got)
	}

	// The new version migrates the data and adds a file.
	os.WriteFile(filepath.Join(root, "nc", "db", "base", "1"), []byte("v2"), 0o600)
	os.WriteFile(filepath.Join(root, "nc", "db", "base", "2"), []byte("new"), 0o600)
	*docker = nil
	if err := c.RestoreSnapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-7", Project: "nc", Service: "app"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "nc", "db", "base", "1")); string(b) != "v1" {
		t.Errorf("data after restore: %q", b)
	}
	if _, err := os.Stat(filepath.Join(root, "nc", "db", "base", "2")); err == nil {
		t.Error("what the new version wrote must go")
	}
	if got := (*docker)[len(*docker)-1]; got != "start bbb" {
		t.Errorf("the updated service stays down for compose up: %s", got)
	}

	if err := c.RestoreSnapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-7", Project: "other"}); err == nil {
		t.Error("a copy is only restored onto its own project")
	}
	if err := c.ForgetSnapshot(ctx, "run-7"); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(c.snapDir()); len(ents) != 0 {
		t.Errorf("left %v", ents)
	}
}

func TestSnapshotLimitsAndFailures(t *testing.T) {
	c, root, docker := snapFixture(t)
	ctx := context.Background()
	if _, err := c.Snapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc", MaxBytes: 4}); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("over the limit: %v", err)
	}
	c.Free = func(string) (int64, error) { return 1 << 30, nil }
	if _, err := c.Snapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"}); err == nil || !strings.Contains(err.Error(), "enough room") {
		t.Errorf("without space: %v", err)
	}
	if len(*docker) != 4 { // ps and inspect, twice: nothing stopped
		t.Errorf("docker %v", *docker)
	}

	if os.Geteuid() == 0 {
		t.Skip("root reads a file with mode 0: the failed copy can't be provoked (the image build runs as root)")
	}
	c.Free = func(string) (int64, error) { return 100 << 30, nil }
	os.Chmod(filepath.Join(root, "nc", "db", "base"), 0)
	defer os.Chmod(filepath.Join(root, "nc", "db", "base"), 0o755)
	*docker = nil
	if _, err := c.Snapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-2", Project: "nc"}); err == nil || !strings.Contains(err.Error(), "copy failed") || !strings.Contains(err.Error(), filepath.Join(root, "nc", "db", "base")) {
		t.Fatalf("a failed copy: %v", err)
	}
	if last := (*docker)[len(*docker)-1]; last != "start aaa bbb" {
		t.Errorf("the app runs again after a failed copy: %v", *docker)
	}
	if ents, _ := os.ReadDir(c.snapDir()); len(ents) != 0 {
		t.Errorf("a failed copy is dropped: %v", ents)
	}

	off := &Compose{Roots: []string{root}, StateDir: t.TempDir()}
	if _, err := off.Snapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-3", Project: "nc"}); err != errSnapshotOff {
		t.Errorf("without tasks.enabled: %v", err)
	}
	if _, err := c.Snapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "../x", Project: "nc"}); err == nil {
		t.Error("id not valid")
	}
}

// A data folder that is a link is refused with the containers still running,
// and an error says the whole path.
func TestSnapshotRefusesALinkBeforeStopping(t *testing.T) {
	c, root, docker := snapFixture(t)
	db := filepath.Join(root, "nc", "db")
	elsewhere := filepath.Join(filepath.Dir(root), "media")
	os.RemoveAll(db)
	if err := os.Symlink(elsewhere, db); err != nil {
		t.Fatal(err)
	}
	_, err := c.Snapshot(context.Background(), agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"})
	if err == nil || !strings.Contains(err.Error(), db+" is a link to "+elsewhere) {
		t.Fatalf("copied a link: %v", err)
	}
	if got := strings.Join(*docker, "|"); strings.Contains(got, "stop") {
		t.Errorf("stopped the app for nothing: %s", got)
	}
	if ents, _ := os.ReadDir(c.snapDir()); len(ents) != 0 {
		t.Errorf("left %v", ents)
	}
}

func TestSnapshotPrune(t *testing.T) {
	c, _, _ := snapFixture(t)
	ctx := context.Background()
	if _, err := c.Snapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"}); err != nil {
		t.Fatal(err)
	}
	c.PruneSnapshots(ctx, time.Now())
	if _, err := os.Stat(filepath.Join(c.snapDir(), "run-1")); err != nil {
		t.Fatal("a fresh copy stays")
	}
	c.PruneSnapshots(ctx, time.Now().Add(keepCopies+time.Hour))
	if ents, _ := os.ReadDir(c.snapDir()); len(ents) != 0 {
		t.Errorf("an old copy goes: %v", ents)
	}
}

func TestDataPathsVolumes(t *testing.T) {
	c := &Compose{Roots: []string{"/opt/appdata"}}
	got, _ := c.dataPaths([]projContainer{{ID: "a", Mounts: []mount{{Type: "volume", Source: "/var/lib/docker/volumes/kk_meili/_data", RW: true}, {Type: "volume", Source: "/var/lib/docker/volumes/../../etc", RW: true},
		{Type: "bind", Source: "/opt/appdata-x/a"}, {Type: "bind", Source: "/opt/appdata/kk/data", RW: true}, {Type: "bind", Source: "/opt/appdata/kk/data-old", RW: true}}}})
	if strings.Join(got, ",") != "/opt/appdata/kk/data,/opt/appdata/kk/data-old,/var/lib/docker/volumes/kk_meili/_data" {
		t.Errorf("paths %v", got)
	}
}

// The database's data are on another disk and only its conf.d is in the roots.
func TestSnapshotSaysWhatItLeavesOut(t *testing.T) {
	c, root, _ := snapFixture(t)
	data := filepath.Join(t.TempDir(), "pg") // not there yet: it counts
	conf := filepath.Join(root, "nc", "conf.d")
	os.MkdirAll(conf, 0o755)
	run := c.Run
	mounts := ""
	c.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if args[0] == "inspect" {
			return []byte("aaa bridge []\nbbb bridge " + mounts + "\nccc bridge []\n"), nil
		}
		return run(ctx, name, args...)
	}
	const other = `{"Type":"bind","Source":"/etc/localtime","RW":false},{"Type":"tmpfs","Destination":"/run","RW":true},{"Type":"volume","Source":"","Destination":"/nfs","RW":true}`
	for id, in := range map[string]string{
		"run-1": fmt.Sprintf(`[{"Type":"bind","Source":%q,"RW":true},{"Type":"bind","Source":%q,"RW":true},%s]`, conf, data, other),
		"run-2": fmt.Sprintf(`[{"Type":"bind","Source":%q,"RW":true},%s]`, data, other),
	} {
		mounts = in
		s, err := c.Snapshot(context.Background(), agentproto.ComposeSnapshotArgs{ID: id, Project: "nc", Service: "db", MaxBytes: 1 << 20})
		if err != nil || !slices.Equal(s.LeftOut, []string{"/nfs", data}) || (id == "run-2") != (len(s.Paths) == 0) {
			t.Errorf("%s: %+v %v", id, s, err)
		}
	}
	mounts = "[]"
	if s, err := c.Snapshot(context.Background(), agentproto.ComposeSnapshotArgs{ID: "run-3", Project: "nc", Service: "db"}); err != nil || s.LeftOut == nil {
		t.Errorf("a hub takes nil for an older agent: %+v %v", s, err)
	}
}

// A copy for prowlarr once stopped gluetun with the
// rest, and what shares gluetun's network came back before it and died.
func TestScopeLeavesTheNetworkRunning(t *testing.T) {
	cs := []projContainer{
		{ID: "p1", Service: "prowlarr", Name: "prowlarr", Deps: []string{"gluetun"}, Net: "container:g1"},
		{ID: "q1", Service: "qbittorrent", Name: "qbittorrent", Net: "container:gluetun"},
		{ID: "j1", Service: "jellyfin", Name: "jellyfin", Net: "media_default"},
		{ID: "g1abc", Service: "gluetun", Name: "gluetun", Net: "media_default"},
	}
	ids := func(xs []projContainer) string {
		var s []string
		for _, x := range xs {
			s = append(s, x.ID)
		}
		return strings.Join(s, " ")
	}
	for service, want := range map[string]string{
		"prowlarr": "p1",             // gluetun keeps running
		"jellyfin": "j1",             // nothing else of the project stops
		"gluetun":  "g1abc p1 q1",    // its users go down with it and start after it
		"":         "g1abc p1 q1 j1", // the whole project, gluetun first
	} {
		if got := ids(scope(cs, service)); got != want {
			t.Errorf("%q: %s, want %s", service, got, want)
		}
	}
}

func TestSnapshotTriesTheStartAgain(t *testing.T) {
	c, _, docker := snapFixture(t)
	startRetry = 0
	run, starts := c.Run, 0
	c.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if args[0] == "start" {
			if starts++; starts == 1 {
				run(ctx, name, args...)
				return []byte("cannot join network of a non running container"), fmt.Errorf("exit status 1")
			}
		}
		return run(ctx, name, args...)
	}
	if _, err := c.Snapshot(context.Background(), agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc", Service: "app"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(*docker, "|"); !strings.Contains(got, "stop -t 120 aaa bbb|") || !strings.HasSuffix(got, "|start aaa bbb|start aaa bbb") {
		t.Errorf("docker %s", got)
	}
}

// swapForLink moves dir away and leaves a link to another folder in its place,
// as a container that can write in the parent would.
func swapForLink(t *testing.T, dir, target string) {
	t.Helper()
	if err := os.Rename(dir, dir+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, dir); err != nil {
		t.Fatal(err)
	}
}

// S26: root must not delete or write through a folder that became a link after
// the copy, whether it leads out of the roots or to another app inside them.
func TestSnapshotRestoreRefusesSymlinkedParent(t *testing.T) {
	for _, old := range []bool{false, true} { // old: a copy made by an agent that didn't save the parents
		for _, inside := range []bool{false, true} {
			if old && inside {
				continue // an old copy only knows the roots
			}
			c, root, _ := snapFixture(t)
			ctx := context.Background()
			if _, err := c.Snapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"}); err != nil {
				t.Fatal(err)
			}
			if old {
				dropParents(t, c, "run-1")
			}
			victim := filepath.Join(filepath.Dir(root), "etc")
			if inside {
				victim = filepath.Join(root, "other")
			}
			os.MkdirAll(filepath.Join(victim, "db"), 0o755)
			os.WriteFile(filepath.Join(victim, "db", "keep"), []byte("x"), 0o600)
			swapForLink(t, filepath.Join(root, "nc"), victim)
			if err := c.RestoreSnapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"}); err == nil {
				t.Errorf("old=%v inside=%v: restored through a link", old, inside)
			}
			if _, err := os.Stat(filepath.Join(victim, "db", "keep")); err != nil {
				t.Errorf("old=%v inside=%v: the other folder lost its data: %v", old, inside, err)
			}
			if _, err := os.Stat(filepath.Join(victim, "config.php")); err == nil {
				t.Errorf("old=%v inside=%v: wrote in the other folder", old, inside)
			}
		}
	}
}

// dropParents rewrites the manifest the way agents before the parents did.
func dropParents(t *testing.T, c *Compose, id string) {
	t.Helper()
	f := filepath.Join(c.snapDir(), id+".json")
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["parents"] == nil {
		t.Fatal("the manifest has no parents")
	}
	delete(m, "parents")
	delete(m, "mounts")
	b, _ = json.Marshal(m)
	os.WriteFile(f, b, 0o600)
}

// The manifest remembers the disk each path was on.
func TestSnapshotOfAnotherDiskIsNotPutBack(t *testing.T) {
	c, root, _ := snapFixture(t)
	ctx := context.Background()
	if _, err := c.Snapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"}); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(c.snapDir(), "run-1.json")
	var m snapManifest
	b, _ := os.ReadFile(f)
	if err := json.Unmarshal(b, &m); err != nil || len(m.Mounts) == 0 || len(m.Mounts) != len(m.Paths) {
		t.Fatalf("mounts %q %v", m.Mounts, err)
	}
	m.Mounts[0] = "/mnt/other"
	if err := c.saveManifest("run-1", m); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, "nc", "db", "base", "1")
	os.WriteFile(data, []byte("v2"), 0o600)
	err := c.RestoreSnapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"})
	if err == nil || !strings.Contains(err.Error(), "was on the disk mounted at /mnt/other") {
		t.Errorf("restored: %v", err)
	}
	if b, _ := os.ReadFile(data); string(b) != "v2" {
		t.Errorf("the data was touched: %q", b)
	}
}

// A copy left by an agent from before the parents were saved still goes back.
func TestSnapshotRestoresOldManifest(t *testing.T) {
	c, root, _ := snapFixture(t)
	ctx := context.Background()
	if _, err := c.Snapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"}); err != nil {
		t.Fatal(err)
	}
	dropParents(t, c, "run-1")
	data := filepath.Join(root, "nc", "db", "base", "1")
	os.WriteFile(data, []byte("v2"), 0o600)
	if err := c.RestoreSnapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(data); string(b) != "v1" {
		t.Errorf("data after restore: %q", b)
	}
	args, err := c.restoreArgs(snapManifest{Paths: []string{"/var/lib/docker/volumes/nc_db/_data"}})
	if err != nil || strings.Join(args, ",") != ",/var/lib/docker/volumes/nc_db/_data," {
		t.Errorf("a volume of an old copy: %q %v", args, err)
	}
}

// An app's folder that the owner links to another disk was copied through the
// link and must go back through it.
func TestSnapshotRestoresThroughTheOwnersLink(t *testing.T) {
	c, root, _ := snapFixture(t)
	ctx := context.Background()
	disk := filepath.Join(filepath.Dir(root), "disk")
	if err := os.Rename(filepath.Join(root, "nc"), disk); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(disk, filepath.Join(root, "nc")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Snapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(disk, "db", "base", "1"), []byte("v2"), 0o600)
	if err := c.RestoreSnapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(disk, "db", "base", "1")); string(b) != "v1" {
		t.Errorf("data after restore: %q", b)
	}
}

// The copy and the start both fail: a person needs both reasons.
func TestSnapshotTellsBothErrors(t *testing.T) {
	c, _, _ := snapFixture(t)
	startRetry = 0
	run, root := c.Run, c.Root
	c.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if args[0] == "start" {
			return []byte("port is already allocated"), fmt.Errorf("exit status 1")
		}
		return run(ctx, name, args...)
	}
	_, err := c.Snapshot(context.Background(), agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"})
	if err == nil || !strings.Contains(err.Error(), agentproto.NotStartedAgain) {
		t.Errorf("a good copy with the app down: %v", err)
	}
	c.Root = func(ctx context.Context, r resticRun) (bool, error) {
		if r.Kind == "copy" {
			return false, fmt.Errorf("disk full")
		}
		return root(ctx, r)
	}
	_, err = c.Snapshot(context.Background(), agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"})
	if err == nil || !strings.Contains(err.Error(), "disk full") || !strings.Contains(err.Error(), agentproto.NotStartedAgain) || !strings.Contains(err.Error(), "port is already allocated") {
		t.Errorf("both errors: %v", err)
	}
	if ents, _ := os.ReadDir(c.snapDir()); len(ents) != 0 {
		t.Errorf("left %v", ents)
	}
}

// The agent dies in the middle of a copy: the next one starts what it stopped
// and drops the half copy.
func TestSnapshotCutShortStartsTheAppAgain(t *testing.T) {
	c, _, docker := snapFixture(t)
	startRetry = 0
	root := c.Root
	c.Root = func(ctx context.Context, r resticRun) (bool, error) {
		if r.Kind == "copy" {
			root(ctx, r)
			panic("killed")
		}
		return root(ctx, r)
	}
	func() {
		defer func() { recover() }()
		c.Snapshot(context.Background(), agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"})
	}()
	if got := strings.Join(*docker, "|"); !strings.Contains(got, "stop -t 120 aaa bbb") || strings.Contains(got, "|start") {
		t.Fatalf("docker %s", got)
	}
	*docker = nil
	c.Root = root
	c.StartStopped(context.Background(), slog.New(slog.DiscardHandler))
	if got := strings.Join(*docker, "|"); got != "start aaa bbb" {
		t.Errorf("docker %s", got)
	}
	if ents, _ := os.ReadDir(c.snapDir()); len(ents) != 0 {
		t.Errorf("left %v", ents)
	}
	c.StartStopped(context.Background(), slog.New(slog.DiscardHandler))
	if len(*docker) != 1 {
		t.Errorf("started twice: %v", *docker)
	}
}

// After a power cut Docker takes minutes to answer: what a cut copy stopped
// stays written down, and starts when it does.
func TestStartStoppedWaitsForDocker(t *testing.T) {
	c, _, docker := snapFixture(t)
	startRetry, stoppedRetry = 0, time.Millisecond
	os.MkdirAll(c.snapDir(), 0o700)
	os.WriteFile(filepath.Join(c.snapDir(), "run-1"+stoppedExt), []byte(`["aaa","bbb"]`), 0o600)
	run, calls := c.Run, 0
	c.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if calls++; calls < 30 {
			return []byte("Cannot connect to the Docker daemon"), fmt.Errorf("exit status 1")
		}
		return run(ctx, name, args...)
	}
	c.StartStopped(context.Background(), slog.New(slog.DiscardHandler))
	if got := strings.Join(*docker, "|"); !strings.HasSuffix(got, "start aaa bbb") {
		t.Errorf("docker %q", got)
	}
	if ents, _ := os.ReadDir(c.snapDir()); len(ents) != 0 {
		t.Errorf("left %v", ents)
	}
}

// An agent that runs for months drops the old copies too, not only when it
// starts or makes another one.
func TestPruneLoopDropsOldCopies(t *testing.T) {
	c, _, _ := snapFixture(t)
	if _, err := c.Snapshot(context.Background(), agentproto.ComposeSnapshotArgs{ID: "run-1", Project: "nc"}); err != nil {
		t.Fatal(err)
	}
	a := onceAgent(&Config{StateDir: c.StateDir})
	a.Compose = c
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.pruneLoop(ctx, 5*time.Millisecond); close(done) }()
	defer func() { cancel(); <-done }()
	time.Sleep(20 * time.Millisecond) // the first pass finds it fresh
	old := time.Now().Add(-keepCopies - time.Hour)
	os.Chtimes(filepath.Join(c.snapDir(), "run-1.json"), old, old)
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(c.snapDir(), "run-1.json")); err != nil {
			return
		}
	}
	t.Error("the old copy is still there")
}
