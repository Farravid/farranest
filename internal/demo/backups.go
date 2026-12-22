package demo

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
)

// atlasJobs: what atlas's agent would report about its backups and updates.
// The nightly restic copy failed nine days ago (B2 answered 503) and didn't
// run seventeen days ago (atlas was off), so the 35-day strip shows both.
// copyTask is the task that copies the documents to the USB disk.
func atlasJobs(now time.Time, copyTask string) agentproto.JobsReport {
	day := func(i, h, m int) time.Time {
		return time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location()).AddDate(0, 0, -i)
	}
	var restic, zfs, gc, apt, sync, kuma, docs, usb []agentproto.JobRun
	for i := 89; i >= 0; i-- {
		start, end, added := resticRun(now, i)
		if !end.After(now) && i != resticOff {
			r := agentproto.JobRun{ID: fmt.Sprintf("r%02d", i), Start: start.UnixMilli(), End: end.UnixMilli(), Result: "ok",
				Restic: &agentproto.ResticStats{Snapshots: 2, Files: 413_000 + int64(i*41), ProcessedBytes: 612 << 30, AddedBytes: added, StoredBytes: added * 9 / 10}}
			if i == resticFailed {
				r.End, r.Result, r.Restic = start.Add(4*time.Minute).UnixMilli(), "failed", nil
				r.Message = "exit-code: Fatal: unable to open repository at b2:atlas-backups: 503 Service Unavailable"
			}
			restic = append(restic, r)
		}
		if s := day(i, 1, 15); s.Before(now) && i < 40 {
			end := s.Add(time.Duration(95+i*13%50) * time.Second)
			docs = append(docs, agentproto.JobRun{ID: fmt.Sprintf("d%02d", i), Start: s.UnixMilli(), End: end.UnixMilli(), Result: "ok",
				Restic: &agentproto.ResticStats{Snapshots: 1, Files: 8_120 + int64(i*3), ProcessedBytes: 21 << 30, AddedBytes: int64(20+i*17%60) << 20, StoredBytes: int64(18+i*15%50) << 20}})
			// The USB disk was unplugged two days ago.
			r := agentproto.JobRun{ID: fmt.Sprintf("u%02d", i), Start: end.UnixMilli(), End: end.Add(time.Duration(40+i*11%30) * time.Second).UnixMilli(), Result: "ok", Copied: s.Add(3 * time.Second).UnixMilli()}
			if i < 2 {
				r.Copied = 0
				r.End, r.Result, r.Message = end.Add(2*time.Second).UnixMilli(), "failed", "exit-code: ERROR: cannot open /mnt/usb/restic: check that it is mounted or reachable. Nothing was created there"
			}
			usb = append(usb, r)
		}
		if s := day(i, 2, 0); s.Before(now) {
			zfs = append(zfs, agentproto.JobRun{ID: fmt.Sprintf("z%02d", i), Start: s.UnixMilli(), End: s.Add(4 * time.Second).UnixMilli(), Result: "ok"})
		}
		if s := day(i, 4, 30); s.Before(now) {
			gc = append(gc, agentproto.JobRun{ID: fmt.Sprintf("g%02d", i), Start: s.UnixMilli(), End: s.Add(time.Duration(90+i%40) * time.Second).UnixMilli(), Result: "ok"})
		}
		if i < 3 {
			// Every 5 and every minute: the last three days are plenty.
			for m := 0; m < 24*60; m += 5 {
				if s := day(i, 0, 0).Add(time.Duration(m) * time.Minute); s.Before(now) {
					r := agentproto.JobRun{ID: fmt.Sprintf("s%d-%d", i, m), Start: s.UnixMilli(), End: s.Add(3 * time.Second).UnixMilli(), Result: "ok"}
					sync = append(sync, r)
					kuma = append(kuma, agentproto.JobRun{ID: fmt.Sprintf("k%d-%d", i, m), Start: s.UnixMilli(), End: s.Add(time.Second).UnixMilli(), Result: "ok"})
				}
			}
		}
		if s := day(i, 6, 10+i%45); s.Before(now) {
			apt = append(apt, agentproto.JobRun{ID: fmt.Sprintf("a%02d", i), Start: s.UnixMilli(), End: s.Add(time.Duration(20+i%90) * time.Second).UnixMilli(), Result: "ok"})
		}
	}
	next := func(h, m int) int64 {
		t := day(0, h, m)
		if t.Before(now) {
			t = t.AddDate(0, 0, 1)
		}
		return t.UnixMilli()
	}
	// The latest past occurrence: before 04:30, today's run hasn't happened yet.
	last := func(h, m int) int64 {
		t := day(0, h, m)
		if t.After(now) {
			t = t.AddDate(0, 0, -1)
		}
		return t.UnixMilli()
	}
	vol := uint64(8) << 40 // atlas's /srv, where the datastore lives
	return agentproto.JobsReport{At: now.UnixMilli(), Jobs: []agentproto.Job{
		{ID: "systemd:restic-backup.service", Kind: "backup", Source: "systemd", Tool: "restic", Title: "Nightly restic backup (photos and documents to B2 and the USB disk)",
			Unit: "restic-backup.service", Schedule: "*-*-* 03:00:00", Next: next(3, 0), Runnable: true, Runs: restic},
		{ID: "systemd:zfs-snapshot.service", Kind: "backup", Source: "systemd", Tool: "snapshot", Title: "Daily snapshot of tank/data",
			Unit: "zfs-snapshot.service", Schedule: "*-*-* 02:00:00", Next: next(2, 0), Runs: zfs},
		{ID: "pbs:garbage_collection:store", Kind: "backup", Source: "pbs", Tool: "pbs", Title: "PBS: garbage collection of store",
			Schedule: "04:30", Next: next(4, 30), Runs: gc},
		{ID: "task:photos-to-nas", Kind: "task", Source: "farranest", Tool: "script", Title: "Copy new phone photos to the NAS folder",
			Unit: "farranest-task-photos-to-nas.service", Schedule: "every 5m", Runnable: true, Task: "photos-to-nas", Runs: sync},
		{ID: "task:documents", Kind: "backup", Source: "farranest", Tool: "restic", Title: "Documents",
			Unit: "farranest-task-documents.service", Schedule: "*-*-* 01:15:00", Next: next(1, 15), Runnable: true, Task: "documents", Runs: docs},
		{ID: "task:" + copyTask, Kind: "backup", Source: "farranest", Tool: "restic", Title: "Documents → USB disk",
			Unit: "farranest-task-" + copyTask + ".service", Schedule: "manual", Runnable: true, Task: copyTask, Runs: usb},
		{ID: "systemd:kuma-push.service", Kind: "task", Source: "systemd", Tool: "script", Title: "Push heartbeats to Uptime Kuma",
			Unit: "kuma-push.service", Schedule: "*:0/5", Runs: kuma},
		{ID: "systemd:apt-daily-upgrade.service", Kind: "update", Source: "systemd", Tool: "apt", Title: "unattended-upgrades (security patches)",
			Unit: "apt-daily-upgrade.service", Schedule: "*-*-* 6:00", Next: next(6, 25), Runs: apt},
	}, Stores: []agentproto.BackupStore{{Kind: "pbs", Name: "store", Path: "/srv/pbs", TotalBytes: vol, UsedBytes: vol * 91 / 100,
		GC: &agentproto.PBSGC{At: last(4, 30), IndexBytes: 31 << 40, DiskBytes: 7 << 40, RemovedBytes: 41 << 30},
		Groups: []agentproto.BackupGroup{
			{Type: "ct", ID: "104", Count: 14, First: day(89, 1, 0).UnixMilli(), Last: last(1, 0)},
			{Type: "host", ID: "atlas", Count: 21, First: day(120, 1, 30).UnixMilli(), Last: last(1, 30)},
			{Type: "vm", ID: "201", Count: 9, First: day(60, 1, 15).UnixMilli(), Last: day(3, 1, 15).UnixMilli()},
		}}}}
}

