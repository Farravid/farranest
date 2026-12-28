package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// The fixtures are a host's files: the journal of backup-photos from a failed
// run (DNS timed out) to a good one, and the PVE and PBS task logs.

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestClassifyJob(t *testing.T) {
	cfg := &Config{}
	for _, c := range []struct{ svc, desc, kind, tool string }{
		{"backup-photos.service", "Restic backup of the photo library", "backup", "restic"},
		{"snapshot-atlas.service", "Daily snapshot of atlas", "backup", "snapshot"},
		{"host-settings-backup.service", "Host settings to the backup server", "backup", "script"},
		// The name says update even though the description says snapshot.
		{"upgrade-vm@201.service", "Update VM 201 with snapshot and rollback", "update", "script"},
		{"upgrade-nas.service", "Upgrade the NAS", "update", "script"},
		{"apt-daily-upgrade.service", "Daily apt upgrade and clean activities", "update", "apt"},
		{"apt-daily.service", "Daily apt download activities", "", ""},
		{"snapper-cleanup.service", "Daily Cleanup of Snapper Snapshots", "", ""},
		{"dpkg-db-backup.service", "Daily dpkg database backup service", "", ""},
		{"proxmox-backup-daily-update.service", "Daily Proxmox Backup Server update and maintenance activities", "", ""},
		{"pve-daily-update.service", "Daily PVE download activities", "", ""},
		{"e2scrub_all.service", "Online ext4 Metadata Check for All Filesystems", "", ""},
		{"kuma-push.service", "Pushes status to Uptime Kuma", "", ""},
		{"nightly.service", "Backup of the photos to the NAS", "backup", "script"},
		// A bare "copy" is any copy: these two of atlas are not backups.
		{"beets-import.service", "Imports new albums into the music library", "", ""},
		{"feeds-refresh.service", "Refreshes the news feeds", "", ""},
	} {
		kind := classifyJob(cfg, c.svc, c.desc)
		if kind != c.kind {
			t.Errorf("%s: kind %q, want %q", c.svc, kind, c.kind)
		}
		if kind != "" && guessTool(kind, c.svc, c.desc) != c.tool {
			t.Errorf("%s: tool %q, want %q", c.svc, guessTool(kind, c.svc, c.desc), c.tool)
		}
	}
	cfg.Jobs.Ignore = []string{"backup-*"}
	cfg.Jobs.Backup = []string{"kuma-push.service"}
	if classifyJob(cfg, "backup-photos.service", "backup") != "" || classifyJob(cfg, "kuma-push.service", "") != "backup" {
		t.Error("agent.yml does not take precedence over the words")
	}
}

func TestJournalRunsFromRealJournal(t *testing.T) {
	u := &unitJournal{inv: map[string]*invocation{}}
	u.read(bytes.NewReader(readFixture(t, "jobs/journal-backup-photos.json")))
	runs := u.runs(timerInfo{ActiveState: "inactive"})
	if len(runs) != 3 {
		t.Fatalf("%d runs, want 3: %+v", len(runs), runs)
	}
	f := runs[0]
	if f.Result != "failed" || !strings.HasPrefix(f.Message, "exit-code: ") || !strings.Contains(f.Message, "failed: rclone:cloud") {
		t.Errorf("the Nov 29 run should fail with its last line: %+v", f)
	}
	if d := time.Duration(f.End-f.Start) * time.Millisecond; d < time.Minute || d > 3*time.Minute {
		t.Errorf("failure duration %v, the journal says ~2 min", d)
	}
	ok := runs[1]
	if ok.Result != "ok" || ok.Message != "" || ok.Restic == nil {
		t.Fatalf("the Nov 30 run succeeded: %+v", ok)
	}
	// Two repositories (cloud and local): snapshots and added bytes add up,
	// files and processed bytes are the same data twice.
	want := agentproto.ResticStats{Snapshots: 2, Files: 18420,
		ProcessedBytes: parseSize("96.512 GiB"),
		AddedBytes:     parseSize("112.420 MiB") + parseSize("112.418 MiB"),
		StoredBytes:    parseSize("98.815 MiB") + parseSize("99.902 MiB")}
	if *ok.Restic != want {
		t.Errorf("restic %+v, want %+v", *ok.Restic, want)
	}
	if runs[2].Result != "ok" || runs[2].Restic.Snapshots != 2 {
		t.Errorf("the Dec 1 run: %+v", runs[2])
	}
}

