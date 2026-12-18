package agent

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// snapFixture: a project «nc» with an app and a db; the db and a config file
// are in the root, the media outside it. Root runs the scripts with sh here.
func snapFixture(t *testing.T) (*Compose, string, *[]string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "appdata")
	db := filepath.Join(root, "nc", "db")
	os.MkdirAll(filepath.Join(db, "base"), 0o755)
	os.MkdirAll(filepath.Join(base, "media"), 0o755)
	os.WriteFile(filepath.Join(db, "base", "1"), []byte("v1"), 0o600)
	os.WriteFile(filepath.Join(root, "nc", "config.php"), []byte("<?php v1"), 0o644)
	mounts := fmt.Sprintf(`[{"Type":"bind","Source":%q},{"Type":"bind","Source":%q},{"Type":"bind","Source":%q},{"Type":"bind","Source":"/var/run/docker.sock"}]`,
		db, filepath.Join(db, "base"), filepath.Join(base, "media"))
	appMounts := fmt.Sprintf(`[{"Type":"bind","Source":%q},{"Type":"bind","Source":%q}]`, filepath.Join(root, "nc", "config.php"), root)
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
			var stderr bytes.Buffer
			cmd := exec.Command(r.Argv[0], r.Argv[1:]...)
			cmd.Stderr = &stderr
			err := cmd.Run()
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
	if _, err := c.Snapshot(ctx, agentproto.ComposeSnapshotArgs{ID: "run-2", Project: "nc"}); err == nil || !strings.Contains(err.Error(), "copy failed") {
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
	got := c.dataPaths([]projContainer{{ID: "a", Mounts: []mount{{"volume", "/var/lib/docker/volumes/kk_meili/_data"}, {"volume", "/var/lib/docker/volumes/../../etc"},
		{"bind", "/opt/appdata-x/a"}, {"bind", "/opt/appdata/kk/data"}, {"bind", "/opt/appdata/kk/data-old"}}}})
	if strings.Join(got, ",") != "/opt/appdata/kk/data,/opt/appdata/kk/data-old,/var/lib/docker/volumes/kk_meili/_data" {
		t.Errorf("paths %v", got)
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
