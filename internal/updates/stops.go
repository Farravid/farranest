package updates

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/upd"
	"github.com/farravid/farranest/internal/versions"
)

// Database: this update changes the major version of a database. Why and Text
// are what a person reads before applying it; nobody else can.
type Database struct {
	Engine string `json:"engine"` // PostgreSQL, MySQL, MariaDB
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"` // "" (either) when it could not be told
	Why    string `json:"why"`
	Text   string `json:"text"`
	Doc    string `json:"doc"`
	// NoCopy: Farranest can't copy the data of this container before updating
	// it, so it doesn't apply the change either.
	NoCopy bool `json:"noCopy,omitempty"`
}

// DatabaseFor is the warning the item shows for tag, or nil.
func (it *Item) DatabaseFor(tag string) *Database {
	switch {
	case it.Available != nil && it.Available.Tag == tag:
		return it.Available.Database
	case it.Beyond != nil && it.Beyond.Tag == tag:
		return it.Beyond.Database
	}
	return nil
}

// backwards: it goes to an earlier major.
func (db *Database) backwards() bool {
	from, ok1 := versions.Parse(db.From)
	to, ok2 := versions.Parse(db.To)
	return ok1 && ok2 && versions.Compare(to, from) < 0
}

// convertedData refuses to put another major version of a database on data
// the current one has converted, to a person too: it can start and damage
// them. old: the run being reverted, or nil.
func (m *Manager) convertedData(ctx context.Context, it *Item, tag string, db *Database, old *Run) error {
	left := m.copyLeft(ctx, it.ContainerID, db, old)
	why := fmt.Sprintf("Going back to %s takes %s from %s to %s, another major version, and its data are already converted: that version cannot use them. Nothing was changed. %s", tag, db.Engine, db.From, db.To, left)
	if db.From == "" || db.To == "" {
		why = fmt.Sprintf("Farranest cannot tell whether going back to %s changes the major version of %s. If it does, its data are already converted and that version cannot use them. Nothing was changed. %s", tag, db.Engine, left)
	}
	return &ApplyError{"database_major", why}
}

// copyLeft says whether a copy from before the change is still on the machine.
func (m *Manager) copyLeft(ctx context.Context, id string, db *Database, old *Run) string {
	var s *upd.Snapshot
	var at time.Time
	for _, r := range m.queryRuns(ctx, `WHERE container_id=? ORDER BY id`, id) {
		if r.Snapshot == nil || r.StartedAt.Add(keepSnapshot).Before(m.now()) {
			continue
		}
		if old != nil && r.ID == old.ID || r.Database != nil && r.Database.From == db.To && r.Database.To == db.From {
			s, at = r.Snapshot, r.StartedAt
		}
	}
	const byHand = "To go back, stop it, put a copy or a dump from before in place and change the version by hand."
	if s == nil {
		return "Farranest has no copy left from before the change. " + byHand
	}
	where := s.Dir
	if where == "" {
		where = s.ID
	}
	until := at.Add(keepSnapshot).Local().Format("2006-01-02")
	if len(s.LeftOut) > 0 {
		return fmt.Sprintf("The copy of its data from before is on its machine, in %s, until %s, without %s. %s", where, until, strings.Join(s.LeftOut, ", "), byHand)
	}
	return fmt.Sprintf("The copy of its data from before is on its machine, in %s, until %s. %s", where, until, byHand)
}

var databaseTexts = map[string][2]string{
	versions.Postgres: {
		"PostgreSQL does not start on the data of another major version. Before applying it, dump every database with pg_dumpall; afterwards, start the new version on a new, empty volume and restore the dump there. The official image also expects the volume at /var/lib/postgresql from version 18 on. Farranest copies the data folder first, and does not apply the update if the copy fails; it does not migrate the data.",
		"https://www.postgresql.org/docs/current/upgrading.html",
	},
	versions.MySQL: {
		"MySQL converts its data when the new version starts, and the previous version can't open them any more: the way back is a copy made before. An LTS series can't be skipped (5.7, then 8.0, then 8.4). Farranest copies the data folder first, and does not apply the update if the copy fails; it does not migrate the data.",
		"https://dev.mysql.com/doc/refman/8.4/en/upgrade-paths.html",
	},
	versions.MariaDB: {
		"MariaDB opens the data of an earlier version, but going back to the previous major version is not supported: the way back is a copy made before. mariadb-upgrade has to run after the change; the official image only does it when MARIADB_AUTO_UPGRADE is set. Farranest copies the data folder first, and does not apply the update if the copy fails; it does not migrate the data.",
		"https://mariadb.com/docs/server/server-management/install-and-upgrade-mariadb/downgrading-between-major-versions-of-mariadb",
	},
}

const heldDatabase = "It changes the major version of a database: a person decides."

// jumpError: the version asked for skips a mandatory stop.
func jumpError(s *upd.Stop) error {
	if s.Missing != "" {
		return &ApplyError{"skips_stop", fmt.Sprintf("Version %s skips a mandatory stop (%s), and the registry has no such tag", s.Target, s.Missing)}
	}
	return &ApplyError{"skips_stop", fmt.Sprintf("Version %s skips a mandatory stop: update to %s first", s.Target, s.Tag)}
}

func hasStops(ref upd.ImageRef, s upd.Strategy) bool {
	return s.OneMajor || versions.StopRule(ref.Repository) != nil
}

// runningImage reads what the registry says about the image that runs now.
func (m *Manager) runningImage(ctx context.Context, ref upd.ImageRef, digest string) (upd.Manifest, error) {
	if digest == "" {
		return upd.Manifest{}, nil
	}
	r := ref
	r.Digest = digest
	return m.tolerant(m.Registry.Resolve(ctx, r))
}