func TestJournalIncrementalReadMatchesFull(t *testing.T) {
	data := readFixture(t, "jobs/journal-backup-photos.json")
	full := &unitJournal{inv: map[string]*invocation{}}
	full.read(bytes.NewReader(data))
	lines := bytes.SplitAfter(data, []byte("\n"))
	for cut := 1; cut < len(lines); cut += 37 {
		part := &unitJournal{inv: map[string]*invocation{}}
		part.read(bytes.NewReader(bytes.Join(lines[:cut], nil)))
		part.read(bytes.NewReader(bytes.Join(lines[cut:], nil)))
		a, b := full.runs(timerInfo{}), part.runs(timerInfo{})
		if len(a) != len(b) {
			t.Fatalf("corte %d: %d frente a %d", cut, len(a), len(b))
		}
		for i := range a {
			if a[i].Result != b[i].Result || a[i].End != b[i].End || (a[i].Restic == nil) != (b[i].Restic == nil) || (a[i].Restic != nil && *a[i].Restic != *b[i].Restic) {
				t.Fatalf("cut %d, run %d: %+v vs %+v", cut, i, a[i], b[i])
			}
		}
	}
}

func TestJournalRunningAndUnfinished(t *testing.T) {
	data := []byte(`{"__REALTIME_TIMESTAMP":"1796093444786043","MESSAGE_ID":"7d4958e842da4a758f6c1cdc7b36dcc5","INVOCATION_ID":"aaa","_PID":"1","MESSAGE":"Starting x"}
{"__REALTIME_TIMESTAMP":"1796093445786043","_SYSTEMD_INVOCATION_ID":"aaa","_PID":"42","MESSAGE":"subiendo"}
{"__REALTIME_TIMESTAMP":"1796000000000000","MESSAGE_ID":"7d4958e842da4a758f6c1cdc7b36dcc5","INVOCATION_ID":"bbb","_PID":"1","MESSAGE":"Starting x"}
`)
	u := &unitJournal{inv: map[string]*invocation{}}
	u.read(bytes.NewReader(data))
	runs := u.runs(timerInfo{ActiveState: "activating", Invocation: "aaa"})
	if len(runs) != 2 || runs[1].Result != "running" || runs[1].End != 0 {
		t.Fatalf("the current one should be running: %+v", runs)
	}
	if runs[0].Result != "failed" || !strings.Contains(runs[0].Message, "It did not finish") {
		t.Errorf("a run with no end that is not the current one did not finish: %+v", runs[0])
	}
}

// A oneshot with RemainAfterExit=yes stays active once it has finished.
func TestJournalRemainAfterExit(t *testing.T) {
	entry := func(sec int, msg, id string) string {
		return fmt.Sprintf(`{"__REALTIME_TIMESTAMP":"%d000000","MESSAGE_ID":"%s","INVOCATION_ID":"%s","_PID":"1"}`+"\n", 1796000000+sec, msg, id)
	}
	runs := func(info timerInfo, entries ...string) []agentproto.JobRun {
		u := &unitJournal{inv: map[string]*invocation{}}
		u.read(strings.NewReader(strings.Join(entries, "")))
		return u.runs(info)
	}
	const end = int64(1796000130) * 1000
	failed := []string{entry(0, msgStarting, "aaa"), entry(5, msgUnitFailed, "aaa"), entry(5, msgJobFailed, "aaa")}
	done := append(failed, entry(100, msgStarting, "bbb"), entry(130, msgStarted, "bbb"))

	if r := runs(timerInfo{ActiveState: "active", Invocation: "bbb", Oneshot: true}, done...); len(r) != 2 || r[0].Result != "failed" || r[1].Result != "ok" || r[1].End != end {
		t.Errorf("finished and still active: %+v", r)
	}
	if r := runs(timerInfo{ActiveState: "inactive", Oneshot: true}, append(done, entry(9000, msgDeactivated, "bbb"))...); r[1].Result != "ok" || r[1].End != end {
		t.Errorf("stopped hours later, it still ended when it finished: %+v", r[1])
	}
	if r := runs(timerInfo{ActiveState: "activating", Invocation: "bbb", Oneshot: true}, done[:4]...); r[1].Result != "running" || r[1].End != 0 {
		t.Errorf("a oneshot at work: %+v", r[1])
	}
	if r := runs(timerInfo{ActiveState: "active", Invocation: "bbb"}, done...); r[1].Result != "running" || r[1].End != 0 {
		t.Errorf("a service that has started is running: %+v", r[1])
	}
	if r := runs(timerInfo{ActiveState: "failed", Invocation: "aaa", Oneshot: true}, failed...); len(r) != 1 || r[0].Result != "failed" {
		t.Errorf("a oneshot that failed: %+v", r)
	}
}