// atlasPackages: Ubuntu with three security fixes waiting and a kernel
// installed but not yet booted.
func atlasPackages(now time.Time) agentproto.PackagesReport {
	upd, sec := "Ubuntu:24.04/noble-updates", "Ubuntu:24.04/noble-security"
	r := agentproto.PackagesReport{At: now.UnixMilli(), Manager: "apt", ListsAt: now.Add(-3 * time.Hour).UnixMilli(), RebootRequired: true,
		RebootPkgs: []string{"linux-image-6.8.0-51-generic"},
		Pending: []agentproto.PendingPkg{
			{Name: "openssl", From: "3.0.13-0ubuntu3.4", To: "3.0.13-0ubuntu3.5", Origin: sec, Security: true},
			{Name: "libssl3t64", From: "3.0.13-0ubuntu3.4", To: "3.0.13-0ubuntu3.5", Origin: sec, Security: true},
			{Name: "curl", From: "8.5.0-2ubuntu10.5", To: "8.5.0-2ubuntu10.6", Origin: sec, Security: true},
			{Name: "docker-ce", From: "5:27.4.1-1~ubuntu.24.04~noble", To: "5:27.5.0-1~ubuntu.24.04~noble", Origin: "Docker CE:noble"},
			{Name: "docker-ce-cli", From: "5:27.4.1-1~ubuntu.24.04~noble", To: "5:27.5.0-1~ubuntu.24.04~noble", Origin: "Docker CE:noble"},
			{Name: "containerd.io", From: "1.7.24-1", To: "1.7.25-1", Origin: "Docker CE:noble"},
			{Name: "systemd", From: "255.4-1ubuntu8.4", To: "255.4-1ubuntu8.5", Origin: upd},
			{Name: "libsystemd0", From: "255.4-1ubuntu8.4", To: "255.4-1ubuntu8.5", Origin: upd},
			{Name: "python3-urllib3", From: "2.0.7-1ubuntu0.1", To: "2.0.7-1ubuntu0.2", Origin: upd},
			{Name: "tzdata", From: "2024a-3ubuntu1.1", To: "2025a-0ubuntu0.24.04", Origin: upd},
			{Name: "ubuntu-drivers-common", From: "1:0.9.7.6ubuntu3.1", To: "1:0.9.7.6ubuntu3.2", Origin: upd},
			{Name: "rocm-smi-lib", To: "6.3.1.60301-48", Origin: "ROCm:noble"},
		}}
	r.Kernel.Running, r.Kernel.Newest = "6.8.0-49-generic", "6.8.0-51-generic"
	for i := 170; i >= 0; i -= 3 {
		s := time.Date(now.Year(), now.Month(), now.Day(), 6, 14, 0, 0, now.Location()).AddDate(0, 0, -i)
		if s.After(now) {
			continue
		}
		n := 1 + i%5
		run := agentproto.AptRun{Start: s.UnixMilli(), End: s.Add(time.Duration(20+n*9) * time.Second).UnixMilli(), Command: "/usr/bin/unattended-upgrade", Upgraded: n}
		for k := 0; k < n; k++ {
			run.Packages = append(run.Packages, []string{"libc6 2.39-0ubuntu8.3 → 2.39-0ubuntu8.4", "openssh-server 1:9.6p1-3ubuntu13.5 → 1:9.6p1-3ubuntu13.7", "libxml2 2.9.14+dfsg-1.3ubuntu3 → 2.9.14+dfsg-1.3ubuntu3.1", "python3.12 3.12.3-1ubuntu0.3 → 3.12.3-1ubuntu0.4", "sudo 1.9.15p5-3ubuntu5 → 1.9.15p5-3ubuntu5.24.04.1"}[k])
		}
		r.History = append(r.History, run)
	}
	manual := now.AddDate(0, 0, -12).Add(-5 * time.Hour)
	r.History = append(r.History, agentproto.AptRun{Start: manual.UnixMilli(), End: manual.Add(4 * time.Minute).UnixMilli(), Command: "apt full-upgrade",
		RequestedBy: "sam (1000)", Upgraded: 41, Installed: 2, Packages: []string{"linux-image-6.8.0-51-generic 6.8.0-51.52", "linux-modules-6.8.0-51-generic 6.8.0-51.52", "docker-ce 5:27.3.1-1 → 5:27.4.1-1", "mesa-vulkan-drivers 24.0.9 → 24.2.8"}})
	sort.Slice(r.History, func(i, j int) bool { return r.History[i].Start < r.History[j].Start })
	return r
}