// tolerant: only a rate limit stops the check; an image that is gone from the
// registry just doesn't tell.
func (m *Manager) tolerant(mf upd.Manifest, err error) (upd.Manifest, error) {
	if _, ok := upd.IsRateLimited(err); ok {
		return upd.Manifest{}, err
	}
	if err != nil {
		return upd.Manifest{}, nil
	}
	return mf, nil
}

// checkJump looks for a mandatory stop between what runs and toTag. Tags that
// aren't versions (latest) are read from the images; known is false when
// they don't say.
func (m *Manager) checkJump(ctx context.Context, ref upd.ImageRef, s upd.Strategy, localDigest, toTag string, mf *upd.Manifest) (stop *upd.Stop, known bool, err error) {
	if !hasStops(ref, s) {
		return nil, true, nil
	}
	from, to := ref.Tag, toTag
	if !versions.IsVersion(from) {
		run, err := m.runningImage(ctx, ref, localDigest)
		if err != nil {
			return nil, false, err
		}
		from = versions.ImageVersion(ref.Repository, run)
	}
	if !versions.IsVersion(to) && mf != nil {
		to = versions.ImageVersion(ref.Repository, *mf)
	}
	if !versions.IsVersion(from) || !versions.IsVersion(to) {
		return nil, false, nil
	}
	tags, err := m.Registry.Tags(ctx, ref)
	if err != nil {
		return nil, false, err
	}
	if !versions.IsVersion(ref.Tag) && !strings.Contains(from, "-") {
		// nextcloud:fpm stops at 31.0.14-fpm.
		for _, t := range tags {
			if versions.IsVersion(t) && strings.HasSuffix(t, "-"+ref.Tag) {
				from += "-" + ref.Tag
				break
			}
		}
	}
	return versions.NextStop(ref.Repository, s.OneMajor, from, to, tags), true, nil
}

// dbMajor says whether going to toTag changes the major version of a
// database, or nil. The tag is enough when it tells (17-alpine, pg17); if
// not, the image config does, and when nothing tells, it is treated as one.
func (m *Manager) dbMajor(ctx context.Context, ref upd.ImageRef, localDigest, toTag string, mf *upd.Manifest) (*Database, error) {
	var next upd.Manifest
	if mf != nil {
		next = *mf
	}
	engine := versions.Engine(ref.Repository, next)
	if engine == "" {
		return nil, nil
	}
	from := versions.TagSeries(engine, ref.Repository, ref.Tag)
	to := versions.TagSeries(engine, ref.Repository, toTag)
	if from != "" && from == to {
		return nil, nil
	}
	var err error
	if to == "" {
		if mf == nil {
			r := ref
			r.Tag, r.Digest = toTag, ""
			if next, err = m.tolerant(m.Registry.Resolve(ctx, r)); err != nil {
				return nil, err
			}
		}
		to = versions.ImageSeries(engine, ref.Repository, next)
	}
	if from == "" {
		run, err := m.runningImage(ctx, ref, localDigest)
		if err != nil {
			return nil, err
		}
		from = versions.ImageSeries(engine, ref.Repository, run)
	}
	if from != "" && from == to {
		return nil, nil
	}
	db := &Database{Engine: engine, From: from, To: to, Text: databaseTexts[engine][0], Doc: databaseTexts[engine][1]}
	if from == "" || to == "" {
		db.Why = fmt.Sprintf("Neither the tag nor the image says which major version of %s it carries, so it may change it: a person decides.", engine)
	} else {
		db.Why = fmt.Sprintf("%s goes from %s to %s, another major version.", engine, from, to)
	}
	return db, nil
}

// missingStop: the version to propose needs a stop the registry doesn't have.
type missingStop struct{ stop *upd.Stop }

func (e *missingStop) Error() string { return e.stop.Text }

// reachable picks the newest of the allowed tags that skips no stop, and the
// stop that keeps the newest one out.
func reachable(ref upd.ImageRef, s upd.Strategy, allowed []string, newest string, tags []string) (string, *upd.Stop, error) {
	next := func(to string) *upd.Stop { return versions.NextStop(ref.Repository, s.OneMajor, ref.Tag, to, tags) }
	var stop *upd.Stop
	if newest != "" {
		stop = next(newest)
	}
	for _, tag := range allowed {
		if tag == ref.Tag {
			continue
		}
		n := next(tag)
		if n == nil {
			return tag, stop, nil
		}
		if stop == nil {
			stop = n
		}
		if n.Missing != "" {
			return "", n, &missingStop{n}
		}
	}
	return "", stop, nil
}

// movingStop refuses, or leaves to a person, a tag that isn't a version
// (latest) whose new image skips a stop. held is why a person has to look.
func (m *Manager) movingStop(ctx context.Context, ref upd.ImageRef, s upd.Strategy, localDigest string, mf *upd.Manifest) (stop *upd.Stop, held string, err error) {
	if versions.IsVersion(ref.Tag) {
		return nil, "", nil // 30-apache never leaves its major
	}
	stop, known, err := m.checkJump(ctx, ref, s, localDigest, ref.Tag, mf)
	if err != nil || known {
		return stop, "", err
	}
	return nil, fmt.Sprintf("The image does not say which version tag %s carries, so Farranest cannot tell whether it skips a mandatory stop: a person decides.", ref.Tag), nil
}

func isMissingStop(err error) *upd.Stop {
	var ms *missingStop
	if errors.As(err, &ms) {
		return ms.stop
	}
	return nil
}