func TestResticJSONSummary(t *testing.T) {
	in := &invocation{}
	in.parseRestic(`{"message_type":"summary","files_new":0,"data_added":1048576,"data_added_packed":524288,"total_files_processed":10,"total_bytes_processed":4096,"snapshot_id":"abcd"}`)
	if !in.resticSeen || in.restic != (agentproto.ResticStats{Snapshots: 1, Files: 10, ProcessedBytes: 4096, AddedBytes: 1048576, StoredBytes: 524288}) {
		t.Errorf("%+v", in.restic)
	}
	if parseSize("512 B") != 512 || parseSize("1.5 KiB") != 1536 || parseSize("raro") != 0 {
		t.Error("parseSize")
	}
}

func TestParseUPID(t *testing.T) {
	pve, ok := parseUPID("UPID:atlas:00142AEA:06891E91:6B0A35A4:vzdump:201:root@pam:")
	if !ok || pve.typ != "vzdump" || pve.id != "201" || pve.pid != 0x142AEA || pve.start.Unix() != 0x6B0A35A4 {
		t.Errorf("PVE: %+v", pve)
	}
	pbs, ok := parseUPID(`UPID:atlas:000006DD:0000043F:00000041:6B0A4AB8:verificationjob:main\x2dstore\x3aweekly\x2dverify:root@pam:`)
	if !ok || pbs.typ != "verificationjob" || pbs.id != "main-store:weekly-verify" || pbs.start.Unix() != 0x6B0A4AB8 {
		t.Errorf("PBS: %+v", pbs)
	}
	// A PID wider than 32 bits is not a UPID (CodeQL go/incorrect-integer-conversion).
	if bad, ok := parseUPID("UPID:atlas:100000000:06891E91:6B0A35A4:vzdump:201:root@pam:"); ok {
		t.Errorf("33-bit PID accepted: %+v", bad)
	}
	act, ok := parseTaskLine("UPID:atlas:000EC090:00AAA3D2:6B0E2A27:vzdump:201:root@pam: 1 6B0E2B87 OK")
	if !ok || act.running || act.status != "OK" || act.end.Unix() != 0x6B0E2B87 {
		t.Errorf("active line: %+v", act)
	}
	run, ok := parseTaskLine("UPID:atlas:000EC090:00AAA3D2:6B0E2A27:vzdump:201:root@pam:")
	if !ok || !run.running {
		t.Errorf("with no end it is running: %+v", run)
	}
}

