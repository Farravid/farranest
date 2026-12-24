package demo

import (
	"context"
	"time"

	"github.com/farravid/farranest/internal/housereview"
	"github.com/farravid/farranest/internal/store"
)

// SeedHouseReview leaves last night's house review: the demo has no model to
// make one.
func SeedHouseReview(ctx context.Context, st *store.Store, now time.Time) {
	var n int
	st.DB.QueryRowContext(ctx, `SELECT count(*) FROM house_findings`).Scan(&n)
	if n > 0 {
		return
	}
	d := 24 * time.Hour
	last := now.Add(-7 * time.Hour)
	for _, f := range []struct {
		kind, resource, name, link  string
		machine                     int64
		level                       int
		title, detail, proof        string
		verdict, why, todo          string
		first, notified, known, end time.Duration // ago; 0 = never
	}{
		{housereview.DiskFills, "disk:1:/srv", "/srv", "/infrastructure/machines/1", 1, 2,
			"The disk /srv of atlas will be full in 9 days", "It is at 91% (737 GB free) and has kept growing for the last two weeks", "",
			housereview.Tell, "The photos, the documents and the media library live on it. When it fills up, the nightly backup and the uploads fail together.",
			"See what grew with the folders view of atlas. The downloads folder is the first place to look.", 7 * time.Hour, 7 * time.Hour, 0, 0},
		{housereview.LogErrors, "container:1:paperless", "paperless", "/containers/1:paperless", 1, 1,
			"New errors in the log of paperless", "The same line, 14 times in the last day", "[ERROR] [celery] Mail account scans@example.com: authentication failed",
			housereview.Tell, "Since yesterday it can't sign in to the mailbox it takes scans from, so what you send by mail is not filed. The app itself answers, and no monitor sees it.",
			"Renew the mailbox password in Paperless, under Mail.", 7 * time.Hour, 7 * time.Hour, 0, 0},
		{housereview.BackupUntested, "repo:2", "USB disk", "/automation/backups/repos/2", 1, 1,
			"Nothing has ever been restored from USB disk", "It keeps 14 copies, and Farranest has no restore from it that ended well", "",
			housereview.Tell, "It is the only copy at home. A copy nobody has restored may turn out to be useless the day it is needed.",
			"Restore one folder to a temporary path and open a file.", 4 * d, 4 * d, 0, 0},
		{housereview.Restarts, "container:1:vaultwarden", "vaultwarden", "/containers/1:vaultwarden", 1, 1,
			"vaultwarden restarts by itself", "Docker has restarted it 4 times. It last started 6 h ago", "",
			housereview.Aside, "The four restarts came together while the machine was starting, and it has been steady since.", "", 7 * time.Hour, 0, 0, 0},
		{housereview.NoBackup, "machine:2", "tower", "/infrastructure/machines/2", 2, 1,
			"tower has no backup", "It has no scheduled backup, and no backup store has a copy of it", "",
			housereview.Tell, "It is a desktop that is often off, and nothing copies its files.", "Add a backup task for its home folder, or mark it as known if nothing on it matters.", 12 * d, 12 * d, 11 * d, 0},
		{housereview.CertExpiring, "monitor:cert:grafana", "grafana.home.arpa", "/monitors", 0, 1,
			"The certificate of grafana.home.arpa is not being renewed", "It expires in 6 days, on " + now.Add(4*d).Format("2006-01-02"), "",
			housereview.Tell, "Every other certificate of the proxy was renewed three weeks ago.", "", 9 * d, 9 * d, 0, 2 * d},
	} {
		at := func(ago time.Duration) any {
			if ago == 0 {
				return nil
			}
			return now.Add(-ago).UnixMilli()
		}
		by, seen := "", last
		if f.known > 0 {
			by = User
		}
		if f.end > 0 {
			seen = now.Add(-f.end)
		}
		st.DB.ExecContext(ctx, `INSERT INTO house_findings(kind,resource,machine_id,name,link,level,title,detail,proof,verdict,why,todo,first_seen,last_seen,notified_at,notified_level,known_at,known_by,ended_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			f.kind, f.resource, f.machine, f.name, f.link, f.level, f.title, f.detail, f.proof, f.verdict, f.why, f.todo, at(f.first), seen.UnixMilli(), at(f.notified), f.level, at(f.known), by, at(f.end))
	}
	st.PutJSON(ctx, "house-review", map[string]any{"lastDaily": now, "last": housereview.Run{At: last, DurationMs: 194_000, By: "schedule", Machines: 2, Containers: 25,
		Unread: []housereview.Unread{
			{Kinds: []string{housereview.LogErrors}, Machine: "tower", Names: []string{}, Why: "Reading logs is turned off in its agent"},
			{Kinds: []string{housereview.MemoryLimit}, Machine: "atlas", Names: []string{"grafana", "vaultwarden"}, Why: "Docker did not give its details"}},
		Parts: 1, Found: 5, New: 3, Tokens: 18_240, Model: "local-model"}})
}