// atlasTasks: the Farranest tasks atlas's demo jobs belong to.
func atlasTasks() []agentproto.TaskDef {
	return []agentproto.TaskDef{{Name: "photos-to-nas", Title: "Copy new phone photos to the NAS folder", Kind: "task",
		Schedule: "every 5m", Enabled: true, Timeout: "30min",
		Script: "#!/bin/bash\n# New photos from the phone's upload folder to /srv/nas/photos\nset -euo pipefail\nrsync -a --ignore-existing /srv/uploads/phone/ /srv/nas/photos/\n"}}
}

// documentsTask is a backup plan that saves to both of atlas's repositories.
func documentsTask(ctx context.Context, f *fleet.Fleet, atlas int64) agentproto.TaskDef {
	p := &agentproto.BackupPlan{Tag: "documents", Paths: []string{"/srv/documents"}, Exclude: []string{"*.tmp"}, Keep: agentproto.BackupKeep{Daily: 30, Monthly: 12}, ReadDataOn: 7, CopyTo: make([]agentproto.PlanCopy, 1)}
	rs, _ := f.Repos(ctx)
	for _, r := range rs {
		if r.MachineID == atlas && r.Name == "USB disk" {
			p.CopyTo[0].Repo = r.ID
		} else if r.MachineID == atlas {
			p.Repo = r.ID
		}
	}
	return agentproto.TaskDef{Name: "documents", Title: "Documents", Kind: "backup", Schedule: "*-*-* 01:15:00", Persistent: true, Enabled: true, Plan: p}
}