// fakeHost puts the PVE/PBS files under a temporary root, with the
// datastore's snapshot folders.
func fakeHost(t *testing.T) *Jobs {
	t.Helper()
	root := t.TempDir()
	put := func(dst, fixture string) {
		p := filepath.Join(root, dst)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, readFixture(t, "jobs/"+fixture), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(pveTaskIndex, "pve-index")
	put(pveTaskActive, "pve-active")
	put(pveJobsCfg, "jobs.cfg")
	put(pbsTaskArchive, "pbs-archive")
	put(pbsCfgDir+"/datastore.cfg", "datastore.cfg")
	put(pbsCfgDir+"/prune.cfg", "prune.cfg")
	put(pbsCfgDir+"/verification.cfg", "verification.cfg")
	put("/mnt/datastore/main/.gc-status", "gc-status.json")
	snaps := map[string][]string{
		"vm/201": {"2026-09-29T01:05:21Z", "2026-10-31T01:05:09Z", "2026-11-29T01:05:33Z", "2026-11-08T01:05:12Z", "2026-11-15T01:05:27Z", "2026-11-22T01:05:05Z",
			"2026-11-02T01:05:18Z", "2026-11-23T01:05:30Z", "2026-11-25T01:05:02Z", "2026-11-26T01:05:14Z", "2026-11-27T01:05:38Z", "2026-11-28T01:05:11Z",
			"2026-11-30T01:05:24Z", "2026-12-01T01:05:16Z"},
		"host/atlas":    {"2026-09-02T02:20:40Z", "2026-11-30T02:07:13Z", "2026-12-01T02:09:51Z"},
		"ns/lab/ct/300": {"2026-11-30T04:00:00Z"},
	}
	for g, ss := range snaps {
		for _, s := range ss {
			os.MkdirAll(filepath.Join(root, "/mnt/datastore/main", g, s), 0o755)
		}
		os.WriteFile(filepath.Join(root, "/mnt/datastore/main", g, "owner"), []byte("root@pam\n"), 0o644)
	}
	return &Jobs{Cfg: &Config{}, Root: root, Now: func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
		Alive:  func(int) bool { return false },
		Statfs: func(string) (uint64, uint64, error) { return 999653638144, 362387865600, nil }}
}

func TestPVEAndPBSFromRealTaskLogs(t *testing.T) {
	j := fakeHost(t)
	r := j.Collect(context.Background())
	by := map[string]agentproto.Job{}
	for _, jb := range r.Jobs {
		by[jb.ID] = jb
	}
	vz, ok := by["vzdump:201"]
	if !ok || vz.Title != "Backup of VM 201 to pbs-main (vzdump)" || vz.Schedule != "01:05" || vz.Kind != "backup" || vz.Source != "pve" {
		t.Fatalf("vzdump: %+v", vz)
	}
	if len(vz.Runs) != 63 {
		t.Errorf("%d vzdump backups, the index has 63 in 90 days", len(vz.Runs))
	}
	var failed []agentproto.JobRun
	for _, x := range vz.Runs {
		if x.Result == "failed" {
			failed = append(failed, x)
		}
	}
	if len(failed) != 2 || failed[1].Message != "job errors" || failed[1].Start != 0x6B04E2CC*1000 {
		t.Errorf("two failed (the last on Nov 24): %+v", failed)
	}
	for id, want := range map[string]struct {
		schedule string
		runs     int
	}{
		"pbs:garbage_collection:main-store": {"sun 05:00", 15},
		"pbs:prunejob:main-store":           {"daily", 90},
		"pbs:verificationjob:main-store":    {"sat 06:30", 13},
	} {
		jb, ok := by[id]
		if !ok || jb.Schedule != want.schedule || len(jb.Runs) != want.runs {
			t.Errorf("%s: %+v (want %+v)", id, jb, want)
		}
	}
	if len(r.Jobs) != 4 {
		t.Errorf("%d jobs; PBS per-group backups are not jobs of their own", len(r.Jobs))
	}
	if len(r.Stores) != 1 {
		t.Fatalf("datastores: %+v", r.Stores)
	}
	s := r.Stores[0]
	if s.Name != "main-store" || s.Path != "/mnt/datastore/main" || s.UsedBytes != 362387865600 || s.GC == nil ||
		s.GC.DiskBytes != 197436502016 || s.GC.IndexBytes != 2140385067008 || s.GC.At != 0x6B0BB150*1000 {
		t.Errorf("datastore: %+v gc %+v", s, s.GC)
	}
	groups := map[string]agentproto.BackupGroup{}
	for _, g := range s.Groups {
		groups[g.NS+"/"+g.Type+"/"+g.ID] = g
	}
	vm := groups["/vm/201"]
	if vm.Count != 14 || time.UnixMilli(vm.Last).UTC().Format(time.RFC3339) != "2026-12-01T01:05:16Z" || time.UnixMilli(vm.First).UTC().Format(time.RFC3339) != "2026-09-29T01:05:21Z" {
		t.Errorf("vm/201: %+v", vm)
	}
	if groups["/host/atlas"].Count != 3 || groups["lab/ct/300"].Count != 1 {
		t.Errorf("grupos: %+v", s.Groups)
	}
}

func TestTaskStillListedButGone(t *testing.T) {
	j := &Jobs{Alive: func(pid int) bool { return pid == 7 }}
	alive, _ := parseTaskLine("UPID:atlas:00000007:00AAA3D2:6B0E2A27:vzdump:201:root@pam:")
	gone, _ := parseTaskLine("UPID:atlas:00000008:00AAA3D2:6B0E2A27:vzdump:201:root@pam:")
	if j.taskRun(alive).Result != "running" || j.taskRun(gone).Result != "failed" {
		t.Error("a job with no end is running only if its process exists")
	}
	w, _ := parseTaskLine("UPID:atlas:00000008:00AAA3D2:6B0E2A27:vzdump:201:root@pam: 6B0E2B87 WARNINGS: 1")
	if r := j.taskRun(w); r.Result != "warning" || r.Message != "WARNINGS: 1" {
		t.Errorf("%+v", r)
	}
}

func TestSystemdJobsAndRunCommand(t *testing.T) {
	cfg := &Config{}
	cfg.Jobs.Runnable = []string{"backup-photos.service"}
	var started string
	j := &Jobs{Cfg: cfg, Root: t.TempDir(), Now: func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
		Timers: func(context.Context) ([]timerInfo, error) {
			return []timerInfo{
				{Timer: "backup-photos.timer", Service: "backup-photos.service", Description: "Restic backup of the photo library", Schedule: "*-*-* 01:25:00", Next: 1, ActiveState: "inactive"},
				{Timer: "kuma-push.timer", Service: "kuma-push.service", Description: "Pushes to Kuma"},
				{Timer: "apt-daily.timer", Service: "apt-daily.service", Description: "Daily apt download activities"},
			}, nil
		},
		Journal: func(_ context.Context, read func(io.Reader), args ...string) error {
			last := args[len(args)-1]
			// Without --all journalctl gives null for a field over 4096 bytes.
			if args[len(args)-2] != "backup-photos.service" || !slices.Contains(args, "--all") {
				t.Errorf("journalctl arguments: %v", args)
			}
			if strings.HasPrefix(last, "--after-cursor=") {
				if last != "--after-cursor=s=abc;i=1" {
					t.Errorf("cursor: %v", args)
				}
				return nil // nothing new since the last read
			}
			if !strings.HasPrefix(last, "--since=@") {
				t.Errorf("the first read uses --since: %v", args)
			}
			read(bytes.NewReader(append(readFixture(t, "jobs/journal-backup-photos.json"), `{"__CURSOR":"s=abc;i=1","MESSAGE":"x"}`+"\n"...)))
			return nil
		},
		StartUnit: func(_ context.Context, u string) error { started = u; return nil },
	}
	j.publish(j.Collect(context.Background()))
	r, v := j.Latest()
	if len(r.Jobs) != 1 || r.Jobs[0].ID != "systemd:backup-photos.service" || r.Jobs[0].Tool != "restic" || !r.Jobs[0].Runnable || len(r.Jobs[0].Runs) != 3 {
		t.Fatalf("%+v", r.Jobs)
	}
	if !j.Watches("backup-photos.service") || j.Watches("kuma-push.service") {
		t.Error("the task units count as watched, the others do not")
	}
	j.publish(j.Collect(context.Background()))
	if _, v2 := j.Latest(); v2 != v {
		t.Error("with no changes there is no new version (it is not resent)")
	}
	if err := j.Start(context.Background(), "systemd:backup-photos.service"); err != nil || started != "backup-photos.service" {
		t.Errorf("lanzar: %v %q", err, started)
	}
	cfg.Jobs.Runnable = nil
	if err := j.Start(context.Background(), "systemd:backup-photos.service"); err != ErrNotRunnable {
		t.Errorf("without jobs.runnable it is not started: %v", err)
	}
}

// A script that fails and then cleans up logs the cleanup last: the reason
// is the last line that reads as an error (lines of an update script).
func TestFailureReasonSkipsCleanup(t *testing.T) {
	var b strings.Builder
	line := func(id, extra string) {
		b.WriteString(`{"__REALTIME_TIMESTAMP":"1790000000000000","INVOCATION_ID":"` + id + `",` + extra + "}\n")
	}
	script := func(id, msg string) {
		m, _ := json.Marshal(msg)
		b.WriteString(`{"__REALTIME_TIMESTAMP":"1790000001000000","_SYSTEMD_INVOCATION_ID":"` + id + `","_PID":"9","MESSAGE":` + string(m) + "}\n")
	}
	for _, id := range []string{"a", "b"} {
		line(id, `"MESSAGE_ID":"7d4958e842da4a758f6c1cdc7b36dcc5","_PID":"1"`)
	}
	script("a", "[2026-09-29 04:37:26] FAILED: apt_ok=yes, failures: seafile.home.arpa(307)")
	script("a", "  WARNING: You have not turned on protection against thin pools running out of space.")
	script("a", "<root@pam> end task UPID:atlas:001D4F7D:0C160172:6ABB2469:qmstart:201:root@pam: OK")
	script("b", "rc=3")
	for _, id := range []string{"a", "b"} {
		line(id, `"MESSAGE_ID":"d9b373ed55a64feb8242e02dbe79a49c","_PID":"1","UNIT_RESULT":"exit-code"`)
	}
	u := &unitJournal{inv: map[string]*invocation{}}
	u.read(strings.NewReader(b.String()))
	runs := u.runs(timerInfo{})
	msgs := map[string]string{}
	for _, r := range runs {
		msgs[r.ID] = r.Message
	}
	if msgs["a"] != "exit-code: [2026-09-29 04:37:26] FAILED: apt_ok=yes, failures: seafile.home.arpa(307)" || msgs["b"] != "exit-code: rc=3" {
		t.Errorf("%q", msgs)
	}
}

func TestCopySaysWhatItCopied(t *testing.T) {
	const at = "2026-03-10T03:00:07.123456789+01:00"
	want, _ := time.Parse(time.RFC3339, at)
	for line, n := range map[string]int64{agentproto.CopiedLine + at: want.UnixMilli(), agentproto.CopiedLine: 0, "x " + agentproto.CopiedLine + at: 0} {
		b, _ := json.Marshal(map[string]string{"_SYSTEMD_INVOCATION_ID": "c1", "_PID": "50", "__REALTIME_TIMESTAMP": "1773108010000000", "MESSAGE": line})
		start := `{"INVOCATION_ID":"c1","_PID":"1","__REALTIME_TIMESTAMP":"1773108009000000","JOB_TYPE":"start","MESSAGE_ID":"7d4958e842da4a758f6c1cdc7b36dcc5","MESSAGE":"Starting"}`
		u := &unitJournal{inv: map[string]*invocation{}}
		u.read(strings.NewReader(start + "\n" + string(b) + "\n"))
		if rs := u.runs(timerInfo{}); len(rs) != 1 || rs[0].Copied != n {
			t.Errorf("%q: %+v, want %d", line, rs, n)
		}
	}
}

// A service that runs every minute fills more journal than a minute reads:
// each reading goes on from the last one, and only the latest runs stay in
// memory.
func TestJournalCutShortGoesOn(t *testing.T) {
	entry := func(i int, sec int, msg string) string {
		return fmt.Sprintf(`{"__CURSOR":"s=abc;i=%d","__REALTIME_TIMESTAMP":"%d000000","MESSAGE_ID":"%s","INVOCATION_ID":"run%d","_PID":"1"}`+"\n", i, 1796000000+i*60+sec, msg, i)
	}
	var b strings.Builder
	for i := range 2000 {
		b.WriteString(entry(i, 0, msgStarting) + entry(i, 5, msgDeactivated))
	}
	b.WriteString(entry(2000, 0, msgStarting) + `{"__CURSOR":"s=ab`)
	var from string
	j := &Jobs{Cfg: &Config{}, Now: func() time.Time { return time.Unix(1796000000+2001*60, 0) }, units: map[string]*unitJournal{}}
	j.Journal = func(_ context.Context, read func(io.Reader), args ...string) error {
		if from = args[len(args)-1]; strings.HasPrefix(from, "--since") {
			read(strings.NewReader(b.String()))
			return context.DeadlineExceeded
		}
		read(strings.NewReader(entry(2000, 5, msgDeactivated)))
		return nil
	}
	info := timerInfo{Service: "backup-photos.service"}
	job, errMsg := j.unitJob(context.Background(), j.Now(), info, "backup")
	if errMsg == "" {
		t.Error("a reading cut short says nothing")
	}
	// The end of the last run is still to be read: it is not a failure.
	if n := len(job.Runs); n < JobsMaxRuns-1 || job.Runs[n-1].ID != "run1999" || job.Runs[n-1].Result != "ok" {
		t.Fatalf("%d runs", n)
	}
	if n := len(j.units[info.Service].inv); n > JobsMaxRuns {
		t.Errorf("%d runs in memory", n)
	}
	job, errMsg = j.unitJob(context.Background(), j.Now(), info, "backup")
	if n := len(job.Runs); errMsg != "" || from != "--after-cursor=s=abc;i=2000" || job.Runs[n-1].ID != "run2000" || job.Runs[n-1].Result != "ok" {
		t.Errorf("second reading from %s: %s, %d runs", from, errMsg, n)
	}
}
