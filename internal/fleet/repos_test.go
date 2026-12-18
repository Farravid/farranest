package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// resticPeer answers restic.* like an agent with one repository.
type resticPeer struct {
	mu    sync.Mutex
	calls []agentproto.ResticArgs
	names []string
}

func (p *resticPeer) Call(ctx context.Context, name string, args any) (json.RawMessage, error) {
	p.mu.Lock()
	p.calls = append(p.calls, args.(agentproto.ResticArgs))
	p.names = append(p.names, name)
	p.mu.Unlock()
	switch name {
	case "restic.snapshots":
		return json.Marshal([]agentproto.ResticSnapshot{
			{ID: "aaaa1111", ShortID: "aaaa1111", Time: 1000, Hostname: "pve", Paths: []string{"/etc"}},
			{ID: "bbbb2222", ShortID: "bbbb2222", Time: 2000, Hostname: "pve", Paths: []string{"/etc"}},
		})
	case "restic.stats":
		return json.Marshal(agentproto.ResticRepoStats{TotalSize: 42 << 20, TotalUncompressedSize: 80 << 20, CompressionRatio: 1.9, Snapshots: 2})
	case "restic.check":
		return json.Marshal(agentproto.ResticCheck{OK: true, Unlocked: true, Output: "no errors were found"})
	case "restic.restore":
		return json.Marshal(agentproto.ResticRestore{Target: "/var/lib/farranest/restores/x", Files: 1, Bytes: 9})
	case "restic.ls":
		return json.Marshal([]agentproto.ResticNode{{Name: "hostname", Type: "file", Path: "/etc/hostname", Size: 9}})
	}
	return nil, errors.New("unknown_command")
}

func (p *resticPeer) Stream(ctx context.Context, name string, args any, fn func(agentproto.LogLine)) error {
	return nil
}

func TestValidateRepo(t *testing.T) {
	ok := RepoInput{Name: "Host settings (cloud)", URL: "rclone:cloud:backups/host", PasswordFile: "/root/.restic/pass", Options: []string{"rclone.connections=2"}, Lock: "/run/lock/restic-cloud.lock"}
	if err := validateRepo(ok); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*RepoInput){
		"sftp":        func(r *RepoInput) { r.URL = "sftp:backup@192.168.1.2:/repo" },
		"local":       func(r *RepoInput) { r.URL = "/var/lib/backup/repo" },
		"bad url":     func(r *RepoInput) { r.URL = "s3:bucket; rm -rf /" },
		"dotdot":      func(r *RepoInput) { r.URL = "/srv/../etc" },
		"relative pw": func(r *RepoInput) { r.PasswordFile = "pass" },
		"bad option":  func(r *RepoInput) { r.Options = []string{"sftp.command=sh"} },
		"mini ssh": func(r *RepoInput) {
			r.Options = []string{"sftp.command=ssh -i /root/.ssh/restic_ed25519 -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=/root/.ssh/known_hosts_restic -o StrictHostKeyChecking=yes backup@192.168.1.2 -s sftp"}
		},
		"bad lock": func(r *RepoInput) { r.Lock = "/etc/passwd" },
	} {
		r := ok
		edit(&r)
		err := validateRepo(r)
		want := name == "sftp" || name == "local" || name == "mini ssh"
		if (err == nil) != want {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestReposReadCheckRestore(t *testing.T) {
	f, c := newFleet(t)
	ctx := context.Background()
	id, _ := f.PutDemoMachine(ctx, DemoMachine{Name: "pve", OS: "linux", Power: "always", Approval: "approved", Fingerprint: "re", LastSeen: c.now()})
	p := &resticPeer{}
	f.AttachPeer(ctx, id, p)
	r, err := f.CreateRepo(ctx, RepoInput{MachineID: id, Name: "Config del host (nube)", URL: "rclone:remote:backups/host-repo",
		PasswordFile: "/root/.restic/pass", Lock: "/run/lock/restic-cloud.lock"}, "sam")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.CreateRepo(ctx, RepoInput{MachineID: id, Name: "again", URL: r.URL, PasswordFile: "/root/.restic/pass"}, "sam"); !errors.Is(err, ErrTaskExists) {
		t.Fatalf("same repository twice: %v", err)
	}
	// Creating it starts the first read in the background.
	for i := 0; i < 150; i++ {
		if r, _ = f.Repo(ctx, r.ID); r.ReadAt != nil && r.Stats != nil && !r.Refreshing {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if r.Snapshots != 2 || r.LastSnap == nil || r.LastSnap.ID != "bbbb2222" || r.Stats == nil || r.Stats.TotalSize != 42<<20 || r.ReadAt == nil {
		t.Fatalf("read: %+v", r)
	}
	if got := p.calls[0].Repo; got.Lock != "/run/lock/restic-cloud.lock" || got.PasswordFile != "/root/.restic/pass" {
		t.Fatalf("the agent gets how to open it: %+v", got)
	}

	if _, err := f.RepoLs(ctx, r.ID, "no-es-hex", "/"); err == nil {
		t.Fatal("bad snapshot id accepted")
	}
	if n, err := f.RepoLs(ctx, r.ID, "bbbb2222", "/etc"); err != nil || len(n) != 1 {
		t.Fatalf("ls: %v %v", n, err)
	}

	if _, err := f.StartRepoOp(ctx, r.ID, "restore", agentproto.ResticArgs{Snapshot: "bbbb2222", Include: []string{"../etc"}}, "sam"); err == nil {
		t.Fatal("relative include accepted")
	}
	if _, err := f.StartRepoOp(ctx, r.ID, "restore", agentproto.ResticArgs{Snapshot: "bbbb2222", Include: []string{"/etc/hostname"}}, "sam"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.StartRepoOp(ctx, r.ID, "check", agentproto.ResticArgs{Unlock: true}, "sam"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r, _ = f.Repo(ctx, r.ID)
		if r.Check != nil && r.Check.State == "done" && len(r.Restores) == 1 && r.Restores[0].State == "done" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if r.Check == nil || r.Check.State != "done" || !r.Check.Check.Unlocked || len(r.Restores) != 1 || r.Restores[0].Restore.Target != "/var/lib/farranest/restores/x" {
		t.Fatalf("ops: %+v %+v", r.Check, r.Restores)
	}
	if r.Restores[0].Args == nil || r.Restores[0].Args.Repo.PasswordFile != "" {
		t.Fatalf("what was restored is kept, without how to open the repository: %+v", r.Restores[0].Args)
	}
	if err := f.DeleteRepo(ctx, r.ID, "sam"); err != nil {
		t.Fatal(err)
	}
	if l, _ := f.Repos(ctx); len(l) != 0 {
		t.Fatalf("deleted: %+v", l)
	}
}