// The days, counted back from today, when the nightly copy failed and when
// atlas was off and it didn't run.
const resticFailed, resticOff = 9, 17

// resticRun is the nightly copy of i days ago: when it started, when it
// ended and how much it added.
func resticRun(now time.Time, i int) (start, end time.Time, added int64) {
	start = time.Date(now.Year(), now.Month(), now.Day(), 3, 0, 0, 0, now.Location()).AddDate(0, 0, -i).Add(time.Duration(i*37%240) * time.Second)
	end = start.Add(time.Duration(33+(i*7)%19) * time.Minute)
	return start, end, int64(300+(i*733)%2200) << 20
}

// lastBackup is the newest nightly copy that ended by now, so the push
// monitor, the unit and the job tell the same time.
func lastBackup(now time.Time) (start, end time.Time, added int64) {
	for i := 0; ; i++ {
		if start, end, added = resticRun(now, i); !end.After(now) && i != resticFailed && i != resticOff {
			return start, end, added
		}
	}
}

// backupPush is the message the nightly copy pushes when it ends.
func backupPush(now time.Time) string {
	start, end, added := lastBackup(now)
	return fmt.Sprintf("Backup done: %.1f GB new in %d min", float64(added)/(1<<30), int(end.Sub(start).Minutes()))
}

func backupEnd(now time.Time) time.Time {
	_, end, _ := lastBackup(now)
	return end
}
